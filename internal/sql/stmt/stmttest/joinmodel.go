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
	JoinDivision = "s4ql: division by zero"
	JoinOverflow = "s4ql: integer overflow"
	JoinTwoRows  = "s4ql: subquery used as a value gave more than one row"
)

var joinErrorPattern = regexp.MustCompile("(" + JoinDivision + "|" + JoinOverflow + `) in \S+ \(at offset \d+\)`)

// JoinTable is one side of a join: its columns, of which one is the primary key, and its indexes, in
// the order in which they were created.
type JoinTable struct {
	Columns []TableColumn
	Indexes []TableIndex
}

// JoinQuery runs a query on SQLite with the arguments of its parameters. It gives each row as its
// values joined by commas, an integer in digits, a text as [strconv.Quote] writes it, NULL as null, and
// a value of another type in any other way.
// With an error it gives the rows before it.
type JoinQuery func(src string, args []any) ([]string, error)

// JoinModel is a select of two tables, or of one, by s4ql's rules of order: the accesses that the rules choose,
// and the statement written again so that SQLite runs the same loops, tests the same conditions in
// the same order, and fails where s4ql does.
type JoinModel struct {
	q      *stmt.Select
	args   []any
	query  JoinQuery
	tables [2]JoinTable
	names  [2]string // folded, as the statement refers to each table
	where  []joinCondition
	on     []joinCondition
	// guard are the conditions of the lookup, whose pairs are the only ones that the engine sees.
	guard []*joinCondition
	// probes are the columns of the outer table that supply the lookup's values.
	probes []int

	// Failed is the error of a constant or a subquery, which comes before any row, or "".
	Failed string
	// Empty reports whether no row is read: a condition between values is not true, or LIMIT is 0.
	Empty bool
	// Lookup reports whether a key or an index of the inner table serves the join.
	Lookup bool
	// Keyed is false for a LIMIT on joined rows whose ORDER BY lacks one of the two primary keys.
	Keyed bool
	// Outer and Inner are the accesses. The values that Inner pins are placeholders.
	Outer, Inner Access
	// Unsure is set where a subquery decides whether the outer table is read at all.
	Unsure bool
	// Order is "delivered", "sorted", or "" for a statement without ORDER BY.
	Order string
	limit int64 // -1 for none
	// forced reports whether the outer table is scanned whole, whatever the rules choose, where an EXISTS
	// that finds nothing counts at its place in the text.
	forced bool
	// none reports whether a condition between values leaves the outer access nothing to read.
	none bool
	// one reports whether the select reads one table, which is the outer one.
	one bool
	// only is a condition that a row must meet, or "", before those of WHERE are tested, or after them if
	// late, and keep are more conditions of WHERE.
	only string
	late bool
	keep []string
	// reals is set where a value may be a real.
	reals bool
	// likes is set where a table may have a column of REAL or BLOB, which only a LIKE and the select list
	// then name.
	likes bool
}

type joinCondition struct {
	stmt.Condition
	// on reports whether the condition is one of ON.
	on bool
	// left and right report whether the condition names a column of each table.
	left, right bool
	// subquery reports whether a scalar subquery or an EXISTS gives one of its values.
	subquery bool
	// known are the values of its constants and subqueries: of Tested, of Value, and of List.
	tested, value *string
	list          []*string
	// outcome of a condition between values: true, false, or NULL.
	outcome string
	// text of the condition for SQLite, which raises the errors of s4ql.
	text string
	// sides of an OR, each the conditions that AND joins.
	sides [][]joinCondition
	// settled is set once the outcome of a condition between values is known.
	settled bool
}

// newJoinModel of the select q of the tables outer and inner, which only names them.
func newJoinModel(q *stmt.Select, outer, inner JoinTable) *JoinModel {
	m := &JoinModel{q: q, tables: [2]JoinTable{outer, inner}, limit: -1, Keyed: true, one: q.Join.On == nil}
	for i, n := range [][2]stmt.Name{{q.Table, q.Alias}, {q.Join.Table, q.Join.Alias}} {
		m.names[i] = asciiFold(n[0].Value)
		if n[1].Raw != "" {
			m.names[i] = asciiFold(n[1].Value)
		}
	}
	return m
}

