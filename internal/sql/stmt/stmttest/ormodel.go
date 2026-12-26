package stmttest

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// Leaves gives the conditions of where, in the order of the text, with the conditions of the sides of an
// OR in place of the OR.
func Leaves(where []stmt.Condition) []stmt.Condition {
	if !slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.Sides != nil }) {
		return where
	}
	var all []stmt.Condition
	for _, c := range where {
		if c.Sides == nil {
			all = append(all, c)
		}
		for _, side := range c.Sides {
			all = append(all, Leaves(side)...)
		}
	}
	return all
}

// HasOr reports whether s has an OR in WHERE, in ON, in HAVING, or in a subquery.
func HasOr(s stmt.Statement) bool {
	in := func(cs []stmt.Condition) bool {
		return slices.ContainsFunc(cs, func(c stmt.Condition) bool { return c.Sides != nil })
	}
	switch s := s.(type) {
	case *stmt.Select:
		return in(s.Where) || in(s.On()) || slices.ContainsFunc(s.Having, func(e stmt.Expression) bool { return e.Kind == stmt.ExprOr }) ||
			slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool { return HasOr(&q) })
	case *stmt.Update:
		return in(s.Where) || slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool { return HasOr(&q) })
	case *stmt.Delete:
		return in(s.Where) || slices.ContainsFunc(s.Subqueries, func(q stmt.Select) bool { return HasOr(&q) })
	}
	return false
}

// raisedPattern finds the error that [raiseText] writes.
var raisedPattern = regexp.MustCompile(`s4ql raises (.*) here`)

// raises begins an expression of SQLite that fails with the text that follows.
const raises = "json_extract('{}', "

// raiseText is an expression of SQLite that fails with the error text once a row reaches it. It names
// the key of the table at side: SQLite tests a condition as soon
// as it has the tables that it names, and can compute one that names none before any row.
func (m *JoinModel) raiseText(text string, side int) string {
	return raises + "'s4ql raises " + strings.ReplaceAll(text, "'", "''") + " here' || substr(typeof(" + m.keyColumn(side) + "), 1, 0))"
}

// constantRow is a table of one row for the text of an OR between values, which can name the key as
// [JoinModel.raiseText] does. SQLite does not see that the row is constant.
func (m *JoinModel) constantRow() string {
	key := Quote(m.tables[0].Columns[m.key(0)].Name)
	return " from (select 1 as " + key + " union all select 2 limit 1) as a"
}

// put the values of the subqueries in the condition c, and in those of its sides.
func (m *JoinModel) put(c *joinCondition, values []*string) {
	for _, v := range []struct {
		t  stmt.Term
		at **string
	}{{c.Tested, &c.tested}, {c.Value, &c.value}} {
		if v.t.Subquery > 0 {
			*v.at = values[v.t.Subquery-1]
		}
	}
	for _, side := range c.sides {
		for i := range side {
			m.put(&side[i], values)
		}
	}
}

// early computes the concatenations of literals and arguments alone that are an operand or an element of
// IN of the OR c, or stand in a CAST or arithmetic of such alone there, whose error comes before any row
// but in ON of a left join. The operand before IN waits for a row, but before one constant, since SQLite
// reads that as =. It sets m.Failed for an error.
func (m *JoinModel) early(c *joinCondition) error {
	if c.match {
		return nil
	}
	for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
		terms := append([]stmt.Term{leaf.Value}, leaf.List...)
		if len(leaf.List) == 0 || len(leaf.List) == 1 && !leaf.List[0].Expression.PerRow() {
			terms = append(terms, leaf.Tested)
		}
		for _, t := range terms {
			for _, e := range concatenations(t.Expression) {
				if _, err := m.evaluate(m.expression(e)); err != nil || m.Failed != "" {
					return err
				}
			}
		}
	}
	return nil
}

// concatenations of literals and parameters alone that are e, or that e holds in a CAST or in arithmetic
// of such alone, each without those inside it, or none for any other e.
func concatenations(e stmt.Expression) []stmt.Expression {
	switch {
	case e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter:
		return nil
	case e.Kind == stmt.ExprConcat && concatenates(e):
		return []stmt.Expression{e}
	case e.Function.Cast() == 0 && !slices.Contains([]stmt.ExpressionKind{stmt.ExprNegate, stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide}, e.Kind):
		return nil
	}
	if e.PerRow() || hasOtherCall(e) {
		return nil
	}
	var found []stmt.Expression
	for _, o := range e.Operands {
		found = append(found, concatenations(o)...)
	}
	return found
}

