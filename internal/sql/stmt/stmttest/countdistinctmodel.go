package stmttest

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// CountDistinctModel is a select with a count(distinct x) by s4ql's rules. SQLite gives the rows of the
// tables that the statement visits, in the order in which s4ql visits them and with the errors of s4ql in
// WHERE. The model computes the rest here: the groups, the aggregates, HAVING, the select list, and the
// order. So it shares nothing with the DISTINCT of SQLite or with that of the engine.
type CountDistinctModel struct {
	q    *stmt.Select
	args []any
	// visits is the statement with * as its list and without GROUP BY and what follows.
	visits *JoinModel
	joined bool
	// plan is how the statement over one table reads its groups, by the rules of [PlanGroups].
	plan GroupPlan
	// by are the terms of the ORDER BY, and then the terms of GROUP BY that it omits, which the engine
	// turns where it draws backward.
	by       []countDistinctTerm
	explicit int
	// ranked is whether the ORDER BY has a term that is no term of GROUP BY, so that a sort orders the groups.
	ranked bool
	limit  int64 // -1 for none
	// chooses is whether the model computes what chooses among values, abs, and a cast of an integer to one.
	chooses bool
	// carried are the values that each group computes once HAVING took it, for the row that stands for it, and
	// extremum the min or max that decides on that row, or none for the first.
	carried  []stmt.Expression
	extremum stmt.Expression
}

// countDistinctTerm is a term of the order: one of GROUP BY, or an expression over the aggregates.
type countDistinctTerm struct {
	group      int // from 0, or -1
	expression stmt.Expression
	descending bool
	// result is the number of the result column that the term gives too, from 1, or 0.
	result int
}

// CountsDistinct reports whether the select q has a count(distinct x) of its own, and not one of a
// subquery.
func CountsDistinct(q *stmt.Select) bool {
	return len(countDistincts(q)) > 0
}

// expressionsOf the select q over its groups: the list, HAVING, and ORDER BY.
func expressionsOf(q *stmt.Select) []stmt.Expression {
	var es []stmt.Expression
	for _, r := range q.Results {
		es = append(es, r.Value.Expression)
	}
	es = append(es, q.Having...)
	for _, o := range q.OrderBy {
		es = append(es, o.Expression)
	}
	return es
}

