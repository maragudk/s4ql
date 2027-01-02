package stmttest

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The errors of a join that SQLite does not give for the text of the statement. [JoinOutcome.Err] has
// them with the operator, if any, and the offset, such as "s4ql: integer overflow in + (at offset 17)".
const (
	JoinDivision  = "s4ql: division by zero"
	JoinOverflow  = "s4ql: integer overflow"
	JoinNotFinite = "s4ql: real result that is not finite"
	JoinTwoRows   = "s4ql: subquery used as a value gave more than one row"
)

var joinErrorPattern = regexp.MustCompile("(" + JoinDivision + "|" + JoinOverflow + "|" + JoinNotFinite + `) in \S+ \(at offset \d+\)`)

// JoinTable is one table of a join: its columns, of which one or more are the primary key, and its indexes, in
// the order in which they were created.
type JoinTable struct {
	Columns []TableColumn
	Indexes []TableIndex
	// Others gives the table of a name that the subquery of an IN reads, in the database of this one. It
	// can be nil for a select without such a subquery.
	Others func(name stmt.Name) JoinTable
	// Reals makes the models hold its columns of type REAL, and the sums of them, as those of [Forward] do.
	Reals bool
	// Pinned, if it is not nil, are the columns that a condition pins, in place of those that the conditions of the select
	// do. Rows that tie are then not taken for what they show.
	Pinned func(position int) bool
	// Body are the rows of a common table expression or a subquery in FROM that the join reads as they are, or nil for a
	// table.
	Body *JoinBody
}

// JoinBody are the rows of a body as a table of a join: the first of the columns of the table is the number of the row,
// which no statement names, and is its primary key.
type JoinBody struct {
	// Source gives the rows to SQLite, as a query in parentheses.
	Source string
	// Key are the positions of the columns that tell the rows apart, unless Hidden: the body does not show one of them. A
	// body with no such column that is not hidden has one row at the most.
	Key    []int
	Hidden bool
	// Alike is whether two of its rows can have the same key, where it hides none of it.
	Alike bool
	// One is whether it has one row at the most, whatever its Key.
	One bool
}

func (b *JoinBody) one() bool { return b != nil && (b.One || len(b.Key) == 0 && !b.Hidden) }

// source gives the table n as SQLite reads it.
func (t JoinTable) source(n stmt.Name) string {
	if t.Body != nil {
		return t.Body.Source
	}
	return Quote(n.Value)
}

// JoinQuery runs a query on SQLite with the arguments of its parameters. It gives each row as its
// values joined by commas, an integer in digits, a text as [strconv.Quote] writes it, NULL as null, a
// real as [fmt.Sprint] does, after any other text, and a value of another type in any other way.
// With an error it gives the rows before it.
type JoinQuery func(src string, args []any) ([]string, error)

// JoinModel is a select of one table or more by s4ql's rules of order: the accesses that the rules choose,
// and the statement written again so that SQLite runs the same loops, tests the same conditions in
// the same order, and fails where s4ql does.
type JoinModel struct {
	q      *stmt.Select
	args   []any
	query  JoinQuery
	tables []JoinTable
	names  []string // folded, as the statement refers to each table
	// all are the conditions of WHERE and then those of each ON, in the order of the text.
	all []joinCondition
	// loops are the joins, in the order of the text.
	loops []joinLoop

	// Failed is the error of a constant or a subquery, which comes before any row, or "".
	Failed string
	// Empty reports whether no row is read: a condition between values is not true, or LIMIT is 0.
	Empty bool
	// Lookup reports whether a key or an index of each table after the first serves its join.
	Lookup bool
	// Keyed is false for a LIMIT on joined rows whose ORDER BY can tie two rows of one of the tables, as
	// [TellsApart] says.
	Keyed bool
	// twice refuses a term of ORDER BY or GROUP BY that an earlier one of the clause is too, or is "".
	twice string
	// Outer is the access to the first table.
	Outer Access
	// Unsure is set where a subquery decides whether the outer table is read at all.
	Unsure bool
	// Order is "delivered", "sorted", or "" for a statement without ORDER BY.
	Order string
	limit int64 // -1 for none
	// forced reports whether the outer table is scanned whole, whatever the rules choose, where an EXISTS
	// that finds nothing counts at its place in the text.
	forced bool
	// path is the access that is forced, also for a correlated subquery, or nil.
	path *Access
	// none reports whether a condition between values leaves the outer access nothing to read.
	none bool
	// one reports whether the select reads one table, which is the outer one.
	one bool
	// only is a condition that a row must meet, or "", before those of WHERE are tested, or after them if
	// late, and keep are more conditions of WHERE.
	only string
	late bool
	keep []string
	// inRow is set while the text of an operand of a value with a column is written, and inPart while that of
	// a part of one that has no column is.
	inRow, inPart bool
	// ranks reports whether one statement of SQLite gives the groups under a LIMIT, in the order of an
	// aggregate, and not one for each group.
	ranks bool
	// reals is set where a value may be a real.
	reals bool
	// sums is whether it fails for a sum or an average of reals that is not finite.
	sums bool
	// values are the texts of the scalar subqueries, by their number from 0.
	values []*string
	// soft is set to write the error of a correlated subquery in the select list as a value.
	soft bool
	// sets are the subqueries of IN, by their number from 0, or nil for one that is not of IN.
	sets []*joinSet
	// planned are the models of those subqueries, and refusals the refusals of them, in the order of the text.
	planned  []setModel
	refusals []string
	// laterals are the correlated subqueries, by their number from 0, or nil for one that is not, and
	// correlated is set where there is one.
	laterals []*joinLateral
	// outside, if it is not nil, says which are correlated in place of laterals.
	outside    func(subquery int) bool
	correlated bool
	// used reports for each subquery whether the select has it: that of a write has the conditions alone.
	used []bool
	// wide is set where one of them has several columns, which is the error in Failed.
	wide bool
}

// uniqueSets of the table beside its primary key.
func (t JoinTable) uniqueSets() []UniqueSet {
	var sets []UniqueSet
	for _, ix := range t.Indexes {
		if !ix.Unique {
			continue
		}
		set := UniqueSet{Index: ix.Name}
		for _, c := range ix.Columns {
			set.Columns = append(set.Columns, c.Position)
		}
		sets = append(sets, set)
	}
	return sets
}

// tellsApart is [TellsApart] for the table.
func (t JoinTable) tellsApart(has, pinned columnSet) (index string, ok bool) {
	return TellsApart(t.Columns, t.uniqueSets(), has, pinned)
}

// bothNeed gives the indexes that a and b both have, of two ways that a statement is decided, each with those that it needs.
func bothNeed(a, b string) string {
	needs := ""
	for index := range strings.SplitSeq(a, ",") {
		if slices.Contains(strings.Split(b, ","), index) {
			needs = addNeed(needs, index)
		}
	}
	return needs
}

// addNeed adds the name of an index to needs, sorted names joined by commas, unless it is there or is "".
func addNeed(needs, index string) string {
	names := slices.DeleteFunc(strings.Split(needs, ","), func(name string) bool { return name == "" })
	if index == "" || slices.Contains(names, index) {
		return needs
	}
	return strings.Join(slices.Sorted(slices.Values(append(names, index))), ",")
}

// addNeeds is needs with the names in more, as [addNeed] adds each.
func addNeeds(needs, more string) string {
	for index := range strings.SplitSeq(more, ",") {
		needs = addNeed(needs, index)
	}
	return needs
}

// orderNeeds gives the unique indexes that the LIMIT and the windows of the select q of the tables need, as
// [JoinModel.Needs], but for a SELECT DISTINCT and for groups, which need none for them.
func orderNeeds(q *stmt.Select, tables []JoinTable) string {
	if q.GroupBy != nil || q.HasAggregate() || q.Distinct || !q.HasTable() {
		return ""
	}
	q = listedOut(q, tables)
	w := &WindowModel{q: q, visits: newJoinModel(q, tables), limit: -1}
	if q.Limited() {
		w.limit = 0
	}
	if w.order() != nil {
		return ""
	}
	needs := w.needs
	if q.Limited() {
		by := func(side int) columnSet {
			return func(position int) bool {
				return slices.ContainsFunc(w.by, func(t windowTerm) bool { return w.column(t.expression) == w.at(side, position) })
			}
		}
		alike, ok := w.visits.showsAlike(by, w.visits.correlates)
		switch {
		case ok && w.total:
			needs = bothNeed(needs, alike)
		case !w.total:
			needs = alike
		}
	}
	for _, r := range q.Results {
		if e := r.Value.Expression; e.Window.Function == stmt.WindowRowNumber {
			more, _ := w.keyed(e.Operands)
			needs = addNeeds(needs, more)
		}
	}
	return needs
}

// SubqueryNeeds gives the unique indexes that the subqueries of the select q and of its bodies, and those of its bodies that have a
// LIMIT, need to tie no two rows, joined by commas, where table gives a table by its name. One of EXISTS needs none.
func SubqueryNeeds(q *stmt.Select, table func(n stmt.Name) JoinTable) string {
	needs := ""
	exists, sets := existsOf(q), setsOf(q)
	for i, sub := range q.Subqueries {
		if slices.Contains(exists, i+1) {
			continue
		}
		if slices.Contains(sets, i+1) {
			needs = addNeeds(needs, SubqueryNeeds(&sub, table))
			if sub.Limited() {
				more, _ := inOrderUnder(&sub, q, table, nil)
				needs = addNeeds(needs, more)
			}
			continue
		}
		if sub.Body != nil {
			continue
		}
		tables := []JoinTable{table(sub.Table)}
		for _, j := range sub.Joins {
			tables = append(tables, table(j.Table))
		}
		if sub.Distinct && sub.Limited() && sub.OrderBy == nil && sub.GroupBy == nil && !sub.HasAggregate() {
			// Its one column has to be the same in every row, or of a table of which the pins leave one row.
			m := newJoinModel(&sub, tables)
			more, _ := m.showsAlike(func(int) columnSet { return func(int) bool { return false } }, m.correlates)
			needs = addNeeds(needs, more)
			continue
		}
		needs = addNeeds(needs, orderNeeds(&sub, tables))
	}
	bodies := []*stmt.Body{q.Body}
	for _, j := range q.Joins {
		bodies = append(bodies, j.Body)
	}
	for _, b := range bodies {
		if b == nil {
			continue
		}
		needs = addNeeds(needs, bodyNeeds(b.Select, table))
		for _, arm := range b.Arms {
			needs = addNeeds(needs, bodyNeeds(arm.Select, table))
		}
	}
	return needs
}

// bodyNeeds is [SubqueryNeeds] of a select whose rows another one reads, with what its own LIMIT needs.
func bodyNeeds(q *stmt.Select, table func(n stmt.Name) JoinTable) string {
	needs := SubqueryNeeds(q, table)
	if q.Limited() {
		more, _ := InOrder(q, table, nil)
		needs = addNeeds(needs, more)
	}
	return needs
}

// joinLoop is one join of a [JoinModel]: the reads of its table for each row of the tables before it.
type joinLoop struct {
	stmt.Join
	// access to the table. The values that it pins are placeholders.
	access Access
	// guard are the conditions of the lookup, whose pairs are the only ones that the engine sees.
	guard []*joinCondition
	// probes are the columns of the tables before it that supply the lookup's values.
	probes []joinColumn
}

// joinColumn is the column at the position of the table at side in FROM.
type joinColumn struct{ side, position int }

type joinCondition struct {
	stmt.Condition
	// join is the number of the join whose ON has the condition, from 1, or 0 for one of WHERE.
	join int
	// match reports whether the condition is one of ON of a left join, which decides a match and does not
	// filter.
	match bool
	// named reports for each table whether the condition names a column of it, and last is the last of
	// them, or 0 for a condition that names none.
	named []bool
	last  int
	// subquery reports whether a scalar subquery or an EXISTS gives one of its values.
	subquery bool
	// known are the values of its constants and subqueries: of Tested, of Value, and of List.
	tested, value *string
	list          []*string
	// outcome of a condition between values: true, false, or NULL.
	outcome string
	// text of the condition for SQLite, which raises the errors of s4ql.
	text string
	// first is the text of the side of a comparison with a correlated subquery that is computed first; the
	// subquery on the other side runs only where it is not NULL. "" for any other condition.
	first string
	// sides of an OR, each the conditions that AND joins.
	sides [][]joinCondition
	// settled is set once the outcome of a condition between values is known.
	settled bool
}

// constant reports whether the condition names no column of a table.
func (c *joinCondition) constant() bool { return !slices.Contains(c.named, true) }

// newJoinModel of the select q of the tables, which only names them.
func newJoinModel(q *stmt.Select, tables []JoinTable) *JoinModel {
	m := &JoinModel{q: q, tables: tables, limit: -1, Keyed: true, one: len(q.Joins) == 0}
	m.sums = slices.ContainsFunc(tables, func(t JoinTable) bool { return t.Reals })
	m.reals = m.sums
	name := func(table, alias stmt.Name) {
		if alias.Raw != "" {
			table = alias
		}
		m.names = append(m.names, asciiFold(table.Value))
	}
	name(q.Table, q.Alias)
	for _, j := range q.Joins {
		name(j.Table, j.Alias)
		m.loops = append(m.loops, joinLoop{Join: j})
	}
	return m
}