// hasOtherCall reports whether a node of e is a call that is no CAST, or a CASE.
func hasOtherCall(e stmt.Expression) bool {
	return e.Kind == stmt.ExprCall && e.Function.Cast() == 0 || e.Chooses() || slices.ContainsFunc(e.Operands, hasOtherCall)
}

// concatenates reports whether e is a literal, a parameter, or a concatenation of those.
func concatenates(e stmt.Expression) bool {
	switch e.Kind {
	case stmt.ExprValue, stmt.ExprParameter:
		return true
	case stmt.ExprConcat:
		return concatenates(e.Operands[0]) && concatenates(e.Operands[1])
	}
	return false
}

// reaches reports whether the OR c between values is tested: LIMIT is not 0, and no condition between
// values before it leaves out every row. One with a subquery comes after those without, but for those of ON
// of a left join, which come in the order of the text.
func (m *JoinModel) reaches(c *joinCondition) bool {
	if m.limit == 0 {
		return false
	}
	before := true
	for o := range m.each() {
		if o == c {
			before = false
			continue
		}
		if !o.constant() || !o.settled || o.Operator == stmt.OpExists && !c.match || o.outcome == "true" || o.match && o.join != c.join {
			continue
		}
		if before && (c.subquery || !o.subquery) || c.subquery && !o.subquery && !c.match {
			return false
		}
	}
	return true
}

// writeSides writes the OR c for SQLite, as a CASE that tests the sides from the left up to the first
// that is true, and each condition of a side up to the first that is not. What the engine computes for
// the first row that reaches a condition, the model computes once, and an error of it is raised there.
func (m *JoinModel) writeSides(c *joinCondition) error {
	c.text = "(case"
	for _, side := range c.sides {
		var texts []string
		for i := range side {
			if err := m.writeInside(&side[i]); err != nil {
				return err
			}
			texts = append(texts, side[i].text)
		}
		c.text += " when " + chain(texts) + " then 1"
	}
	c.text += " else 0 end)"
	return nil
}

// chain writes the conditions texts, of which SQLite tests each only where those before it are true, as one.
func chain(texts []string) string {
	text := texts[len(texts)-1]
	for _, t := range slices.Backward(texts[:len(texts)-1]) {
		text = "case when " + t + " then " + text + " else 0 end"
	}
	return text
}

// writeInside writes a condition of a side of an OR.
func (m *JoinModel) writeInside(c *joinCondition) error {
	if c.sides != nil {
		return m.writeSides(c)
	}
	raised := ""
	once := func(t stmt.Term, known **string) error {
		if !t.Expression.Present() || t.Expression.PerRow() || raised != "" {
			return nil
		}
		v, err := m.evaluate(m.expression(t.Expression))
		if m.Failed != "" {
			raised, m.Failed = m.Failed, ""
		}
		*known = v
		return err
	}
	failed := errors.Join(once(c.Tested, &c.tested), once(c.Value, &c.value))
	for i, t := range c.List {
		failed = errors.Join(failed, once(t, &c.list[i]))
	}
	if failed != nil {
		return failed
	}
	if raised = cmp.Or(raised, m.likeConstants(c.Condition)); raised != "" {
		c.text = m.raiseText(raised, c.last)
		return nil
	}
	for _, t := range []struct {
		subquery int
		known    *string
	}{{c.Tested.Subquery, c.tested}, {c.Value.Subquery, c.value}} {
		// The engine computes the subquery before it reads the other side.
		if t.subquery > 0 && m.lateralAt(t.subquery-1) == nil && raisedPattern.MatchString(*t.known) {
			c.text = m.raiseText(raisedPattern.FindStringSubmatch(*t.known)[1], c.last)
			return nil
		}
	}
	return m.write(c)
}

// raiseTwoRows is an expression of SQLite that fails as the subquery of the number n does, which gives
// more than one row.
func (m *JoinModel) raiseTwoRows(n int) string {
	for _, c := range Leaves(slices.Concat(m.q.Where, m.q.On())) {
		for _, t := range []stmt.Term{c.Tested, c.Value} {
			if t.Subquery == n {
				return m.raiseText(fmt.Sprintf("%v (at offset %v)", JoinTwoRows, t.Span.Start), 0)
			}
		}
	}
	panic(fmt.Sprintf("stmttest: no condition has the subquery %v", n))
}

