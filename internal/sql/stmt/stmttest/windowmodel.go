package stmttest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// WindowModel is a select with a window function by s4ql's rules. SQLite gives the rows of the tables that
// WHERE leaves, in the order in which s4ql visits them and with the errors of s4ql. The model numbers and
// counts them here, orders them, and computes the select list, so it shares nothing with the window
// functions of SQLite or with those of the engine. The groups of a statement with GROUP BY are those of a
// [CountDistinctModel], which the model counts.
type WindowModel struct {
	q      *stmt.Select
	args   []any
	visits *JoinModel
	// compute computes the expressions over a row, or is that of the groups with GROUP BY.
	compute *CountDistinctModel
	// before is the statement that gives the groups with the aggregates of the list and without its LIMIT,
	// or nil without GROUP BY.
	before *CountDistinctModel
	// windows are the row_numbers of the list, each window once.
	windows []stmt.Expression
	by      []windowTerm
	// total is whether the ORDER BY leaves no two rows tied.
	total   bool
	refusal string
	// missing are the columns of the keys that the window at the offset refusedAt lacks, if it is refused,
	// each after the name of its table, and beside what the message says of other unique columns, where text writes
	// a column as in missing.
	missing [][2]string
	beside  func(text func(side, position int) string) string
	// needs are the names of the unique indexes that tell the rows apart in a window or under the LIMIT, as
	// [JoinModel.Needs].
	needs     string
	refusedAt int
	limit     int64 // -1 for none
	// from is the text after FROM of the rows that the windows see where they are those of a body, with its
	// arguments, and ends the error that comes after them, or "".
	from     string
	fromArgs []any
	ends     string
	// carried are the values that each row or group computes before the windows see it, and chooses is
	// [CountDistinctModel.chooses].
	carried []stmt.Expression
	chooses bool
}

// windowTerm is a term of an order: the result column of the number result, from 1, or the expression.
type windowTerm struct {
	result     int
	expression stmt.Expression
	descending bool
	// position is whether the text has the position of the result column.
	position bool
}

// refusalNames reports whether the refusal got names the column of each key that the window lacks, in
// their order and as a statement can write it, and stands at the window.
func (w *WindowModel) refusalNames(got string) bool {
	var bare, qualified []string
	for _, m := range w.missing {
		bare = append(bare, nameInAdvice(m[1]))
		qualified = append(qualified, nameInAdvice(m[0])+"."+nameInAdvice(m[1]))
	}
	is := func(columns []string, table bool) bool {
		beside := w.beside(func(side, position int) string {
			name := nameInAdvice(w.visits.tables[side].Columns[position].Name)
			if table {
				name = nameInAdvice(w.visits.names[side]) + "." + name
			}
			return name
		})
		return asciiFold(got) == asciiFold(fmt.Sprintf("%vadd %v to the ORDER BY of its window%v (at offset %v)", refusedWindow, strings.Join(columns, ", "), beside, w.refusedAt))
	}
	// A select of one table can leave its columns unqualified.
	return is(qualified, true) || len(w.visits.tables) == 1 && is(bare, false)
}

// ZerosError is the error of [PlanWindow] for a select whose GROUP BY computes a real that no min or max
// decides. The sign of a zero is then that of the first row that the access reads, in SQLite too.
type ZerosError struct {
	// Results are the places in the select list, from 0, of the columns that hold such a term.
	Results []int
}

func (ZerosError) Error() string { return "a term of GROUP BY whose zeros can have two signs" }

// HasWindow reports whether the select q has a window function.
func HasWindow(q *stmt.Select) bool {
	return slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprWindow })
}

// listedOut gives the select q of the tables with its terms resolved, as [Named] says, and with the columns of
// each * in its place.
func listedOut(q *stmt.Select, tables []JoinTable) *stmt.Select {
	q = Named(q, ColumnsOf(tables)...)
	if !slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Star }) {
		return q
	}
	listed := *q
	listed.Results, listed.OrderBy = nil, slices.Clone(q.OrderBy)
	// places are the new numbers of the result columns.
	places := map[int]int{}
	for i, r := range q.Results {
		if !r.Star {
			listed.Results = append(listed.Results, r)
			places[i+1] = len(listed.Results)
			continue
		}
		for side, t := range tables {
			ref := refs(q)[side]
			if r.StarTable.Raw != "" && r.StarTable.Fold() != ref.Fold() {
				continue
			}
			for _, c := range t.Columns {
				// The text has no offset for it.
				listed.Results = append(listed.Results, stmt.ResultColumn{Column: stmt.Name{Raw: Quote(c.Name), Value: c.Name, Qualifier: ref.Value, Offset: -1}})
			}
		}
	}
	for i, o := range listed.OrderBy {
		listed.OrderBy[i].Result = places[o.Result]
	}
	return &listed
}