// aggregatesOf the select q that are of the kinds, each in the order of the text.
func aggregatesOf(q *stmt.Select, keep func(a stmt.Aggregate) bool) []stmt.Expression {
	var found []stmt.Expression
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate && keep(e.Aggregate) {
			found = append(found, e)
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, e := range expressionsOf(q) {
		walk(e)
	}
	return found
}

func countDistincts(q *stmt.Select) []stmt.Expression {
	return aggregatesOf(q, func(a stmt.Aggregate) bool { return a == stmt.AggCountDistinct })
}

// PlanCountDistinct models the select q of the tables, in the order of the text, as [PlanJoin] models a join. An error is a statement that it does not model, or one of query.
func PlanCountDistinct(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery) (*CountDistinctModel, error) {
	if !CountsDistinct(q) {
		return nil, errors.New("a select without count(distinct x)")
	}
	return planCounts(q, args, tables, forced, query)
}

// planCounts is [PlanCountDistinct] for a select with any aggregates or GROUP BY.
func planCounts(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery) (*CountDistinctModel, error) {
	return planChoices(q, args, tables, forced, query, false)
}

// planChoices is [planCounts] for a select whose expressions can choose, as [CountDistinctModel.chooses] says.
func planChoices(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery, chooses bool) (*CountDistinctModel, error) {
	plain := *q
	plain.Results, plain.Columns, plain.GroupBy, plain.Having, plain.OrderBy, plain.Limit = nil, nil, nil, nil, nil, stmt.Term{}
	joined := len(tables) > 1
	d := &CountDistinctModel{q: q, args: args, joined: joined, limit: -1, chooses: chooses}
	m := newJoinModel(&plain, tables)
	d.visits, m.args, m.query, m.forced = m, args, query, forced != nil && forced.Full
	if slices.ContainsFunc(tables, func(t JoinTable) bool { return t.Columns == nil }) {
		return nil, errors.New("a table that SQLite does not have")
	}
	if q.Limited() {
		n, ok := BoundValue(q.Limit, args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		if d.limit = n; n == 0 {
			m.limit = 0
		}
	}
	if err := errors.Join(m.holdsPlain(), d.holds()); err != nil {
		return nil, err
	}
	if err := d.order(); err != nil {
		return nil, err
	}
	if err := m.conditions(); err != nil {
		return nil, err
	}
	if joined {
		if err := m.lookup(); err != nil {
			return nil, err
		}
	}
	if d.Refusal() != "" {
		return d, nil
	}
	if err := m.compute(); err != nil || m.Failed != "" {
		return d, err
	}
	if m.limit == 0 {
		m.Empty = true
	}
	if joined {
		return d, m.access(forced)
	}
	return d, d.choose(forced)
}

// holds gives an error for an expression that the model does not compute.
func (d *CountDistinctModel) holds() error {
	var failed error
	refuse := func(format string, args ...any) { failed = errors.Join(failed, fmt.Errorf(format, args...)) }
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		switch e.Kind {
		case stmt.ExprCase, stmt.ExprMatch:
			if !d.chooses {
				refuse("%v in the select list, HAVING, or ORDER BY", e.Kind)
			}
		case stmt.ExprExists, stmt.ExprSubquery, stmt.ExprExcluded, stmt.ExprIn, stmt.ExprOr, stmt.ExprAnd:
			refuse("%v in the select list, HAVING, or ORDER BY", e.Kind)
		case stmt.ExprCall:
			if e.Function != stmt.FuncHex && e.Function != stmt.FuncLower && (!d.chooses || !e.Chooses() && e.Function != stmt.FuncAbs && e.Function != stmt.FuncCastInteger) {
				refuse("the function %v", e.Function)
			}
		case stmt.ExprColumn:
			if _, _, err := d.visits.resolve(e.Column); err != nil {
				refuse("%w", err)
			}
		case stmt.ExprAggregate:
			// A sum of reals depends on the order in its call, and a tie of two zeros on the access.
			if a := e.Aggregate; a != stmt.AggCount && a != stmt.AggCountStar && a != stmt.AggCountDistinct && e.Operands[0].Kind != stmt.ExprColumn &&
				(!d.chooses || a != stmt.AggMin && a != stmt.AggMax || computesReal(e, d.visits.tables)) {
				refuse("%v of an expression", a)
			}
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, e := range slices.Concat(expressionsOf(d.q), d.q.GroupBy) {
		if e.Present() {
			walk(e)
		}
	}
	for _, r := range d.q.Results {
		if r.Star || r.Value.Subquery > 0 {
			refuse("* or a subquery in the select list")
		}
		if r.Column.Raw != "" && d.keyOf(stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}) < 0 {
			refuse("a column beside the aggregates")
		}
	}
	return failed
}

// keyOf gives the term of GROUP BY that e is, or -1.
func (d *CountDistinctModel) keyOf(e stmt.Expression) int {
	return slices.IndexFunc(d.q.GroupBy, func(g stmt.Expression) bool {
		if g.Kind == stmt.ExprColumn && e.Kind == stmt.ExprColumn {
			side, position, err := d.visits.resolve(e.Column)
			other, at, err2 := d.visits.resolve(g.Column)
			return err == nil && err2 == nil && side == other && position == at
		}
		return g.Equal(e)
	})
}

// order gives the terms by which the groups come.
func (d *CountDistinctModel) order() error {
	if len(d.q.GroupBy) == 0 {
		// The one row has no order, and s4ql computes no term of it.
		return nil
	}
	for _, o := range d.q.OrderBy {
		t := countDistinctTerm{group: o.Group - 1, expression: o.Expression, descending: o.Descending, result: o.Result}
		switch {
		case t.group >= 0:
		case o.Result > 0:
			r := d.q.Results[o.Result-1]
			if t.expression = r.Value.Expression; r.Column.Raw != "" {
				t.expression = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
			}
			if !t.expression.Present() {
				return errors.New("an ORDER BY of a value")
			}
			t.group = d.keyOf(t.expression)
		case !o.Expression.Present():
			return errors.New("an ORDER BY of a column")
		}
		if t.group < 0 {
			d.ranked = true
		}
		d.by = append(d.by, t)
	}
	d.explicit = len(d.by)
	for i := range d.q.GroupBy {
		if !slices.ContainsFunc(d.by, func(t countDistinctTerm) bool { return t.group == i }) {
			d.by = append(d.by, countDistinctTerm{group: i})
		}
	}
	return nil
}

// Refusal is the start of the message with which s4ql refuses the statement, or "".
func (d *CountDistinctModel) Refusal() string {
	if d.limit >= 0 && len(d.by) > d.explicit {
		return refusedGroupLimit
	}
	if d.joined && !d.visits.Lookup {
		return d.visits.Refusal()
	}
	return ""
}

// choose the access to the one table.
func (d *CountDistinctModel) choose(forced *Access) error {
	m := d.visits
	t := m.tables[0]
	conditions, err := m.outerTerms()
	if err != nil {
		return err
	}
	scan := &stmt.Select{Table: d.q.Table, Where: conditions, GroupBy: d.q.GroupBy, OrderBy: d.q.OrderBy}
	if d.limit >= 0 {
		scan.Limit = LiteralTerm(d.limit)
	}
	if len(d.q.GroupBy) == 0 {
		scan.OrderBy = nil
		if d.q.Where == nil && d.q.OrderBy == nil {
			// It has no use for an access, and reads every row whatever is forced.
			forced = nil
		}
	}
	if m.none {
		scan.Where = append(slices.Clone(conditions), stmt.Condition{Column: stmt.Name{Raw: Quote(t.Columns[0].Name), Value: t.Columns[0].Name}, Operator: stmt.OpEqual, Value: stmt.Term{Value: stmt.Null{}}})
		forced = nil
	}
	if a, ok := ChosenAccess(t.Columns, t.Indexes, &stmt.Select{Table: d.q.Table, Where: conditions}, nil); ok && a.None && forced != nil && !forced.Full {
		// A condition with NULL leaves a forced index nothing to read either, as [JoinModel.access] says.
		forced = nil
	}
	if forced != nil && !forced.Full {
		// Its conditions bound a forced index too.
		a, ok := forcedAccess(t.Columns, t.Indexes, &stmt.Select{Table: d.q.Table, Where: conditions}, *forced)
		if !ok {
			return errors.New("no index of the name that is forced")
		}
		forced = &a
	}
	if d.plan, err = PlanGroups(scan, nil, t.Columns, t.Indexes, forced, false); err != nil || d.plan.Computed {
		return err
	}
	// The terms that the ORDER BY omits have the directions of the key that delivers the groups.
	for i := d.explicit; i < len(d.by); i++ {
		_, position, err := m.resolve(d.q.GroupBy[d.by[i].group].Column)
		if err != nil {
			return err
		}
		for _, c := range d.plan.By {
			if c.Position == position {
				d.by[i].descending = c.Descending
			}
		}
	}
	return nil
}

// visited is a row of the statement before its groups: the values of the columns of its tables, whether
// WHERE is true for it, and the error of WHERE that ends the rows with it.
type visited struct {
	values []any
	holds  bool
	err    string
}

// rows that the statement visits, where the engine drew backward.
func (d *CountDistinctModel) rows(backward bool) ([]visited, error) {
	m := d.visits
	if m.Empty {
		return nil, nil
	}
	read := func(src string, args []any) ([]string, string, error) {
		rows, err := m.query(src, args)
		if err != nil {
			return rows, joinError(err), nil
		}
		return rows, "", nil
	}
	var out []visited
	if d.joined {
		from, args := m.nest(len(m.tables), make([]bool, len(m.tables)), m.on(), m.wheres())
		list, err := m.list()
		if err != nil {
			return nil, err
		}
		rows, failed, err := read("select "+list+from, args)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			values, err := splitRow(row)
			if err != nil {
				return nil, err
			}
			out = append(out, visited{values: values, holds: true})
		}
		if failed != "" {
			out = append(out, visited{err: failed})
		}
		return out, nil
	}
	t := m.tables[0]
	where, args, _, ok := AccessText(t.Columns, t.Indexes, d.plan.Access, false)
	if !ok {
		return nil, errors.New("no text of the access")
	}
	order := termsSQL(t.Columns, d.plan.Key, len(d.plan.Key))
	if len(d.q.GroupBy) > 0 && !d.plan.Computed {
		// The terms of GROUP BY come first, of which the draw turns those that the ORDER BY omits, unless a
		// sort by an aggregate follows, which reads the groups forward.
		rev := len(d.plan.By)
		if backward && !d.ranked {
			rev = d.plan.Explicit
		}
		order = termsSQL(t.Columns, d.plan.By, rev) + ", " + order
	}
	from := " from (select * from " + Quote(d.q.Table.Value) + where + " order by " + order + " limit -1) as a"
	all, failed, err := read("select a.*"+from, args)
	if err != nil || failed != "" {
		return nil, errors.Join(err, errors.New("the rows of the table fail: "+failed))
	}
	// WHERE stops at the first condition that is not true.
	test := "1"
	for _, text := range slices.Backward(m.texts(func(*joinCondition) bool { return true })) {
		test = "case when " + text + " then " + test + " else 0 end"
	}
	holds, failed, err := read("select "+test+from, args)
	if err != nil {
		return nil, err
	}
	for i, row := range all {
		v := visited{}
		if v.values, err = splitRow(row); err != nil {
			return nil, err
		}
		if i == len(holds) {
			v.err = failed
			return append(out, v), nil
		}
		v.holds = holds[i] == "1"
		out = append(out, v)
	}
	return out, nil
}

// modelFailure is an error of s4ql, as [JoinOutcome.Err] has it.
type modelFailure string

func (f modelFailure) Error() string { return string(f) }

// evaluate e on the values of a row, and, for an aggregate, on those of the calls in aggregates.
func (d *CountDistinctModel) evaluate(e stmt.Expression, row []any, aggregates func(e stmt.Expression) any) (any, error) {
	switch e.Kind {
	case stmt.ExprValue:
		return BoundValue(stmt.Term{Value: e.Value}, d.args), nil
	case stmt.ExprParameter:
		return d.args[e.Parameter-1], nil
	case stmt.ExprColumn:
		side, position, err := d.visits.resolve(e.Column)
		if err != nil {
			return nil, err
		}
		for _, t := range d.visits.tables[:side] {
			position += len(t.Columns)
		}
		return row[position], nil
	case stmt.ExprAggregate:
		return aggregates(e), nil
	}
	if d.chooses {
		if v, ok, err := d.choice(e, row, aggregates); ok || err != nil {
			return v, err
		}
	}
	var operands []any
	for _, o := range e.Operands {
		v, err := d.evaluate(o, row, aggregates)
		if err != nil {
			return nil, err
		}
		operands = append(operands, v)
	}
	fail := func(kind string) error {
		return modelFailure(fmt.Sprintf("%v in %v (at offset %v)", kind, e.Kind, e.Span.Start))
	}
	truth := func(b bool) any { return map[bool]int64{true: 1}[b] }
	x := operands[0]
	switch e.Kind {
	case stmt.ExprIsNull:
		return truth((x == nil) == (e.Operator == stmt.OpIsNull)), nil
	case stmt.ExprCall:
		text, isText := x.(string)
		bytes, isBlob := x.([]byte)
		switch {
		case e.Function == stmt.FuncHex && isBlob:
			return fmt.Sprintf("%X", bytes), nil
		case e.Function == stmt.FuncHex && x == nil:
			return "", nil
		case x == nil:
			return nil, nil
		case !isText:
			return nil, fmt.Errorf("%v of %T", e.Function, x)
		case e.Function == stmt.FuncHex:
			return fmt.Sprintf("%X", text), nil
		default:
			return strings.Map(func(c rune) rune {
				if c >= 'A' && c <= 'Z' {
					return c + 'a' - 'A'
				}
				return c
			}, text), nil
		}
	case stmt.ExprNegate:
		switch x := x.(type) {
		case nil:
			return nil, nil
		case int64:
			if x == math.MinInt64 {
				return nil, fail(JoinOverflow)
			}
			return -x, nil
		case float64:
			return -x, nil
		}
		return nil, fmt.Errorf("%v of %T", e.Kind, x)
	}
	y := operands[1]
	if x == nil || y == nil {
		return nil, nil
	}
	if e.Kind == stmt.ExprDivide && (y == any(int64(0)) || y == any(0.0)) {
		return nil, fail(JoinDivision)
	}
	switch e.Kind {
	case stmt.ExprConcat:
		l, ok := x.(string)
		r, ok2 := y.(string)
		if !ok || !ok2 {
			return nil, fmt.Errorf("%T || %T", x, y)
		}
		return l + r, nil
	case stmt.ExprCompare:
		n := compareDistinct(x, y)
		holds := map[stmt.Operator]bool{stmt.OpEqual: n == 0, stmt.OpNotEqual: n != 0, stmt.OpLess: n < 0, stmt.OpLessOrEqual: n <= 0, stmt.OpGreater: n > 0, stmt.OpGreaterOrEqual: n >= 0}
		return truth(holds[e.Operator]), nil
	}
	i, isInt := x.(int64)
	j, isInt2 := y.(int64)
	if isInt && isInt2 {
		n, ok := integerOf(e.Kind, i, j)
		if !ok {
			return nil, fail(JoinOverflow)
		}
		return n, nil
	}
	f, isReal := x.(float64)
	g, isReal2 := y.(float64)
	if isInt {
		f = float64(i)
	}
	if isInt2 {
		g = float64(j)
	}
	if !isInt && !isReal || !isInt2 && !isReal2 {
		return nil, fmt.Errorf("%T %v %T", x, e.Kind, y)
	}
	n := map[stmt.ExpressionKind]float64{stmt.ExprAdd: f + g, stmt.ExprSubtract: f - g, stmt.ExprMultiply: f * g, stmt.ExprDivide: f / g}[e.Kind]
	if math.IsInf(n, 0) || math.IsNaN(n) {
		return nil, fail("s4ql: real result that is not finite")
	}
	return n, nil
}

// choice gives the value of e and true if it chooses among its operands, of which it computes only those that
// it needs, or if it is a call of abs or a cast of an integer to one.
func (d *CountDistinctModel) choice(e stmt.Expression, row []any, aggregates func(e stmt.Expression) any) (any, bool, error) {
	at := func(i int) (any, error) { return d.evaluate(e.Operands[i], row, aggregates) }
	switch {
	case e.Function == stmt.FuncAbs:
		x, err := at(0)
		if n, ok := x.(float64); ok {
			return math.Abs(n), true, nil
		}
		if n, ok := x.(int64); ok && n < 0 {
			if n == math.MinInt64 {
				return nil, true, modelFailure("1/1: integer overflow")
			}
			return -n, true, nil
		}
		return x, true, err
	case e.Function == stmt.FuncCastInteger:
		x, err := at(0)
		if _, ok := x.(int64); err == nil && x != nil && !ok {
			err = fmt.Errorf("a cast of the %T %v", x, x)
		}
		return x, true, err
	case !e.Chooses():
		return nil, false, nil
	case e.Function == stmt.FuncCoalesce, e.Function == stmt.FuncIfnull:
		for i := range e.Operands {
			if x, err := at(i); x != nil || err != nil {
				return x, true, err
			}
		}
		return nil, true, nil
	case e.Function == stmt.FuncNullif:
		x, err := at(0)
		if err != nil {
			return nil, true, err
		}
		y, err := at(1)
		if x != nil && y != nil && compareDistinct(x, y) == 0 {
			x = nil
		}
		return x, true, err
	case e.Kind == stmt.ExprCall && e.Function != stmt.FuncIif:
		return nil, true, fmt.Errorf("the function %v", e.Function)
	}
	first := 0
	var base any
	if e.Kind == stmt.ExprMatch {
		var err error
		if base, err = at(0); err != nil {
			return nil, true, err
		}
		first = 1
	}
	for i := first; i+1 < len(e.Operands); i += 2 {
		x, err := at(i)
		if err != nil {
			return nil, true, err
		}
		holds := x != nil && x != any(int64(0))
		if e.Kind == stmt.ExprMatch {
			holds = x != nil && base != nil && compareDistinct(base, x) == 0
		}
		if holds {
			x, err = at(i + 1)
			return x, true, err
		}
	}
	if (len(e.Operands)-first)%2 == 0 {
		return nil, true, nil
	}
	x, err := at(len(e.Operands) - 1)
	return x, true, err
}

// stands gives the row that stands for the group: the first one, or the last on which the min or max that
// decides changed, as its first value does and each NULL before that.
func (d *CountDistinctModel) stands(g *countDistinctGroup) ([]any, error) {
	stands := g.rows[0]
	if !d.extremum.Present() {
		return stands, nil
	}
	var best any
	for _, row := range g.rows {
		v, err := d.evaluate(d.extremum.Operands[0], row, nil)
		if err != nil {
			return nil, err
		}
		n := 0
		if best != nil && v != nil {
			if n = compareDistinct(v, best); d.extremum.Aggregate == stmt.AggMax {
				n = -n
			}
		}
		if best == nil || n < 0 {
			best, stands = v, row
		}
	}
	return stands, nil
}

// extremumOf the select q: the last of its different calls of min and max, in the order in which SQLite
// looks at them, which takes HAVING last.
func extremumOf(q *stmt.Select) stmt.Expression {
	list := *q
	list.Having = nil
	having := &stmt.Select{Having: q.Having}
	extremum := func(a stmt.Aggregate) bool { return a == stmt.AggMin || a == stmt.AggMax }
	var calls []stmt.Expression
	for _, e := range append(aggregatesOf(&list, extremum), aggregatesOf(having, extremum)...) {
		if !slices.ContainsFunc(calls, e.Same) {
			calls = append(calls, e)
		}
	}
	if calls == nil {
		return stmt.Expression{}
	}
	return calls[len(calls)-1]
}

// integerOf gives x op y, or false if it does not fit an int64. y is not 0 for a division.
func integerOf(op stmt.ExpressionKind, x, y int64) (int64, bool) {
	switch op {
	case stmt.ExprAdd:
		n := x + y
		return n, (n > x) == (y > 0)
	case stmt.ExprSubtract:
		n := x - y
		return n, (n < x) == (y > 0)
	case stmt.ExprMultiply:
		if x == 0 || y == 0 {
			return 0, true
		}
		n := x * y
		return n, n/y == x && (x != math.MinInt64 || y != -1)
	}
	return x / y, x != math.MinInt64 || y != -1
}

// countDistinctGroup is a group as the statement reads it.
type countDistinctGroup struct {
	keys []any
	rows [][]any
	// arguments are the values of each aggregate of the statement, in the order of the text, for each row.
	arguments [][]any
}

// aggregate gives the value of the aggregate at i of the statement for the group.
func (g *countDistinctGroup) aggregate(e stmt.Expression, i int) (any, error) {
	if e.Aggregate == stmt.AggCountStar {
		return int64(len(g.rows)), nil
	}
	var values []any
	for _, v := range g.arguments[i] {
		if v == nil {
			continue
		}
		if e.Aggregate == stmt.AggCountDistinct && slices.ContainsFunc(values, func(other any) bool { return compareDistinct(v, other) == 0 }) {
			continue
		}
		values = append(values, v)
	}
	switch e.Aggregate {
	case stmt.AggCount, stmt.AggCountDistinct:
		return int64(len(values)), nil
	}
	if len(values) == 0 {
		if e.Aggregate == stmt.AggTotal {
			return 0.0, nil
		}
		return nil, nil
	}
	switch e.Aggregate {
	case stmt.AggMin:
		return slices.MinFunc(values, compareDistinct), nil
	case stmt.AggMax:
		return slices.MaxFunc(values, compareDistinct), nil
	}
	// Some order of the values reaches the sum of those above 0, and another that of those below.
	above, below := new(big.Int), new(big.Int)
	for _, v := range values {
		n, ok := v.(int64)
		if !ok {
			return nil, fmt.Errorf("%v of %T", e.Aggregate, v)
		}
		if n > 0 {
			above.Add(above, big.NewInt(n))
		} else {
			below.Add(below, big.NewInt(n))
		}
	}
	if !above.IsInt64() || !below.IsInt64() {
		return nil, modelFailure("1/1: integer overflow")
	}
	sum := above.Int64() + below.Int64()
	switch e.Aggregate {
	case stmt.AggAvg:
		return float64(sum) / float64(len(values)), nil
	case stmt.AggTotal:
		return float64(sum), nil
	}
	return sum, nil
}

// countDistinctOutcome is what the statement gives by the model.
type countDistinctOutcome struct {
	rows [][]any
	err  string
	// groups that the statement read to their ends, whether HAVING took them or not, and sorted the
	// number of rows that it sorted by the terms of GROUP BY.
	groups []*countDistinctGroup
	sorted int
	// kept is the number of groups that HAVING took.
	kept int
	// unread is set where a constant of HAVING lets the statement end before it reads a row.
	unread bool
}

// outcome of the statement, where the engine drew backward.
func (d *CountDistinctModel) outcome(backward bool) (countDistinctOutcome, error) {
	var o countDistinctOutcome
	if d.visits.Failed != "" {
		o.err = d.visits.Failed
		return o, nil
	}
	if d.limit == 0 {
		return o, nil
	}
	visits, err := d.rows(backward)
	if err != nil {
		return o, err
	}
	// failed ends the statement with an error of s4ql, which comes before every row where they are sorted.
	failed := func(err error) (countDistinctOutcome, error) {
		if d.ranked {
			o.rows = nil
		}
		if f, ok := err.(modelFailure); ok {
			o.err = string(f)
			return o, nil
		}
		return o, err
	}
	calls := aggregatesOf(d.q, func(stmt.Aggregate) bool { return true })
	grouped := len(d.q.GroupBy) > 0
	var early, late []stmt.Expression
	for _, h := range d.q.Having {
		switch {
		case h.HasAggregate() || !grouped:
			late = append(late, h)
		case h.HasColumn():
			early = append(early, h)
		default:
			// It is computed once, before any row is read.
			v, err := d.evaluate(h, nil, nil)
			if err != nil {
				return failed(err)
			}
			if v != any(int64(1)) {
				o.unread = true
				return o, nil
			}
		}
	}
	keysOf := func(row []any) ([]any, error) {
		var keys []any
		for _, g := range d.q.GroupBy {
			v, err := d.evaluate(g, row, nil)
			if err != nil {
				return nil, err
			}
			keys = append(keys, v)
		}
		return keys, nil
	}
	// passes reports whether every condition is true.
	passes := func(conditions []stmt.Expression, row []any, aggregates func(e stmt.Expression) any) (bool, error) {
		for _, h := range conditions {
			if v, err := d.evaluate(h, row, aggregates); err != nil || v == nil || v == any(int64(0)) {
				return false, err
			}
		}
		return true, nil
	}
	var ranks [][]any
	// finish a group, and report whether the statement goes on.
	finish := func(g *countDistinctGroup) (bool, error) {
		o.groups = append(o.groups, g)
		values := make([]any, len(calls))
		for i, c := range calls {
			if values[i], err = g.aggregate(c, i); err != nil {
				return false, err
			}
		}
		aggregates := func(e stmt.Expression) any {
			return values[slices.IndexFunc(calls, func(c stmt.Expression) bool { return c.Span == e.Span })]
		}
		var first []any
		if len(g.rows) > 0 {
			first = g.rows[0]
		}
		if ok, err := passes(late, first, aggregates); err != nil || !ok {
			return true, err
		}
		if len(d.carried) > 0 {
			stands, err := d.stands(g)
			if err != nil {
				return false, err
			}
			for _, e := range d.carried {
				if _, err := d.evaluate(e, stands, nil); err != nil {
					return false, err
				}
			}
		}
		o.kept++
		rank, out := make([]any, len(d.by)), make([]any, len(d.q.Results))
		order := func() error {
			for i, t := range d.by {
				if t.group >= 0 {
					rank[i] = g.keys[t.group]
				} else if rank[i], err = d.evaluate(t.expression, first, aggregates); err != nil {
					return err
				}
			}
			return nil
		}
		// results computes those that a term of ORDER BY gives too, or the others.
		results := func(repeated bool) error {
			for i, r := range d.q.Results {
				e := r.Value.Expression
				if repeated != slices.ContainsFunc(d.by, func(t countDistinctTerm) bool { return t.group < 0 && t.result == i+1 }) {
					continue
				}
				switch {
				case r.Column.Raw != "":
					out[i] = g.keys[d.keyOf(stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column})]
				case !e.Present():
					out[i] = BoundValue(r.Value, d.args)
				case d.keyOf(e) >= 0:
					out[i] = g.keys[d.keyOf(e)]
				default:
					if out[i], err = d.evaluate(e, first, aggregates); err != nil {
						if d.ranked && d.limit > 0 {
							return errors.New("a result that fails for a group that the LIMIT may leave out")
						}
						return err
					}
				}
			}
			return nil
		}
		// The terms of a sort come after the results that they do not repeat, and under a LIMIT first.
		steps := []func() error{func() error { return results(false) }}
		if d.ranked {
			steps = slices.Insert(steps, map[bool]int{false: 1}[d.limit > 0], order)
		}
		for _, step := range append(steps, func() error { return results(true) }) {
			if err := step(); err != nil {
				return false, err
			}
		}
		o.rows, ranks = append(o.rows, out), append(ranks, rank)
		return d.ranked || d.limit < 0 || int64(len(o.rows)) < d.limit, nil
	}
	take := func(g *countDistinctGroup, row []any) error {
		g.rows = append(g.rows, row)
		for i, c := range calls {
			if c.Aggregate == stmt.AggCountStar || slices.ContainsFunc(calls[:i], c.Equal) {
				continue
			}
			v, err := d.evaluate(c.Operands[0], row, nil)
			if err != nil {
				return err
			}
			// The aggregate can stand in the statement several times, and is computed once.
			for j, other := range calls {
				if other.Equal(c) {
					g.arguments[j] = append(g.arguments[j], v)
				}
			}
		}
		return nil
	}
	open := func(keys []any) *countDistinctGroup {
		return &countDistinctGroup{keys: keys, arguments: make([][]any, len(calls))}
	}
	same := func(a, b []any) bool { return slices.CompareFunc(a, b, compareDistinct) == 0 }
	if grouped && (d.joined || d.plan.Computed) {
		// A spool sorts the rows by the terms of GROUP BY first, forward where a sort by an aggregate follows.
		type keyed struct{ keys, row []any }
		var rows []keyed
		for _, v := range visits {
			if v.err != "" {
				return failed(modelFailure(v.err))
			}
			if !v.holds {
				continue
			}
			if ok, err := passes(early, v.values, nil); err != nil {
				return failed(err)
			} else if !ok {
				continue
			}
			keys, err := keysOf(v.values)
			if err != nil {
				return failed(err)
			}
			rows = append(rows, keyed{keys, v.values})
		}
		o.sorted = len(rows)
		slices.SortStableFunc(rows, func(a, b keyed) int {
			for i, t := range d.by {
				if t.group < 0 {
					continue
				}
				if n := compareDistinct(a.keys[t.group], b.keys[t.group]); n != 0 {
					if t.descending != (i >= d.explicit && backward && !d.ranked) {
						return -n
					}
					return n
				}
			}
			return 0
		})
		early, visits = nil, nil
		for _, r := range rows {
			visits = append(visits, visited{values: r.row, holds: true})
		}
	}
	var g *countDistinctGroup
	if !grouped {
		g = open(nil)
	}
	for _, v := range visits {
		if grouped {
			keys, err := keysOf(v.values)
			if err != nil {
				return failed(err)
			}
			if g != nil && !same(g.keys, keys) {
				if more, err := finish(g); err != nil {
					return failed(err)
				} else if !more {
					return o, nil
				}
				g = nil
			}
			if v.err != "" {
				break
			}
			if !v.holds {
				continue
			}
		}
		if v.err != "" {
			break
		}
		if !v.holds {
			continue
		}
		if ok, err := passes(early, v.values, nil); err != nil {
			return failed(err)
		} else if !ok {
			continue
		}
		if g == nil {
			keys, _ := keysOf(v.values)
			g = open(keys)
		}
		if err := take(g, v.values); err != nil {
			return failed(err)
		}
	}
	if n := len(visits); n > 0 && visits[n-1].err != "" {
		return failed(modelFailure(visits[n-1].err))
	}
	if g != nil {
		if _, err := finish(g); err != nil {
			return failed(err)
		}
	}
	if d.ranked {
		at := make([]int, len(o.rows))
		for i := range at {
			at[i] = i
		}
		slices.SortStableFunc(at, func(a, b int) int {
			for i, t := range d.by {
				if n := compareDistinct(ranks[a][i], ranks[b][i]); n != 0 {
					if t.descending != (i >= d.explicit && backward) {
						return -n
					}
					return n
				}
			}
			return 0
		})
		var rows [][]any
		for _, i := range at {
			rows = append(rows, o.rows[i])
		}
		if o.rows = rows; d.limit >= 0 {
			o.rows = rows[:min(len(rows), int(d.limit))]
		}
	}
	return o, nil
}