// PlanJoin models the select q of the tables, in the order of the text, whose names SQLite resolves, with the
// arguments args, an int64, a string, or nil each. A forced access replaces the outer one that the
// rules choose. It computes the constants and the subqueries of q with query. An error is a statement
// that it does not model, or one of query.
func PlanJoin(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery) (*JoinModel, error) {
	path := forced
	if forced != nil && forced.Index != "" && !slices.ContainsFunc(tables[0].Indexes, func(ix TableIndex) bool { return ix.Name == forced.Index }) {
		// A path by the name of an index that the table does not have leaves the rules in place, and a
		// correlated subquery can be of a table that has it.
		forced = nil
	}
	return planJoinBy(q, args, tables, forced, path, query)
}

// planJoinBy is [PlanJoin] with path as the access that the correlated subqueries of q are forced to.
func planJoinBy(q *stmt.Select, args []any, tables []JoinTable, forced, path *Access, query JoinQuery) (*JoinModel, error) {
	// The alias of a value ties every row, and no sort reads it.
	ordered := *q
	ordered.OrderBy = slices.DeleteFunc(slices.Clone(q.OrderBy), func(o stmt.OrderColumn) bool {
		if o.Result == 0 {
			return false
		}
		r := q.Results[o.Result-1]
		return r.Column.Raw == "" && !r.Value.Expression.Present() && subqueryOf(r.Value) == 0
	})
	q = &ordered
	m := newJoinModel(q, tables)
	m.args, m.query, m.forced, m.path = args, query, forced != nil && forced.Full, path
	if q.Limited() {
		n, ok := BoundValue(q.Limit, args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		m.limit = n
	}
	if err := m.plans(); err != nil {
		return nil, err
	}
	if m.wide || m.correlated && m.refusals != nil {
		return m, nil
	}
	if err := m.holds(); err != nil {
		return nil, err
	}
	if err := m.conditions(); err != nil {
		return nil, err
	}
	if m.later() != nil {
		return m, nil
	}
	if err := m.lookup(); err != nil {
		return nil, err
	}
	if err := m.order(); err != nil {
		return nil, err
	}
	if m.Refusal() != "" {
		return m, nil
	}
	if err := m.compute(); err != nil || m.Failed != "" {
		return m, err
	}
	return m, m.access(forced)
}

// holds gives an error for a statement with a type, a value, or an operation that the model does not have.
func (m *JoinModel) holds() error {
	failed := m.holdsTypes()
	// ofLike gives an error for an operand of LIKE that the model does not have. It has every literal and
	// argument.
	var ofLike func(e stmt.Expression) error
	value := func(t stmt.Term) error {
		switch v := BoundValue(t, m.args).(type) {
		case nil, int64, string:
			return nil
		case float64:
			if m.reals {
				return nil
			}
			return errors.New("a real")
		default:
			return fmt.Errorf("a value of the type %T", v)
		}
	}
	var expression func(e stmt.Expression) error
	expression = func(e stmt.Expression) error {
		if n := leaves(e); n > maxLeaves {
			return fmt.Errorf("an expression that the model writes with %v values", n)
		}
		switch e.Kind {
		case stmt.ExprValue:
			return value(stmt.Term{Value: e.Value})
		case stmt.ExprParameter:
			return value(stmt.Term{Parameter: e.Parameter})
		case stmt.ExprCall:
			// The profiles that this model judges write CAST AS REAL for integers alone, for which it is finite.
			if !e.Chooses() && !cannotFail(e.Function) && !slices.Contains([]stmt.Function{stmt.FuncHex, stmt.FuncLower, stmt.FuncCastReal}, e.Function) {
				return fmt.Errorf("the function %v", e.Function)
			}
		case stmt.ExprExists, stmt.ExprExcluded:
			return errors.New("EXISTS or EXCLUDED in an expression")
		}
		check := expression
		if e.Kind == stmt.ExprLike {
			check = ofLike
		}
		for _, o := range e.Operands {
			if err := check(o); err != nil {
				return err
			}
		}
		return nil
	}
	ofLike = func(e stmt.Expression) error {
		if e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter {
			return nil
		}
		return expression(e)
	}
	term := func(t stmt.Term) error {
		switch {
		case t.Subquery > 0, t.Expression.Kind == stmt.ExprSubquery, m.lateralOf(t) != nil:
			return nil
		case t.Expression.Present():
			return expression(t.Expression)
		}
		return value(t)
	}
	for _, r := range m.q.Results {
		failed = errors.Join(failed, term(r.Value))
	}
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.On())) {
		if isLike(c.Operator) {
			failed = errors.Join(failed, expression(c.Expression))
			for _, t := range append([]stmt.Term{c.Tested}, c.List...) {
				failed = errors.Join(failed, ofLike(t.Expression))
			}
			continue
		}
		failed = errors.Join(failed, term(c.Tested), expression(c.Expression), term(c.Value))
		for _, t := range c.List {
			failed = errors.Join(failed, term(t))
		}
	}
	for _, e := range slices.Concat(m.q.GroupBy, m.q.Having) {
		failed = errors.Join(failed, expression(e))
	}
	for _, o := range m.q.OrderBy {
		failed = errors.Join(failed, expression(o.Expression))
	}
	for i, sub := range m.q.Subqueries {
		if !sub.Set && m.has(i) && m.lateralAt(i) == nil {
			failed = errors.Join(failed, holdsSubquery(sub))
		}
	}
	if !m.ranks && m.one && m.grouped() && m.limit >= 0 && slices.ContainsFunc(m.q.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == 0 }) &&
		slices.ContainsFunc(m.q.Results, func(r stmt.ResultColumn) bool {
			e := r.Value.Expression
			return computed(e) && (e.Kind != stmt.ExprAggregate || e.Aggregate.Adds() || computed(e.Operands[0]))
		}) {
		// The engine computes the results of a group only where it is among the first of those so far.
		failed = errors.Join(failed, errors.New("LIMIT on groups that an aggregate orders, with a result that can fail"))
	}
	return failed
}

// holdsSubquery gives an error for a subquery that SQLite can answer in another way than s4ql, whose own
// errors the model does not raise in it, or that [subqueryText] does not write whole.
func holdsSubquery(sub stmt.Select) error {
	if sub.GroupBy != nil || sub.Having != nil {
		return errors.New("a subquery with GROUP BY or HAVING")
	}
	for _, r := range sub.Results {
		e := r.Value.Expression
		if e.Kind == stmt.ExprAggregate && !e.Aggregate.Adds() && (len(e.Operands) == 0 || e.Operands[0].Kind == stmt.ExprColumn) {
			continue
		}
		if e.Present() {
			return errors.New("a subquery that computes a result")
		}
	}
	for _, c := range Leaves(sub.Where) {
		if isLike(c.Operator) && !c.Expression.Present() && !slices.ContainsFunc(append([]stmt.Term{c.Tested}, c.List...), func(t stmt.Term) bool {
			return t.Expression.Present() && t.Expression.Kind != stmt.ExprColumn
		}) {
			// SQLite and s4ql compute nothing before a LIKE of columns and values.
			continue
		}
		if c.Expression.Present() || slices.ContainsFunc(append([]stmt.Term{c.Tested, c.Value}, c.List...), func(t stmt.Term) bool { return t.Expression.Present() }) {
			return errors.New("a subquery that computes a condition")
		}
	}
	for _, o := range sub.OrderBy {
		if o.Name.Raw == "" {
			return errors.New("a subquery that computes a term of ORDER BY")
		}
	}
	return nil
}

// maxLeaves is how many values the model writes for one expression. The operators of the profile
// [Joins] stay below it, and so do those of [CTE] that merges put into one another: 6 / (n - 2) of one
// of a level before writes about twelve times the values of that.
const maxLeaves = 20_000

// leaves gives how many values [JoinModel.expression] writes for e, which has each operand of an integer
// operator several times, or more than [maxLeaves] once there are more.
func leaves(e stmt.Expression) int {
	n := 0
	for _, o := range e.Operands {
		times := 1
		switch e.Kind {
		case stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply:
			times = 3
		case stmt.ExprDivide:
			times = 4
		case stmt.ExprIn, stmt.ExprLike:
			times = 2
		}
		if n += times * leaves(o); n > maxLeaves {
			return n
		}
	}
	return max(n, 1)
}

func asciiFold(s string) string { return (stmt.Name{Value: s}).Fold() }

// resolve the name n to its table, from 0, and the position of its column.
func (m *JoinModel) resolve(n stmt.Name) (side, position int, err error) {
	found := -1
	for i, t := range m.tables {
		if n.Qualifier != "" && asciiFold(n.Qualifier) != m.names[i] {
			continue
		}
		p := ColumnOf(t.Columns, stmt.Name{Value: n.Value})
		if p < 0 {
			continue
		}
		if found >= 0 {
			// The first of the columns of a star is its alias.
			if m.q.Results == nil && m.q.Columns == nil {
				return found, position, nil
			}
			return 0, 0, fmt.Errorf("the name %q is ambiguous", n.Raw)
		}
		found, position = i, p
	}
	if found < 0 {
		return 0, 0, fmt.Errorf("no table of the join has the column %q", n.Raw)
	}
	return found, position, nil
}

func (m *JoinModel) column(side, position int) string {
	return joinAlias(side) + "." + Quote(m.tables[side].Columns[position].Name)
}

// joinAlias is the name of the table at side in the statement that a [JoinModel] writes.
func joinAlias(side int) string { return string(rune('a' + side)) }

// keyColumn is the first column of the primary key of the table at side, which is NULL for no row of it.
func (m *JoinModel) keyColumn(side int) string { return m.column(side, m.key(side)) }

func (m *JoinModel) key(side int) int { return KeyOf(m.tables[side].Columns)[0] }

// conditions of WHERE and of each ON, each with the tables that it names.
func (m *JoinModel) conditions() error {
	var failed error
	var read func(cs []stmt.Condition, join int) []joinCondition
	read = func(cs []stmt.Condition, join int) (all []joinCondition) {
		for _, c := range cs {
			j := joinCondition{Condition: c, join: join, match: join > 0 && m.loops[join-1].Left, named: make([]bool, len(m.tables)), list: make([]*string, len(c.List))}
			for _, side := range c.Sides {
				inside := read(side, join)
				for _, o := range inside {
					for i, named := range o.named {
						j.named[i] = j.named[i] || named
					}
					j.last, j.subquery = max(j.last, o.last), j.subquery || o.subquery
				}
				j.sides = append(j.sides, inside)
			}
			var names func(e stmt.Expression)
			see := func(n stmt.Name) {
				side, _, err := m.resolve(n)
				failed = errors.Join(failed, err)
				j.named[side], j.last = true, max(j.last, side)
			}
			names = func(e stmt.Expression) {
				if e.Kind == stmt.ExprColumn {
					see(e.Column)
				}
				for _, o := range e.Operands {
					names(o)
				}
			}
			if c.Column.Raw != "" {
				see(c.Column)
			}
			names(c.Expression)
			for _, t := range append([]stmt.Term{c.Tested, c.Value}, c.List...) {
				names(t.Expression)
				if l := m.lateralOf(t); l != nil {
					for _, n := range l.names {
						j.named[n.side], j.last = true, max(j.last, n.side)
					}
					continue
				}
				j.subquery = j.subquery || t.Subquery > 0
			}
			all = append(all, j)
		}
		return all
	}
	m.all = read(m.q.Where, 0)
	for i, l := range m.loops {
		m.all = append(m.all, read(l.On, i+1)...)
	}
	return failed
}

// each condition, those of WHERE before those of ON.
func (m *JoinModel) each() iter.Seq[*joinCondition] {
	return func(yield func(*joinCondition) bool) {
		for i := range m.all {
			if !yield(&m.all[i]) {
				return
			}
		}
	}
}

// later gives the first condition of an ON, those of WHERE left out, that names a table after its join, or nil.
func (m *JoinModel) later() *joinCondition {
	for c := range m.each() {
		if c.join > 0 && c.last > c.join {
			return c
		}
	}
	return nil
}

// matches reports whether the conditions of ON of a join of two tables decide a match, as they do in a
// left join, and do not filter.
func (m *JoinModel) matches() bool { return !m.one && m.loops[0].Left }

func (m *JoinModel) aggregated() bool { return m.q.HasAggregate() || m.grouped() }
func (m *JoinModel) grouped() bool    { return len(m.q.GroupBy) > 0 }

// alone gives the column that the term t is, or false.
func alone(t stmt.Term) (stmt.Name, bool) {
	return t.Expression.Column, t.Expression.Kind == stmt.ExprColumn
}