// PlanWindow models the select q of the tables, in the order of the text, as [PlanJoin] models a join. An
// error is a statement that it does not model, or one of query.
func PlanWindow(q *stmt.Select, args []any, tables []JoinTable, forced *Access, query JoinQuery) (*WindowModel, error) {
	return (&WindowModel{q: q, args: args, limit: -1}).plan(tables, forced, query)
}

// plan the select of w, as [PlanWindow] says.
func (w *WindowModel) plan(tables []JoinTable, forced *Access, query JoinQuery) (*WindowModel, error) {
	q, args := w.q, w.args
	switch {
	case slices.ContainsFunc(tables, func(t JoinTable) bool { return t.Columns == nil }):
		return nil, errors.New("a table that SQLite does not have")
	case !HasWindow(q):
		return nil, errors.New("a select without a window function")
	}
	q = listedOut(q, tables)
	w.q = q
	if q.Limited() {
		n, ok := BoundValue(q.Limit, args).(int64)
		if !ok {
			return nil, errors.New("a LIMIT that is no integer")
		}
		w.limit = n
	}
	if len(q.GroupBy) > 0 {
		return w, w.planGroups(tables, forced, query)
	}
	plain := *q
	plain.Results, plain.Columns, plain.OrderBy, plain.Limit = nil, nil, nil, stmt.Term{}
	if q.OrderBy != nil {
		// The ORDER BY chooses no access, so the forced one holds with it, as [JoinModel.access] says of a GROUP BY that is not nil.
		plain.GroupBy = []stmt.Expression{}
	}
	m := newJoinModel(&plain, tables)
	m.args, m.query, m.forced = args, query, forced != nil && forced.Full
	if w.limit == 0 {
		m.limit = 0
	}
	w.visits, w.compute = m, &CountDistinctModel{q: &stmt.Select{Table: q.Table, Joins: q.Joins}, args: args, visits: m, chooses: w.chooses}
	if err := errors.Join(m.holds(), w.holds()); err != nil {
		return nil, err
	}
	if err := errors.Join(w.order(), m.conditions()); err != nil {
		return nil, err
	}
	if m.later() == nil {
		if err := m.lookup(); err != nil {
			return nil, err
		}
	}
	if w.refuse(); w.refusal != "" {
		return w, nil
	}
	if err := m.compute(); err != nil || m.Failed != "" {
		return w, err
	}
	return w, m.access(forced)
}

// planWindowOver models the select q, without GROUP BY, over the rows of the text from, whose columns are those
// of the one table. The first one numbers them.
func planWindowOver(q *stmt.Select, args []any, tables []JoinTable, from string, fromArgs []any, query JoinQuery) (*WindowModel, error) {
	w := &WindowModel{q: q, args: args, limit: -1, from: from, fromArgs: fromArgs, chooses: true}
	if q.Limited() {
		w.limit = BoundValue(q.Limit, args).(int64)
	}
	m := newJoinModel(&stmt.Select{Table: q.Table}, tables)
	m.args, m.query = args, query
	w.visits, w.compute = m, &CountDistinctModel{q: &stmt.Select{Table: q.Table}, args: args, visits: m, chooses: true}
	return w, errors.Join(w.holds(), w.order())
}