// held is the most values that the statement holds at once: those of all count(distinct x) of one group.
// The same count(distinct x) twice is one.
func (d *CountDistinctModel) held(o countDistinctOutcome) int {
	calls := aggregatesOf(d.q, func(stmt.Aggregate) bool { return true })
	most := 0
	for _, g := range o.groups {
		n := 0
		for i, c := range calls {
			if c.Aggregate == stmt.AggCountDistinct && !slices.ContainsFunc(calls[:i], c.Equal) {
				v, _ := g.aggregate(c, i)
				n += int(v.(int64))
			}
		}
		most = max(most, n)
	}
	return most
}

// Early reports whether the statement fails before it reads a row of its tables: as soon as it is called,
// where another error comes with the rows.
func (d *CountDistinctModel) Early() bool { return d.visits.Failed != "" }

// Failure is the refusal or the error with which the statement ends where the engine drew backward, or "".
func (d *CountDistinctModel) Failure(backward bool) (string, error) {
	if r := d.Refusal(); r != "" {
		return r, nil
	}
	o, err := d.outcome(backward)
	return o.err, err
}

// modelText writes the values of a row so that two are the same only if they are of one type and value,
// with the sign of a zero.
func modelText(row []any) string {
	var texts []string
	for _, v := range row {
		switch v := v.(type) {
		case nil:
			texts = append(texts, "null")
		case float64:
			texts = append(texts, "real "+strconv.FormatFloat(v, 'g', -1, 64))
		case string:
			texts = append(texts, strconv.Quote(v))
		default:
			texts = append(texts, fmt.Sprint(v))
		}
	}
	return strings.Join(texts, ",")
}