// lookup chooses the access of each loop.
func (m *JoinModel) lookup() error {
	m.Lookup = true
	for i := range m.loops {
		if err := m.lookupOf(i + 1); err != nil {
			return err
		}
	}
	return nil
}

// lookupOf chooses the access to the table at inner by the conditions that can serve it: each compares a
// column of it with a column of a table before it or with a value. Those of a left join are in its ON, and
// those of another join in any clause that does not decide a match.
func (m *JoinModel) lookupOf(inner int) error {
	type probe struct {
		*joinCondition
		position int
		outer    *joinColumn
		op       stmt.Operator
	}
	loop := &m.loops[inner-1]
	var probes []probe
	var terms []stmt.Condition
	columns, indexes := m.tables[inner].Columns, m.tables[inner].Indexes
	// equal are the columns of the rows of a body that find them, all together.
	var equal []IndexKeyColumn
	for c := range m.each() {
		// moved is set for a condition behind a left join, which finds no rows of its table.
		moved := loop.Left && !c.match
		if c.match != loop.Left && !moved || c.match && c.join != inner || c.last != inner {
			continue
		}
		if c.Column.Raw == "" || isIn(c.Condition) || isLike(c.Operator) || m.ofLateral(c.Condition) {
			continue
		}
		side, position, err := m.resolve(c.Column)
		if err != nil {
			return err
		}
		p := probe{joinCondition: c, position: position, op: c.Operator}
		if n, ok := alone(c.Value); ok {
			other, at, err := m.resolve(n)
			switch {
			case err != nil:
				return err
			case other == side:
				continue
			case side == inner:
				p.outer = &joinColumn{other, at}
			default:
				p.position, p.outer, p.op = at, &joinColumn{side, position}, c.Operator.Swapped()
			}
		} else if side != inner || c.Value.Expression.PerRow() {
			continue
		}
		column := columns[p.position]
		if moved {
			continue
		}
		if p.op == stmt.OpIsNull && !takesNull(column) || p.op != stmt.OpEqual && m.tables[inner].Body != nil {
			continue
		}
		term := stmt.Condition{Column: stmt.Name{Raw: Quote(column.Name), Value: column.Name}, Operator: p.op}
		if p.op != stmt.OpIsNull && p.op != stmt.OpIsNotNull {
			term.Value = LiteralTerm(placeholder(column))
		}
		terms, probes = append(terms, term), append(probes, p)
		if m.tables[inner].Body != nil && !slices.ContainsFunc(equal, func(k IndexKeyColumn) bool { return k.Position == p.position }) {
			equal = append(equal, IndexKeyColumn{Position: p.position})
		}
	}
	if equal != nil {
		indexes = []TableIndex{{Name: "rows", Columns: equal}}
		m.tables = slices.Clone(m.tables)
		m.tables[inner].Indexes = indexes
	}
	var ok bool
	if loop.access, ok = ChosenAccess(columns, indexes, &stmt.Select{Where: terms}, nil); !ok {
		return errors.New("no access to the inner table")
	}
	pinned := len(loop.access.Pins)
	m.Lookup = m.Lookup && (pinned > 0 || m.tables[inner].Body.one())
	key, _ := AccessKey(columns, indexes, loop.access)
	for i, k := range key {
		for _, p := range probes {
			pins := p.op == stmt.OpEqual || p.op == stmt.OpIsNull
			bounds := p.op == stmt.OpLess || p.op == stmt.OpLessOrEqual || p.op == stmt.OpGreater || p.op == stmt.OpGreaterOrEqual
			if p.position != k.Position || i < pinned && !pins || i == pinned && !bounds || i > pinned {
				continue
			}
			loop.guard = append(loop.guard, p.joinCondition)
			if p.outer != nil {
				loop.probes = append(loop.probes, *p.outer)
			}
			if pins {
				break
			}
		}
	}
	return nil
}

func placeholder(c TableColumn) any {
	switch strings.ToUpper(c.Type) {
	case "TEXT":
		return ""
	case "REAL":
		return 0.0
	case "BLOB":
		return []byte{}
	}
	return int64(0)
}

// order says how the rows come in the order of ORDER BY, and whether a LIMIT has every key.
func (m *JoinModel) order() error {
	if err := m.repeats(); err != nil {
		return err
	}
	if m.aggregated() {
		m.Keyed = m.limit < 0 || m.inOrder()
		return nil
	}
	if len(m.q.OrderBy) > 0 {
		m.Order = "sorted"
	}
	for _, o := range m.q.OrderBy {
		if _, _, _, err := m.orderColumn(o); err != nil {
			return err
		}
	}
	m.Keyed = m.limit < 0 || m.inOrder()
	return nil
}

// inOrder reports whether the rows come in one order, as [InOrder] says. [BodyJoinModel] judges a join of bodies itself.
func (m *JoinModel) inOrder() bool {
	if slices.ContainsFunc(m.tables, func(t JoinTable) bool { return t.Body != nil }) {
		return true
	}
	_, ok := InOrder(m.q, tablesOf(m.q, m.tables), m.args)
	return ok
}

// repeats finds the first term of GROUP BY, or else of ORDER BY, that is what an earlier one is.
func (m *JoinModel) repeats() error {
	var terms []stmt.Expression
	for i, e := range m.q.GroupBy {
		term := located(m.q, e, ColumnsOf(m.tables)...)
		if slices.ContainsFunc(terms, term.Equal) {
			m.twice = fmt.Sprintf("column named twice in GROUP BY (at offset %v)", m.q.GroupOffsets[i])
			return nil
		}
		terms = append(terms, term)
	}
	if m.aggregated() {
		// The statement pass says which terms repeat another there, unless GROUP BY names an alias or two
		// terms write a column in two ways.
		groups := map[int]bool{}
		for _, o := range m.q.OrderBy {
			if o.Group > 0 && groups[o.Group] {
				at := o.Name.Offset
				if o.Expression.Present() {
					at = o.Expression.Span.Start
				}
				m.twice = fmt.Sprintf("column named twice in ORDER BY (at offset %v)", at)
				return nil
			}
			groups[o.Group] = true
		}
		return nil
	}
	seen := map[[2]int]bool{}
	for _, o := range m.q.OrderBy {
		side, position, ok, err := m.orderColumn(o)
		of := [2]int{side, position}
		switch {
		case err != nil:
			return err
		case !ok && o.Result == 0:
			continue
		case !ok:
			of = [2]int{-1, o.Result}
		}
		if seen[of] {
			m.twice = fmt.Sprintf("column named twice in ORDER BY (at offset %v)", o.Name.Offset)
			return nil
		}
		seen[of] = true
	}
	return nil
}

// orderColumn gives the column that the term o of ORDER BY sorts by, or false for an expression.
func (m *JoinModel) orderColumn(o stmt.OrderColumn) (side, position int, ok bool, err error) {
	if o.Expression.Present() {
		return 0, 0, false, nil
	}
	name := o.Name
	if o.Result > 0 {
		if name = m.q.Results[o.Result-1].Column; name.Raw == "" {
			return 0, 0, false, nil
		}
	}
	side, position, err = m.resolve(name)
	return side, position, true, err
}

// sortsValue reports whether a term of ORDER BY is a value that the statement computes for each row.
func (m *JoinModel) sortsValue() bool {
	return slices.ContainsFunc(m.q.OrderBy, func(o stmt.OrderColumn) bool {
		_, _, column, _ := m.orderColumn(o)
		return !column
	})
}

// compute the constants of WHERE and then of ON, the subqueries in the order of the text, and the
// outcome of each condition between values.
func (m *JoinModel) compute() error {
	constant := func(t stmt.Term) (*string, error) {
		if !t.Expression.Present() || t.Expression.PerRow() || m.Failed != "" {
			return nil, nil
		}
		return m.evaluate(m.expression(t.Expression))
	}
	all := func(f func(c *joinCondition) error) error {
		for c := range m.each() {
			if err := f(c); err != nil || m.Failed != "" {
				return err
			}
		}
		return nil
	}
	err := all(func(c *joinCondition) (err error) {
		if c.sides != nil {
			return m.early(c)
		}
		if c.tested, err = constant(c.Tested); err != nil {
			return err
		}
		if c.value, err = constant(c.Value); err != nil {
			return err
		}
		for i, t := range c.List {
			if c.list[i], err = constant(t); err != nil {
				return err
			}
		}
		if m.Failed == "" {
			m.Failed = m.likeConstants(c.Condition)
		}
		return nil
	})
	if err != nil || m.Failed != "" {
		return err
	}
	values := make([]*string, len(m.q.Subqueries))
	// An OR between values can fail, and those that have no subquery do so before any subquery.
	if err := all(func(c *joinCondition) error {
		if !c.constant() || c.subquery {
			return nil
		}
		return m.settle(c, values)
	}); err != nil || m.Failed != "" {
		return err
	}
	exists, later := map[int]bool{}, map[int]bool{}
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.On())) {
		if c.Operator == stmt.OpExists {
			exists[c.Value.Subquery-1] = true
		}
	}
	_ = all(func(c *joinCondition) error {
		for _, side := range c.Sides {
			for _, o := range Leaves(side) {
				later[o.Tested.Subquery-1], later[o.Value.Subquery-1] = true, true
			}
		}
		return nil
	})
	m.sets = make([]*joinSet, len(m.q.Subqueries))
	for i, sub := range m.q.Subqueries {
		if !m.has(i) {
			continue
		}
		if m.lateralAt(i) != nil {
			if err := m.computeLateral(i, values); err != nil {
				return err
			}
			continue
		}
		if sub.Set {
			if err := m.set(i, later, values); err != nil || m.Failed != "" {
				return err
			}
			continue
		}
		if m.limit == 0 {
			// The engine computes none.
			values[i] = new("null")
			m.Unsure = true
			continue
		}
		if !sub.Limited() || exists[i] {
			// The order counts for nothing then, not even for the first row that fails.
			sub.OrderBy = nil
		}
		text, bound := subqueryText(sub, m.args)
		if sub.OrderBy == nil && scansByKey(sub) {
			// SQLite would take an index that has the columns, or read one end of it for min and max. The
			// LIMIT keeps the conditions outside.
			table := Quote(sub.Table.Value)
			by := " indexed by " + Quote("sqlite_autoindex_"+sub.Table.Value+"_1")
			if sub.Table.Fold() == SchemaTable {
				// SQLite has no index of its key.
				by = " order by name"
			}
			text = strings.Replace(text, " from "+table, " from (select * from "+table+by+" limit -1) as "+table, 1)
		}
		// The engine computes its constants first, and stops at the second row.
		src, failure := "select * from "+text+" limit 2", ""
		if BoundValue(sub.Limit, m.args) != int64(0) {
			for _, c := range sub.Where {
				failure = cmp.Or(failure, m.likeConstants(c))
			}
		}
		if exists[i] {
			src = "select exists " + text
		}
		rows, err := m.query(src, bound)
		if failure != "" {
			err = errors.New(failure)
		}
		if err != nil {
			if later[i] {
				return fmt.Errorf("a subquery in an OR that fails: %w", err)
			}
			m.Failed = err.Error()
			return nil
		}
		switch len(rows) {
		case 0:
			values[i] = new("null")
		case 1:
			values[i] = new(literalSQL(rows[0]))
			if _, err := parseLiteral(*values[i]); err != nil {
				return fmt.Errorf("a subquery that gives %v", rows[0])
			}
		default:
			if later[i] {
				// The first row that reaches the condition finds the second row.
				values[i] = new(m.raiseTwoRows(i + 1))
				continue
			}
			for c := range m.each() {
				for _, t := range []stmt.Term{c.Tested, c.Value} {
					if t.Subquery == i+1 {
						m.Failed = fmt.Sprintf("%v (at offset %v)", JoinTwoRows, t.Span.Start)
					}
				}
			}
			for _, r := range m.q.Results {
				if subqueryOf(r.Value) == i+1 {
					m.Failed = fmt.Sprintf("%v (at offset %v)", JoinTwoRows, r.Value.Span.Start)
				}
			}
			return nil
		}
	}
	if m.grouped() && m.limit != 0 {
		for _, h := range m.q.Having {
			if h.HasColumn() || h.HasAggregate() || h.HasSet() {
				continue
			}
			// A constant condition of HAVING that is not true discards every group before the loops.
			truth, err := m.evaluate("coalesce(" + m.expression(h) + ", 0)")
			if err != nil || truth == nil {
				return err
			}
			if *truth == "0" {
				m.Empty, m.Unsure = true, true
			}
		}
	}
	m.values = values
	return all(func(c *joinCondition) error { return m.settle(c, values) })
}