// planGroups models the statement over groups.
func (w *WindowModel) planGroups(tables []JoinTable, forced *Access, query JoinQuery) error {
	computes := func(g stmt.Expression) bool { return g.Kind != stmt.ExprColumn && computesReal(g, tables) }
	undecided := func(g stmt.Expression) bool {
		return computes(g) && !extremumDecides(w.q, g, newJoinModel(w.q, tables))
	}
	if slices.ContainsFunc(w.q.GroupBy, undecided) {
		var zeros ZerosError
		var holds func(e stmt.Expression) bool
		holds = func(e stmt.Expression) bool {
			return slices.ContainsFunc(w.q.GroupBy, func(g stmt.Expression) bool { return e.Equal(g) && undecided(g) }) || slices.ContainsFunc(e.Operands, holds)
		}
		for i, r := range w.q.Results {
			if holds(r.Value.Expression) {
				zeros.Results = append(zeros.Results, i)
			}
		}
		return zeros
	}
	if slices.ContainsFunc(w.q.GroupBy, computes) {
		return errors.New("a term of GROUP BY that computes a real")
	}
	after, before := *w.q, *w.q
	after.Results, before.Results, before.OrderBy, before.Limit = nil, nil, nil, stmt.Term{}
	for _, r := range w.q.Results {
		if e := r.Value.Expression; e.Kind == stmt.ExprWindow {
			if e.Window.Function != stmt.WindowCount {
				return errors.New("a row_number over groups")
			}
			r.Value = stmt.Term{Value: stmt.Null{}}
		}
		after.Results = append(after.Results, r)
	}
	count := stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: stmt.AggCountStar, Span: stmt.Span{Start: -1}}
	for _, call := range append(aggregatesOf(&after, func(stmt.Aggregate) bool { return true }), count) {
		before.Results = append(before.Results, stmt.ResultColumn{Value: stmt.Term{Expression: call}})
	}
	var err error
	if w.compute, err = planChoices(&after, w.args, tables, forced, query, w.chooses); err != nil {
		return err
	}
	w.visits, w.refusal = w.compute.visits, w.compute.Refusal()
	for _, t := range w.compute.by[:w.compute.explicit] {
		// A term over the aggregates sorts the groups, and is computed after all are counted.
		o := stmt.OrderColumn{Group: t.group + 1, Expression: count, Descending: t.descending}
		if t.group >= 0 {
			o.Expression = stmt.Expression{}
		}
		before.OrderBy = append(before.OrderBy, o)
	}
	if w.before, err = planChoices(&before, w.args, tables, forced, query, w.chooses); err != nil {
		return err
	}
	w.before.carried, w.before.extremum = w.carried, extremumOf(w.q)
	// It reads the groups as the statement does, whose LIMIT can choose another access.
	w.before.plan = w.compute.plan
	for i := range w.before.by {
		w.before.by[i].descending = w.compute.by[i].descending
	}
	return nil
}

// extremumDecides reports whether the last min or max of the select q decides the term g of its GROUP BY in a
// group, whatever the access: every column of g is of the table whose only key column the extremum is of,
// so that one row has it, or is the column of the extremum, whose equal values are the same value unless
// they are reals.
func extremumDecides(q *stmt.Select, g stmt.Expression, m *JoinModel) bool {
	if !q.GroupExtremum.Present() || q.GroupExtremum.Operands[0].Kind != stmt.ExprColumn {
		return false
	}
	of, position, err := m.resolve(q.GroupExtremum.Operands[0].Column)
	if err != nil {
		return false
	}
	alone, exact := slices.Equal(KeyOf(m.tables[of].Columns), []int{position}), m.tables[of].Columns[position].Type != "REAL"
	var same func(e stmt.Expression) bool
	same = func(e stmt.Expression) bool {
		if e.Kind == stmt.ExprColumn {
			side, at, err := m.resolve(e.Column)
			return err == nil && side == of && (alone || exact && at == position)
		}
		return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !same(o) })
	}
	return same(g)
}

// computesReal reports whether e can compute a real: it has a literal, a parameter, or a column of the
// tables that is one, or that has the name of one, or a julianday.
func computesReal(e stmt.Expression, tables []JoinTable) bool {
	_, isReal := e.Value.(stmt.Real)
	return isReal || e.Kind == stmt.ExprParameter || e.Function == stmt.FuncJulianday ||
		e.Kind == stmt.ExprColumn && slices.ContainsFunc(tables, func(t JoinTable) bool {
			return slices.ContainsFunc(t.Columns, func(c TableColumn) bool {
				return c.Type == "REAL" && strings.EqualFold(c.Name, e.Column.Value)
			})
		}) ||
		slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return computesReal(o, tables) })
}

// holds gives an error for a result column that the model does not compute, and collects the windows.
func (w *WindowModel) holds() error {
	var failed error
	expressions := &stmt.Select{}
	for _, r := range w.q.Results {
		e := r.Value.Expression
		switch {
		case r.Value.Subquery > 0:
			failed = errors.Join(failed, errors.New("a subquery in the select list"))
		case e.Kind == stmt.ExprWindow && e.Window.Function == stmt.WindowRowNumber && !slices.ContainsFunc(w.windows, e.Equal):
			w.windows = append(w.windows, e)
			expressions.GroupBy = append(expressions.GroupBy, e.Operands...)
		case r.Column.Raw != "":
			expressions.GroupBy = append(expressions.GroupBy, stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column})
		case e.Present() && e.Kind != stmt.ExprWindow:
			expressions.GroupBy = append(expressions.GroupBy, e)
		}
	}
	return errors.Join(failed, (&CountDistinctModel{q: expressions, visits: w.visits, chooses: w.chooses}).holds())
}