// outerSelect is the select of the outer table by which [ChosenAccess] chooses, with the conditions
// where. That of a join has no ORDER BY, because the loops deliver one only by the primary key.
func (m *JoinModel) outerSelect(where []stmt.Condition) *stmt.Select {
	s := &stmt.Select{Where: where}
	if !m.one {
		return s
	}
	plain := func(position int) stmt.Name {
		name := m.tables[0].Columns[position].Name
		return stmt.Name{Raw: Quote(name), Value: name}
	}
	if m.limit >= 0 {
		s.Limit = LiteralTerm(m.limit)
	}
	for _, g := range m.q.GroupBy {
		if g.Kind != stmt.ExprColumn {
			s.GroupBy = nil
			return s
		}
		_, position, _ := m.resolve(g.Column)
		s.GroupBy = append(s.GroupBy, stmt.Expression{Kind: stmt.ExprColumn, Column: plain(position)})
	}
	for _, o := range m.q.OrderBy {
		if o.Group > 0 {
			_, position, _ := m.resolve(m.q.GroupBy[o.Group-1].Column)
			s.OrderBy = append(s.OrderBy, stmt.OrderColumn{Name: plain(position), Descending: o.Descending, Group: o.Group})
			continue
		}
		_, position, ok, err := m.orderColumn(o)
		if m.aggregated() || err != nil || !ok {
			s.OrderBy = nil
			return s
		}
		s.OrderBy = append(s.OrderBy, stmt.OrderColumn{Name: plain(position), Descending: o.Descending})
	}
	return s
}

// placed reports whether a scan of one table by the key of the outer access, which is forced, gives
// the rows in the order of ORDER BY, and whether it gives them backward: the columns that the conditions
// terms pin count in neither.
func (m *JoinModel) placed(terms []stmt.Condition) (delivered, backward bool) {
	columns := m.tables[0].Columns
	key, _ := AccessKey(columns, m.tables[0].Indexes, m.Outer)
	s := m.outerSelect(terms)
	if len(s.GroupBy) > 0 {
		var positions []int
		var descending []bool
		for _, k := range key {
			positions, descending = append(positions, k.Position), append(descending, k.Descending)
		}
		return deliversGroups(columns, s, positions, descending), false
	}
	if s.OrderBy == nil {
		return false, false
	}
	pinned := func(position int) bool {
		_, ok := pinOf(columns, accessTerms(columns, terms, nil), position, true)
		return ok
	}
	key = slices.DeleteFunc(slices.Clone(key), func(k IndexKeyColumn) bool { return pinned(k.Position) })
	i := 0
	for _, o := range s.OrderBy {
		position := ColumnOf(columns, o.Name)
		if pinned(position) {
			continue
		}
		if i == len(key) || key[i].Position != position || i > 0 && backward != (o.Descending != key[i].Descending) {
			return false, false
		}
		backward = o.Descending != key[i].Descending
		i++
	}
	return true, backward
}

// sortedFirst gives the terms of ORDER BY of a select of one table whose columns the storage sorts the
// rows of the access by, before any condition reads one: an error then comes in the place of its row.
// It is nil for a select that sorts its results, or whose access delivers the order.
func (m *JoinModel) sortedFirst() []string {
	if !m.one || m.Order != "sorted" || m.aggregated() {
		return nil
	}
	var by []string
	for _, o := range m.q.OrderBy {
		_, position, ok, err := m.orderColumn(o)
		if err != nil || !ok {
			return nil
		}
		by = append(by, Quote(m.tables[0].Columns[position].Name)+map[bool]string{true: " desc"}[o.Descending])
	}
	return by
}

// descends reports whether the key that delivers the groups of one table holds the term g of GROUP BY
// descending, so that a forward read gives them so.
func (m *JoinModel) descends(g stmt.Expression) bool {
	if !m.one || !m.Outer.Delivered || g.Kind != stmt.ExprColumn {
		return false
	}
	_, position, _ := m.resolve(g.Column)
	key, _ := AccessKey(m.tables[0].Columns, m.tables[0].Indexes, m.Outer)
	return slices.ContainsFunc(key, func(k IndexKeyColumn) bool { return k.Position == position && k.Descending })
}

// OuterAccess gives the kind of the access to the outer table and the index that it reads, as the event
// of a statement names them.
func (m *JoinModel) OuterAccess() (kind, index string) {
	if kind = m.Outer.kind(); kind == "index" {
		index = m.Outer.Index
	}
	return kind, index
}