// Judge compares the outcome got of the engine and its event with the model, as [JoinModel.Judge]
// does, and counts what the statement reached.
func (d *CountDistinctModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	if want := d.Refusal(); want != "" || got.Refused != "" {
		switch {
		case want == "" || !refusedWith(got.Refused, want):
			return fmt.Sprintf("the engine refuses the count(distinct x) with %q, and the rules with %q", got.Refused, want), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the count(distinct x) after the rows %v", got.Rows), nil
		}
		kind, _, _ := strings.Cut(want, " on ")
		count("refused by the rules: " + kind)
		return "", nil
	}
	drawn := got.Event["statement.direction"] == "backward"
	o, err := d.outcome(drawn)
	if err != nil {
		return "", err
	}
	var want, given []string
	for _, row := range o.rows {
		want = append(want, modelText(row))
	}
	for _, row := range got.Rows {
		values, err := splitRow(row)
		if err != nil {
			return "", err
		}
		given = append(given, modelText(values))
	}
	failure := o.err
	if got.First && len(want) > 0 {
		want, failure = want[:1], ""
	}
	if got.Err != failure || !slices.Equal(given, want) {
		return fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and the model the error %q and the rows %v", d.difference(given, want, got.Err, failure), got.Err, given, failure, want), nil
	}
	if d.visits.Failed != "" {
		what, _, _ := strings.Cut(d.visits.Failed, " in ")
		what, _, _ = strings.Cut(what, " (at ")
		count("error before any row: " + what)
		return "", nil
	}
	if failure := d.judgeEvent(got, o); failure != "" {
		return failure, nil
	}
	if got.First {
		count("first row of a count(distinct x)")
		return "", nil
	}
	d.kinds(o, count)
	return "", nil
}