// column of the tables that the expression e is, or -1 for another expression.
func (w *WindowModel) column(e stmt.Expression) int {
	if e.Kind != stmt.ExprColumn {
		return -1
	}
	side, position, err := w.visits.resolve(e.Column)
	if err != nil {
		return -1
	}
	return w.at(side, position)
}

// at gives the place of a column of the table at side in a row.
func (w *WindowModel) at(side, position int) int {
	for _, t := range w.visits.tables[:side] {
		position += len(t.Columns)
	}
	return position
}

// keyed reports whether the expressions tell the rows of each table apart, and gives the unique indexes that they need
// for it, as [JoinModel.Needs].
func (w *WindowModel) keyed(es []stmt.Expression) (needs string, ok bool) {
	for side, t := range w.visits.tables {
		index, ok := t.tellsApart(w.has(es, side))
		if !ok {
			return "", false
		}
		needs = addNeed(needs, index)
	}
	return needs, true
}

// has reports whether the column at a position of the table at side is one of the expressions.
func (w *WindowModel) has(es []stmt.Expression, side int) func(position int) bool {
	return func(position int) bool {
		return slices.ContainsFunc(es, func(e stmt.Expression) bool { return w.column(e) == w.at(side, position) })
	}
}

// order finds the terms of the ORDER BY and whether they are a total order, also where it gives an error:
// they tell the rows of each table apart, as [TellsApart] says, or they have a number with each term of its PARTITION BY, a column or the expression of a result column.
func (w *WindowModel) order() error {
	var es []stmt.Expression
	var err error
	for _, o := range w.q.OrderBy {
		t := windowTerm{result: o.Result, expression: o.Expression, descending: o.Descending, position: o.Name.Raw != "" && o.Name.Raw[0] <= '9'}
		switch {
		case o.Result > 0:
			r := w.q.Results[o.Result-1]
			if t.expression = r.Value.Expression; r.Column.Raw != "" {
				t.expression = stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
			}
			if !t.expression.Present() {
				// It orders nothing.
				err = errors.New("an ORDER BY of a value")
				continue
			}
		case !o.Expression.Present():
			t.expression = stmt.Expression{Kind: stmt.ExprColumn, Column: o.Name}
			if w.column(t.expression) < 0 {
				err = errors.New("an ORDER BY of a column that no table has")
			}
		}
		w.by, es = append(w.by, t), append(es, t.expression)
	}
	numbered := slices.ContainsFunc(es, func(n stmt.Expression) bool {
		return n.Kind == stmt.ExprWindow && !slices.ContainsFunc(n.PartitionBy(), func(p stmt.Expression) bool {
			return !slices.ContainsFunc(w.by, func(t windowTerm) bool {
				return w.column(p) >= 0 && w.column(t.expression) == w.column(p) || p.Kind != stmt.ExprColumn && t.expression.Equal(p)
			})
		})
	})
	needs, keyed := w.keyed(es)
	if w.total = keyed || numbered; keyed && !numbered && w.limit >= 0 {
		w.needs = needs
	}
	return err
}

const refusedWindow = "row_number under an ORDER BY that can tie; "

// WindowRefusal reports whether a refusal with the message is one that a [WindowModel] decides.
func WindowRefusal(message string) bool {
	return strings.Contains(message, refusedWindow) || strings.Contains(message, refusedTie) || strings.Contains(message, refusedUnordered) || JoinRefusal(message)
}

// refuse decides whether s4ql refuses the statement: an ON that names a later table, a window or a LIMIT
// whose order can tie, or a join without a lookup.
func (w *WindowModel) refuse() {
	windows := w.windows
	if w.visits.later() != nil {
		// The refusal of the condition comes before that of a window.
		windows = nil
	}
	for _, e := range windows {
		if needs, ok := w.keyed(e.Operands); ok {
			w.needs = addNeeds(needs, w.needs)
			continue
		}
		w.refusal, w.refusedAt = refusedWindow, e.Span.Start
		var tied []int
		for side, t := range w.visits.tables {
			if _, ok := t.tellsApart(w.has(e.Operands, side)); ok {
				continue
			}
			tied = append(tied, side)
			for _, position := range KeyOf(t.Columns) {
				if !w.has(e.Operands, side)(position) {
					w.missing = append(w.missing, [2]string{w.visits.names[side], t.Columns[position].Name})
				}
			}
		}
		w.beside = func(text func(side, position int) string) string {
			beside := ""
			for _, side := range tied {
				t := w.visits.tables[side]
				beside += besideKey(t.Columns, t.uniqueSets(), w.has(e.Operands, side), func(position int) string { return text(side, position) })
			}
			return beside
		}
		return
	}
	m := *w.visits
	m.q = w.q
	m.Keyed = w.limit < 0 || w.total
	w.refusal = m.Refusal()
}