// filterKinds counts what the select of one or two tables with an OR or a LIKE, which SQLite answered with the outcome o, reached,
// where the outer loop ran in the direction drawn. It counts what a LIKE reached for one with a LIKE, and
// what an OR did for any other.
func (m *JoinModel) filterKinds(o JoinOutcome, drawn []bool, count func(string)) error {
	word := FilterWord(m.q)
	from := "one table"
	if !m.one {
		from = map[bool]string{true: "a left join", false: "an inner join"}[m.matches()]
	}
	count(word + " in a select of " + from)
	var ors []*joinCondition
	if word == "like" {
		m.likeShapes(count)
	} else {
		if slices.ContainsFunc(m.q.Having, func(e stmt.Expression) bool { return e.Kind == stmt.ExprOr }) {
			count("or in HAVING")
		}
		if slices.ContainsFunc(m.q.Subqueries, func(q stmt.Select) bool { return HasOr(&q) }) {
			count("or in a subquery")
		}
		for c := range m.each() {
			if c.sides != nil {
				ors = append(ors, c)
				m.shapes(c, count)
			}
		}
	}
	if o.Err != "" {
		failure, _, _ := strings.Cut(o.Err, " in ")
		failure, _, _ = strings.Cut(failure, " (at ")
		count(word + " beside an error: " + failure)
		if len(o.Rows) > 0 {
			count("rows before the error of a select with " + word)
		}
		return nil
	}
	if len(ors) == 0 && word == "or" {
		return nil
	}
	count(word + " beside the access " + m.Outer.kind())
	switch {
	case m.aggregated():
		count(word + " below an aggregate or GROUP BY")
	case m.Order != "" && len(o.Rows) > 1:
		count(word + " in " + m.Order + " order")
	case len(o.Rows) > 1:
		count(word + " read " + map[bool]string{true: "backward", false: "forward"}[drawn[0]])
	}
	if m.limit > 0 && int64(len(o.Rows)) == m.limit {
		count(word + " with a LIMIT that ends it")
	}
	if m.Empty || m.limit >= 0 {
		// The questions below read rows that the statement does not.
		return nil
	}
	if word == "like" {
		m.likeKinds(count)
		return nil
	}
	for _, c := range ors {
		if c.constant() {
			continue
		}
		var texts []string
		for _, side := range c.sides {
			var inside []string
			for _, o := range side {
				inside = append(inside, o.text)
			}
			texts = append(texts, chain(inside))
		}
		for _, q := range []struct{ kind, test string }{
			{"row that the first side lets through", texts[0]},
			{"row that a later side alone lets through", "coalesce(" + texts[0] + ", 0) = 0"},
			{"row that a later side lets through beside a NULL of the first", "(" + texts[0] + ") is null"},
		} {
			ok, err := m.passes(c, q.test)
			if err != nil {
				return err
			}
			if ok {
				count(q.kind)
			}
		}
		for _, text := range texts[1:] {
			if ok, err := m.passes(c, "coalesce("+text+", 1) in (0, 1)"); err != nil && !ok {
				count("error of a later side that a true one hides")
			}
		}
		if m.rejects(c) {
			count("row that no side lets through, in " + m.place(c))
		}
	}
	return nil
}

// passes reports whether a pair, or a row of one table, passes all conditions and test, which stands where
// the condition c does.
func (m *JoinModel) passes(c *joinCondition, test string) (bool, error) {
	on, where := m.texts(func(o *joinCondition) bool { return o.join > 0 }), m.texts((*joinCondition).inWhere)
	// Without the condition c, whose truth test asks for in another way.
	if isLike(c.Operator) {
		on, where = m.texts(func(o *joinCondition) bool { return o.join > 0 && o != c }), m.texts(func(o *joinCondition) bool { return o.join == 0 && o != c })
	}
	// SQLite would test a condition on the outer table alone before it reads the inner one.
	key := m.keyColumn(len(m.tables) - 1)
	test = "case when typeof(" + key + ") = '' then 0 else " + test + " end"
	if c.match {
		n, err := m.number("count("+m.keyColumn(1)+")", append(slices.Clone(on), test), m.read())
		return n > 0, err
	}
	// ON of an inner join comes after WHERE.
	tested, last := append(slices.Clone(on), test), where
	if c.join == 0 {
		tested, last = on, append(slices.Clone(where), test)
	}
	n, err := m.number("count(*)", tested, last)
	return n > 0, err
}