// settle the condition c, whose subqueries have the values: its text and, of one between values, its
// outcome, which can set m.Failed for an OR.
func (m *JoinModel) settle(c *joinCondition, values []*string) error {
	if c.settled {
		return nil
	}
	c.settled = true
	m.put(c, values)
	if err := m.write(c); err != nil {
		return err
	}
	if !c.constant() {
		return nil
	}
	if c.sides != nil && !m.reaches(c) {
		c.outcome, c.text = "true", "1"
		return nil
	}
	from := ""
	if c.sides != nil {
		from = m.constantRow()
	}
	truth, err := m.evaluate("case when "+c.text+" then 'true' when "+c.text+" is null then 'NULL' else 'false' end", from)
	if c.sides != nil && m.Failed != "" {
		return nil
	}
	if err != nil || truth == nil {
		return errors.Join(err, errors.New("a condition between values that fails: "+m.Failed))
	}
	c.outcome = strings.Trim(*truth, "'")
	c.text = map[bool]string{true: "1", false: "0"}[c.outcome == "true"]
	on := c.match
	// A path that a test forces reads the rows also beside an EXISTS that finds nothing.
	placed := c.subquery && (c.Operator != stmt.OpExists || m.forced)
	switch {
	case c.outcome == "true":
	case !on && !placed:
		m.Empty, m.none = true, true
	case !on:
		m.Unsure = true
	}
	if on || placed {
		// SQLite tests a condition without a column before the loops, and s4ql counts this one at
		// its place. The key of the outer table is never NULL.
		c.text = "(" + m.keyColumn(0) + " is null or " + c.text + ")"
	}
	return nil
}

// evaluate the text of an expression without a column, or of one with a column of from. It sets
// m.Failed for an error.
func (m *JoinModel) evaluate(text string, from ...string) (*string, error) {
	// The name of the column would be the text, which can be longer than a limit.
	rows, err := m.query("select "+text+" as v"+strings.Join(from, ""), nil)
	if err != nil {
		m.Failed = joinError(err)
		return nil, nil
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("select %v gives %v rows", text, len(rows))
	}
	return new(literalSQL(rows[0])), nil
}