// Refusal is the start of the message with which s4ql refuses the statement, or "".
func (w *WindowModel) Refusal() string { return w.refusal }

// Early reports whether the statement fails before it reads a row of its tables: as soon as it is called,
// where another error comes with the rows.
func (w *WindowModel) Early() bool { return w.visits.Failed != "" }

// Total reports whether the ORDER BY alone decides the order of the rows: by its terms, or as a LIMIT
// requires.
func (w *WindowModel) Total() bool { return w.limit >= 0 || w.before == nil && w.total }

// TotalWindowOrder reports whether the ORDER BY of the select q of the tables, whose names SQLite resolves,
// leaves no two rows without an order, by the terms that [TotalJoinOrder] says or by the alias of a
// number. It needs no model that holds q.
func TotalWindowOrder(q *stmt.Select, tables []JoinTable) bool {
	q = listedOut(q, tables)
	w := &WindowModel{q: q, visits: newJoinModel(q, tables)}
	_ = w.order()
	return TotalJoinOrder(q, tables) || q.GroupBy == nil && w.total
}

// Failure is the refusal or the error with which the statement ends where the engine drew backward, or "".
func (w *WindowModel) Failure(backward bool) (string, error) {
	if w.refusal != "" {
		return w.refusal, nil
	}
	o, err := w.outcome(backward)
	return o.err, err
}

// windowOutcome is what the statement gives by the model.
type windowOutcome struct {
	rows [][]any
	err  string
	// seen is the number of rows that the window functions see, and held that of the rows of all sorts.
	seen, held int
	// numbered are the rows in the order of each window of [WindowModel.windows], and visited in that in
	// which the statement reads them.
	// given are the rows that the statement gives, in their order.
	numbered       [][]*windowRow
	visited, given []*windowRow
}

// windowRow is a row that WHERE leaves.
type windowRow struct {
	values []any
	// numbers of the row by each window, and terms the values of its terms.
	numbers []int64
	terms   [][]any
	// rank are the values of the terms of the ORDER BY, and tied reports whether the row given before it
	// has the same.
	rank []any
	tied bool
}

// outcome of the statement, where the engine drew backward.
func (w *WindowModel) outcome(backward bool) (windowOutcome, error) {
	o := windowOutcome{}
	switch {
	case w.visits.Failed != "":
		o.err = w.visits.Failed
		return o, nil
	case w.limit == 0:
		return o, nil
	case w.before != nil:
		return w.groups(backward)
	}
	// failed ends the statement with an error of s4ql.
	failed := func(err error) (windowOutcome, error) {
		if f, ok := err.(modelFailure); ok {
			o.err = string(f)
			return o, nil
		}
		return o, err
	}
	rows, failure, err := w.read()
	if err != nil {
		return o, err
	}
	o.visited, o.seen = rows, len(rows)
	carry := func(r *windowRow) error {
		for _, e := range w.carried {
			if _, err := w.compute.evaluate(e, r.values, nil); err != nil {
				return err
			}
		}
		return nil
	}
	if len(w.windows) == 0 {
		for _, r := range rows {
			if err := carry(r); err != nil {
				return failed(err)
			}
		}
	}
	// Each sort takes every row before the next one starts, and the first one fails with WHERE.
	for n, e := range w.windows {
		for _, r := range rows {
			if n == 0 {
				if err := carry(r); err != nil {
					return failed(err)
				}
			}
			terms := make([]any, len(e.Operands))
			for i, x := range e.Operands {
				if terms[i], err = w.compute.evaluate(x, r.values, nil); err != nil {
					return failed(err)
				}
			}
			r.terms = append(r.terms, terms)
		}
		if failure != "" {
			break
		}
		rows = slices.Clone(rows)
		slices.SortFunc(rows, func(a, b *windowRow) int {
			for i := range e.Operands {
				if c := compareDistinct(a.terms[n][i], b.terms[n][i]); c != 0 {
					if i >= e.Window.Partitions && e.Window.Descending[i-e.Window.Partitions] {
						return -c
					}
					return c
				}
			}
			return 0
		})
		for i, r := range rows {
			number := int64(1)
			if i > 0 && !w.starts(n, rows[i-1], r) {
				number += rows[i-1].numbers[n]
			}
			r.numbers = append(r.numbers, number)
		}
		o.numbered = append(o.numbered, rows)
		o.held += len(rows)
	}
	// value of the result column e of a row.
	value := func(e stmt.Expression, r *windowRow) (any, error) {
		switch {
		case e.Kind != stmt.ExprWindow:
			return w.compute.evaluate(e, r.values, nil)
		case e.Window.Function == stmt.WindowCount:
			return int64(o.seen), nil
		}
		return r.numbers[slices.IndexFunc(w.windows, e.Equal)], nil
	}
	for _, r := range rows {
		if failure != "" && len(w.windows) > 0 {
			break
		}
		for _, t := range w.by {
			v, err := value(t.expression, r)
			if err != nil {
				return failed(err)
			}
			r.rank = append(r.rank, v)
		}
	}
	if failure != "" {
		o.err = failure
		return o, nil
	}
	rows = slices.Clone(o.visited)
	if backward && !w.total {
		slices.Reverse(rows)
	}
	slices.SortStableFunc(rows, func(a, b *windowRow) int {
		for i, t := range w.by {
			if c := compareDistinct(a.rank[i], b.rank[i]); c != 0 {
				if t.descending {
					return -c
				}
				return c
			}
		}
		if len(w.by) == 0 || w.total {
			return 0
		}
		// The rows that tie come by the primary keys, whatever the access.
		for side := range w.visits.tables {
			for _, position := range KeyOf(w.visits.tables[side].Columns) {
				at := w.at(side, position)
				if c := compareDistinct(a.values[at], b.values[at]); c != 0 {
					if backward {
						return -c
					}
					return c
				}
			}
		}
		return 0
	})
	if w.limit >= 0 {
		rows = rows[:min(len(rows), int(w.limit))]
	}
	o.held += len(rows)
	for i, r := range rows {
		r.tied = i > 0 && slices.CompareFunc(rows[i-1].rank, r.rank, compareDistinct) == 0
	}
	o.given = rows
	for _, r := range rows {
		out := make([]any, len(w.q.Results))
		for i, c := range w.q.Results {
			e := c.Value.Expression
			switch {
			case c.Column.Raw != "":
				e = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}
			case !e.Present():
				out[i] = BoundValue(c.Value, w.args)
				continue
			}
			if out[i], err = value(e, r); err != nil {
				return failed(err)
			}
		}
		o.rows = append(o.rows, out)
	}
	return o, nil
}