// place names where the condition c is.
func (m *JoinModel) place(c *joinCondition) string {
	switch {
	case c.join == 0:
		return "WHERE"
	case c.match:
		return "ON of a left join"
	}
	return "ON of an inner join"
}

// rejects reports whether a pair, or a row of one table, passes the conditions without c and not with it.
func (m *JoinModel) rejects(c *joinCondition) bool {
	texts := func(on, with bool) []string {
		return m.texts(func(o *joinCondition) bool { return (o.join > 0) == on && (with || o != c) })
	}
	what, read := "count(*)", func(with bool) []string { return texts(false, with) }
	if c.match {
		what, read = "count("+m.keyColumn(1)+")", func(bool) []string { return m.read() }
	}
	all, err := m.number(what, texts(true, false), read(false))
	if err != nil {
		// The condition c guards an error of another one.
		return false
	}
	some, err := m.number(what, texts(true, true), read(true))
	return err == nil && all > some
}

// shapes counts how the OR c is written.
func (m *JoinModel) shapes(c *joinCondition, count func(string)) {
	count("or in " + m.place(c))
	switch {
	case !m.one && c.named[0] && c.named[1]:
		count("or over both tables")
	case c.constant():
		count("or between values that is " + map[bool]string{true: "true", false: "not true"}[c.outcome == "true"])
	}
	for _, side := range c.Sides {
		if len(side) > 1 {
			count("and in an or")
		}
		if slices.ContainsFunc(side, func(o stmt.Condition) bool { return o.Sides != nil }) {
			count("or in an and in an or")
		}
	}
	for _, leaf := range Leaves([]stmt.Condition{c.Condition}) {
		switch {
		case leaf.Operator == stmt.OpExists:
			count("side with EXISTS")
		case leaf.Tested.Subquery > 0 || leaf.Value.Subquery > 0:
			count("side with a scalar subquery")
		case isIn(leaf):
			count("side with " + leaf.Operator.String())
		case leaf.Operator == stmt.OpIsNull || leaf.Operator == stmt.OpIsNotNull:
			count("side with " + leaf.Operator.String())
		case leaf.TestsValue():
			count("side between values")
		case leaf.Expression.Present() || computed(leaf.Value.Expression):
			count("side that computes a value")
		}
	}
}

// OrWrite is an update or a delete with an OR, a LIKE, IN of a subquery, or a correlated subquery: what [JoinModel] says of the select of the keys of the rows
// with its condition.
type OrWrite struct {
	model *JoinModel
	write string
	// Keyed is the text of the write that has the keys of its rows in place of its condition, and Args its
	// arguments, for a write that SQLite fails because it tests its conditions in another order.
	Keyed string
	Args  []any
	// Err is the error of the first row that fails, or "".
	Err string
	// refusal is that of a subquery of IN, or "".
	refusal string
	keys    []string
	// computes reports whether SET has an expression or a subquery, and sets is the model of its values, or nil.
	computes bool
	sets     *JoinModel
}

// OrTable gives the name of the table of the update or the delete s.
func OrTable(s stmt.Statement) stmt.Name {
	switch s := s.(type) {
	case *stmt.Update:
		return s.Table
	case *stmt.Delete:
		return s.Table
	}
	return stmt.Name{}
}