// literalSQL of a value as a [JoinQuery] writes it.
func literalSQL(v string) string {
	if s, err := strconv.Unquote(v); err == nil {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return v
}

// joinError is the text of an error of SQLite, with those of [raise] as the errors of s4ql.
func joinError(err error) string {
	if raised := raisedPattern.FindStringSubmatch(err.Error()); raised != nil {
		return raised[1]
	}
	if own := joinErrorPattern.FindString(err.Error()); own != "" {
		return own
	}
	return err.Error()
}

// formed gives the conditions of HAVING of the select q behind one that is true and computes every sum and average of q, in the
// order of the text, if one that is not finite fails: s4ql forms the aggregates of a group before it tests the group.
func (m *JoinModel) formed(q *stmt.Select, having []string) []string {
	if !m.sums {
		return having
	}
	var calls []string
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Aggregate.Adds() {
			calls = append(calls, "typeof("+m.expression(e)+")")
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range q.Results {
		walk(r.Value.Expression)
	}
	for _, h := range q.Having {
		walk(h)
	}
	for _, o := range q.OrderBy {
		walk(o.Expression)
	}
	if calls == nil {
		return having
	}
	return append([]string{"max('', " + strings.Join(calls, ", ") + ") >= ''"}, having...)
}

// raise is an expression of SQLite that fails with the error own of the operator of e.
func raise(own string, e stmt.Expression) string {
	return fmt.Sprintf("json_extract('{}', '%v in %v (at offset %v)')", own, e.Kind, e.Span.Start)
}

func valueSQL(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case string:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	case float64:
		return strconv.FormatFloat(v, 'e', -1, 64)
	case []byte:
		return fmt.Sprintf("x'%x'", v)
	}
	return fmt.Sprint(v)
}

// expression writes e for SQLite, where an integer operator that overflows and a division by zero
// raise an error, as they fail in s4ql. SQLite would compute a part without a column of a value with one before
// it reads a row, and s4ql computes it with the value, so such a part has a call of random here.
func (m *JoinModel) expression(e stmt.Expression) string {
	if len(e.Operands) > 0 {
		inRow, inPart := m.inRow, m.inPart
		defer func() { m.inRow, m.inPart = inRow, inPart }()
		computes := e.Kind == stmt.ExprCall || e.Kind == stmt.ExprConcat
		m.inPart = m.inPart || m.inRow && computes && !e.PerRow()
		m.inRow = m.inRow || e.PerRow() && computes
	}
	if e.Chooses() {
		return choiceText(e, m.expression)
	}
	leaf := func(v any) string {
		if m.inPart {
			return "iif(random() is null, null, " + valueSQL(v) + ")"
		}
		return valueSQL(v)
	}
	switch e.Kind {
	case stmt.ExprValue:
		return leaf(BoundValue(stmt.Term{Value: e.Value}, m.args))
	case stmt.ExprParameter:
		return leaf(m.args[e.Parameter-1])
	case stmt.ExprColumn:
		side, position, err := m.resolve(e.Column)
		if err != nil {
			panic("stmttest: " + err.Error())
		}
		return m.column(side, position)
	case stmt.ExprAggregate:
		call := aggregateText(e, m.expression)
		if m.sums && e.Aggregate.Adds() {
			arg := m.expression(e.Operands[0])
			// SQLite gives an infinity, or NULL for the difference of two.
			return fmt.Sprintf("(case when count(%[1]v) > 0 and (%[2]v is null or %[2]v in (9e999, -9e999)) then %[3]v else %[2]v end)", arg, call,
				fmt.Sprintf("json_extract('{}', '%v in %v (at offset %v)')", JoinNotFinite, e.Aggregate, e.Span.Start))
		}
		return call
	case stmt.ExprCall:
		return choiceText(e, m.expression)
	case stmt.ExprIsNull:
		return "(" + m.expression(e.Operands[0]) + " " + e.Operator.String() + ")"
	case stmt.ExprIn:
		if e.Subquery > 0 {
			return m.inSet(e)
		}
		var list []string
		for _, o := range e.Operands[1:] {
			list = append(list, m.expression(o))
		}
		return "(" + inList(m.expression(e.Operands[0]), e.Operator, list, slices.ContainsFunc(e.Operands[1:], computed)) + ")"
	case stmt.ExprLike:
		var list []string
		for _, o := range e.Operands[1:] {
			list = append(list, m.expression(o))
		}
		return likeText(m.expression(e.Operands[0]), e.Operator, list, slices.ContainsFunc(e.Operands[1:], computed))
	case stmt.ExprOr:
		// A condition, of which only its truth counts, as [JoinModel.writeSides] writes one.
		text := "(case"
		for _, o := range e.Operands {
			text += " when " + m.expression(o) + " then 1"
		}
		return text + " else 0 end)"
	case stmt.ExprAnd:
		var texts []string
		for _, o := range e.Operands {
			texts = append(texts, m.expression(o))
		}
		return chain(texts)
	case stmt.ExprNegate:
		x := m.expression(e.Operands[0])
		return fmt.Sprintf("(case when typeof(%[1]v) = 'integer' and typeof(-(%[1]v)) = 'real' then %[2]v else 0 - (%[1]v) end)", x, raise(JoinOverflow, e))
	}
	l, r := m.expression(e.Operands[0]), m.expression(e.Operands[1])
	op := e.Kind.String()
	switch e.Kind {
	case stmt.ExprCompare:
		return "(" + l + " " + e.Operator.String() + " " + r + ")"
	case stmt.ExprConcat:
		return "(" + l + " || " + r + ")"
	}
	text := "(case"
	if e.Kind == stmt.ExprDivide {
		text += fmt.Sprintf(" when %v is not null and %v = 0 then %v", l, r, raise(JoinDivision, e))
	}
	return text + fmt.Sprintf(" when typeof(%[1]v) = 'integer' and typeof(%[2]v) = 'integer' and typeof(%[1]v %[3]v %[2]v) = 'real' then %[4]v else %[1]v %[3]v %[2]v end)", l, r, op, raise(JoinOverflow, e))
}

// computed reports whether e computes a value of each row, and so can fail.
func computed(e stmt.Expression) bool {
	return e.PerRow() && len(e.Operands) > 0
}

// inList writes the test of left by op, IN or NOT IN, against the elements of list. SQLite stops at an
// equal element and the engine computes them all, so before a list with a computed element left and
// every element are computed in their order: a typeof is never NULL.
func inList(left string, op stmt.Operator, list []string, computed bool) string {
	text := left + " " + op.String() + " (" + strings.Join(list, ", ") + ")"
	if !computed {
		return text
	}
	first := "typeof(" + left + ")"
	for _, e := range list {
		first += " || typeof(" + e + ")"
	}
	return "case when " + first + " is null then null else " + text + " end"
}

// write the condition c for SQLite.
func (m *JoinModel) write(c *joinCondition) error {
	term := func(t stmt.Term, known *string) string {
		switch {
		case known != nil:
			return *known
		case t.Expression.Present():
			return m.expression(t.Expression)
		}
		return valueSQL(BoundValue(t, m.args))
	}
	var left string
	switch {
	case c.sides != nil:
		return m.writeSides(c)
	case c.Operator == stmt.OpExists:
		if c.text = *c.value; c.Not {
			c.text = "not " + c.text
		}
		return nil
	case c.Column.Raw != "":
		side, position, err := m.resolve(c.Column)
		if err != nil {
			return err
		}
		left = m.column(side, position)
	case c.Expression.Present():
		left = m.expression(c.Expression)
	default:
		left = term(c.Tested, c.tested)
	}
	switch {
	case c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull:
		c.text = left + " " + c.Operator.String()
	case m.lateralOf(c.Value) != nil && isIn(c.Condition):
		c.text = m.lateralIn(m.lateralOf(c.Value), left, c.Operator)
	case c.value != nil && isIn(c.Condition):
		c.text = left + " " + c.Operator.String() + " " + *c.value
	case isIn(c.Condition), isLike(c.Operator):
		var list []string
		for i, t := range c.List {
			list = append(list, term(t, c.list[i]))
		}
		text := inList
		if isLike(c.Operator) {
			text = likeText
		}
		c.text = text(left, c.Operator, list, slices.ContainsFunc(c.List, func(t stmt.Term) bool { return computed(t.Expression) }))
	case c.ValueFirst:
		c.text = term(c.Value, c.value) + " " + c.Operator.Swapped().String() + " " + left
	default:
		c.text = left + " " + c.Operator.String() + " " + term(c.Value, c.value)
	}
	if m.ofLateral(c.Condition) && !isIn(c.Condition) && !isLike(c.Operator) && c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull {
		if c.first = left; m.lateralOf(c.Tested) != nil && subqueryOf(c.Value) == 0 {
			c.first = term(c.Value, c.value)
		}
		c.text = fmt.Sprintf("case when (%v) is null then null else %v end", c.first, c.text)
	}
	return nil
}

// outerTerms gives the conditions that can serve the access to the outer table, with their values.
func (m *JoinModel) outerTerms() ([]stmt.Condition, error) {
	columns := m.tables[0].Columns
	var terms []stmt.Condition
	for c := range m.each() {
		in := c.Operator == stmt.OpIn && c.Value.Subquery == 0 && !slices.ContainsFunc(c.List, func(e stmt.Term) bool { return e.Subquery > 0 || e.Expression.PerRow() })
		if or, ok := m.rangeSides(c); ok {
			terms = append(terms, or)
			continue
		}
		if c.match || c.last > 0 || c.Column.Raw == "" || isIn(c.Condition) && !in || isLike(c.Operator) || c.Value.Expression.PerRow() || m.ofLateral(c.Condition) {
			continue
		}
		_, position, err := m.resolve(c.Column)
		if err != nil {
			return nil, err
		}
		term := stmt.Condition{Column: stmt.Name{Raw: Quote(columns[position].Name), Value: columns[position].Name}, Operator: c.Operator}
		for i, e := range c.List {
			if c.list[i] == nil {
				term.List = append(term.List, LiteralTerm(BoundValue(e, m.args)))
				continue
			}
			v, err := parseLiteral(*c.list[i])
			if err != nil {
				return nil, err
			}
			term.List = append(term.List, LiteralTerm(v))
		}
		if !in && c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull {
			switch {
			case c.value != nil:
				v, err := parseLiteral(*c.value)
				if err != nil {
					return nil, err
				}
				term.Value = LiteralTerm(v)
			default:
				term.Value = LiteralTerm(BoundValue(c.Value, m.args))
			}
		}
		terms = append(terms, term)
	}
	return terms, nil
}

// rangeSides gives the OR c with those conditions of its sides that can make ranges of a key, with their values, or false
// for another condition, for an OR of a join or of a later table, and for one with a side that has none. A condition whose value
// is an expression makes none: it is computed when a row reaches it.
func (m *JoinModel) rangeSides(c *joinCondition) (stmt.Condition, bool) {
	or := stmt.Condition{Operator: stmt.OpOr}
	if c.sides == nil || c.match || c.last > 0 {
		return or, false
	}
	columns := m.tables[0].Columns
	known := func(t stmt.Term) bool { return !t.Expression.Present() && t.Subquery == 0 }
	for _, side := range c.sides {
		var terms []stmt.Condition
		for _, in := range side {
			if in.Column.Raw == "" || in.sides != nil || in.Expression.Present() || isLike(in.Operator) {
				continue
			}
			term := stmt.Condition{Operator: in.Operator}
			switch in.Operator {
			case stmt.OpIn:
				if in.Value.Subquery > 0 || slices.ContainsFunc(in.List, func(t stmt.Term) bool { return !known(t) }) {
					continue
				}
				for _, t := range in.List {
					term.List = append(term.List, LiteralTerm(BoundValue(t, m.args)))
				}
			case stmt.OpEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
				if !known(in.Value) {
					continue
				}
				term.Value = LiteralTerm(BoundValue(in.Value, m.args))
			case stmt.OpIsNull:
			default:
				continue
			}
			_, position, err := m.resolve(in.Column)
			if err != nil {
				return or, false
			}
			term.Column = stmt.Name{Raw: Quote(columns[position].Name), Value: columns[position].Name}
			terms = append(terms, term)
		}
		if terms == nil {
			return or, false
		}
		or.Sides = append(or.Sides, terms)
	}
	return or, true
}

// ends gives the one min or max of a column that is all that the select of one table computes, or nothing. terms are the
// conditions that serve its access.
func (m *JoinModel) ends(terms []stmt.Condition) []AccessEnd {
	if !m.one || m.tables[0].Body != nil {
		return nil
	}
	n := 0
	for range m.each() {
		n++
	}
	return endsOf(m.q, len(terms) < n, func(name stmt.Name) int {
		_, position, err := m.resolve(name)
		if err != nil {
			return -1
		}
		return position
	})
}

// access chooses how the outer table is read, by the conditions on it alone that filter, and whether
// the loops deliver the order.
func (m *JoinModel) access(forced *Access) error {
	if m.limit == 0 {
		m.Empty = true
	}
	columns := m.tables[0].Columns
	terms, err := m.outerTerms()
	if err != nil {
		return err
	}
	if m.one && len(m.all) == 0 && m.q.GroupBy == nil && m.q.OrderBy == nil && len(m.ends(terms)) == 0 && forced != nil && !forced.Full {
		// The engine reads one table without a condition, an order, or the end of a key by the rules, whatever index is forced.
		forced = nil
	}
	var ok bool
	if m.Outer, ok = ChosenAccess(columns, m.tables[0].Indexes, m.outerSelect(terms), nil, m.ends(terms)...); !ok && m.tables[0].Body == nil {
		return errors.New("no access to the outer table")
	}
	switch {
	case m.none:
		m.Outer = Access{None: true, Delivered: true}
	case m.tables[0].Body != nil:
		// Its rows come as they are, whatever the conditions.
		m.Outer = Access{Full: true}
	case forced != nil && (forced.Full || !m.Outer.None):
		// A condition with NULL leaves a forced index nothing to read either, and only a full scan
		// reads every row.
		m.Outer = *forced
		if !forced.Full {
			key, ok := AccessKey(columns, m.tables[0].Indexes, *forced)
			if !ok {
				return fmt.Errorf("no index %q of the outer table", forced.Index)
			}
			var positions []int
			for _, k := range key {
				positions = append(positions, k.Position)
			}
			m.Outer = fitAccess(columns, accessTerms(columns, terms, nil), positions)
			m.Outer.Index = forced.Index
			m.Outer.Covering = forced.Index != "" && covers(columns, positions)
			for _, end := range m.ends(terms) {
				var descending []bool
				for _, k := range key {
					descending = append(descending, k.Descending)
				}
				m.Outer.End, m.Outer.Backward = end.placed(columns, accessTerms(columns, terms, nil), positions, descending, m.Outer)
			}
		}
	}
	if m.one && forced != nil && !m.Outer.None && !m.Outer.Get && m.Outer.End == nil {
		m.Outer.Delivered, m.Outer.Backward = m.placed(terms)
	}
	if m.Order == "sorted" && (!m.one || !m.sortsValue()) && m.delivers() {
		m.Order = "delivered"
	}
	return nil
}

func parseLiteral(text string) (any, error) {
	if text == "null" {
		return nil, nil
	}
	if s, ok := strings.CutPrefix(text, "'"); ok {
		return strings.ReplaceAll(strings.TrimSuffix(s, "'"), "''", "'"), nil
	}
	return strconv.ParseInt(text, 10, 64)
}

// orderedKeys gives the direction of each table whose primary key ORDER BY names, or false where it is not the
// keys of the first tables, in the order of the text, each with its columns in their order and one way. The columns of a
// body with one row at the most for each row before it order nothing.
func (m *JoinModel) orderedKeys() ([]bool, bool) {
	var backward []bool
	by := m.q.OrderBy
	for at, t := range m.tables {
		if len(by) == 0 {
			break
		}
		key := KeyOf(t.Columns)
		if t.Body != nil {
			found := func(position int) bool {
				return t.Indexes != nil && slices.ContainsFunc(t.Indexes[0].Columns, func(k IndexKeyColumn) bool { return k.Position == position })
			}
			if at == 0 || !t.Body.one() && (t.Body.Hidden || slices.ContainsFunc(t.Body.Key, func(k int) bool { return !found(k) })) {
				return nil, false
			}
			for len(by) > 0 {
				if side, _, ok, err := m.orderColumn(by[0]); err != nil || !ok || side != at {
					break
				}
				by = by[1:]
			}
			if t.Body.Alike && !t.Body.one() && len(by) > 0 {
				return nil, false
			}
			backward = append(backward, false)
			continue
		}
		if len(by) < len(key) {
			return nil, false
		}
		for i, want := range key {
			side, position, ok, err := m.orderColumn(by[i])
			if err != nil || !ok || side != at || position != want || by[i].Descending != by[0].Descending {
				return nil, false
			}
		}
		backward, by = append(backward, by[0].Descending), by[len(key):]
	}
	return backward, len(by) == 0
}

// delivers reports whether the loops give the rows in the order of ORDER BY: by the primary key
// of the first table, or by it and then those of the tables after it, in the order of the text.
func (m *JoinModel) delivers() bool {
	if m.one {
		return m.Outer.Delivered
	}
	backward, ok := m.orderedKeys()
	if !ok || m.Outer.Index != "" {
		return false
	}
	for i := 1; i < len(backward); i++ {
		a := m.loops[i-1].access
		if a.Get || a.Index == "" || m.tables[i].Body != nil {
			continue
		}
		// An index holds the columns of the key last, and can hold them the other way.
		key, _ := AccessKey(m.tables[i].Columns, m.tables[i].Indexes, a)
		rest := key[min(len(a.Pins), len(key)):]
		if !slices.EqualFunc(rest, KeyOf(m.tables[i].Columns), func(k IndexKeyColumn, position int) bool { return k.Position == position && !k.Descending }) {
			return false
		}
	}
	return true
}

// directions of the loops, where those that no order decides are those of drawn.
func (m *JoinModel) directions(drawn []bool) []bool {
	backward := make([]bool, len(m.tables))
	if m.aggregated() {
		backward[0] = m.Outer.End != nil && m.Outer.Backward
		return backward
	}
	copy(backward, drawn)
	if m.Order == "delivered" && m.one {
		backward[0] = m.Outer.Backward
	} else if m.Order == "delivered" {
		named, _ := m.orderedKeys()
		copy(backward, named)
	}
	return backward
}

// texts of the conditions that keep holds for.
func (m *JoinModel) texts(keep func(c *joinCondition) bool) []string {
	var texts []string
	for c := range m.each() {
		if keep(c) {
			texts = append(texts, c.text)
		}
	}
	return texts
}

func (c *joinCondition) inWhere() bool { return c.join == 0 }

// on gives the texts of the conditions of each ON.
func (m *JoinModel) on() [][]string {
	on := make([][]string, len(m.loops))
	for i := range on {
		on[i] = m.texts(func(c *joinCondition) bool { return c.join == i+1 })
	}
	return on
}

func clause(word string, texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	return " " + word + " " + strings.Join(texts, " and ")
}

// shield puts each condition under COALESCE, which hides from SQLite that NULL fails it.
func shield(texts []string) []string {
	var shielded []string
	for _, t := range texts {
		shielded = append(shielded, "coalesce("+t+", 0)")
	}
	return shielded
}

// NestedLoops writes FROM and WHERE of left joins as loops that SQLite runs as they stand. The
// queries reads give the rows of the tables a, b, and so on in the order of the loops, which their
// LIMIT keeps. SQLite tests the conditions on of each table after the first for each pair and where for each
// row that remains, at the first loop that has the columns of the condition, in the
// order of the text. It turns a left join whose WHERE fails for NULL into an inner join, and then tests
// WHERE before ON, unless COALESCE hides that.
func NestedLoops(reads []string, on [][]string, where []string) string {
	text := fmt.Sprintf(" from (%v limit -1) as a", reads[0])
	for i, read := range reads[1:] {
		text += fmt.Sprintf(" left join (%v limit -1) as %v%v", read, joinAlias(i+1), clause("on", on[i]))
	}
	return text + clause("where", shield(where))
}

// nest writes FROM and WHERE of the first n tables as the loops of the engine in the directions of backward, with the
// conditions on of each join and where: each table is a subquery whose LIMIT keeps its order, and the conditions of
// the lookup come first, because the engine never sees a pair that fails them. An inner join is a left
// join without its rows of NULLs: SQLite ends an inner join at the first outer row where the inner table
// is empty, and the engine tests the conditions on the outer table for every row of it. The conditions of its
// ON follow those of WHERE, and after follows those of every ON.
func (m *JoinModel) nest(n int, backward []bool, on [][]string, where []string, after ...string) (string, []any) {
	read, args, outer, _ := AccessText(m.tables[0].Columns, m.tables[0].Indexes, m.Outer, backward[0])
	if m.one {
		if by := m.sortedFirst(); by != nil {
			// The rows that tie come by the primary key, whatever the access.
			_, _, outer, _ = AccessText(m.tables[0].Columns, nil, Access{Full: true}, backward[0])
			outer = " order by " + strings.Join(by, ", ") + strings.Replace(outer, " order by ", ", ", 1)
			// SQLite would keep a term twice in a sorted subquery of every column, and find a wide row too
			// long: the keys are sorted alone, and each then reads its row.
			table := Quote(m.q.Table.Value)
			var keys, same []string
			for i, name := range KeyNames(m.tables[0].Columns) {
				keys = append(keys, fmt.Sprintf("%v as s4ql_k%v", Quote(name), i))
				same = append(same, fmt.Sprintf("r.%v = o.s4ql_k%v", Quote(name), i))
			}
			sorted := "select " + strings.Join(keys, ", ") + " from " + table + read + outer + " limit -1"
			return " from (select r.* from (" + sorted + ") as o cross join " + table + " as r" + clause("on", same) + " limit -1) as a" + clause("where", shield(where)), args
		}
	}
	reads := []string{"select * from " + m.tables[0].source(m.q.Table) + read + outer}
	var pairs [][]string
	var matched, filters []string
	for i, l := range m.loops[:n-1] {
		_, _, inner, _ := AccessText(m.tables[i+1].Columns, m.tables[i+1].Indexes, l.access, backward[i+1])
		reads = append(reads, "select * from "+m.tables[i+1].source(l.Table)+inner)
		var guard []string
		for _, g := range l.guard {
			guard = append(guard, g.text)
		}
		if l.Left {
			guard = append(guard, on[i]...)
		} else {
			matched, filters = append(matched, m.keyColumn(i+1)+" is not null"), append(filters, on[i]...)
		}
		pairs = append(pairs, shield(guard))
	}
	loops := NestedLoops(reads, pairs, slices.Concat(matched, where, filters, after))
	if m.one && m.Outer.End != nil {
		// The first row that passes has the value, and no row after it is read.
		loops = " from (select a.*" + loops + " limit 1) as a"
	}
	return loops, args
}

// arrival gives the terms by which the loops in the directions of backward order their pairs. A select of
// one table that sorts by an expression keeps the rows that tie in the order of the primary key, whatever
// the access.
func (m *JoinModel) arrival(backward []bool) []string {
	var terms []string
	if m.one {
		for _, position := range KeyOf(m.tables[0].Columns) {
			terms = append(terms, "+"+m.column(0, position)+map[bool]string{true: " desc"}[backward[0]])
		}
		return terms
	}
	accesses := []Access{m.Outer}
	for _, l := range m.loops {
		accesses = append(accesses, l.access)
	}
	for side, a := range accesses {
		key, _ := AccessKey(m.tables[side].Columns, m.tables[side].Indexes, a)
		for _, k := range key {
			terms = append(terms, "+"+m.column(side, k.Position)+map[bool]string{true: " desc"}[k.Descending != backward[side]])
		}
	}
	return terms
}

// list writes the select list.
func (m *JoinModel) list() (string, error) {
	var out []string
	star := func(table stmt.Name) {
		for side := range m.tables {
			if table.Raw != "" && asciiFold(table.Value) != m.names[side] {
				continue
			}
			for i := range m.tables[side].Columns {
				out = append(out, m.column(side, i))
			}
		}
	}
	named := func(n stmt.Name) error {
		side, position, err := m.resolve(n)
		if err == nil {
			out = append(out, m.column(side, position))
		}
		return err
	}
	switch {
	case m.q.Results != nil:
		for _, r := range m.q.Results {
			switch {
			case r.Star:
				star(r.StarTable)
			case r.Column.Raw != "":
				if err := named(r.Column); err != nil {
					return "", err
				}
			case subqueryOf(r.Value) > 0:
				out = append(out, fmt.Sprintf(`%v as "r%v"`, m.result(r), len(out)))
			case r.Value.Expression.Present():
				// Without an alias, SQLite names the column by the text, which can be over a limit on its length.
				out = append(out, fmt.Sprintf(`%v as "r%v"`, m.expression(r.Value.Expression), len(out)))
			default:
				out = append(out, valueSQL(BoundValue(r.Value, m.args)))
			}
		}
	case m.q.Columns == nil:
		star(stmt.Name{})
	default:
		for _, n := range m.q.Columns {
			if err := named(n); err != nil {
				return "", err
			}
		}
	}
	return strings.Join(out, ", "), nil
}

// result writes the value of the result column r, a computed one or a scalar subquery.
func (m *JoinModel) result(r stmt.ResultColumn) string {
	n := subqueryOf(r.Value)
	if n == 0 {
		return m.expression(r.Value.Expression)
	}
	// The value of one that is not correlated is a literal, and SQLite takes a number alone in ORDER BY for a position.
	text := *m.values[n-1]
	if m.soft {
		text = strings.ReplaceAll(text, raises, "(")
	}
	return "coalesce(" + text + ", null)"
}

// sorts gives a bare column with a + before it, so that SQLite does not take the order of the
// subqueries for the one that it needs, and sorts before it gives a row. The text of a wide row stays
// bare, because SQLite would keep it twice; [JoinModel.Query] has a term of its own before a first one.
func (m *JoinModel) sorts(side, position int) string {
	text := m.column(side, position)
	if strings.EqualFold(m.tables[side].Columns[position].Type, "text") {
		return text
	}
	return "+" + text
}

// Query writes the statement for SQLite, with the rows in the order in which the engine gives them
// in the directions of drawn: of the first loop, or of the terms of GROUP BY that ORDER BY
// omits, and of the loops after it.
func (m *JoinModel) Query(drawn []bool) (string, []any, error) {
	backward := m.directions(drawn)
	list, err := m.list()
	if err != nil {
		return "", nil, err
	}
	on, where := m.on(), m.wheres()
	// after are the conditions that each joined row meets last.
	var after []string
	var having []string
	for _, h := range m.q.Having {
		if m.grouped() && h.HasColumn() && !h.HasAggregate() && !h.HasSet() && !h.Random() {
			// A condition on the terms of the groups alone is tested for each pair that passes the others,
			// before its terms are computed. SQLite would test it in an earlier loop if it named the tables of that alone.
			text := m.expression(h)
			if !m.one {
				text = "case when typeof(" + m.keyColumn(len(m.tables)-1) + ") <> '' then " + text + " end"
			}
			after = append(after, text)
			continue
		}
		having = append(having, m.expression(h))
	}
	having = m.formed(m.q, having)
	from, args := m.nest(len(m.tables), backward, on, where, after...)
	src := "select " + list + from
	down := map[bool]string{true: " desc"}
	switch {
	case m.grouped():
		group, by := m.groups(len(drawn) > 0 && drawn[0])
		if !m.one && !strings.HasPrefix(group[0], "+") {
			// SQLite would take a bare first term for the order of the loops, as below, and give a group before it
			// reads the pairs of the next, where the engine has read every pair.
			whole := "typeof(" + m.keyColumn(0) + ") = ''"
			group, by = slices.Insert(group, 0, whole), slices.Insert(by, 0, whole)
		}
		src += " group by " + strings.Join(group, ", ") + clause("having", having) + " order by " + strings.Join(by, ", ")
	case m.aggregated():
		// SQLite reads one row alone for a single min or max, and count(*) keeps it from that.
		src += clause("having", append(having, "count(*) >= 0"))
	case m.Order == "sorted" && m.sortedFirst() == nil:
		var by []string
		for _, o := range m.q.OrderBy {
			side, position, ok, err := m.orderColumn(o)
			switch {
			case err != nil:
				return "", nil, err
			case ok:
				by = append(by, m.sorts(side, position)+down[o.Descending])
			case o.Result > 0:
				hard := *m
				hard.soft = false
				by = append(by, hard.result(m.q.Results[o.Result-1])+down[o.Descending])
			default:
				by = append(by, m.expression(o.Expression)+down[o.Descending])
			}
		}
		ties := m.arrival(backward)
		if m.one && m.sortsValue() {
			// They come by the primary key, whatever index the scan reads.
			ties = []string{"+" + m.column(0, m.key(0)) + down[backward[0]]}
		}
		if !strings.HasPrefix(by[0], "+") {
			// A bare first term can be the order of the loops, and SQLite would then sort the rows of one value
			// at a time and stop at the LIMIT. A term that is 0 for every row, which SQLite does not know, stands
			// before it.
			by = slices.Insert(by, 0, "typeof("+m.keyColumn(0)+") = ''")
		}
		src += " order by " + strings.Join(append(by, ties...), ", ")
	}
	if m.limit >= 0 {
		src += fmt.Sprint(" limit ", m.limit)
	}
	return src, args, nil
}

// wheres gives the conditions of WHERE for SQLite.
func (m *JoinModel) wheres() []string {
	where := slices.Concat(m.texts((*joinCondition).inWhere), m.keep)
	if m.Empty {
		where = []string{"0"}
	}
	switch {
	case m.only != "" && m.late:
		where = []string{chain(append(shield(where), m.only))}
	case m.only != "":
		where = []string{"case when " + m.only + " then " + chain(append(shield(where), "1")) + " else 0 end"}
	}
	return where
}

// groups gives the terms of GROUP BY and of ORDER BY for SQLite: those that ORDER BY names first, and
// then the others in the order of the text, which one draw turns together.
func (m *JoinModel) groups(backward bool) (group, by []string) {
	text := func(e stmt.Expression) string {
		if e.Kind == stmt.ExprColumn {
			side, position, _ := m.resolve(e.Column)
			return m.sorts(side, position)
		}
		return m.expression(e)
	}
	down := map[bool]string{true: " desc"}
	named := map[int]bool{}
	for _, o := range m.q.OrderBy {
		if o.Group > 0 {
			t := text(m.q.GroupBy[o.Group-1])
			named[o.Group-1] = true
			group, by = append(group, t), append(by, t+down[o.Descending])
			continue
		}
		t := ""
		switch {
		case o.Result > 0:
			t = m.expression(m.q.Results[o.Result-1].Value.Expression)
		default:
			if side, position, column, err := m.orderColumn(o); column && err == nil {
				t = m.sorts(side, position)
				break
			}
			t = m.expression(o.Expression)
		}
		by = append(by, t+down[o.Descending])
	}
	for i, g := range m.q.GroupBy {
		if !named[i] {
			group, by = append(group, text(g)), append(by, text(g)+down[backward != m.descends(g)])
		}
	}
	return group, by
}

// JoinOutcome is what the engine or SQLite gave for a join.
type JoinOutcome struct {
	// Rows of the statement, or those before its error, as a [JoinQuery] writes them.
	Rows []string
	// Err is SQLite's error, as the [JoinQuery] of the model gives its text, one of the errors above,
	// or "".
	Err string
	// Refused is the message of s4ql for a statement that it does not support, or "".
	Refused string
	// Asked is whether Refused is a question to the model, and no answer of s4ql.
	Asked bool
	// First restricts the outcome to the first row, or the error before it.
	First bool
	// Event holds the attributes of the engine's event, or is nil for an outcome whose event is unknown.
	Event map[string]string
	// Needs is what [OrderNeeds] gives for the statement.
	Needs string
}

// narrower reports whether the outcome is the refusal of a LIMIT over a body for its order, and counts it with count. The models find more of
// these orders total than s4ql does.
func (o JoinOutcome) narrower(count func(kind string)) bool {
	if o.Asked || !slices.ContainsFunc([]string{"LIMIT over a CTE", "LIMIT on a join of a CTE", "LIMIT on SELECT DISTINCT", refusedGroupLimit}, func(start string) bool {
		return strings.HasPrefix(o.Refused, start)
	}) {
		return false
	}
	count("refused: a LIMIT over a body whose rows the model tells apart")
	return true
}

// Outcome of the statement in SQLite, in the directions of drawn.
func (m *JoinModel) Outcome(drawn []bool) (JoinOutcome, error) {
	if m.Failed != "" {
		return JoinOutcome{Err: m.Failed}, nil
	}
	src, args, err := m.Query(drawn)
	if err != nil {
		return JoinOutcome{}, err
	}
	rows, err := m.query(src, args)
	if err != nil {
		return JoinOutcome{Rows: rows, Err: joinError(err)}, nil
	}
	return JoinOutcome{Rows: rows}, nil
}

// The messages of [JoinModel.Refusal], or how they start.
const (
	refusedUnordered  = "LIMIT without ORDER BY"
	refusedTie        = "LIMIT under an ORDER BY that can tie"
	refusedGroupLimit = "LIMIT without ORDER BY on every GROUP BY column"
	refusedLimit      = "LIMIT on a join without ORDER BY on all primary keys"
	refusedLookup     = "join without a lookup on "
	refusedLater      = "ON that names "
	refusedLeftLater  = "ON of a left join that names "
)

// Refusal is the message with which s4ql refuses the statement, without the offset unless it is that of a term, or "".
func (m *JoinModel) Refusal() string {
	if c := m.later(); c != nil {
		return map[bool]string{true: refusedLeftLater, false: refusedLater}[c.match] + m.names[c.last] + ", a table after its join"
	}
	switch {
	case m.twice != "":
		return m.twice
	case m.wide:
		// SQLite's error of the columns of a subquery of IN comes before every refusal.
		return ""
	case m.refusals != nil:
		return m.refusals[0]
	case !m.Keyed && m.aggregated():
		return refusedGroupLimit
	case !m.Keyed && m.one:
		return tieOf(m.q)
	case !m.Keyed:
		return refusedLimit
	}
	for i, l := range m.loops {
		if len(l.access.Pins) == 0 && !m.tables[i+1].Body.one() {
			return map[bool]string{true: "left "}[l.Left] + refusedLookup + l.Table.Value
		}
	}
	return ""
}

// tieOf the select q of one table with a LIMIT, whose rows can tie, is its refusal without the offset.
func tieOf(q *stmt.Select) string {
	switch {
	case q.GroupBy != nil:
		return refusedGroupLimit
	case q.Distinct && q.OrderBy != nil:
		return "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"
	case q.Distinct:
		return "LIMIT on SELECT DISTINCT without ORDER BY"
	case q.OrderBy != nil:
		return refusedTie
	}
	return refusedUnordered
}

// refusedAt is the offset of the refusal that [JoinModel.Refusal] gives, or -1 for one of a subquery.
func (m *JoinModel) refusedAt() int {
	if c := m.later(); c != nil {
		return m.loops[c.join-1].Table.Offset
	}
	switch {
	case m.twice != "" || m.refusals != nil:
		// The refusal of a term has its offset.
		return -1
	case !m.Keyed:
		return m.q.Limit.Span.Start
	}
	for _, l := range m.loops {
		if len(l.access.Pins) == 0 {
			return l.Table.Offset
		}
	}
	return -1
}

// JoinRefusal reports whether message, of an error of s4ql, is that of a refusal that
// [JoinModel.Refusal] can give for a join, and not that of another rule or of a subquery.
func JoinRefusal(message string) bool {
	refusal, ok := strings.CutPrefix(message, "s4ql: not supported: ")
	return ok && slices.ContainsFunc([]string{"column named twice in ORDER BY", "column named twice in GROUP BY", refusedGroupLimit, refusedLimit, "left " + refusedLookup, refusedLookup, refusedLeftLater, refusedLater}, func(prefix string) bool { return strings.HasPrefix(refusal, prefix) })
}

// Judge compares the outcome got of the engine with that of SQLite, and the event with the model, and counts with count what the join reached, unless
// count is nil. It gives what differs, or "".
func (m *JoinModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if want := m.setRefusal(m.Refusal(), got.Refused); want != "" || got.Refused != "" {
		switch {
		case want == "" || !refusedWith(got.Refused, want):
			return fmt.Sprintf("the engine refuses the join with %q, and the rules with %q", got.Refused, want), nil
		case m.refusedAt() >= 0 && !strings.HasSuffix(got.Refused, fmt.Sprintf(" (at offset %v)", m.refusedAt())):
			return fmt.Sprintf("the engine refuses the join with %q, and the rules at offset %v", got.Refused, m.refusedAt()), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the join after the rows %v, and the rules before any", got.Rows), nil
		case count != nil:
			kind, _, _ := strings.Cut(want, " on ")
			kind, _, _ = strings.Cut(kind, " (at ")
			kind, _, _ = strings.Cut(kind, " that names ")
			count("refused by the rules: " + kind)
		}
		return "", nil
	}
	// Every loop that no order turns reads forward.
	want, err := m.Outcome(nil)
	if err != nil {
		return "", err
	}
	if m.one && m.grouped() && want.Err != "" {
		if want, err = m.groupsBefore(nil); err != nil {
			return "", err
		}
	}
	if m.correlated && m.one && m.Order == "sorted" && want.Err != "" {
		if want, err = m.sortedBefore(nil); err != nil {
			return "", err
		}
	}
	if got.First && len(want.Rows) > 0 {
		want.Rows, want.Err = want.Rows[:1], ""
	}
	if got.Err != want.Err || !slices.Equal(got.Rows, want.Rows) {
		// A model that failed may have no values of its subqueries, and then there is no text to write with them.
		src := "a constant or a subquery that comes before any row"
		if m.Failed == "" {
			src, _, _ = m.Query(nil)
		}
		return fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and SQLite the error %q and the rows %v for %v", m.difference(got, want), got.Err, got.Rows, want.Err, want.Rows, src), nil
	}
	if m.Failed != "" {
		if count != nil {
			failure, _, _ := strings.Cut(m.Failed, " in ")
			failure, _, _ = strings.Cut(failure, " (at ")
			count("error before any row: " + failure)
		}
		return "", nil
	}
	if failure, err := m.judgeEvent(got); failure != "" || err != nil {
		return failure, err
	}
	if count == nil {
		return "", nil
	}
	if got.First {
		count("first row of a join")
		return "", nil
	}
	if m.correlated {
		return "", m.lateralKinds(want, count)
	}
	if HasSet(m.q) {
		return "", m.setKinds(want, count)
	}
	if len(m.loops) > 1 && !m.keyed() {
		return "", m.chainKinds(want, count)
	}
	if HasFilter(m.q) {
		return "", m.filterKinds(want, count)
	}
	if m.keyed() {
		return "", m.keyKinds(want, count)
	}
	return "", m.kinds(want, count)
}

// groupsBefore gives the outcome of a select of one table with groups of which one fails: the groups before
// the one that fails, each computed alone, in the order of the groups, because SQLite reads every row before
// it gives one. A group ends before the first row of the next one meets a condition. The error of a row comes
// before any group where the rows are kept to sort them, by a computed term, and so does that of a group
// where the groups are sorted, by an aggregate.
func (m *JoinModel) groupsBefore(drawn []bool) (JoinOutcome, error) {
	if m.Failed != "" {
		return JoinOutcome{Err: m.Failed}, nil
	}
	first, q := *m, *m.q
	first.limit, first.q, q.Having = -1, &q, nil
	for _, h := range m.q.Having {
		if h.HasColumn() && !h.HasAggregate() && !h.HasSet() {
			// A condition on the terms of GROUP BY alone is one on each row.
			first.keep = append(first.keep, m.expression(h))
			continue
		}
		q.Having = append(q.Having, h)
	}
	// The engine computes the terms in the order of GROUP BY.
	ordered := *m
	ordered.q = &stmt.Select{GroupBy: m.q.GroupBy}
	terms, _ := ordered.groups(false)
	var texts []string
	for _, term := range terms {
		texts = append(texts, valueSQL(term+" is ")+" || quote("+term+")")
	}
	key, where := strings.Join(texts, " || ' and ' || "), []string(nil)
	if slices.ContainsFunc(m.q.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn }) {
		where, first.late = first.wheres(), true
		from, args := m.nest(1, []bool{false}, nil, where)
		if _, err := m.query("select "+key+from, args); err != nil {
			return JoinOutcome{Err: joinError(err)}, nil
		}
	}
	group, by := m.groups(len(drawn) > 0 && drawn[0])
	sorted := len(by) > len(group)
	if sorted {
		// The groups come in the order of the terms that ORDER BY names, whatever is drawn.
		ordered.q.OrderBy = slices.DeleteFunc(slices.Clone(m.q.OrderBy), func(o stmt.OrderColumn) bool { return o.Group == 0 })
		group, by = ordered.groups(false)
	}
	from, args := m.nest(1, m.directions(drawn), nil, where)
	keys, err := m.query("select "+key+from+" group by "+strings.Join(group, ", ")+" order by "+strings.Join(by, ", "), args)
	if err != nil {
		return JoinOutcome{}, err
	}
	var rows []string
	for _, key := range keys {
		first.only = key
		if text, err := strconv.Unquote(key); err == nil {
			first.only = text
		}
		alone, err := first.Outcome(drawn)
		switch {
		case err != nil:
			return JoinOutcome{}, err
		case alone.Err != "" && sorted:
			return JoinOutcome{Err: alone.Err}, nil
		case alone.Err != "":
			return m.limited(rows, alone.Err), nil
		}
		rows = append(rows, alone.Rows...)
	}
	// The group that fails in SQLite is one that a condition on the terms leaves out.
	return m.limited(rows, ""), nil
}