// starts reports whether the row b starts a partition of the window n after the row a.
func (w *WindowModel) starts(n int, a, b *windowRow) bool {
	return slices.CompareFunc(a.terms[n][:w.windows[n].Window.Partitions], b.terms[n][:w.windows[n].Window.Partitions], compareDistinct) != 0
}

// read gives the rows that WHERE leaves, forward, and the error of s4ql that ends them, or "".
func (w *WindowModel) read() ([]*windowRow, string, error) {
	m := w.visits
	if m.Empty {
		return nil, "", nil
	}
	from, args := " from "+w.from, w.fromArgs
	if w.from == "" {
		from, args = m.nest(len(m.tables), make([]bool, len(m.tables)), m.on(), m.wheres())
	}
	list, err := m.list()
	if err != nil {
		return nil, "", err
	}
	texts, err := m.query("select "+list+from, args)
	failure := ""
	if err != nil {
		failure = joinError(err)
	} else {
		failure = w.ends
	}
	var rows []*windowRow
	for _, text := range texts {
		values, err := splitRow(text)
		if err != nil {
			return nil, "", err
		}
		rows = append(rows, &windowRow{values: values})
	}
	return rows, failure, nil
}

// groups gives the outcome of a statement with GROUP BY.
func (w *WindowModel) groups(backward bool) (windowOutcome, error) {
	all, err := w.before.outcome(backward)
	if err != nil || all.err != "" {
		// Every group is counted before the first one comes.
		return windowOutcome{err: all.err}, err
	}
	given, err := w.compute.outcome(backward)
	if err != nil {
		return windowOutcome{}, err
	}
	o := windowOutcome{rows: given.rows, err: given.err, seen: all.kept, held: all.kept + all.sorted + w.before.held(all)}
	if w.compute.ranked {
		o.held += len(given.rows)
	}
	for _, row := range o.rows {
		for i, r := range w.q.Results {
			if r.Value.Expression.Kind == stmt.ExprWindow {
				row[i] = int64(all.kept)
			}
		}
	}
	return o, nil
}