// PlanOrWrite of the update or the delete s of the text src, which writes `where` and `returning` as the
// generator does, with the arguments args, of the table, whose access is forced or nil, by the rows that
// query gives.
func PlanOrWrite(src string, s stmt.Statement, args []any, table JoinTable, forced *Access, query JoinQuery) (*OrWrite, error) {
	sel := &stmt.Select{Table: OrTable(s)}
	w, word := &OrWrite{}, cmp.Or(strings.TrimSuffix(FormOf(s), ": "), "a subquery")
	var set []stmt.ResultColumn
	switch s := s.(type) {
	case *stmt.Update:
		for _, a := range s.Set {
			if a.Value.Subquery > 0 {
				set = append(set, stmt.ResultColumn{Value: a.Value})
			} else if a.Value.Expression.Present() {
				if !a.Value.Expression.HasColumn() {
					return nil, errors.New("a value of SET without a column")
				}
				set = append(set, stmt.ResultColumn{Value: a.Value})
			}
		}
		sel.Where, sel.Subqueries, w.write = s.Where, s.Subqueries, "update with "+word
		if s.Returning.Present() {
			w.write += " and RETURNING"
		}
	case *stmt.Delete:
		sel.Where, sel.Subqueries, w.write = s.Where, s.Subqueries, "delete with "+word
		if s.Returning.Present() {
			w.write += " and RETURNING"
		}
	}
	names := KeyNames(table.Columns)
	if len(names) != 1 {
		return nil, errors.New("a write to a table whose primary key does not have one column")
	}
	key := names[0]
	sel.Columns = []stmt.Name{{Raw: Quote(key), Value: key}}
	var err error
	if w.model, err = planJoin(sel, args, []JoinTable{table}, forced, query, HasLike(s)); err != nil {
		return nil, err
	}
	if w.model.correlated {
		w.write = strings.Replace(w.write, " with "+word, " with a correlated subquery", 1)
	}
	if slices.ContainsFunc(set, func(r stmt.ResultColumn) bool { return r.Value.Subquery > 0 }) {
		all := *sel
		all.Columns, all.Results = nil, set
		if w.sets, err = planJoin(&all, args, []JoinTable{table}, forced, query, HasLike(s)); err != nil {
			return nil, err
		}
		if w.sets.correlated && !w.model.correlated {
			w.write = strings.Replace(w.write, " with "+word, " with a correlated subquery", 1)
		}
		reads := func(n stmt.Name) bool { return asciiFold(n.Value) == asciiFold(sel.Table.Value) }
		for _, r := range set {
			if w.sets.lateralOf(r.Value) == nil {
				continue
			}
			if q := sel.Subqueries[r.Value.Subquery-1]; reads(q.Table) || slices.ContainsFunc(q.Joins, func(j stmt.Join) bool { return reads(j.Table) }) {
				w.refusal = "correlated subquery in SET that reads the table of the update, where SQLite sees the rows that the update has changed so far, which no rewrite gives; to compute from the rows as they were before it, select the primary keys and the values first, and write SET c = CASE k WHEN ? THEN ? ... END WHERE k IN (?, ...)"
				return w, nil
			}
		}
		if w.refusal = w.sets.Refusal(); w.refusal != "" {
			return w, nil
		}
	}
	if w.refusal = w.model.Refusal(); w.refusal != "" {
		return w, nil
	}
	got, err := w.model.Outcome(nil)
	if err != nil {
		return nil, err
	}
	for _, key := range got.Rows {
		w.keys = append(w.keys, literalSQL(key))
	}
	if w.Err = got.Err; w.sets != nil && w.sets.Failed != "" {
		// One of SET that is not correlated fails before any row.
		w.Err = w.sets.Failed
	} else if up, ok := s.(*stmt.Update); ok && (set != nil || forced != nil && w.Err != "") {
		// An update in one pass computes SET for each row before it reads the next, and another does so for
		// the rows that it read, in the order of the key.
		changing := &stmt.Select{Table: sel.Table, Where: sel.Where, Subqueries: sel.Subqueries, Results: set}
		if set == nil {
			changing.Columns = sel.Columns
		}
		rules, path := w.model, forced
		if forced != nil {
			// The access of the rules decides, whatever access is forced.
			if rules, err = planJoin(sel, args, []JoinTable{table}, nil, query, HasLike(s)); err != nil {
				return nil, err
			}
		}
		if !rules.onePass(up) {
			if changing.Where, forced = nil, &(Access{Full: true}); w.Err != "" || len(w.keys) == 0 {
				changing = nil
			}
		}
		if changing != nil {
			values, err := planJoinBy(changing, args, []JoinTable{table}, forced, path, query, HasLike(s))
			if err != nil {
				return nil, err
			}
			if changing.Where == nil {
				values.only = values.column(0, values.key(0)) + " in (" + strings.Join(w.keys, ", ") + ")"
			}
			if got, err = values.Outcome(nil); err != nil {
				return nil, err
			}
			if w.Err = got.Err; w.Err != "" && forced != nil && changing.Where != nil {
				if w.Err, err = values.firstError(rules, w.Err); err != nil {
					return nil, err
				}
			}
		}
	}
	w.computes = set != nil
	where := outsideSubqueries(src, " where ")
	if where < 0 {
		// The write has none, and changes every row.
		if where = outsideSubqueries(src, " returning "); where < 0 {
			where = len(src)
		}
	}
	parameters := 0
	for _, tok := range token.Tokens(src[:where]) {
		if tok.Kind == token.Variable {
			parameters++
		}
	}
	// A call can lack arguments, and then fails.
	w.Args = args[:min(parameters, len(args))]
	w.Keyed = src[:where] + " where " + Quote(key) + " in (" + strings.Join(w.keys, ", ") + ")"
	if len(w.keys) == 0 {
		w.Keyed = src[:where] + " where 1 = 0"
	}
	if at := strings.Index(src, " returning "); at >= 0 {
		w.Keyed += src[at:]
	}
	return w, nil
}