// limited gives the outcome of a statement that would give the rows and then the error err, up to its LIMIT.
func (m *JoinModel) limited(rows []string, err string) JoinOutcome {
	if m.limit >= 0 && int64(len(rows)) >= m.limit {
		return JoinOutcome{Rows: rows[:m.limit]}
	}
	return JoinOutcome{Rows: rows, Err: err}
}

// difference names how got differs from want: by the kind of the join, what gives its order, and the
// error or the rows.
func (m *JoinModel) difference(got, want JoinOutcome) string {
	how := map[bool]string{true: "left join", false: "inner join"}[m.matches()]
	if len(m.loops) > 1 {
		how = "chain of joins"
	}
	if m.one {
		how = "select of one table"
	}
	switch {
	case m.aggregated():
		how += " with aggregates"
	case m.Order == "":
		how += " in the order of its loops"
	default:
		how += " in " + m.Order + " order"
	}
	if got.Err != want.Err {
		return how + " with another error"
	}
	if want.Err != "" {
		return how + " with other rows before its error"
	}
	lacks, has := len(without(want.Rows, got.Rows)) > 0, len(without(got.Rows, want.Rows)) > 0
	switch {
	case lacks && has:
		return how + " with other rows"
	case lacks:
		return how + " without some rows"
	case has:
		return how + " with rows too many"
	}
	return how + " with its rows in another order"
}