// Judge compares the outcome got of the engine and its event with the model, as [JoinModel.Judge]
// does, and counts what the statement reached.
func (w *WindowModel) Judge(got JoinOutcome, count func(kind string)) (string, error) {
	if count == nil {
		count = func(string) {}
	}
	if w.refusal != "" || got.Refused != "" {
		switch {
		case w.refusal == "" || !strings.HasPrefix(asciiFold(got.Refused), asciiFold(w.refusal)) || w.missing != nil && !w.refusalNames(got.Refused):
			return fmt.Sprintf("the engine refuses the window function with %q, and the rules with %q for the columns %q", got.Refused, w.refusal, w.missing), nil
		case len(got.Rows) > 0:
			return fmt.Sprintf("the engine refuses the window function after the rows %v", got.Rows), nil
		}
		kind, _, _ := strings.Cut(w.refusal, "; ")
		kind, _, _ = strings.Cut(kind, " on ")
		count("refused by the rules: " + kind)
		return "", nil
	}
	o, err := w.outcome(got.Event["statement.direction"] == "backward" && w.limit < 0)
	if err != nil {
		return "", err
	}
	var given [][]any
	for _, row := range got.Rows {
		values, err := splitRow(row)
		if err != nil {
			return "", err
		}
		given = append(given, values)
	}
	want, failure := o.rows, o.err
	if got.First && len(want) > 0 {
		want, failure = want[:1], ""
	}
	if a, b := rowTexts(given), rowTexts(want); got.Err != failure || !slices.Equal(a, b) {
		return fmt.Sprintf("%v: the engine gives the error %q and the rows %v, and the model the error %q and the rows %v", w.difference(given, want, got.Err, failure), got.Err, a, failure, b), nil
	}
	if w.visits.Failed != "" {
		what, _, _ := strings.Cut(w.visits.Failed, " in ")
		what, _, _ = strings.Cut(what, " (at ")
		count("error before any row: " + what)
		return "", nil
	}
	if failure := w.judgeEvent(got, o); failure != "" {
		return failure, nil
	}
	if got.First {
		count("first row of a window function")
		return "", nil
	}
	w.kinds(o, count)
	return "", nil
}

func rowTexts(rows [][]any) []string {
	var texts []string
	for _, row := range rows {
		texts = append(texts, modelText(row))
	}
	return texts
}

// over names what the statement reads.
func (w *WindowModel) over() string {
	how := "a table"
	switch {
	case len(w.q.Joins) > 0 && w.q.Joins[0].Left:
		how = "a left join"
	case len(w.q.Joins) > 0:
		how = "an inner join"
	}
	if w.before != nil {
		how = "groups of " + how
	}
	return how
}

// difference names how the rows got and the error gotErr differ from those of the model: by a count, by a
// number, or by the rows without them.
func (w *WindowModel) difference(got, want [][]any, gotErr, wantErr string) string {
	how := "window function over " + w.over()
	switch {
	case gotErr != wantErr:
		return how + " with another error"
	case wantErr != "":
		return how + " with other rows before its error"
	}
	// without gives the rows with NULL for the values of f.
	without := func(rows [][]any, f stmt.WindowFunction) [][]any {
		var out [][]any
		for _, row := range rows {
			row = slices.Clone(row)
			for i, r := range w.q.Results {
				if i < len(row) && r.Value.Expression.Window.Function == f {
					row[i] = nil
				}
			}
			out = append(out, row)
		}
		return out
	}
	same := func(a, b [][]any) bool { return slices.Equal(rowTexts(a), rowTexts(b)) }
	switch {
	case same(without(got, stmt.WindowCount), without(want, stmt.WindowCount)):
		for _, i := range w.places(stmt.WindowCount) {
			for k := range got {
				switch c := compareDistinct(got[k][i], want[k][i]); {
				case c < 0:
					return how + " with a lower count"
				case c > 0:
					return how + " with a higher count"
				}
			}
		}
	case same(without(got, stmt.WindowRowNumber), without(want, stmt.WindowRowNumber)):
		return how + " with other numbers"
	}
	a, b := slices.Sorted(slices.Values(rowTexts(got))), slices.Sorted(slices.Values(rowTexts(want)))
	switch {
	case slices.Equal(a, b):
		return how + " with its rows in another order"
	case len(a) < len(b):
		return how + " without some rows"
	case len(a) > len(b):
		return how + " with rows too many"
	}
	return how + " with other rows"
}

// places of the result columns that are the function f.
func (w *WindowModel) places(f stmt.WindowFunction) []int {
	var places []int
	for i, r := range w.q.Results {
		if r.Value.Expression.Window.Function == f {
			places = append(places, i)
		}
	}
	return places
}