// firstError gives the error of the first row of m that fails, in the order in which rules reads the table,
// or before, that of an OR between values, where the table is empty.
func (m *JoinModel) firstError(rules *JoinModel, before string) (string, error) {
	_, _, order, _ := AccessText(m.tables[0].Columns, m.tables[0].Indexes, rules.Outer, false)
	id := m.column(0, m.key(0))
	keys, err := m.query("select "+id+" from "+Quote(m.q.Table.Value)+" as a"+order, nil)
	if err != nil || len(keys) == 0 {
		return before, err
	}
	for _, key := range keys {
		row := *m
		row.only = id + " = " + literalSQL(key)
		if got, err := row.Outcome(nil); err != nil || got.Err != "" {
			return got.Err, err
		}
	}
	return "", errors.New("SQLite fails for a row, and for none of them alone")
}

// onePass reports whether the update s, whose rows m reads, changes each row before it reads the next: it
// sets no column by which it reads, and has no subquery and no RETURNING.
func (m *JoinModel) onePass(s *stmt.Update) bool {
	key, _ := AccessKey(m.tables[0].Columns, m.tables[0].Indexes, m.Outer)
	return len(s.Subqueries) == 0 && !s.Returning.Present() && !slices.ContainsFunc(s.Set, func(a stmt.Assignment) bool {
		return slices.ContainsFunc(key, func(k IndexKeyColumn) bool {
			return asciiFold(m.tables[0].Columns[k.Position].Name) == asciiFold(a.Column.Value)
		})
	})
}

// Judge the error of the engine for the write, or "", its refusal, or "", and the event of the write, or
// nil, before SQLite runs it. It gives what differs, or "".
func (w *OrWrite) Judge(err, refused string, event map[string]string) string {
	if w.refusal != "" || refused != "" {
		if w.refusal == "" || !strings.HasPrefix(asciiFold(strings.TrimPrefix(refused, "s4ql: not supported: ")), asciiFold(w.refusal)) {
			return fmt.Sprintf("the rules refuse it with %q", w.refusal)
		}
		return ""
	}
	if err != w.Err {
		return fmt.Sprintf("the rows of its condition the error %q", w.Err)
	}
	if err != "" {
		return ""
	}
	if event != nil && !w.model.Unsure {
		access, index := w.model.OuterAccess()
		if event["statement.access"] != access || event["statement.index"] != index {
			return fmt.Sprintf("the write reads its rows by the access %v %q, and the model by %v %q", event["statement.access"], event["statement.index"], access, index)
		}
	}
	return ""
}

// Kinds counts with count what the write reached.
func (w *OrWrite) Kinds(count func(string)) {
	if w.refusal != "" {
		count(w.write + " that the rules refuse")
		return
	}
	kind := strings.TrimSuffix(w.write, " and RETURNING")
	if w.model.correlated || w.sets != nil {
		if w.Err == "" {
			w.model.lateralForms(count)
		}
		if w.sets != nil {
			count(kind + " in SET")
			if w.Err == "" {
				w.sets.lateralForms(count)
			}
		}
	} else if HasSet(w.model.q) && w.Err == "" {
		w.model.bodies(count)
	}
	switch {
	case w.Err != "":
		count(kind + " that fails")
	case len(w.keys) == 0:
		count(kind + " that changes no row")
	default:
		count(kind)
		if w.computes {
			count(kind + " that computes a value")
		}
		if kind != w.write {
			count(w.write)
		}
	}
}

// outsideSubqueries gives the index of the first part in src that stands in no parentheses, or -1.
func outsideSubqueries(src, part string) int {
	depth := 0
	for i := range len(src) {
		switch {
		case src[i] == '(':
			depth++
		case src[i] == ')':
			depth--
		case depth == 0 && strings.HasPrefix(src[i:], part):
			return i
		}
	}
	return -1
}