// without gives the rows of a that b does not hold, each as often as a holds it more.
func without(a, b []string) []string {
	left := slices.Clone(b)
	return slices.DeleteFunc(slices.Clone(a), func(row string) bool {
		i := slices.Index(left, row)
		if i >= 0 {
			left = slices.Delete(left, i, i+1)
		}
		return i >= 0
	})
}

func (a Access) kind() string {
	switch {
	case a.None:
		return "none"
	case a.Full:
		return "full_scan"
	case a.Index != "" && !a.Get:
		return "index"
	}
	return "primary_key"
}

// number of the pairs that a query of the loops of two tables gives, with the conditions on and where, or of the
// rows of one table.
func (m *JoinModel) number(what string, on, where []string) (int64, error) {
	return m.numberOf(len(m.tables), what, [][]string{on}, where)
}

// numberOf the rows that a query of the loops of the first n tables gives, with the conditions that [JoinModel.nest] takes.
func (m *JoinModel) numberOf(n int, what string, on [][]string, where []string, after ...string) (int64, error) {
	from, args := m.nest(n, make([]bool, n), on, where, after...)
	rows, err := m.query("select "+what+from, args)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(rows[0], 10, 64)
}

// before gives how many rows a query of the loops of the first n tables gives, where only those rows of the
// tables before the one at side count that the join of it takes, and for which extra holds. A statement that
// reads no row has none.
func (m *JoinModel) before(side, n int, what string, extra ...string) (int64, error) {
	where, after := m.filters(side)
	return m.numberOf(n, what, m.on(), where, append(after, extra...)...)
}

// filters gives the conditions of WHERE on the tables before the one at side alone, with one that nothing passes
// for a statement that reads no row, and then those of the ON of the joins from side on. The conditions of an
// ON before it come between them.
func (m *JoinModel) filters(side int) (where, after []string) {
	if m.Empty {
		return []string{"0"}, nil
	}
	where = m.texts(func(c *joinCondition) bool { return c.last < side && c.join == 0 })
	return where, m.texts(func(c *joinCondition) bool { return c.last < side && !c.match && c.join >= side })
}

// read gives the conditions that filter the rows of the first of two tables, as [JoinModel.filters] does.
func (m *JoinModel) read() []string {
	where, after := m.filters(1)
	return append(where, after...)
}

// unmatched gives how many rows of the tables before the one at side its left join had no match for.
func (m *JoinModel) unmatched(side int) (int64, error) {
	return m.before(side, side+1, "count(*)", m.keyColumn(side)+" is null")
}

// lookups gives how many lookups the join of the table at side ran: one for each row before it that has
// every value of the lookup.
func (m *JoinModel) lookups(side int) (int64, error) {
	var supplied []string
	for _, g := range m.loops[side-1].guard {
		if g.value != nil && *g.value == "null" && g.Operator != stmt.OpIsNull {
			return 0, nil
		}
		if _, ok := alone(g.Value); !ok && g.value == nil && g.Operator != stmt.OpIsNull && BoundValue(g.Value, m.args) == nil {
			return 0, nil
		}
	}
	for _, p := range m.loops[side-1].probes {
		supplied = append(supplied, m.column(p.side, p.position)+" is not null")
	}
	return m.before(side, side, "count(*)", supplied...)
}