// over names what the statement reads.
func (d *CountDistinctModel) over() string {
	how := "a table"
	switch {
	case len(d.q.Joins) > 1:
		how = "several joins"
	case d.joined:
		how = map[bool]string{true: "a left join", false: "an inner join"}[d.q.Joins[0].Left]
	}
	if len(d.q.GroupBy) > 0 {
		how = "groups of " + how
	}
	return how
}

func (d *CountDistinctModel) difference(got, want []string, gotErr, wantErr string) string {
	how := "count(distinct x) over " + d.over()
	lacks, has := without(want, got), without(got, want)
	switch {
	case gotErr != wantErr:
		return how + " with another error"
	case wantErr != "":
		return how + " with other rows before its error"
	case len(lacks) == 0 && len(has) == 0:
		return how + " with its rows in another order"
	case len(lacks) == len(has):
		if n := d.higher(lacks, has); n != "" {
			return how + " with " + n
		}
		return how + " with other rows"
	case len(lacks) > 0 && len(has) > 0:
		return how + " with other rows"
	case len(lacks) > 0:
		return how + " without some rows"
	}
	return how + " with rows too many"
}

// higher says whether the counts of the rows has are the higher ones or the lower ones, where the rows
// are those of lacks, but for the columns that are a count(distinct x) alone. It is "" otherwise.
func (d *CountDistinctModel) higher(lacks, has []string) string {
	up, down := false, false
	for i := range lacks {
		a, _ := splitRow(lacks[i])
		b, _ := splitRow(has[i])
		for j := range min(len(a), len(b), len(d.q.Results)) {
			n := cmp.Compare(modelText(a[j:j+1]), modelText(b[j:j+1]))
			if n == 0 {
				continue
			}
			if e := d.q.Results[j].Value.Expression; e.Kind != stmt.ExprAggregate || e.Aggregate != stmt.AggCountDistinct {
				return ""
			}
			if compareDistinct(a[j], b[j]) < 0 {
				up = true
			} else {
				down = true
			}
		}
	}
	switch {
	case up && !down:
		return "a higher count"
	case down && !up:
		return "a lower count"
	}
	return ""
}