// Event gives what the event of the statement has of its access to the table, and of the order and the
// direction of its rows, or nothing where the model does not know them.
func (w *WindowModel) Event() map[string]string {
	want := map[string]string{"statement.windows": fmt.Sprint(len(w.places(stmt.WindowCount)) + len(w.places(stmt.WindowRowNumber))), "statement.windows.carried": ""}
	if w.limit == 0 || w.visits.Unsure {
		return want
	}
	if w.before != nil {
		maps.Copy(want, w.compute.Event())
		return want
	}
	access := w.visits.Outer
	want["statement.access"], want["statement.index"], want["statement.order"], want["statement.direction"] = access.kind(), "", "", ""
	if access.kind() == "index" {
		want["statement.index"] = access.Index
	}
	if len(w.by) > 0 {
		want["statement.order"] = "sorted"
	}
	if !w.total && w.limit < 0 {
		want["statement.direction"] = "forward or backward"
	}
	return want
}

// judgeEvent compares the event with the model: what [WindowModel.Event] gives, the rows that the window
// functions saw, and the rows of the spools.
func (w *WindowModel) judgeEvent(got JoinOutcome, o windowOutcome) string {
	if got.Event == nil {
		return ""
	}
	want := w.Event()
	want["statement.order.unique"] = addNeeds(w.needs, got.Needs)
	if got.Err == "" && w.limit != 0 {
		want["statement.windows.rows"] = fmt.Sprint(o.seen)
		if !got.First {
			want["statement.spool_rows"] = fmt.Sprint(o.held)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if either := want[k] == "forward or backward" && (got.Event[k] == "forward" || got.Event[k] == "backward"); !either && got.Event[k] != want[k] {
			return fmt.Sprintf("the event of the window function has %v %q, and the model %q", k, got.Event[k], want[k])
		}
	}
	return ""
}

// kinds counts what the statement reached.
func (w *WindowModel) kinds(o windowOutcome, count func(string)) {
	counts, numbers := w.places(stmt.WindowCount), w.places(stmt.WindowRowNumber)
	when := func(holds bool, kind string) {
		if holds {
			count(kind)
		}
	}
	when(len(counts) > 0, "count(*) over () over "+w.over())
	when(len(numbers) > 0, "row_number over "+w.over())
	if o.err != "" {
		failure, _, _ := strings.Cut(o.err, " in ")
		count("window function that fails: " + failure)
		when(len(o.rows) > 0, "rows before the error of a window function")
		return
	}
	if w.limit == 0 {
		count("LIMIT 0")
		return
	}
	when(o.seen == 0, "window function over no row")
	when(len(counts) > 0 && o.seen > len(o.rows), "count of rows that the LIMIT leaves out")
	when(len(counts) > 0 && len(numbers) > 0, "count beside a number")
	when(len(counts)+len(numbers) > max(1, len(w.windows)+min(1, len(counts))), "one window function twice")
	when(len(w.windows) > 1, "several windows")
	if w.before != nil {
		return
	}
	when(w.limit > 0, "window function with LIMIT")
	when(len(w.by) == 0, "rows without an ORDER BY")
	when(len(w.by) > 0 && !w.total && slices.ContainsFunc(o.given, func(r *windowRow) bool { return r.tied }), "rows that tie in the ORDER BY")
	when(slices.ContainsFunc(w.by, func(t windowTerm) bool { return t.expression.Kind == stmt.ExprWindow }), "rows in the order of a number")
	when(slices.ContainsFunc(w.by, func(t windowTerm) bool { return t.expression.Kind == stmt.ExprWindow && t.position }), "rows in the order of the position of a number")
	when(slices.ContainsFunc(w.q.Results, func(r stmt.ResultColumn) bool { return r.Column.Offset < 0 }), "window function beside a *")
	for n, e := range w.windows {
		rows, partitions := o.numbered[n], e.Window.Partitions
		restarted, shared, null, tied, away, nullKey := false, false, false, false, false, false
		for i, r := range rows {
			away = away || r != o.visited[i]
			for _, v := range r.terms[n][partitions:] {
				nullKey = nullKey || v == nil
			}
			if i == 0 {
				continue
			}
			if w.starts(n, rows[i-1], r) {
				restarted = true
				continue
			}
			shared = shared || partitions > 0
			null = null || slices.Contains(r.terms[n][:partitions], nil)
			// Two rows that the terms before the key leave tied.
			tied = tied || len(e.Operands) > partitions+1 && compareDistinct(rows[i-1].terms[n][partitions], r.terms[n][partitions]) == 0
		}
		when(restarted && shared, "partitions of several rows")
		when(null, "partition of NULL with several rows")
		when(tied, "window whose first term ties")
		when(nullKey && len(rows) > 1, "NULL in the ORDER BY of a window")
		when(away, "window in another order than that of the scan")
		when(slices.Contains(e.Window.Descending, true) && len(rows) > 1, "window with a descending term")
		when(slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return o.Kind != stmt.ExprColumn }), "window by an expression")
	}
}