// judgeEvent compares the attributes of the event with the model: the access to each table, the order,
// and, for a statement that read all its rows, the outer rows without a match, the lookups of each of several
// joins, and the rows of the spool.
func (m *JoinModel) judgeEvent(got JoinOutcome) (string, error) {
	if got.Event == nil {
		return "", nil
	}
	var kinds, accesses, indexes []string
	left := false
	for i, l := range m.loops {
		left = left || l.Left
		index, access := "", l.access.kind()
		if !l.access.Get {
			index = l.access.Index
		}
		if m.tables[i+1].Body != nil {
			index, access = "", "materialized"
		}
		kinds, accesses, indexes = append(kinds, map[bool]string{true: "left", false: "inner"}[l.Left]), append(accesses, access), append(indexes, index)
	}
	want := map[string]string{"statement.join.kind": strings.Join(kinds, ","), "statement.join.access": strings.Join(accesses, ","), "statement.join.index": words(indexes), "statement.order": m.Order}
	if !left {
		want["statement.join.unmatched"] = ""
	}
	if m.one && m.Order == "sorted" && !m.aggregated() && m.sortedFirst() == nil {
		// The event leaves it out where the sort is not by the columns of the table alone.
		want["statement.order"] = ""
	}
	if len(m.loops) < 2 {
		want["statement.join.table_lookups"] = ""
	}
	want["statement.order.unique"] = got.Needs
	if !m.Unsure {
		want["statement.access"], want["statement.index"] = m.Outer.kind(), ""
		if m.Outer.kind() == "index" {
			want["statement.index"] = m.Outer.Index
		}
		want["statement.reads"] = m.Outer.reads(m.q.Table)
		for _, l := range m.loops {
			want["statement.reads"] += "," + l.access.reads(l.Table)
		}
		if len(m.q.Subqueries) > 0 || slices.ContainsFunc(m.tables, func(t JoinTable) bool { return t.Body != nil }) {
			// Those of the subqueries and of the bodies are not in the model.
			delete(want, "statement.reads")
		}
		want["statement.in.lookups"] = ""
		if m.Outer.Points != nil {
			want["statement.in.lookups"] = fmt.Sprint(len(m.Outer.Points))
		}
	}
	if m.one && m.sortsValue() {
		// The spool sorts the rows by a value of the select list, and the scan has no order.
		want["statement.order"] = ""
	}
	if m.aggregated() || m.Unsure {
		// Loops that read nothing deliver every order.
		delete(want, "statement.order")
	}
	// least and most are how many rows more than the model says a sort holds that looks for the two zeros of rows that tie.
	var least, most int64
	if got.Err == "" && !got.First && (m.limit < 0 || m.Empty || m.Order == "sorted" || m.grouped()) {
		var unmatched int64
		var lookups []string
		for i, l := range m.loops {
			if l.Left {
				n, err := m.unmatched(i + 1)
				if err != nil {
					return "", err
				}
				unmatched += n
			}
			if len(m.loops) > 1 {
				n, err := m.lookups(i + 1)
				if err != nil {
					return "", err
				}
				lookups = append(lookups, fmt.Sprint(n))
			}
		}
		if left {
			want["statement.join.unmatched"] = fmt.Sprint(unmatched)
		}
		if lookups != nil {
			want["statement.join.table_lookups"] = strings.Join(lookups, ",")
		}
		if !m.aggregated() && !m.one {
			where := m.texts((*joinCondition).inWhere)
			if m.Empty {
				where = []string{"0"}
			}
			n, err := m.numberOf(len(m.tables), "count(*)", m.on(), where)
			if err != nil {
				return "", err
			}
			all := n
			if m.limit >= 0 {
				n = min(n, m.limit)
			}
			want["statement.spool_rows"] = ""
			if m.Order == "sorted" && m.limit != 0 {
				want["statement.spool_rows"] = fmt.Sprint(n)
				if m.signs() {
					least, most = 0, n
					if m.limit >= 0 {
						least, most = all-n, all+n
					}
				}
			}
			if m.Unsure && n == 0 {
				delete(want, "statement.spool_rows")
			}
		}
	}
	if got.Err == "" && !got.First {
		if HasSet(m.q) && m.one && !m.aggregated() && m.Order != "sorted" {
			want["statement.spool_rows"] = ""
		}
		m.setEvent(want)
		if err := m.lateralEvent(want); err != nil {
			return "", err
		}
	}
	if held, err := strconv.ParseInt(got.Event["statement.spool_rows"], 10, 64); err == nil && most > 0 {
		// Rows that tie can have both zeros in a value, also a row that a LIMIT leaves out. The event then counts all rows, and once more
		// those that tie and those of the LIMIT.
		if n, err := strconv.ParseInt(want["statement.spool_rows"], 10, 64); err == nil && held >= n+least && held <= n+most {
			want["statement.spool_rows"] = fmt.Sprint(held)
		}
	}
	if slices.ContainsFunc(m.tables, func(t JoinTable) bool { return t.Body != nil }) {
		// The rows of the bodies are among those of the spools too, and the access of the first item is that of its body.
		delete(want, "statement.spool_rows")
		if m.tables[0].Body != nil {
			delete(want, "statement.access")
			delete(want, "statement.index")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if k == "statement.reads" && asciiFold(got.Event[k]) == asciiFold(want[k]) {
			// The event has the name of the table as it was created.
			continue
		}
		if got.Event[k] != want[k] {
			return fmt.Sprintf("the event of the join has %v %q, and the model %q", k, got.Event[k], want[k]), nil
		}
	}
	return "", nil
}

// signs reports whether a result column computes a value that can be a real, so also -0.0. No column holds that.
func (m *JoinModel) signs() bool {
	var real func(e stmt.Expression) bool
	real = func(e stmt.Expression) bool {
		return e.Function == stmt.FuncCastReal || computesReal(e, m.tables) || slices.ContainsFunc(e.Operands, real)
	}
	return slices.ContainsFunc(m.q.Results, func(r stmt.ResultColumn) bool {
		return !r.Star && r.Column.Raw == "" && (r.Value.Subquery > 0 || real(r.Value.Expression))
	})
}

// reads gives how the event says that the access a reads the table of the name.
func (a Access) reads(table stmt.Name) string {
	kind := "scan"
	switch {
	case a.None:
		return table.Value + " none"
	case a.Get:
		return table.Value + " row"
	case a.End != nil:
		kind = "end"
	case a.Ranges != nil:
		kind = "ranges"
	case a.Lower != nil || a.Upper != nil:
		kind = "range"
	case a.Held() > 0:
		kind = "search"
	}
	index := a.Index
	if index == "" {
		index = "primary_key"
	}
	if a.Covering {
		index += " covering"
	}
	return table.Value + " " + kind + " " + index
}

// words of the joins for an attribute of the event, which is not there if no join has one.
func words(of []string) string {
	if !slices.ContainsFunc(of, func(w string) bool { return w != "" }) {
		return ""
	}
	return strings.Join(of, ",")
}

// kinds counts what the join of two tables, which SQLite answered with the outcome o, reached.
func (m *JoinModel) kinds(o JoinOutcome, count func(string)) error {
	kind := map[bool]string{true: "left join", false: "inner join"}[m.matches()]
	count(kind)
	if asciiFold(m.q.Table.Value) == asciiFold(m.loops[0].Table.Value) {
		count(kind + " of a table with itself")
	}
	lookup := "by an index"
	inner := m.loops[0].access
	if inner.Get {
		lookup = "by the primary key"
	}
	count(kind + ": lookup " + lookup)
	for _, g := range m.loops[0].guard {
		switch {
		case g.Operator == stmt.OpIsNull:
			count("lookup by IS NULL")
		case g.subquery:
			count("lookup by a scalar subquery")
		case !g.named[0]:
			count("lookup by a constant")
		case g.Operator != stmt.OpEqual:
			count("lookup with a bound from the outer row")
		}
	}
	if len(inner.Pins) > 1 {
		count("lookup by two columns")
	}
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		count(kind + " that fails: " + failure)
		if len(o.Rows) > 0 {
			count("rows before the error of a join")
		}
		return nil
	}
	switch {
	case m.Empty && m.limit == 0:
		count("LIMIT 0")
	case m.Empty:
		count(kind + " emptied by a condition")
	case m.grouped():
		count(kind + " with GROUP BY")
	case m.aggregated():
		count(kind + " with an aggregate")
	case m.Order == "":
		if len(o.Rows) > 1 {
			count("rows without ORDER BY")
		}
	default:
		order := m.Order + " order"
		if m.limit > 0 {
			order += " with LIMIT"
		}
		if len(o.Rows) > 1 {
			count(order)
		}
	}
	if m.Empty || m.limit > 0 && m.Order == "delivered" {
		// The questions below read rows that the statement does not.
		return nil
	}
	on, where := m.on()[0], m.texts((*joinCondition).inWhere)
	key, right := m.keyColumn(0), m.keyColumn(1)
	// ask counts the kind if the query of the loops finds something.
	ask := func(kind, what string, on, where []string) error {
		n, err := m.number(what, on, where)
		if err == nil && n > 0 {
			count(kind)
		}
		return err
	}
	// A bare test for NULL would have SQLite run an inner join.
	matched := append(m.read(), right+" is not null")
	unmatched := append(m.read(), right+" is null")
	if !m.matches() {
		// WHERE guards ON.
		matched = where
	}
	asks := []error{
		ask(kind+": several matches of one row", "count(*) - count(distinct "+key+")", on, matched),
	}
	// A left join keeps the outer rows whose lookup finds nothing.
	outer := *m
	outer.loops = slices.Clone(m.loops)
	outer.loops[0].Left = true
	for _, p := range m.loops[0].probes {
		n, err := outer.number("count(*)", nil, append(m.read(), m.column(0, p.position)+" is null"))
		if n > 0 {
			count(kind + ": a NULL that supplies the lookup")
		}
		asks = append(asks, err)
	}
	if !m.matches() {
		return errors.Join(asks...)
	}
	rejected, err := m.number("count(*)", on, unmatched)
	if err != nil {
		return err
	}
	kept, err := m.number("count(*)", on, append(slices.Clone(where), right+" is null"))
	if err != nil {
		return err
	}
	if kept > 0 && slices.ContainsFunc(m.all, func(c joinCondition) bool { return c.join == 0 && c.last > 0 }) {
		count("row of NULLs that WHERE keeps")
	}
	if len(where) > 0 && rejected > kept {
		count("row of NULLs that WHERE rejects")
	}
	asks = append(asks, ask("left row with a match", "count(*)", on, matched), ask("left row without a match", "count(*)", on, unmatched))
	pairs := func(on []string) (int64, error) { return m.number("count("+right+")", on, m.read()) }
	all, err := pairs(on)
	if err != nil {
		return err
	}
	for c := range m.each() {
		if c.join == 0 || c.last > 0 {
			continue
		}
		others := m.texts(func(o *joinCondition) bool { return o.join > 0 && o != c })
		n, err := pairs(others)
		if err != nil {
			// Another condition guards an error of these.
			continue
		}
		if n == all {
			continue
		}
		switch {
		case c.named[0]:
			count("condition of ON on the left table alone that decides a match")
		default:
			count("condition between values in ON that is " + c.outcome)
		}
	}
	return errors.Join(asks...)
}

// chainKinds counts what the join of three tables or more, which SQLite answered with the outcome o, reached.
func (m *JoinModel) chainKinds(o JoinOutcome, count func(string)) error {
	tables := fmt.Sprint(len(m.tables))
	if len(m.tables) > 4 {
		tables = "five or more"
	}
	count("chain of " + tables + " tables")
	kind := func(l joinLoop) string { return map[bool]string{true: "left", false: "inner"}[l.Left] }
	names := map[string]int{asciiFold(m.q.Table.Value): 1}
	for i, l := range m.loops {
		names[asciiFold(l.Table.Value)]++
		if i > 0 {
			count("chain: " + kind(l) + " join after " + kind(m.loops[i-1]) + " join")
		}
		lookup := "an index"
		if l.access.Get {
			lookup = "the primary key"
		}
		count(fmt.Sprintf("chain: %v join with a lookup by %v", kind(l), lookup))
		if i == 0 {
			continue
		}
		for _, g := range l.guard {
			switch {
			case g.constant():
			case g.last == i+1 && !slices.Contains(g.named[:i+1], true):
				count("chain: lookup by a constant after the first join")
			case !g.named[i]:
				count("chain: lookup by a column of a table before the last one")
			}
			if g.join != i+1 {
				count("chain: lookup by a condition outside its own ON")
			}
		}
		suppliers := map[int]bool{}
		for _, p := range l.probes {
			suppliers[p.side] = true
		}
		if len(suppliers) > 1 {
			count("chain: lookup by columns of two tables")
		}
	}
	for _, n := range names {
		if n > 1 {
			count("chain with a table more than once")
			break
		}
	}
	for c := range m.each() {
		named := 0
		for _, n := range c.named {
			if n {
				named++
			}
		}
		switch {
		case named > 2:
			count("chain: condition on three tables")
		case c.join > 0 && c.last < c.join && !c.constant():
			count("chain: ON of " + kind(m.loops[c.join-1]) + " join with a condition on the tables before it alone")
		case c.join == 0 && c.last > 0 && c.last < len(m.loops):
			count("chain: WHERE on a table in the middle")
		case c.join > 1 && c.match && c.constant():
			count("chain: condition between values in a later ON that is " + c.outcome)
		}
	}
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		count("chain that fails: " + failure)
		if len(o.Rows) > 0 {
			count("chain: rows before its error")
		}
		return nil
	}
	switch {
	case m.Empty && m.limit == 0:
		count("chain: LIMIT 0")
	case m.Empty:
		count("chain emptied by a condition")
	case m.grouped():
		count("chain with GROUP BY")
	case m.aggregated():
		count("chain with an aggregate")
	case m.Order == "":
		if len(o.Rows) > 1 {
			count("chain: rows without ORDER BY")
		}
	default:
		order := m.Order + " order"
		if m.Order == "delivered" && len(m.q.OrderBy) > 1 {
			order += map[bool]string{true: " of every key", false: " of some keys"}[len(m.q.OrderBy) == len(m.tables)]
		}
		if m.limit > 0 {
			order += " with LIMIT"
		}
		if len(o.Rows) > 1 {
			count("chain: " + order)
		}
	}
	if m.Empty || m.limit > 0 && m.Order == "delivered" {
		// The questions below read rows that the statement does not.
		return nil
	}
	for i, l := range m.loops {
		side := i + 1
		right := m.keyColumn(side)
		if l.Left && side < len(m.loops) {
			n, err := m.before(side+1, side+1, "count(*)", right+" is null")
			if err != nil {
				return err
			}
			if n > 0 {
				count("chain: a row of NULLs that a later join meets")
			}
		}
		if side == 1 {
			continue
		}
		// WHERE guards the ON of an inner join on its table, and the ON of a left join guards WHERE.
		taken := side + 1
		if l.Left {
			taken = side
		}
		matched, err := m.before(taken, side+1, "count(*)", right+" is not null")
		if err != nil {
			return err
		}
		if matched > 0 {
			count("chain: " + kind(l) + " join after the first with a match")
		}
		if l.Left {
			n, err := m.unmatched(side)
			if err != nil {
				return err
			}
			if n > 0 {
				count("chain: left join after the first without a match")
			}
		}
		for before := range side {
			if before == 0 || !m.loops[before-1].Left {
				continue
			}
			nulls := m.keyColumn(before) + " is null"
			met, err := m.before(side, side, "count(*)", nulls)
			if err != nil {
				return err
			}
			passed, err := m.before(taken, side+1, "count(*)", nulls, right+" is not null")
			if err != nil {
				return err
			}
			switch {
			case met == 0:
			case passed > 0:
				count("chain: a row of NULLs that " + kind(l) + " join gives a match")
			case l.Left:
				count("chain: a row of NULLs that left join gives NULLs again")
			default:
				count("chain: a row of NULLs that inner join removes")
			}
		}
		// The rows of the tables before this one, by their keys: with a match each, they are as many as the pairs.
		var keys []string
		for before := range side {
			keys = append(keys, "quote("+m.keyColumn(before)+")")
		}
		several, err := m.before(taken, side+1, "count(*) - count(distinct "+strings.Join(keys, " || ',' || ")+")", right+" is not null", m.keyColumn(side-1)+" is not null")
		if err != nil {
			return err
		}
		if several > 0 {
			count("chain: several matches of one row of a table in the middle")
		}
	}
	return nil
}