// Event gives what the event of the statement has of its access to the table, and of the order and the
// direction of its groups, or nothing where the model does not know them.
func (d *CountDistinctModel) Event() map[string]string {
	m := d.visits
	want := map[string]string{}
	if !m.Unsure && d.limit != 0 {
		access := m.Outer
		if !d.joined {
			access = d.plan.Access
			if len(d.q.GroupBy) > 0 && !d.plan.Computed {
				want["statement.order"] = map[bool]string{true: "delivered", false: "sorted"}[access.Delivered]
			}
		}
		want["statement.access"], want["statement.index"] = access.kind(), ""
		if access.kind() == "index" {
			want["statement.index"] = access.Index
		}
		if len(d.q.GroupBy) > 0 && len(d.by) > d.explicit {
			want["statement.direction"] = "forward or backward"
		}
	}
	return want
}

// judgeEvent compares the event with the model: what [CountDistinctModel.Event] gives, and the rows of
// the spools, which are the values that the statement held, the rows that it sorted by their groups, and
// the groups that it sorted.
func (d *CountDistinctModel) judgeEvent(got JoinOutcome, o countDistinctOutcome) string {
	if got.Event == nil {
		return ""
	}
	want := d.Event()
	other := slices.ContainsFunc(d.q.Subqueries, func(s stmt.Select) bool { return CountsDistinct(&s) })
	if o.unread && !other && !got.First {
		// It holds nothing, and opens at the most what would sort its groups.
		want["statement.spool_rows"] = ""
		if d.ranked {
			want["statement.spool_rows"] = "0"
		}
	} else if got.Err == "" && !got.First && !other && d.limit != 0 {
		n := d.held(o) + o.sorted
		if d.ranked {
			n += len(o.rows)
		}
		want["statement.spool_rows"] = fmt.Sprint(n)
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if either := want[k] == "forward or backward" && (got.Event[k] == "forward" || got.Event[k] == "backward"); !either && got.Event[k] != want[k] {
			return fmt.Sprintf("the event of the count(distinct x) has %v %q, and the model %q", k, got.Event[k], want[k])
		}
	}
	return ""
}