// PlanJoin models the select q of the tables outer and inner, whose names SQLite resolves, with the
// arguments args, an int64, a string, or nil each. A forced access replaces the outer one that the
// rules choose. It computes the constants and the subqueries of q with query. An error is a statement
// that it does not model, or one of query.
func PlanJoin(q *stmt.Select, args []any, outer, inner JoinTable, forced *Access, query JoinQuery) (*JoinModel, error) {
	return planJoin(q, args, outer, inner, forced, query, HasLike(q))
}

// planJoin is [PlanJoin] for a statement whose tables can have columns of every type if likes, as one with
// a LIKE can.
func planJoin(q *stmt.Select, args []any, outer, inner JoinTable, forced *Access, query JoinQuery, likes bool) (*JoinModel, error) {
	// The alias of a value ties every row, and no sort reads it.
	ordered := *q
	ordered.OrderBy = slices.DeleteFunc(slices.Clone(q.OrderBy), func(o stmt.OrderColumn) bool {
		if o.Result == 0 {
			return false
		}
		r := q.Results[o.Result-1]
		return r.Column.Raw == "" && !r.Value.Expression.Present()
	})
	q = &ordered
	m := newJoinModel(q, outer, inner)
	m.args, m.query, m.forced, m.likes = args, query, forced != nil && forced.Full, likes
	if q.Limited() {
		n, ok := BoundValue(q.Limit, args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		m.limit = n
	}
	if err := m.holds(); err != nil {
		return nil, err
	}
	if err := m.conditions(); err != nil {
		return nil, err
	}
	if err := m.lookup(); err != nil {
		return nil, err
	}
	if err := m.order(); err != nil {
		return nil, err
	}
	if !m.Lookup || !m.Keyed {
		return m, nil
	}
	if err := m.compute(); err != nil || m.Failed != "" {
		return m, err
	}
	return m, m.access(forced)
}

// holds gives an error for a statement with a type, a value, or an operation that the model does not have.
func (m *JoinModel) holds() error {
	for _, t := range m.tables {
		for _, c := range t.Columns {
			if !plainType(c.Type) && !m.likes {
				return fmt.Errorf("a column of the type %v", c.Type)
			}
		}
	}
	var failed error
	if m.likes {
		failed = m.holdsLike()
	}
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
			if !slices.Contains([]stmt.Function{stmt.FuncHex, stmt.FuncLower}, e.Function) {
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
		case t.Subquery > 0:
			return nil
		case t.Expression.Present():
			return expression(t.Expression)
		}
		return value(t)
	}
	for _, r := range m.q.Results {
		failed = errors.Join(failed, term(r.Value))
	}
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.Join.On)) {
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
	for _, sub := range m.q.Subqueries {
		failed = errors.Join(failed, holdsSubquery(sub))
	}
	if m.one && m.grouped() && m.limit >= 0 && slices.ContainsFunc(m.q.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == 0 }) &&
		slices.ContainsFunc(m.q.Results, func(r stmt.ResultColumn) bool {
			e := r.Value.Expression
			return computed(e) && (e.Kind != stmt.ExprAggregate || e.Aggregate == stmt.AggSum || computed(e.Operands[0]))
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
		if e.Kind == stmt.ExprAggregate && e.Aggregate != stmt.AggSum && (len(e.Operands) == 0 || e.Operands[0].Kind == stmt.ExprColumn) {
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
// [Joins] stay below it.
const maxLeaves = 1000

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

// resolve the name n to its table, 0 or 1, and the position of its column.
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
	return [2]string{"a", "b"}[side] + "." + Quote(m.tables[side].Columns[position].Name)
}

func (m *JoinModel) key(side int) int {
	return slices.IndexFunc(m.tables[side].Columns, func(c TableColumn) bool { return c.PrimaryKey })
}

// conditions of WHERE and of ON, each with the tables that it names.
func (m *JoinModel) conditions() error {
	var failed error
	var read func(cs []stmt.Condition, on bool) []joinCondition
	read = func(cs []stmt.Condition, on bool) (all []joinCondition) {
		for _, c := range cs {
			j := joinCondition{Condition: c, on: on, list: make([]*string, len(c.List))}
			for _, side := range c.Sides {
				inside := read(side, on)
				for _, o := range inside {
					j.left, j.right, j.subquery = j.left || o.left, j.right || o.right, j.subquery || o.subquery
				}
				j.sides = append(j.sides, inside)
			}
			var names func(e stmt.Expression)
			see := func(n stmt.Name) {
				side, _, err := m.resolve(n)
				failed = errors.Join(failed, err)
				j.left, j.right = j.left || side == 0, j.right || side == 1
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
				j.subquery = j.subquery || t.Subquery > 0
			}
			all = append(all, j)
		}
		return all
	}
	m.where, m.on = read(m.q.Where, false), read(m.q.Join.On, true)
	return failed
}

// each condition, those of WHERE before those of ON.
func (m *JoinModel) each() iter.Seq[*joinCondition] {
	return func(yield func(*joinCondition) bool) {
		for _, cs := range [][]joinCondition{m.where, m.on} {
			for i := range cs {
				if !yield(&cs[i]) {
					return
				}
			}
		}
	}
}

// matches reports whether the conditions of ON decide a match, as they do in a left join, and do not
// filter.
func (m *JoinModel) matches() bool { return m.q.Join.Left }

func (m *JoinModel) aggregated() bool { return m.q.HasAggregate() || m.grouped() }
func (m *JoinModel) grouped() bool    { return len(m.q.GroupBy) > 0 }

// omits reports whether ORDER BY omits a term of GROUP BY.
func (m *JoinModel) omits() bool {
	named := 0
	for _, o := range m.q.OrderBy {
		if o.Group > 0 {
			named++
		}
	}
	return named < len(m.q.GroupBy)
}

// alone gives the column that the term t is, or false.
func alone(t stmt.Term) (stmt.Name, bool) {
	return t.Expression.Column, t.Expression.Kind == stmt.ExprColumn
}

// lookup chooses the access to the inner table by the conditions that can serve it: each compares a
// column of the inner table with a column of the outer one or with a value.
func (m *JoinModel) lookup() error {
	if m.one {
		m.Lookup = true
		return nil
	}
	type probe struct {
		*joinCondition
		position, outer int
		op              stmt.Operator
	}
	var probes []probe
	var terms []stmt.Condition
	columns := m.tables[1].Columns
	for c := range m.each() {
		if m.matches() && !c.on {
			continue
		}
		if c.Column.Raw == "" || isIn(c.Condition) || isLike(c.Operator) || !c.right {
			continue
		}
		side, position, err := m.resolve(c.Column)
		if err != nil {
			return err
		}
		p := probe{joinCondition: c, position: position, outer: -1, op: c.Operator}
		if n, ok := alone(c.Value); ok {
			other, at, err := m.resolve(n)
			switch {
			case err != nil:
				return err
			case other == side:
				continue
			case side == 1:
				p.outer = at
			default:
				p.position, p.outer, p.op = at, position, c.Operator.Swapped()
			}
		} else if side == 0 || c.Value.Expression.PerRow() {
			continue
		}
		column := columns[p.position]
		if p.op == stmt.OpIsNull && !takesNull(column) {
			continue
		}
		term := stmt.Condition{Column: stmt.Name{Raw: Quote(column.Name), Value: column.Name}, Operator: p.op}
		if p.op != stmt.OpIsNull && p.op != stmt.OpIsNotNull {
			term.Value = LiteralTerm(placeholder(column))
		}
		terms, probes = append(terms, term), append(probes, p)
	}
	var ok bool
	if m.Inner, ok = ChosenAccess(columns, m.tables[1].Indexes, &stmt.Select{Where: terms}, nil); !ok {
		return errors.New("no access to the inner table")
	}
	m.Lookup = len(m.Inner.Pins) > 0
	key, _ := AccessKey(columns, m.tables[1].Indexes, m.Inner)
	for i, k := range key {
		for _, p := range probes {
			pins := p.op == stmt.OpEqual || p.op == stmt.OpIsNull
			bounds := p.op == stmt.OpLess || p.op == stmt.OpLessOrEqual || p.op == stmt.OpGreater || p.op == stmt.OpGreaterOrEqual
			if p.position != k.Position || i < len(m.Inner.Pins) && !pins || i == len(m.Inner.Pins) && !bounds || i > len(m.Inner.Pins) {
				continue
			}
			m.guard = append(m.guard, p.joinCondition)
			if p.outer >= 0 {
				m.probes = append(m.probes, p.outer)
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

// order says how the rows come in the order of ORDER BY, and whether a LIMIT has both keys.
func (m *JoinModel) order() error {
	if m.aggregated() {
		m.Keyed = m.limit < 0 || !m.omits()
		return nil
	}
	if len(m.q.OrderBy) > 0 {
		m.Order = "sorted"
	}
	named := [2]bool{}
	for _, o := range m.q.OrderBy {
		side, position, ok, err := m.orderColumn(o)
		if err != nil {
			return err
		}
		if ok && position == m.key(side) {
			named[side] = true
		}
	}
	m.Keyed = m.limit < 0 || named[0] && (named[1] || m.one)
	return nil
}

// TotalJoinOrder reports whether the ORDER BY of the join q of the tables outer and inner, whose names
// SQLite resolves, leaves no two rows without an order: it names both primary keys or, of groups, every
// term of GROUP BY. It needs no model that holds q.
func TotalJoinOrder(q *stmt.Select, outer, inner JoinTable) bool {
	m := newJoinModel(q, outer, inner)
	if m.aggregated() {
		return !m.omits()
	}
	m.limit = 0
	return m.order() == nil && m.Keyed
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
		if c.left || c.right || c.subquery {
			return nil
		}
		return m.settle(c, values)
	}); err != nil || m.Failed != "" {
		return err
	}
	exists, later := map[int]bool{}, map[int]bool{}
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.Join.On)) {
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
	for i, sub := range m.q.Subqueries {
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
			text = strings.Replace(text, " from "+table, " from (select * from "+table+" indexed by "+Quote("sqlite_autoindex_"+sub.Table.Value+"_1")+" limit -1) as "+table, 1)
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
			return nil
		}
	}
	if m.grouped() && m.limit != 0 {
		for _, h := range m.q.Having {
			if h.HasColumn() || h.HasAggregate() {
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
	if c.left || c.right {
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
	on := m.matches() && c.on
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
		c.text = "(" + m.column(0, m.key(0)) + " is null or " + c.text + ")"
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
// raise an error, as they fail in s4ql.
func (m *JoinModel) expression(e stmt.Expression) string {
	switch e.Kind {
	case stmt.ExprValue:
		return valueSQL(BoundValue(stmt.Term{Value: e.Value}, m.args))
	case stmt.ExprParameter:
		return valueSQL(m.args[e.Parameter-1])
	case stmt.ExprColumn:
		side, position, err := m.resolve(e.Column)
		if err != nil {
			panic("stmttest: " + err.Error())
		}
		return m.column(side, position)
	case stmt.ExprAggregate:
		if e.Aggregate == stmt.AggCountStar {
			return "count(*)"
		}
		return e.Aggregate.String() + "(" + m.expression(e.Operands[0]) + ")"
	case stmt.ExprCall:
		return e.Function.String() + "(" + m.expression(e.Operands[0]) + ")"
	case stmt.ExprIsNull:
		return "(" + m.expression(e.Operands[0]) + " " + e.Operator.String() + ")"
	case stmt.ExprIn:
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
		return fmt.Sprintf("(case when typeof(%[1]v) = 'integer' and typeof(-(%[1]v)) = 'real' then %[2]v else -(%[1]v) end)", x, raise(JoinOverflow, e))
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
		c.text = *c.value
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
	return nil
}

// outerTerms gives the conditions that can serve the access to the outer table, with their values.
func (m *JoinModel) outerTerms() ([]stmt.Condition, error) {
	columns := m.tables[0].Columns
	var terms []stmt.Condition
	for c := range m.each() {
		if m.matches() && c.on || c.right || c.Column.Raw == "" || isIn(c.Condition) || isLike(c.Operator) || c.Value.Expression.PerRow() {
			continue
		}
		_, position, err := m.resolve(c.Column)
		if err != nil {
			return nil, err
		}
		term := stmt.Condition{Column: stmt.Name{Raw: Quote(columns[position].Name), Value: columns[position].Name}, Operator: c.Operator}
		if c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull {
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
	if m.one && len(m.where) == 0 && m.q.GroupBy == nil && m.q.OrderBy == nil && forced != nil && !forced.Full {
		// The engine reads one table without a condition or an order by the rules, whatever index is forced.
		forced = nil
	}
	var ok bool
	if m.Outer, ok = ChosenAccess(columns, m.tables[0].Indexes, m.outerSelect(terms), nil); !ok {
		return errors.New("no access to the outer table")
	}
	switch {
	case m.none:
		m.Outer = Access{None: true, Delivered: true}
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
		}
	}
	if m.one && forced != nil && !m.Outer.None && !m.Outer.Get {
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

// delivers reports whether the two loops give the rows in the order of ORDER BY: by the primary key
// of the outer table, or by it and then that of the inner table.
func (m *JoinModel) delivers() bool {
	if m.one {
		return m.Outer.Delivered
	}
	if m.Outer.Index != "" || len(m.q.OrderBy) > 2 {
		return false
	}
	for i, o := range m.q.OrderBy {
		side, position, ok, err := m.orderColumn(o)
		if err != nil || !ok || side != i || position != m.key(i) {
			return false
		}
	}
	if len(m.q.OrderBy) == 1 {
		return true
	}
	key, _ := AccessKey(m.tables[1].Columns, m.tables[1].Indexes, m.Inner)
	rest := key[min(len(m.Inner.Pins), len(key)):]
	return m.Inner.Get || len(rest) == 1 && rest[0].Position == m.key(1) && !rest[0].Descending
}

// directions of the two loops, where the engine drew those of drawn.
func (m *JoinModel) directions(drawn [2]bool) [2]bool {
	switch {
	case m.aggregated():
		return [2]bool{}
	case m.Order == "delivered" && m.one:
		drawn[0] = m.Outer.Backward
	case m.Order == "delivered":
		for i, o := range m.q.OrderBy {
			drawn[i] = o.Descending
		}
	}
	return drawn
}

// draws reports whether the engine draws the direction of the outer loop, or that of the terms of GROUP BY
// that ORDER BY omits, and the direction of the inner loop.
func (m *JoinModel) draws() (outer, inner bool) {
	switch {
	case m.aggregated():
		return m.omits(), false
	case m.Order == "delivered":
		return false, len(m.q.OrderBy) == 1 && !m.one
	}
	return true, !m.one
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

func (c *joinCondition) inOn() bool    { return c.on }
func (c *joinCondition) inWhere() bool { return !c.on }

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

// NestedLoops writes FROM and WHERE of a left join as two loops that SQLite runs as they stand. The
// queries outer and inner give the rows of the tables a and b in the order of the loops, which their
// LIMIT keeps. SQLite tests the conditions on for each pair and where for each row that remains, in the
// order of the text. It turns a left join whose WHERE fails for NULL into an inner join, and then tests
// WHERE before ON, unless COALESCE hides that.
func NestedLoops(outer, inner string, on, where []string) string {
	return fmt.Sprintf(" from (%v limit -1) as a left join (%v limit -1) as b%v%v", outer, inner, clause("on", on), clause("where", shield(where)))
}

// loops writes FROM and WHERE as the two loops of the engine in the directions of backward, with the
// conditions on and where: each table is a subquery whose LIMIT keeps its order, and the conditions of
// the lookup come first, because the engine never sees a pair that fails them. An inner join is a left
// join without its rows of NULLs: SQLite ends an inner join at the first outer row where the inner table
// is empty, and the engine tests the conditions on the outer table for every row of it.
func (m *JoinModel) loops(backward [2]bool, on, where []string) (string, []any) {
	read, args, outer, _ := AccessText(m.tables[0].Columns, m.tables[0].Indexes, m.Outer, backward[0])
	if m.one {
		if by := m.sortedFirst(); by != nil {
			// The rows that tie come by the primary key, whatever the access.
			_, _, outer, _ = AccessText(m.tables[0].Columns, nil, Access{Full: true}, backward[0])
			outer = " order by " + strings.Join(by, ", ") + strings.Replace(outer, " order by ", ", ", 1)
		}
		return " from (select * from " + Quote(m.q.Table.Value) + read + outer + " limit -1) as a" + clause("where", shield(where)), args
	}
	_, _, inner, _ := AccessText(m.tables[1].Columns, m.tables[1].Indexes, m.Inner, backward[1])
	var guard []string
	for _, g := range m.guard {
		guard = append(guard, g.text)
	}
	if m.matches() {
		guard = append(guard, on...)
	} else {
		where = slices.Concat([]string{m.column(1, m.key(1)) + " is not null"}, where, on)
	}
	return NestedLoops("select * from "+Quote(m.q.Table.Value)+read+outer, "select * from "+Quote(m.q.Join.Table.Value)+inner, shield(guard), where), args
}

// arrival gives the terms by which the loops in the directions of backward order their pairs.
func (m *JoinModel) arrival(backward [2]bool) []string {
	var terms []string
	for side, a := range []Access{m.Outer, m.Inner}[:map[bool]int{true: 1, false: 2}[m.one]] {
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
			case r.Value.Expression.Present():
				out = append(out, m.expression(r.Value.Expression))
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

// sorts gives a bare column with a + before it, so that SQLite does not take the order of the
// subqueries for the one that it needs, and sorts before it gives a row. The text of a wide row stays
// bare, because SQLite would keep it twice.
func (m *JoinModel) sorts(side, position int) string {
	text := m.column(side, position)
	if strings.EqualFold(m.tables[side].Columns[position].Type, "text") {
		return text
	}
	return "+" + text
}

// Query writes the statement for SQLite, with the rows in the order in which the engine gives them
// where it drew the directions of drawn: of the outer loop, or of the terms of GROUP BY that ORDER BY
// omits, and of the inner loop.
func (m *JoinModel) Query(drawn [2]bool) (string, []any, error) {
	backward := m.directions(drawn)
	list, err := m.list()
	if err != nil {
		return "", nil, err
	}
	from, args := m.loops(backward, m.texts((*joinCondition).inOn), m.wheres())
	src := "select " + list + from
	down := map[bool]string{true: " desc"}
	var having []string
	for _, h := range m.q.Having {
		having = append(having, m.expression(h))
	}
	switch {
	case m.grouped():
		group, by := m.groups(drawn[0])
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
				by = append(by, m.expression(m.q.Results[o.Result-1].Value.Expression)+down[o.Descending])
			default:
				by = append(by, m.expression(o.Expression)+down[o.Descending])
			}
		}
		ties := m.arrival(backward)
		if m.one && m.sortsValue() {
			// They come by the primary key, whatever index the scan reads.
			ties = []string{"+" + m.column(0, m.key(0)) + down[backward[0]]}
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
	// First restricts the outcome to the first row, or the error before it.
	First bool
	// Event holds the attributes of the engine's event, or is nil for an outcome whose event is unknown.
	Event map[string]string
}

// Outcome of the statement in SQLite, in the directions of drawn.
func (m *JoinModel) Outcome(drawn [2]bool) (JoinOutcome, error) {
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

// The starts of the messages of [JoinModel.Refusal].
const (
	refusedGroupLimit = "LIMIT without ORDER BY on every GROUP BY column"
	refusedLimit      = "LIMIT on a join without ORDER BY on both primary keys; include "
	refusedLookup     = "join without a lookup on "
)

// Refusal is the start of the message with which s4ql refuses the statement, or "".
func (m *JoinModel) Refusal() string {
	switch {
	case !m.Keyed && m.aggregated():
		return refusedGroupLimit
	case !m.Keyed && m.one && m.q.OrderBy == nil:
		return "LIMIT without ORDER BY; "
	case !m.Keyed && m.one:
		return "LIMIT under an ORDER BY that can tie; "
	case !m.Keyed:
		return refusedLimit
	case !m.Lookup && m.matches():
		return "left " + refusedLookup + m.q.Join.Table.Value + "; "
	case !m.Lookup:
		return refusedLookup + m.q.Join.Table.Value + "; "
	}
	return ""
}

// JoinRefusal reports whether message, of an error of s4ql, is that of a refusal that
// [JoinModel.Refusal] can give for a join, and not that of another rule or of a subquery.
func JoinRefusal(message string) bool {
	refusal, ok := strings.CutPrefix(message, "s4ql: not supported: ")
	return ok && slices.ContainsFunc([]string{refusedGroupLimit, refusedLimit, "left " + refusedLookup, refusedLookup}, func(prefix string) bool { return strings.HasPrefix(refusal, prefix) })
}

// Judge compares the outcome got of the engine with that of SQLite in the directions that the event of
// the engine names, and the event with the model, and counts with count what the join reached, unless
// count is nil. It gives what differs, or "".
func (m *JoinModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if want := m.Refusal(); want != "" || got.Refused != "" {
		switch {
		case want == "" || !strings.HasPrefix(asciiFold(got.Refused), asciiFold(want)):
			return fmt.Sprintf("the engine refuses the join with %q, and the rules with %q", got.Refused, want), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the join after the rows %v, and the rules before any", got.Rows), nil
		case count != nil:
			kind, _, _ := strings.Cut(want, " on ")
			count("refused by the rules: " + kind)
		}
		return "", nil
	}
	const drew = "statement.direction"
	drawn := [2]bool{got.Event[drew] == "backward", got.Event["statement.join.direction"] == "backward"}
	want, err := m.Outcome(drawn)
	if err != nil {
		return "", err
	}
	if m.one && m.grouped() && want.Err != "" {
		if want, err = m.groupsBefore(drawn); err != nil {
			return "", err
		}
	}
	if got.First && len(want.Rows) > 0 {
		want.Rows, want.Err = want.Rows[:1], ""
	}
	if got.Err != want.Err || !slices.Equal(got.Rows, want.Rows) {
		src, _, _ := m.Query(drawn)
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
	if HasFilter(m.q) {
		return "", m.filterKinds(want, drawn, count)
	}
	return "", m.kinds(want, drawn, got.Event != nil, count)
}

// groupsBefore gives the outcome of a select of one table with groups of which one fails: the groups before
// the one that fails, each computed alone, in the order of the groups, because SQLite reads every row before
// it gives one. A group ends before the first row of the next one meets a condition. The error of a row comes
// before any group where the rows are kept to sort them, by a computed term, and so does that of a group
// where the groups are sorted, by an aggregate.
func (m *JoinModel) groupsBefore(drawn [2]bool) (JoinOutcome, error) {
	if m.Failed != "" {
		return JoinOutcome{Err: m.Failed}, nil
	}
	first, q := *m, *m.q
	first.limit, first.q, q.Having = -1, &q, nil
	for _, h := range m.q.Having {
		if h.HasColumn() && !h.HasAggregate() {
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
		from, args := m.loops([2]bool{}, nil, where)
		if _, err := m.query("select "+key+from, args); err != nil {
			return JoinOutcome{Err: joinError(err)}, nil
		}
	}
	group, by := m.groups(drawn[0])
	sorted := len(by) > len(group)
	if sorted {
		// The groups come in the order of the terms that ORDER BY names, whatever is drawn.
		ordered.q.OrderBy = slices.DeleteFunc(slices.Clone(m.q.OrderBy), func(o stmt.OrderColumn) bool { return o.Group == 0 })
		group, by = ordered.groups(false)
	}
	from, args := m.loops(m.directions(drawn), nil, where)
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
	if m.one {
		how = "select of one table"
	}
	switch {
	case m.aggregated():
		how += " with aggregates"
	case m.Order == "":
		how += " in the drawn order"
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

// number of the pairs that a query of the loops gives, with the conditions on and where.
func (m *JoinModel) number(what string, on, where []string) (int64, error) {
	from, args := m.loops([2]bool{}, on, where)
	rows, err := m.query("select "+what+from, args)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(rows[0], 10, 64)
}

// read gives the conditions of WHERE that a left join tests on the row of the outer table alone, with
// one that nothing passes for a statement that reads no row.
func (m *JoinModel) read() []string {
	if m.Empty {
		return []string{"0"}
	}
	return m.texts(func(c *joinCondition) bool { return !c.right && (!m.matches() || !c.on) })
}

// judgeEvent compares the attributes of the event with the model: the access to each table, the order,
// and, for a statement that read all its rows, the outer rows without a match and the rows of the
// spool.
func (m *JoinModel) judgeEvent(got JoinOutcome) (string, error) {
	if got.Event == nil {
		return "", nil
	}
	want := map[string]string{"statement.join.kind": "inner", "statement.join.access": m.Inner.kind(), "statement.join.index": "", "statement.order": m.Order, "statement.join.unmatched": ""}
	if m.matches() {
		want["statement.join.kind"] = "left"
		delete(want, "statement.join.unmatched")
	}
	if m.one {
		want["statement.join.kind"], want["statement.join.access"] = "", ""
	}
	if !m.Inner.Get {
		want["statement.join.index"] = m.Inner.Index
	}
	if !m.Unsure {
		want["statement.access"], want["statement.index"] = m.Outer.kind(), ""
		if m.Outer.kind() == "index" {
			want["statement.index"] = m.Outer.Index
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
	if !m.Unsure {
		outer, inner := m.draws()
		want["statement.direction"] = map[bool]string{true: "forward or backward"}[outer]
		want["statement.join.direction"] = map[bool]string{true: "forward or backward"}[inner]
	}
	if got.Err == "" && !got.First && (m.limit < 0 || m.Empty || m.Order == "sorted" || m.grouped()) {
		if m.matches() {
			n, err := m.number("count(*)", m.texts((*joinCondition).inOn), append(m.read(), m.column(1, m.key(1))+" is null"))
			if err != nil {
				return "", err
			}
			want["statement.join.unmatched"] = fmt.Sprint(n)
		}
		if !m.aggregated() && !m.one {
			where := m.texts((*joinCondition).inWhere)
			if m.Empty {
				where = []string{"0"}
			}
			n, err := m.number("count(*)", m.texts((*joinCondition).inOn), where)
			if err != nil {
				return "", err
			}
			if m.limit >= 0 {
				n = min(n, m.limit)
			}
			want["statement.spool_rows"] = ""
			if m.Order == "sorted" && m.limit != 0 {
				want["statement.spool_rows"] = fmt.Sprint(n)
			}
			if m.Unsure && n == 0 {
				delete(want, "statement.spool_rows")
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if drawn := want[k] == "forward or backward" && (got.Event[k] == "forward" || got.Event[k] == "backward"); !drawn && got.Event[k] != want[k] {
			return fmt.Sprintf("the event of the join has %v %q, and the model %q", k, got.Event[k], want[k]), nil
		}
	}
	return "", nil
}

// kinds counts what the join, which SQLite answered with the outcome o, reached.
func (m *JoinModel) kinds(o JoinOutcome, drawn [2]bool, known bool, count func(string)) error {
	kind := map[bool]string{true: "left join", false: "inner join"}[m.matches()]
	count(kind)
	if asciiFold(m.q.Table.Value) == asciiFold(m.q.Join.Table.Value) {
		count(kind + " of a table with itself")
	}
	lookup := "by an index"
	if m.Inner.Get {
		lookup = "by the primary key"
	}
	count(kind + ": lookup " + lookup)
	for _, g := range m.guard {
		switch {
		case g.Operator == stmt.OpIsNull:
			count("lookup by IS NULL")
		case g.subquery:
			count("lookup by a scalar subquery")
		case !g.left:
			count("lookup by a constant")
		case g.Operator != stmt.OpEqual:
			count("lookup with a bound from the outer row")
		}
	}
	if len(m.Inner.Pins) > 1 {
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
	direction := map[bool]string{true: "backward", false: "forward"}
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
		if known && len(o.Rows) > 1 {
			count("loops " + direction[drawn[0]] + " and " + direction[drawn[1]])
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
	on, where := m.texts((*joinCondition).inOn), m.texts((*joinCondition).inWhere)
	key, right := m.column(0, m.key(0)), m.column(1, m.key(1))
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
	outer, q := *m, *m.q
	outer.q, q.Join.Left = &q, true
	for _, position := range m.probes {
		n, err := outer.number("count(*)", nil, append(m.read(), m.column(0, position)+" is null"))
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
	if kept > 0 && slices.ContainsFunc(m.where, func(c joinCondition) bool { return c.right }) {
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
		if !c.on || c.right {
			continue
		}
		others := m.texts(func(o *joinCondition) bool { return o.on && o != c })
		n, err := pairs(others)
		if err != nil {
			// Another condition guards an error of these.
			continue
		}
		if n == all {
			continue
		}
		switch {
		case c.left:
			count("condition of ON on the left table alone that decides a match")
		default:
			count("condition between values in ON that is " + c.outcome)
		}
	}
	return errors.Join(asks...)
}