// kinds counts what the statement reached.
func (d *CountDistinctModel) kinds(o countDistinctOutcome, count func(string)) {
	over := "count(distinct x) over " + d.over()
	count(over)
	if o.err != "" {
		failure, _, _ := strings.Cut(o.err, " in ")
		count("count(distinct x) that fails: " + failure)
		if len(o.rows) > 0 {
			count("rows before the error of a count(distinct x)")
		}
		return
	}
	if d.limit == 0 {
		count("LIMIT 0")
		return
	}
	if d.limit > 0 {
		count("groups with LIMIT")
	}
	for _, s := range d.q.Subqueries {
		if CountsDistinct(&s) {
			count("count(distinct x) in a scalar subquery")
		}
	}
	if d.ranked {
		count("groups in the order of an aggregate")
	}
	if len(d.q.GroupBy) > 0 && !d.joined && !d.plan.Computed {
		count("groups in " + map[bool]string{true: "delivered", false: "sorted"}[d.plan.Access.Delivered] + " order")
	}
	if slices.ContainsFunc(d.q.Having, func(h stmt.Expression) bool {
		return CountsDistinct(&stmt.Select{Having: []stmt.Expression{h}})
	}) {
		count("count(distinct x) in HAVING")
	}
	calls := aggregatesOf(d.q, func(stmt.Aggregate) bool { return true })
	seen := map[string]bool{}
	first := func(kind string) {
		if !seen[kind] {
			seen[kind] = true
			count(kind)
		}
	}
	has := func(values []any, v any) bool {
		return slices.ContainsFunc(values, func(other any) bool { return v != nil && compareDistinct(v, other) == 0 })
	}
	counted, dropped := 0, false
	for i, c := range calls {
		if c.Aggregate != stmt.AggCountDistinct || slices.ContainsFunc(calls[:i], c.Equal) {
			continue
		}
		counted++
		for n, g := range o.groups {
			values := g.arguments[i]
			different := 0
			for k, v := range values {
				if v == nil {
					first("NULL that does not count")
					continue
				}
				if !has(values[:k], v) {
					different++
					if n > 0 && has(o.groups[n-1].arguments[i], v) {
						first("value of the group before")
					}
					for j, other := range calls {
						if j < i && other.Aggregate == stmt.AggCountDistinct && has(g.arguments[j], v) {
							first("value of another count(distinct x)")
						}
					}
					continue
				}
				dropped = true
				first(over + ": duplicate dropped")
				if compareDistinct(v, values[k-1]) != 0 {
					first("duplicate apart from its like")
				}
				if modelText([]any{v}) != modelText([]any{values[slices.IndexFunc(values, func(other any) bool { return other != nil && compareDistinct(v, other) == 0 })]}) {
					first("duplicate with a zero of the other sign")
				}
				if different > 5 {
					first("duplicate after more than five values")
				}
			}
			if n > 0 && different != 0 {
				if v, _ := o.groups[0].aggregate(c, i); v != any(int64(different)) {
					first("groups with different counts")
				}
			}
		}
	}
	if counted > 1 {
		count("several count(distinct x)")
	}
	if dropped && len(calls) > counted {
		count("count(distinct x) of duplicates beside another aggregate")
	}
}
