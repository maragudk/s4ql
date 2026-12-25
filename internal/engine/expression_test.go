package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// expressed reports whether s is a statement with an arithmetic expression: in the SET of an update,
// or in a condition of its WHERE or of the WHERE of a subquery, also as an element of IN of a list.
// The select list of a select is not counted.
func expressed(s stmt.Statement) bool {
	var where []stmt.Condition
	var subqueries []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Update:
		where, subqueries = s.Where, s.Subqueries
		for _, a := range s.Set {
			if a.Value.Expression.Present() {
				return true
			}
		}
	case *stmt.Delete:
		where, subqueries = s.Where, s.Subqueries
	}
	for _, q := range subqueries {
		where = append(where[:len(where):len(where)], q.Where...)
	}
	for _, c := range where {
		if c.Expression.Present() || c.Value.Expression.Present() || slices.ContainsFunc(c.List, func(e stmt.Term) bool { return e.Expression.Present() }) {
			return true
		}
	}
	return false
}

// unlistedSites of the statement s: its [stmttest.ArithmeticSites] but those of the select list, which
// a select computes for the rows that it gives, by rules that the checks of SET and of the WHERE do
// not model.
func unlistedSites(s stmt.Statement) []stmttest.ArithmeticSite {
	return slices.DeleteFunc(stmttest.ArithmeticSites(s), func(site stmttest.ArithmeticSite) bool { return site.Result > 0 })
}

// conditionTerms of the conditions where: the value of each, or the elements of IN, and the
// arithmetic expression or the value that it tests, as a term, where it tests one, in the order of
// the text.
func conditionTerms(where []stmt.Condition) []stmt.Term {
	var terms []stmt.Term
	for _, c := range where {
		tested := stmt.Term{Expression: c.Expression, Span: c.Expression.Span}
		switch {
		case c.TestsValue():
			terms = append(terms, c.Tested, c.Value)
		case !c.Expression.Present():
			terms = append(terms, c.Value)
		case c.ValueFirst:
			terms = append(terms, c.Value, tested)
		default:
			terms = append(terms, tested, c.Value)
		}
		// The elements of IN, after the side that it tests; its Value is the zero Term.
		terms = append(terms, c.List...)
	}
	return terms
}

// conditionParameters of the condition c: the numbers of its parameters, in the order of the text,
// but those of a subquery.
func conditionParameters(c stmt.Condition) []int {
	var ps []int
	for _, t := range conditionTerms([]stmt.Condition{c}) {
		ps = append(ps, termParameters(t)...)
	}
	return ps
}

// termParameters of the term t: the number of its parameter, or those of its arithmetic expression in
// the order of the text, but those of a subquery.
func termParameters(t stmt.Term) []int {
	if t.Parameter > 0 {
		return []int{t.Parameter}
	}
	return expressionParameters(t.Expression)
}

// expressionParameters of the expression e, in the order of the text.
func expressionParameters(e stmt.Expression) []int {
	if e.Kind == stmt.ExprParameter {
		return []int{e.Parameter}
	}
	var ps []int
	for _, o := range e.Operands {
		ps = append(ps, expressionParameters(o)...)
	}
	return ps
}

// conditionColumns of the condition c: the column that it tests, or the columns of the expression that
// it tests, and the columns of its value, in the order of the text.
func conditionColumns(c stmt.Condition) []stmt.Name {
	var names []stmt.Name
	if !c.Expression.Present() {
		names = append(names, c.Column)
	}
	for _, t := range conditionTerms([]stmt.Condition{c}) {
		names = append(names, expressionColumns(t.Expression)...)
	}
	return names
}

// expressionColumns of the expression e, in the order of the text.
func expressionColumns(e stmt.Expression) []stmt.Name {
	if e.Kind == stmt.ExprColumn {
		return []stmt.Name{e.Column}
	}
	var names []stmt.Name
	for _, o := range e.Operands {
		names = append(names, expressionColumns(o)...)
	}
	return names
}

// The kinds of the calls with arithmetic that [pair.checkArithmetic] decides without SQLite.
const (
	excusedArithmeticType = "arithmetic refused by the rule of exact types"
	excusedEvaluation     = "evaluation error that SQLite's result of its operator justifies"
	// modeledDue is the kind of a select with arithmetic whose due errors [pair.due] decides by the
	// range of the model's access.
	modeledDue = "arithmetic of a select whose due errors the model's access decides"
)

// checkArithmetic of the call c of the statement s with arithmetic, with the arguments args as SQLite
// binds them, whose answer of the engine is got, against s4ql's rules for arithmetic, independently
// of the engine. A statement that SQLite does not prepare gets SQLite's error, which the caller
// compares. Otherwise:
//
//   - "Not supported" must be a refusal of [arithmeticRefusals], and one of them must come if there are
//     any: the engine may give any of them, since their order is the engine's own, which its own tests
//     pin. A refusal comes before anything is computed or read, so where one is due nothing else may
//     come but SQLite's `string or blob too big` of a literal or an argument, which the engine
//     measures before some of the refusals, as [pair.leafTooLong] says.
//   - An evaluation error must be justified by SQLite: SQLite's result of the failing operator alone,
//     on its operands, must show the quirk that s4ql refuses, for a row that the documented rule may
//     evaluate, as [pair.justify] says, and the error of a subquery that found a second row must be at
//     the first that finds two rows, as [subqueryCall.rowsError] says. The call is not run in SQLite,
//     and nothing changed. An update or a delete in a read-only transaction computes nothing, so it
//     never has one.
//   - Where the engine gives no error, no evaluation error was due, as [pair.due] says.
//   - Before both, an update or a delete without a subquery is judged by the rules of order, as
//     [pair.writeOrder] says, whatever the engine gives, and the two rules above judge only what it
//     leaves undecided. A select, and an update or a delete with a subquery, is judged so by the
//     expressions without a column that come before any row, as [pair.constantOrder] says, where
//     no refusal is due.
//
// It gives the kind of excuse if the rule decides the call, or "", and what differs, or "".
func (p *pair) checkArithmetic(c stmttest.Call, s stmt.Statement, args []any, got answer) (excuse, failure string) {
	t, o := p.t, p.o
	t.Helper()
	if len(args) != s.Parameters() {
		return "", ""
	}
	if err := o.prepare(t, c.Src); err != nil {
		// An update or a delete with two subqueries of * of more than one column, which SQLite does not
		// prepare, and s4ql refuses, as [wideRule] says.
		if rule := wideRule(t, o, s, err); rule != "" {
			if got.err != "not supported" || got.message != rule {
				return excusedType, fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and the rule %q", c.Src, args, got, rule)
			}
			return excusedType, ""
		}
		return "", ""
	}
	refusals := arithmeticRefusals(t, o, s, args, p.readOnly)
	if len(refusals) > 0 && got.err != "not supported" && !p.refusedForLength(s, args, got) {
		return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and the rules refuse it first with one of %q", c.Src, args, got, refusals)
	}
	constant := false
	if len(refusals) == 0 {
		var why string
		if constant, why = p.constantOrder(c, s, args, got); why != "" {
			return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and %v", c.Src, args, got, why)
		}
	}
	switch got.err {
	case "not supported":
		if !slices.Contains(refusals, got.message) {
			return excusedArithmeticType, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, and the rules %q", c.Src, args, got.message, refusals)
		}
		return excusedArithmeticType, ""
	case evaluationError:
		excuse := excusedEvaluation
		if subqueryRowsOf(got) {
			excuse = excusedSubqueryRows
		}
		if _, isSelect := s.(*stmt.Select); p.readOnly && !isSelect {
			// An update or a delete in a read-only transaction computes nothing, and gives SQLite's
			// error for the write.
			return excuse, fmt.Sprintf("%q with the arguments %#v: the engine gives %q in a read-only transaction", c.Src, args, got.message)
		}
		if constant {
			return excuse, ""
		}
		if decided, _, why := p.writeOrder(c, s, args, got, false); decided {
			if why != "" {
				return excuse, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, and %v", c.Src, args, got.message, why)
			}
			return excuse, ""
		}
		if why := p.justify(s, args, got.eval); why != "" {
			return excuse, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, which %v", c.Src, args, got.message, why)
		}
		if sel, ok := s.(*stmt.Select); ok && p.computed == nil && !p.i.e.Forced() && p.modelled(c, sel) {
			return excuse, p.firstDue(c, sel)
		}
		return excuse, ""
	case "":
		if decided, _, why := p.writeOrder(c, s, args, got, false); decided {
			if why != "" {
				return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and %v", c.Src, args, got, why)
			}
			return "", ""
		}
		if due := p.due(s, args, readEvery(s, args, c.Query, got)); due != "" {
			return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and %v", c.Src, args, got, due)
		}
		if sel, ok := s.(*stmt.Select); ok && sel.Limited() && sel.OrderBy != nil && len(got.rows) > 0 {
			// A row that fails, and whose place in the order is before that of a row that the engine gave, fails first.
			r, err := stmttest.Raise(c.Src, o.limit)
			is.NotError(t, err, c.Src)
			if stray := o.strays(t, r, args, got.rows, stmttest.ShowsOne(sel)); stray != "" {
				return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and %v", c.Src, args, got, stray)
			}
		}
	default:
		if _, _, why := p.writeOrder(c, s, args, got, false); why != "" {
			return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and %v", c.Src, args, got, why)
		}
	}
	return "", ""
}

// firstDue runs the call c of the select s, which has an error of an operator and which [stmttest.JoinModel] holds,
// again, and gives what is wrong with its answer by the model, or "": the error must be the first that the rows of
// the access have, in the direction of the event.
func (p *pair) firstDue(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	var event map[string]string
	if p.i.events != nil {
		p.i.events.keep(true)
	}
	got := p.i.queryValues(c.Src, values(c.Args))
	if p.i.events != nil {
		event = p.i.events.keep(false)
	}
	return judgeJoin(p.t, p.o, c, s, got, event, nil, nil)
}

// leafTooLong reports whether a literal or an argument of the select, the update, the delete, or the
// upsert s, with the arguments args, is a text or a blob longer than the length limit of the pair, for
// which the engine may give SQLite's `string or blob too big` where a refusal is due. It accepts more
// than the engine's order. The engine measures an argument and a literal alone with the lengths,
// before the refusals of types, of a LIMIT, and of the order, and a literal inside an expression when
// it binds the expression: one of SET before the types of SET, and one of WHERE after them, among the
// refusals of WHERE in the order of the text. So for `update t set s = 1 where s = lower('<too
// long>')` the engine refuses the type of SET, and the check would also accept the error of the
// length.
func (p *pair) leafTooLong(s stmt.Statement, args []any) bool {
	limit := p.i.limit
	if limit == 0 {
		return false
	}
	if slices.ContainsFunc(args, func(a any) bool { return byteLength(a) > limit }) {
		return true
	}
	var terms []stmt.Term
	var roots []stmt.Expression
	switch s := s.(type) {
	case *stmt.Insert:
		set, where := stmttest.UpsertClause(s.Conflict)
		terms = slices.Clone(s.Values)
		for _, a := range set {
			terms = append(terms, a.Value)
		}
		for _, c := range where {
			terms, roots = append(append(terms, c.Value), c.List...), append(roots, c.Expression)
		}
	case *stmt.Select:
		// The engine measures the literals of the select list, alone and in an expression, before
		// its refusals of types.
		for _, r := range s.Results {
			terms = append(terms, r.Value)
		}
		for _, c := range s.Where {
			terms = append(append(terms, c.Value), c.List...)
		}
		terms = append(terms, subqueryTerms(s)...)
	default:
		terms = changeTerms(s)
	}
	if _, ok := s.(*stmt.Insert); !ok {
		for _, site := range unlistedSites(s) {
			roots = append(roots, site.Root)
		}
		for _, q := range subqueriesIn(s) {
			if q.HasAggregate() || len(q.GroupBy) > 0 {
				for _, r := range q.Results {
					terms = append(terms, r.Value)
				}
			}
		}
	}
	for _, v := range terms {
		roots = append(roots, v.Expression)
	}
	return slices.ContainsFunc(terms, func(v stmt.Term) bool { return byteLength(v.Value) > limit }) ||
		slices.ContainsFunc(roots, func(e stmt.Expression) bool { return longestLiteral(e) > limit })
}

// arithmeticRefusals of the select, the update, or the delete s with arithmetic, which SQLite
// prepares, with the arguments args as SQLite binds them, on the database of o: every "not supported"
// that s4ql's rules give for it, whatever their order, as [stmttest.ArithmeticRefusals] gives them.
func arithmeticRefusals(t testing.TB, o *oracle, s stmt.Statement, args []any, readOnly bool) []string {
	t.Helper()
	name, columns := o.tableOf(t, s)
	return stmttest.ArithmeticRefusals(name, columns, s, args, readOnly, func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) })
}

// computedTerms of the values that the engine computed for the subqueries of the statement of the
// pair, as literals, or nil where it computed none.
func (p *pair) computedTerms() []stmt.Term {
	if p.computed == nil {
		return nil
	}
	var terms []stmt.Term
	for _, v := range p.computed {
		terms = append(terms, valueTerm(v))
	}
	return terms
}

// rows reports whether SQLite gives a row for the query src with the arguments args, which must not
// fail.
func (p *pair) rows(src string, args []any) bool {
	p.t.Helper()
	a := p.o.run(p.t, src, args...)
	if a.err != "" {
		p.t.Fatalf("%q: SQLite gives %v", src, a.err)
	}
	return len(a.rows) > 0
}

// finds is the [stmttest.Finds] of SQLite.
func (p *pair) finds(src string, args []any) (found, malformed bool) {
	p.t.Helper()
	a := p.o.run(p.t, src, args...)
	if malformed = a.err == "1/1: malformed JSON"; a.err != "" && !malformed {
		p.t.Fatalf("%q: SQLite gives %v", src, a.err)
	}
	return len(a.rows) > 0, malformed
}

// quirkRows of the operator n of the site of the statement s, with the arguments args, of the kind:
// whether SQLite shows the quirk of n, as [stmttest.QuirkQuery] says, for a row that the conditions
// of [stmttest.SiteGuard] hold for, and, if access.must and the site is of a WHERE, that the access
// reads: the range of the model's access, access.conditions, where access.modeled, and otherwise
// every condition that may serve the access. A subquery of the statement has the value that the
// engine computed, where it computed them.
func (p *pair) quirkRows(s stmt.Statement, site stmttest.ArithmeticSite, n stmt.Expression, kind error, args []any, access accessGuard) bool {
	p.t.Helper()
	_, where := tableWhere(s)
	if site.Sub > 0 {
		where = subqueriesIn(s)[site.Sub-1].Where
	}
	var guard []stmt.Condition
	if site.Set < 0 && site.Result == 0 && access.must {
		if access.modeled && site.Sub == 0 {
			guard = slices.Clone(access.conditions)
		} else {
			for _, c := range where {
				// IN and NOT IN of a list serve no access.
				if !isIn(c) && !c.Expression.Present() && !c.Value.Expression.PerRow() {
					guard = append(guard, c)
				}
			}
		}
	}
	guard = append(guard, stmttest.SiteGuard(s, site)...)
	src, bound := stmttest.QuirkQuery(s, site, n, kind, guard, p.computedTerms(), args)
	if textIn(s) {
		// A text of the conditions of the guard that SQLite finds too long shows the quirk for no row:
		// such a statement fails in SQLite, and the rules of text judge it, as [pair.textDifference]
		// says. An evaluation error that it would justify is then not justified, and fails.
		if a := p.o.run(p.t, src, bound...); a.err == tooBig {
			return false
		}
	}
	return p.rows(src, bound)
}

// accessGuard of [pair.quirkRows]: whether a row must be one that the access reads, and, where
// modeled, the conditions of the range of the model's access, as [pair.modelGuard] gives them.
type accessGuard struct {
	must, modeled bool
	conditions    []stmt.Condition
}

// modelGuard of the select s with arithmetic, with the arguments args, which the engine ran without
// an error: the conditions that hold for a row that the model's access reads, as
// [stmttest.ChosenAccess] chooses it, and true; or nil and false where the pair has no model's
// access for s, as for a statement that is no select, one with a subquery or a LIMIT, or one that
// the model does not take. The model chooses from the conditions that may serve the access, as the
// rule of the engine says: those that are not computed for each row, each value of arithmetic as the
// value that SQLite gives it.
func (p *pair) modelGuard(s stmt.Statement, args []any) ([]stmt.Condition, bool) {
	sel, ok := s.(*stmt.Select)
	if !ok || sel.Subqueries != nil || sel.Limited() {
		return nil, false
	}
	return p.accessRange(sel, args)
}

// writeGuard of the update or the delete s with arithmetic, with the arguments args, which the
// instance of the pair ran by the rules: the conditions that hold for a row that the model's access
// reads, as [pair.accessRange] gives them for the select of its WHERE, since a write finds its rows
// as a select without ORDER BY and LIMIT does, and true; or nil and false for another statement, one
// with a subquery, whose access depends on its value, and an instance that reads every row.
func (p *pair) writeGuard(s stmt.Statement, args []any) ([]stmt.Condition, bool) {
	switch s.(type) {
	case *stmt.Update, *stmt.Delete:
	default:
		return nil, false
	}
	if subqueried(s) || p.i.e.ScansAll() {
		return nil, false
	}
	sel, selArgs := stmttest.SelectOf(s, args)
	if sel == nil {
		return nil, false
	}
	return p.accessRange(sel, selArgs)
}

// accessRange of the select s with arithmetic and without subqueries, with the arguments args: the
// conditions that hold for a row that the model's access reads, as [stmttest.ChosenAccess] chooses it
// from the conditions that may serve the access, as [pair.reducedSelect] gives them, and true; or
// nil and false where the model does not take it.
func (p *pair) accessRange(sel *stmt.Select, args []any) ([]stmt.Condition, bool) {
	a, ok := p.modelAccess(sel, args)
	return a.Range, ok
}

// modelAccess of the select s with arithmetic and without subqueries, with the arguments args: the
// columns and the indexes of its table, the access that [stmttest.ChosenAccess] chooses from the
// conditions that may serve the access, as [pair.reducedSelect] gives them, and the conditions that
// hold for a row that it reads, nil for every row, and true; or false where the model does not take
// it.
func (p *pair) modelAccess(sel *stmt.Select, args []any) (stmttest.WriteAccess, bool) {
	t, o := p.t, p.o
	t.Helper()
	reduced, ok := p.reducedSelect(sel, args, true)
	if !ok {
		return stmttest.WriteAccess{}, false
	}
	table, columns := o.columns(t, sel.Table.Value)
	if columns == nil {
		return stmttest.WriteAccess{}, false
	}
	_, indexes := o.tableIndexes(t, table, columns)
	a, ok := stmttest.ChosenAccess(columns, indexes, reduced, nil)
	if !ok {
		return stmttest.WriteAccess{}, false
	}
	guard, ok := rangeOf(columns, indexes, a)
	return stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: a, Range: guard}, ok
}

// rangeOf the access a of a table of the columns and the indexes: the conditions that hold for a row
// that it reads, nil for every row, and true; or false for an index that the table does not have.
func rangeOf(columns []stmttest.TableColumn, indexes []stmttest.TableIndex, a stmttest.Access) ([]stmt.Condition, bool) {
	primary := stmttest.KeyOf(columns)
	key := primary
	if a.Index != "" {
		i := slices.IndexFunc(indexes, func(i stmttest.TableIndex) bool { return i.Name == a.Index })
		if i < 0 {
			return nil, false
		}
		key = nil
		for _, c := range indexes[i].Columns {
			key = append(key, c.Position)
		}
		for _, position := range primary {
			if !slices.Contains(key, position) {
				key = append(key, position)
			}
		}
	}
	name := func(position int) stmt.Name { return stmt.Name{Value: columns[position].Name} }
	var guard []stmt.Condition
	switch {
	case a.None:
		// The key is never NULL.
		return []stmt.Condition{{Column: name(primary[0]), Operator: stmt.OpIsNull}}, true
	case a.Full:
		return nil, true
	}
	for i, pin := range a.Pins {
		if pin == nil {
			guard = append(guard, stmt.Condition{Column: name(key[i]), Operator: stmt.OpIsNull})
			continue
		}
		guard = append(guard, stmt.Condition{Column: name(key[i]), Operator: stmt.OpEqual, Value: literalTerm(pin)})
	}
	if a.Lower != nil {
		op := map[bool]stmt.Operator{true: stmt.OpGreater, false: stmt.OpGreaterOrEqual}[a.LowerOpen]
		guard = append(guard, stmt.Condition{Column: name(key[len(a.Pins)]), Operator: op, Value: literalTerm(a.Lower)})
	}
	if a.Upper != nil {
		op := map[bool]stmt.Operator{true: stmt.OpLess, false: stmt.OpLessOrEqual}[a.UpperOpen]
		guard = append(guard, stmt.Condition{Column: name(key[len(a.Pins)]), Operator: op, Value: literalTerm(a.Upper)})
	}
	return guard, true
}

// reducedSelect of the select s with arithmetic and without subqueries, with the arguments args: the
// select of the conditions of s that may serve the access, as the rule of the engine says, those that
// are not computed for each row and are not IN of a list, in their order, and its ORDER BY and LIMIT, with no parameter: each
// value a literal, and, if constants, each expression without a column the literal of the value that
// SQLite gives it, or without those conditions otherwise. It reports false where SQLite gives an
// expression no value of one row.
func (p *pair) reducedSelect(s *stmt.Select, args []any, constants bool) (*stmt.Select, bool) {
	return p.reducedSelectOf(s, args, func(stmt.Expression) bool { return constants })
}

// reducedSelectOf is [pair.reducedSelect] with the conditions whose value is an expression without a
// column for which keep reports true, and without the others. Where s has a select list, it verifies
// that no result or non-alias ORDER BY column is missing, resolves ORDER BY through
// [stmttest.AccessOrder], and clears Results so the reduced select holds no parameters.
func (p *pair) reducedSelectOf(s *stmt.Select, args []any, keep func(stmt.Expression) bool) (*stmt.Select, bool) {
	t, o := p.t, p.o
	t.Helper()
	reduced := *s
	reduced.Where = nil
	if s.Results != nil {
		_, columns := o.columns(t, s.Table.Value)
		if columns == nil {
			return nil, false
		}
		for _, r := range s.Results {
			if r.Column.Raw != "" && stmttest.ColumnOf(columns, r.Column) < 0 {
				return nil, false
			}
			if _, status := stmttest.MissingName(columns, r.Value.Expression); status == stmttest.NameMissing {
				return nil, false
			}
		}
		for _, ob := range s.OrderBy {
			if ob.Result == 0 && stmttest.ColumnOf(columns, ob.Name) < 0 {
				return nil, false
			}
		}
		reduced.OrderBy = stmttest.AccessOrder(s)
		reduced.Results = nil
	}
	if s.Limit.Parameter > 0 {
		if s.Limit.Parameter > len(args) {
			return nil, false
		}
		n, ok := args[s.Limit.Parameter-1].(int64)
		if !ok || n < 0 {
			return nil, false
		}
		reduced.Limit = literalTerm(n)
	}
	for _, c := range s.Where {
		if isIn(c) || c.Expression.Present() || c.Value.Expression.PerRow() || c.Value.Expression.Present() && !keep(c.Value.Expression) {
			// IN and NOT IN of a list serve no access, as a condition computed for each row does not.
			continue
		}
		if slices.ContainsFunc(termParameters(c.Value), func(p int) bool { return p < 1 || p > len(args) }) {
			return nil, false
		}
		switch {
		case c.Value.Expression.Present():
			text, bound := stmttest.ExpressionText(c.Value.Expression, args)
			a := o.run(t, "select "+text, bound...)
			if a.err != "" || len(a.rows) != 1 {
				return nil, false
			}
			v, ok := literalOf(a.rows[0])
			if !ok {
				return nil, false
			}
			c.Value = v
		case c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull:
			c.Value = literalTerm(stmttest.BoundValue(c.Value, args))
		}
		reduced.Where = append(reduced.Where, c)
	}
	return &reduced, true
}

// literalTerm of the value v as SQLite binds it, as a literal of the statement pass.
func literalTerm(v any) stmt.Term {
	switch v := v.(type) {
	case int64:
		return stmt.Term{Value: stmt.Integer(v)}
	case float64:
		return stmt.Term{Value: stmt.Real(v)}
	case string:
		return stmt.Term{Value: stmt.Text(v)}
	case []byte:
		return stmt.Term{Value: stmt.Blob(v)}
	}
	return stmt.Term{Value: stmt.Null{}}
}

// literalOf the text of a value of a row of an answer of SQLite: the literal of its integer, its
// real, its text, or NULL, and true, or false for another text.
func literalOf(text string) (stmt.Term, bool) {
	if text == "null" {
		return stmt.Term{Value: stmt.Null{}}, true
	}
	if strings.HasPrefix(text, `"`) {
		v, err := strconv.Unquote(text)
		return stmt.Term{Value: stmt.Text(v)}, err == nil
	}
	if f, ok := strings.CutPrefix(text, "real "); ok {
		r, err := strconv.ParseFloat(f, 64)
		return stmt.Term{Value: stmt.Real(r)}, err == nil
	}
	i, err := strconv.ParseInt(text, 10, 64)
	return stmt.Term{Value: stmt.Integer(i)}, err == nil
}

// valueTerm of the value v, as a literal of the statement pass.
func valueTerm(v *s4qlpb.Value) stmt.Term {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return stmt.Term{Value: stmt.Integer(v.GetInteger())}
	case s4qlpb.Value_Real_case:
		return stmt.Term{Value: stmt.Real(v.GetReal())}
	case s4qlpb.Value_Text_case:
		return stmt.Term{Value: stmt.Text(v.GetText())}
	case s4qlpb.Value_Blob_case:
		return stmt.Term{Value: stmt.Blob(v.GetBlob())}
	}
	return stmt.Term{Value: stmt.Null{}}
}

// justify the evaluation error ee of the engine for the statement s with the arguments args: what is
// wrong with it, or "", as [stmttest.Justify] says, with the values that the engine computed for the
// subqueries of s. For an update or a delete that the instance ran, a row of its WHERE must be one
// that the model's access reads too, as [pair.writeGuard] gives it, where it gives one, so that a
// write that reads rows outside its access fails here. A select needs no such guard, since
// [pair.checkAccess] compares its access with the model's. The error of a subquery that found a
// second row is judged as [subqueryCall.rowsError] says, by what SQLite finds for the subqueries of
// the call of the pair, and counted.
func (p *pair) justify(s stmt.Statement, args []any, ee *expr.Error) string {
	if ee == nil {
		return "is no *expr.Error"
	}
	if ee.Kind == stmttest.ErrSubqueryRows {
		if _, isSelect := s.(*stmt.Select); p.readOnly && !isSelect {
			return "is of a write in a read-only transaction, which computes nothing"
		}
		if why := p.sub.rowsError(ee.Span.Start); why != "" {
			return why
		}
		p.count("subquery that gave ErrSubqueryRows")
		return ""
	}
	// An access that reads every row gives no condition, and so no guard.
	access, ok := p.writeGuard(s, args)
	if ok {
		p.count("arithmetic of a write whose evaluation error the model's access judges")
	}
	return stmttest.JustifyWithin(s, args, ee.Kind, ee.Op, ee.Span.Start, p.computedTerms(), access, p.rows)
}

// The kinds of [pair.writeOrder]: a write that the rules of order decide, one whose first failure
// was due and came, and each case that they leave to [pair.justify] and [pair.due].
const (
	writeOrderJudged = "exact write errors: an update or a delete judged by the rules of order"
	writeOrderCame   = "exact write errors: the first failure by the rules of order, due and given"
	// writeOrderTooLong is a write that gave SQLite's `string or blob too big` where the walk's first
	// failure is a text with a column that is too long. The message names no operator and no row, so
	// a text that is too long on a later row, or at another operator, passes here too.
	writeOrderTooLong = "exact write errors: a text with a column too long, due and given"
	// writeOrderConstantTooLong is a write that gave SQLite's `string or blob too big` where the walk's
	// first failure is a text without a column that is too long, which the rules compute before any
	// row, or a literal or an argument that is too long, which fails before anything is computed.
	writeOrderConstantTooLong = "exact write errors: a text without a column too long, due and given"
	// writeOrderLongRecord is an update that gave SQLite's `string or blob too big`, another failure
	// than the walk's first, where the new record of a row that it changes before that failure may be
	// too long, whose length the walk does not model exactly.
	writeOrderLongRecord = "exact write errors: loose, a record that may be too long"
	// writeOrderUnmodeled is a write whose access the model does not take.
	writeOrderUnmodeled = "exact write errors: loose, an access that the model does not take"
	// writeOrderForced is a write of an instance that reads by a path that the test forces.
	writeOrderForced = "exact write errors: loose, a path that the test forces"
	// writeOrderUnique is an update that sets the key and gave `UNIQUE constraint failed`, where a
	// row that it changed before the walk's first failure may have met the key of another.
	writeOrderUnique = "exact write errors: loose, a new key that may meet another before the evaluation error"
	// writeOrderRefused is a write whose walk SQLite refuses, as for more arguments or a deeper
	// expression than it takes.
	writeOrderRefused = "exact write errors: loose, a walk that SQLite refuses"
)

// writeOrder judges the evaluation error of the update or the delete s without a subquery, with the
// arguments args, whose answer of the engine is got, by s4ql's rules of order, as
// [stmttest.FirstFailure] walks its rows by the model's access: an evaluation error of the engine must
// be the first failure, at its operator, of its kind, and the engine must give the first failure,
// an evaluation error, `string or blob too big` for a text that is too long, which carries no
// operator, or a NOT NULL constraint of its column, where the walk finds one. It reports
// whether the rules decide the call, whether the call was left loose for a changed row whose new
// record may be too long, and what is wrong, or "". Where twoPass, s is an update whose
// subqueries have been replaced by their values, which the engine reads in two passes, as
// [stmttest.WriteAccess] says. A select, a statement with a subquery, and a write in a read-only
// transaction, which computes nothing, are not decided; nor, each counted, a write that gave `string
// or blob too big` where the walk's first failure is no text that is too long, but the new record of
// a row that it changes before that failure may be, whose length the walk does not model exactly;
// one whose access the model does not take; one of an instance that reads by a path or in a
// direction that the test forces; one whose walk SQLite refuses, as for more arguments or a deeper
// expression than it takes; and an update that sets the key and gave `UNIQUE constraint failed`
// after it changed a row before the walk's first failure, whose new key the walk does not look up.
func (p *pair) writeOrder(c stmttest.Call, s stmt.Statement, args []any, got answer, twoPass bool) (bool, bool, string) {
	switch s.(type) {
	case *stmt.Update, *stmt.Delete:
	default:
		return false, false, ""
	}
	if subqueried(s) || p.readOnly {
		return false, false, ""
	}
	// Without the model's access, or with a path or a direction that the test forces, the walk decides
	// an expression without a column that fails, which comes before any row, and nothing else.
	forced := p.i.e.Forced() || p.i.e.Directed()
	var access *stmttest.WriteAccess
	if table, where := tableWhere(s); table.Raw != "" && !forced && whereParamsInBounds(where, len(args)) {
		if a, ok := p.modelAccess(&stmt.Select{Table: table, Where: where}, args); ok {
			a.TwoPass = twoPass
			access = &a
		}
	}
	// The queries of the walk are longer than the length limit, which bounds the text of a statement
	// too, so they run without it, and the walk measures its texts against the limit itself.
	refused := false
	walked, err := stmttest.FirstFailure(access, s, args, p.o.limit, p.walkQuery(&refused))
	switch {
	case errors.Is(err, stmttest.ErrNoAccess) && forced:
		p.count(writeOrderForced)
		return false, false, ""
	case errors.Is(err, stmttest.ErrNoAccess):
		p.count(writeOrderUnmodeled)
		return false, false, ""
	case err != nil && refused:
		p.count(writeOrderRefused)
		return false, false, ""
	case err != nil:
		p.t.Fatalf("the walk of %q with %#v: %v", c.Src, args, err)
	}
	f := walked.First
	_, isUpdate := s.(*stmt.Update)
	switch {
	case got.err == tooBig && f != nil && f.Kind == expr.ErrTooLong && f.Constant:
		p.count(writeOrderConstantTooLong)
		p.count(writeOrderCame)
	case got.err == tooBig && f != nil && f.Kind == expr.ErrTooLong:
		p.count(writeOrderTooLong)
		p.count(writeOrderCame)
	case got.eval == nil && f != nil && f.Own() != "" && gave(got, f):
		p.count(writeOrderCame)
	case got.err == tooBig && walked.LongRecord:
		p.count(writeOrderLongRecord)
		return false, true, ""
	case got.err == tooBig && f == nil:
		return true, false, "by the rules of order the statement fails nowhere"
	case got.err == tooBig:
		return true, false, fmt.Sprintf("by the rules of order the first failure is %v", f)
	case got.err == evaluationError:
		ee := got.eval
		switch {
		case ee == nil:
			return true, false, "is no *expr.Error"
		case f == nil:
			return true, false, "by the rules of order the statement fails nowhere"
		case f.Kind == nil || ee.Kind != f.Kind || ee.Op.String() != f.Op.String() || ee.Function != f.Function || ee.Span.Start != f.Offset:
			return true, false, fmt.Sprintf("by the rules of order the first failure is %v", f)
		}
		p.count(writeOrderCame)
	case f == nil:
	case f.Kind == nil && strings.HasPrefix(got.err, "19/1299: ") && strings.HasSuffix(got.err, "."+f.NotNull):
		p.count(writeOrderCame)
	case isUpdate && f.Changed > 0 && strings.Contains(got.err, "UNIQUE constraint failed"):
		p.count(writeOrderUnique)
		return false, false, ""
	default:
		return true, false, fmt.Sprintf("by the rules of order %v was due", f)
	}
	p.count(writeOrderJudged)
	return true, false, ""
}

// whereParamsInBounds reports whether every parameter referenced in where is within 1..n.
func whereParamsInBounds(where []stmt.Condition, n int) bool {
	for _, c := range where {
		if slices.ContainsFunc(conditionParameters(c), func(p int) bool { return p < 1 || p > n }) {
			return false
		}
	}
	return true
}

// walkQuery gives the query of the walks of [stmttest.FirstFailure] and the functions beside it: a
// select of SQLite without the length limit, which bounds the text of a statement too, where the
// queries of a walk are longer, so that the walk measures its texts against the limit itself. It
// sets refused, where it is not nil, when SQLite refuses a query.
func (p *pair) walkQuery(refused *bool) func(src string, args []any) ([]string, error) {
	return func(src string, args []any) ([]string, error) {
		answer := p.o.unlimited(p.t, src, args...)
		if answer.err != "" {
			if refused != nil {
				*refused = true
			}
			return nil, errors.New(answer.err)
		}
		return answer.rows, nil
	}
}

// constantJudged is a select, or an update or a delete with a subquery, whose first failure is of an
// expression without a column, of the statement or of its first subquery that the rules compute, and
// which gave it, as [pair.constantOrder] judges it.
const constantJudged = "exact constant errors: a select or a statement with a subquery whose constant fails, due and given"

// constantOrder judges the select, or the update or the delete with a subquery, s, with the arguments
// args, whose answer of the engine is got, by s4ql's rules of order for its expressions without a
// column, which come before any row and whatever the rows: those of the statement, SET and then the
// WHERE, in the order of the text, and then those of its first subquery that the rules compute, as
// [uncomputedOf] says, before the subquery reads a row, as [stmttest.ConstantFailure] gives the
// first failure among each. Where one fails, the engine must give that failure: `string or blob too
// big` for a text that is too long, which carries no operator, or the evaluation error at its operator.
// It reports whether the rules decide the call, and what is wrong, or "". An update or a delete
// without a subquery is left to [pair.writeOrder], one in a read-only transaction computes nothing,
// and a statement with a literal or an argument that is too long, which fails before anything is
// computed, as [pair.leafTooLong] says, is not decided; nor where no such constant fails, nor a later
// subquery, which comes after the rows of the first; nor, counted, where SQLite refuses a query of
// the walk, as for more arguments or a deeper expression than it takes.
func (p *pair) constantOrder(c stmttest.Call, s stmt.Statement, args []any, got answer) (bool, string) {
	switch s.(type) {
	case *stmt.Select:
	case *stmt.Update, *stmt.Delete:
		if !subqueried(s) || p.readOnly {
			return false, ""
		}
	default:
		return false, ""
	}
	if p.leafTooLong(s, args) {
		return false, ""
	}
	refused := false
	query := p.walkQuery(&refused)
	f, err := stmttest.ConstantFailure(s, args, p.o.limit, query)
	if err != nil && refused {
		p.count(writeOrderRefused)
		return false, ""
	}
	if err != nil {
		p.t.Fatalf("the constants of %q with %#v: %v", c.Src, args, err)
	}
	uncomputed := uncomputedOf(s, args)
	for _, q := range subqueriesIn(s) {
		if f != nil {
			break
		}
		if uncomputed(q) {
			continue
		}
		if f, err = stmttest.ConstantFailure(&q, args, p.o.limit, query); err != nil && refused {
			p.count(writeOrderRefused)
			return false, ""
		}
		if err != nil {
			p.t.Fatalf("the constants of the subquery %q with %#v: %v", c.Src[q.Span.Start:q.Span.End], args, err)
		}
		break
	}
	if f == nil {
		return false, ""
	}
	if !gave(got, f) {
		return true, fmt.Sprintf("by the rules of order the first failure is %v", f)
	}
	p.count(constantJudged)
	return true, ""
}

// gave reports whether the answer got of the engine is the failure f of an expression, as the rules
// of order find it: SQLite's own error where it has one, as [stmttest.Failure.Own] says, whose message
// names no operator, or the evaluation error of the kind of f at its operator, or its function, and
// offset.
func gave(got answer, f *stmttest.Failure) bool {
	if own := f.Own(); own != "" {
		return got.err == own
	}
	return got.err == evaluationError && got.eval != nil &&
		got.eval.Kind == f.Kind && got.eval.Op.String() == f.Op.String() && got.eval.Function == f.Function && got.eval.Span.Start == f.Offset
}

// changedBefore reports whether the update u, with the arguments args, which failed with the
// evaluation error ee at an operator of its SET, changed a row before the row that failed, by
// SQLite's rows: whether its WHERE holds for a row, and the first such row in the order of the key,
// which the update changes first, shows the quirk of no operator of SET. An update with a subquery
// is left out.
func (p *pair) changedBefore(u *stmt.Update, args []any, ee *expr.Error) bool {
	t := p.t
	t.Helper()
	if ee == nil || u.Subqueries != nil {
		return false
	}
	// The length limit fails no row here, as the row that failed was the first that did.
	rows := func(src string, args []any) bool {
		a := p.o.unlimited(t, src, args...)
		if a.err != "" {
			t.Fatalf("%q: SQLite gives %v", src, a.err)
		}
		return len(a.rows) > 0
	}
	first, firstArgs := stmttest.SelectText(&stmt.Select{Table: u.Table, Where: u.Where}, args, " order by "+p.keyOrder(u.Table)+" limit 1")
	if !rows(first, firstArgs) {
		return false
	}
	inSet := false
	for _, site := range stmttest.ArithmeticSites(u) {
		if site.Set < 0 {
			continue
		}
		for _, n := range stmttest.Operators(site.Root) {
			if n.Span.Start == ee.Span.Start && n.Kind.String() == ee.Op.String() {
				inSet = true
			}
			for _, kind := range stmttest.KindsOf(n) {
				quirk, bound := stmttest.Quirk(n, kind, args)
				reached, reachedArgs := stmttest.ComputedWhere(site.Root, n, args)
				quirk, bound = quirk+reached, append(bound, reachedArgs...)
				if rows("select 1 from ("+first+") where "+quirk, append(slices.Clone(firstArgs), bound...)) {
					return false
				}
			}
		}
	}
	return inSet
}

// due is what evaluation error was due for the statement s, with the arguments args, which the engine
// ran without one, or "": each expression without a column of the statement, and of a subquery that
// it computed, is computed, and so is each expression of a condition for a row that the access reads
// and that every condition before it holds for, and each of SET for a row that the WHERE holds for,
// so SQLite's result of none of their operators may show a quirk there, as [pair.quirkRows] says.
// The rows that the access reads are those of the model's access for a select, as [pair.modelGuard]
// gives it, and otherwise those that every condition that may serve the access holds for. A subquery
// reads only up to its second row, and a select with LIMIT only up to its last, which their access
// and their order decide, so neither has a due error for a row, but a select with LIMIT that read every row of its
// access, as everyRow reports, which it does where it gave fewer rows than its LIMIT: its rows are
// those of the range of the model's access, as [pair.accessRange] gives it, where the model takes
// it. A subquery with LIMIT 0 gives NULL and computes nothing, also no expression without a column.
func (p *pair) due(s stmt.Statement, args []any, everyRow bool) string {
	sel, isSelect := s.(*stmt.Select)
	limited := isSelect && sel.Limited() && !everyRow
	computed := !subqueried(s) || p.computed != nil
	subs := subqueriesIn(s)
	access := accessGuard{must: true}
	switch {
	case isSelect && sel.Limited() && everyRow:
		p.count("arithmetic: select with LIMIT that gave fewer rows than its LIMIT, whose due errors its access decides")
		if sel.Subqueries == nil {
			access.conditions, access.modeled = p.accessRange(sel, args)
		}
	default:
		if access.conditions, access.modeled = p.modelGuard(s, args); access.modeled {
			p.count(modeledDue)
		}
	}
	for _, site := range unlistedSites(s) {
		switch {
		case !site.Root.PerRow() && site.Sub > 0 && (!computed || limitZero(subs[site.Sub-1].Limit, args)):
			continue
		case site.Root.PerRow() && (site.Sub > 0 || !computed || limited):
			continue
		}
		for _, n := range stmttest.Operators(site.Root) {
			for _, kind := range stmttest.KindsOf(n) {
				if p.quirkRows(s, site, n, kind, args, access) {
					return fmt.Sprintf("SQLite shows the quirk of %v of %v at offset %v for a row that the rule evaluates", kind, n.Kind, n.Span.Start)
				}
			}
		}
	}
	return ""
}

// readEvery reports whether the select s with LIMIT, with the arguments args, whose answer of the
// engine is got, through Query if query, read every row of its access: whether it gave fewer rows
// than its LIMIT, which stops the reading only once it has given its last row.
func readEvery(s stmt.Statement, args []any, query bool, got answer) bool {
	sel, ok := s.(*stmt.Select)
	if !ok || !sel.Limited() || !query || got.err != "" {
		return false
	}
	n, ok := stmttest.BoundValue(sel.Limit, args).(int64)
	return ok && int64(len(got.rows)) < n
}

// limitZero reports whether the term of a LIMIT, with the arguments args, is the integer 0; a LIMIT
// that the select does not have is not.
func limitZero(limit stmt.Term, args []any) bool {
	return stmttest.BoundValue(limit, args) == int64(0)
}

// arithmeticRows of the table n of [arithmeticSetUp], with the edges of each type and NULL.
var arithmeticRows = []stmttest.Call{
	{Src: "insert into n values (1, 0, 10, 0.5, 'a', x'01', 1)", Supported: true},
	{Src: "insert into n values (2, 1, 20, -2.5, 'b', x'02', 2)", Supported: true},
	{Src: "insert into n values (3, -1, null, 1e308, 'c', null, 3)", Supported: true},
	{Src: "insert into n values (4, 9223372036854775807, 30, null, null, x'04', 4)", Supported: true},
	{Src: "insert into n values (5, -9223372036854775808, 40, 2.0, 'e', x'05', 5)", Supported: true},
	{Src: "insert into n values (6, null, 50, -0.0, 'f', x'06', 6)", Supported: true},
}

// arithmeticSetUp is the table n of the differential tests of arithmetic: a column of each type, an
// index on an INT and one on a REAL column, and [arithmeticRows]; and the tables of [keyChanges].
var arithmeticSetUp = slices.Concat([]stmttest.Call{
	{Src: "create table n (k int primary key, i int, j integer, r real, s text, b blob, u int not null) strict, without rowid", Supported: true},
	{Src: "create index n_i on n (i)", Supported: true},
	{Src: "create index n_r on n (r desc)", Supported: true},
}, arithmeticRows, []stmttest.Call{
	// The tables of [keyChanges]: an integer key and a real one, each with an index that runs with the
	// key and one that runs against it.
	{Src: "create table m (k int primary key, a int, b int) strict, without rowid", Supported: true},
	{Src: "create index m_a on m (a)", Supported: true},
	{Src: "create index m_b on m (b)", Supported: true},
	{Src: "insert into m values (1, 10, -1)", Supported: true},
	{Src: "insert into m values (2, 20, -2)", Supported: true},
	{Src: "insert into m values (3, 30, -3)", Supported: true},
	{Src: "insert into m values (4, 40, -4)", Supported: true},
	{Src: "create table q (k real primary key, a real, b real) strict, without rowid", Supported: true},
	{Src: "create index q_a on q (a)", Supported: true},
	{Src: "create index q_b on q (b)", Supported: true},
	{Src: "insert into q values (1.0, 10.0, -1.0)", Supported: true},
	{Src: "insert into q values (2.0, 20.0, -2.0)", Supported: true},
	{Src: "insert into q values (3.0, 30.0, -3.0)", Supported: true},
	{Src: "insert into q values (4.0, 40.0, -4.0)", Supported: true},
})

// keyChanges are calls of [arithmeticCases] that change the key with arithmetic or a copy of a
// column, on the tables m, of an integer key, and q, of a real one, of [arithmeticSetUp]: each SET
// without a WHERE, with one on the key, and with one on each index, with and without RETURNING, each
// in a transaction that is rolled back, so that each starts from the same rows. SQLite changes the
// rows of an update that changes the key in the order of the key, as s4ql does, whatever the access,
// so the two give the same `UNIQUE constraint failed` and the same rows.
func keyChanges() []stmttest.Call {
	var calls []stmttest.Call
	for _, table := range []string{"m", "q"} {
		for _, set := range []string{"k = k + 1", "k = k - 1", "k = -k", "k = 6 - k", "k = k * 2", "k = k + 10", "k = k - 10",
			"k = a", "k = b", "a = k, k = a", "k = k + 1, a = k", "a = k + 1, k = a / 10"} {
			for _, where := range []string{"", " where k > 1", " where a >= 20", " where b <= -2", " where b >= -3 and a > 10"} {
				for _, returning := range []string{"", " returning *"} {
					calls = append(calls, stmttest.Call{Src: "begin"}, stmttest.Call{Src: "update " + table + " set " + set + where + returning}, stmttest.Call{Src: "rollback"})
				}
			}
		}
	}
	return append(calls, stmttest.Call{Src: "update m set k = k + 10 returning *"}, stmttest.Call{Src: "update q set k = -k"})
}

// arithmeticCases of the differential tests of arithmetic, run in their order on the rows of
// [arithmeticSetUp], each through Exec and through Query, and then those of [keyChanges]. A call whose
// text is "begin", "begin read only", "commit", or "rollback" begins or ends a transaction of the pair.
var arithmeticCases = slices.Concat([]stmttest.Call{
	// Each operator, in SET and on both sides of a comparison, with constants and per row.
	{Src: "select k from n where i + 1 = 2"},
	{Src: "select k from n where 2 = i + 1"},
	{Src: "select k from n where j - 5 > 10"},
	{Src: "select k from n where 10 >= j - 5"},
	{Src: "select k from n where j * 2 <= 40"},
	{Src: "select k from n where j / 3 < 10"},
	{Src: "select k from n where r * 2 > 0.0"},
	{Src: "select k from n where r / 2 != 0.25"},
	{Src: "select k from n where -j < -20"},
	{Src: "select k from n where -r <= 0.0"},
	{Src: "select k from n where k = 1 + 1"},
	{Src: "select k from n where k > ? * 2", Args: []any{int64(1)}},
	{Src: "select k from n where k < 10 / ?", Args: []any{int64(3)}},
	{Src: "select k from n where k = ? - 1", Args: []any{nil}},
	{Src: "select k from n where r = 1.5 - 1", Args: nil},
	{Src: "select k from n where i = j / 10 - 1"},
	{Src: "select k from n where j / 10 = k"},
	{Src: "select k from n where j * 2 < u * 15"},
	{Src: "select k from n where r * 2 < j * 1.0"},
	{Src: "select k from n where k = u"},
	{Src: "select k from n where j > i"},
	{Src: "select k from n where s = s and b <= b"},
	{Src: "update n set j = j + 1 where k = 1"},
	{Src: "update n set j = j - k, u = u * 2 where k > 1 returning *"},
	{Src: "update n set r = r / 2 returning k, r"},
	{Src: "update n set r = -r where k = 2 returning r"},
	{Src: "update n set j = -j * ? where k < 3", Args: []any{int64(3)}},
	{Src: "update n set r = j * 0.5, j = k + 100 where k = 2 returning *"},
	{Src: "update n set i = j where k = 6"},
	{Src: "update n set s = s, b = b, r = r where k = 1 returning *"},
	{Src: "delete from n where j - 100 = k returning k"},
	{Src: "insert into n values (2, 1, 20, -2.5, 'b', x'02', 2)"},

	// Every pair of types: an expression of each type compared with and set into a column of each.
	{Src: "select k from n where i = 1.0 * 1"},
	{Src: "select k from n where r = 1 + 1"},
	{Src: "select k from n where s = 1 + 1"},
	{Src: "select k from n where b = 1.5 * 2"},
	{Src: "select k from n where s = k + 1"},
	{Src: "select k from n where r = ? + 1", Args: []any{nil}},
	{Src: "select k from n where k + 0 = 'a'"},
	{Src: "select k from n where k + 0 = ?", Args: []any{"a"}},
	{Src: "select k from n where k + 0 = 2.0"},
	{Src: "select k from n where k + 0.0 = 2.0"},
	{Src: "select k from n where k + 0 = (select r from n where k = 1)"},
	{Src: "select k from n where k + 0 = (select j from n where k = 1)"},
	{Src: "select k from n where k * 1.0 = r * 1"},
	{Src: "select k from n where s + 1 = 1"},
	{Src: "select k from n where k + ? = 1", Args: []any{[]byte("x")}},
	{Src: "select k from n where k = r"},
	{Src: "select k from n where s = b"},
	{Src: "update n set i = r * 2"},
	{Src: "update n set r = i + 1"},
	{Src: "update n set s = i + 1"},
	{Src: "update n set b = 1 + 1"},
	{Src: "update n set i = ? + 1", Args: []any{nil}},
	{Src: "update n set u = ? + 1 where k = 1", Args: []any{nil}},
	{Src: "update n set u = i + 1"},
	{Src: "update n set i = s"},
	{Src: "update n set j = i where k = 1 returning j"},
	{Src: "update n set r = j"},

	// The rows again, as the updates before set i to NULL on every row.
	{Src: "delete from n"},
}, arithmeticRows, []stmttest.Call{
	// Overflow, division by zero, and a result that is not finite: in SET, in a constant, and in WHERE,
	// guarded and unguarded, with and without an index, with a LIMIT.
	{Src: "update n set i = i + 1"},
	{Src: "update n set i = i - 1 where k = 5"},
	{Src: "update n set j = j / (k - 2)"},
	{Src: "update n set r = r * 10"},
	{Src: "update n set j = j + 1, i = i * 2 where k < 5"},
	{Src: "update n set i = 1 where k = ? + 1", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set i = ? * 2 where k = 99", Args: []any{int64(math.MaxInt64)}},
	{Src: "select k from n where k = 1 / ?", Args: []any{int64(0)}},
	{Src: "select k from n where k = 1 / ? and k = 99", Args: []any{0.0}},
	{Src: "select k from n where k = ? * 1e308", Args: []any{10.0}},
	{Src: "select k from n where i + 1 > 0"},
	{Src: "select k from n where k <> 4 and i + 1 > 0"},
	{Src: "select k from n where i + 1 > 0 and k <> 4"},
	{Src: "select k from n where k < 4 and i + 1 > 0"},
	{Src: "select k from n where i + 1 > 0 and k < 4"},
	{Src: "select k from n where i < 2 and i - 1 < 0"},
	{Src: "select k from n where i - 1 < 0 and i > -5"},
	{Src: "select k from n where j / (k - 3) > 0"},
	{Src: "select k from n where k <> 3 and j / (k - 3) > 0"},
	{Src: "select k from n where r * 10 > 0"},
	{Src: "select k from n where r < 1e300 and r * 10 > 0"},
	{Src: "select k from n where j / (k - 3) > 0 order by k limit 1"},
	{Src: "select k from n where j / (k - 3) > 0 order by k desc limit 1"},
	{Src: "select k from n where r * 10 > 0 order by r limit 2"},
	{Src: "delete from n where i * 2 = 0"},
	{Src: "delete from n where k = 4 and i * 2 = 0"},

	// A subquery: with arithmetic inside its WHERE, beside it, and failing in it.
	{Src: "select k from n where k = (select k from n where j + 0 = 20)"},
	{Src: "select k from n where k + 0 = (select k from n where u * 2 = ? order by k limit 1)", Args: []any{int64(4)}},
	{Src: "update n set u = u + 1 where k = (select k from n where j - 1 >= ? order by j limit 1) returning k, u", Args: []any{int64(25)}},
	{Src: "select k from n where k = (select k from n where i + 1 > 0 order by k limit 1)"},
	{Src: "select k from n where k = (select k from n where k = 1 + ?)", Args: []any{int64(math.MaxInt64)}},
	{Src: "delete from n where k = (select k from n where r * 10 > 0 order by k desc limit 1)"},

	// In a transaction, rolled back and committed, and usable after a failure.
	{Src: "begin"},
	{Src: "update n set j = j * 2 where k < 3 returning *"},
	{Src: "update n set i = i + 1"},
	{Src: "select k, j from n where j / 2 > 0"},
	{Src: "rollback"},
	{Src: "begin"},
	{Src: "update n set u = u + 10 returning u"},
	{Src: "update n set r = r * 10"},
	{Src: "delete from n where u - 10 = 1"},
	{Src: "commit"},
	{Src: "select * from n"},

	// In a read-only transaction, an update or a delete computes no constant and reads no row, and
	// gives SQLite's error for the write; a select computes as outside one.
	{Src: "begin read only"},
	{Src: "delete from n where k = 1 + ?", Args: []any{int64(math.MaxInt64)}},
	{Src: "delete from n where k = 99 and i = ? * 2", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set i = ? * 2", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set i = ? * 2 where k = 1", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set j = j + 1 where k = 1 + ?", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set i = i + 1"},
	{Src: "update n set k = k + 1"},
	{Src: "delete from n where j / (k - 3) > 0"},
	{Src: "delete from n where k = (select k from n where j = 1 + ?)", Args: []any{int64(math.MaxInt64)}},
	{Src: "update n set i = r * 2"},
	{Src: "update n set j = 1 where s = k + 1"},
	{Src: "select k from n where k = 1 + ?", Args: []any{int64(math.MaxInt64)}},
	{Src: "select k from n where i + 1 > 0"},
	{Src: "select k from n where j / 10 = k"},
	{Src: "rollback"},

	// The same text again with other arguments, as a prepared statement runs.
	{Src: "update n set u = u + ? where k = ? returning u", Args: []any{int64(1), int64(2)}},
	{Src: "update n set u = u + ? where k = ? returning u", Args: []any{int64(math.MaxInt64), int64(2)}},
	{Src: "update n set u = u + ? where k = ? returning u", Args: []any{nil, int64(2)}},
	{Src: "update n set u = u + ? where k = ? returning u", Args: []any{2.5, int64(2)}},
	{Src: "update n set u = u + ? where k = ? returning u", Args: []any{int64(-1), int64(2)}},

	// Negative zero stored and given.
	{Src: "update n set r = -0.0 * 1 where k = 2 returning r"},
	{Src: "update n set r = r * -1 returning r"},
	{Src: "select k from n where r = 0.0 * -1"},
}, writeOrderCases(), keyChanges())

// writeOrderCases are calls of [arithmeticCases] for the rules of order of a write, on the rows of
// [arithmeticRows], in a transaction that is rolled back: each by two rows or two operators that
// fail with different errors, of which [pair.writeOrder] requires the first. The access read
// forward, by the primary key and by an index; the values of SET in the order of the text; the
// conditions of a WHERE in the order of the text; the left operand before the right; and the WHERE
// of every row before the first change, for an update that sets the key and for one with
// RETURNING, where a change in one pass would fail on an earlier row; and the change of a row in one
// pass before the WHERE of the next. The constants of SET before those of the WHERE; a part without
// a column inside an expression with a column computed with it, for each row; the values of SET
// before NOT NULL; and a value of SET that is NULL for a column that does not take it, which fails
// once the update finds a row where no value has a column, and is checked with each row otherwise.
func writeOrderCases() []stmttest.Call {
	return slices.Concat([]stmttest.Call{{Src: "begin"}, {Src: "delete from n"}}, arithmeticRows, []stmttest.Call{
		{Src: "delete from n where 10 / (k - 1) + 10 / (k - 6) > 0"},
		{Src: "delete from n where i > -2 and 10 / (i - 1) + 10 / i > 0"},
		{Src: "update n set i = 10 / (k - k), j = 9223372036854775807 + k"},
		{Src: "delete from n where 10 / (k - k) > 0 and 9223372036854775807 + k > 0"},
		{Src: "delete from n where (9223372036854775807 + k) + 10 / (k - k) > 0"},
		{Src: "update n set k = k + 100, j = j + 9223372036854775807 where 10 / (6 - k) > 0"},
		{Src: "update n set j = j + 9223372036854775807 where 10 / (6 - k) > 0 returning k"},
		{Src: "update n set j = 10 / (k - 1) where 10 / (k - 2) <> 0"},
		{Src: "update n set j = 9223372036854775807 + 1 where k > 10 / (1 - 1)"},
		{Src: "delete from n where (9223372036854775807 + k) + 2 / ? > 0", Args: []any{int64(0)}},
		{Src: "delete from n where k > 100 and (2 / ?) / (k - i) > 0", Args: []any{int64(0)}},
		{Src: "update n set u = i + 0, j = 10 / (k - k) where k = 6"},
		{Src: "update n set k = k, u = null where 10 / (k - 5) < 0"},
		{Src: "update n set k = k + 0, u = null where 10 / (k - 5) < 0"},
		{Src: "update n set k = 7, u = null where 10 / (k - 5) < 0"},
		{Src: "rollback"},
	})
}

func TestPair_arithmetic(t *testing.T) {
	run := func(t *testing.T, p *pair, i *instance, calls []stmttest.Call) {
		t.Helper()
		for _, c := range arithmeticSetUp {
			is.Equal(t, "", p.step(c), c.Src)
		}
		var log []string
		for _, c := range calls {
			if p.runTxCommand(c.Src) {
				log = append(log, "-- "+c.Src)
				continue
			}
			// A read runs through Exec and through Query. A write runs once, as each call is one, through
			// Query where it has RETURNING, so that its rows are compared, and through Exec otherwise.
			ways := []bool{false, true}
			switch s, _ := stmt.Check(c.Src); s := s.(type) {
			case *stmt.Update:
				ways = []bool{s.Returning.Present()}
			case *stmt.Delete:
				ways = []bool{s.Returning.Present()}
			case *stmt.Insert:
				ways = []bool{s.Returning.Present()}
			}
			for _, query := range ways {
				c.Query = query
				log = append(log, fmt.Sprintf("%v -- with %#v, as a query: %v", c.Src, c.Args, query))
				if failure := p.step(c); failure != "" {
					t.Fatalf("after\n%v\n%v", strings.Join(log[:len(log)-1], "\n"), failure)
				}
			}
		}
		want := p.o.state(t)
		is.Equal(t, want, i.state(), strings.Join(log, "\n"))
		is.Equal(t, want, p.other.state(), strings.Join(log, "\n"))
		if i.memory == nil {
			i.restart(true, engine.Options{})
			is.Equal(t, want, i.state(), "after a replay into an empty cache")
		}
	}

	t.Run("should give SQLite's answer or an error that SQLite's own result justifies, for each case, on the core and in memory", func(t *testing.T) {
		for _, memory := range []bool{false, true} {
			i := newInstance(t, engine.Options{})
			if memory {
				i = newMemoryInstance(t)
			}
			y := tally{}
			run(t, newPair(t, i, y), i, arithmeticCases)
			for _, kind := range []string{"excused: " + excusedArithmeticType, "excused: " + excusedEvaluation, comparedWithSQLite, "reached: " + modeledDue, "reached: " + writeOrderJudged, "reached: " + writeOrderCame} {
				is.True(t, y[kind] > 0, kind)
			}
		}
	})

	t.Run("should judge a text that is too long by the rules of order, and leave a record too long loose", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		long := strings.Repeat("y", 600)
		for _, c := range []stmttest.Call{
			{Src: "create table m (k int primary key, i int, s text) strict, without rowid", Supported: true},
			{Src: "insert into m values (1, 9223372036854775807, 'x')", Supported: true},
			{Src: "insert into m values (2, 0, '" + long + "')", Supported: true},
			// The overflow of the WHERE of row 1 comes before the text of row 2 that is too long.
			{Src: "update m set s = s || s where i + 1 > 0"},
			// The overflow of the first condition of row 1 comes before the text of the second condition
			// of row 2 that is too long.
			{Src: "delete from m where i + 1 > 0 and hex(s) = 'a'"},
			// The text of row 2 is too long, and no row before it fails.
			{Src: "update m set s = s || s where i - 1 < 0"},
			{Src: "delete from m where hex(s) = 'a'"},
			// A concatenation without a column that is too long, before the overflow of row 1.
			{Src: "delete from m where i + 1 > 0 and s = ? || ?", Args: []any{long, long}},
			// A text without a column with a call, before any row also where the access reads none, and
			// where SQLite computes it only when a row reaches it.
			{Src: "delete from m where k = 99 and s = lower(? || ?)", Args: []any{long, long}},
			// The constants of SET before those of the WHERE, text and arithmetic in one sequence.
			{Src: "update m set i = 1 / ? where s = ? || ?", Args: []any{int64(0), long, long}},
			{Src: "update m set s = hex(?) where i = 1 / ?", Args: []any{long, int64(0)}},
			// The text is within the limit, and the record of the row is not.
			{Src: "update m set s = s || ? where k = 2", Args: []any{strings.Repeat("z", 398)}},
		} {
			is.Equal(t, "", p.step(c), c.Src)
		}
		t.Log(y)
		is.Equal(t, 2, y["reached: "+writeOrderTooLong])
		is.Equal(t, 3, y["reached: "+writeOrderConstantTooLong])
		is.Equal(t, 1, y["reached: "+writeOrderLongRecord])
	})

	t.Run("should accept an evaluation error of the select list of either order of the rows, where a row shows SQLite's quirk, and no other", func(t *testing.T) {
		// The directions of the scans come from a fixed seed, so that the run is the same every time.
		y := tally{}
		p := newPair(t, sameDirections(t, 1), y)
		for _, src := range []string{
			"create table t (k int primary key) strict, without rowid",
			"insert into t values (0)",
			"insert into t values (9223372036854775807)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		// Forward, the row k = 0 fails 1 / k first, and backward, the row of the largest k fails k * 2.
		src := "select 1 / k + k * 2 from t"
		for _, query := range []bool{true, false} {
			for range 20 {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: query}), src)
			}
		}
		is.True(t, y["reached: listed: a failure at the first row"] == 80, fmt.Sprint(y))
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.True(t, !expressed(s))
		for _, c := range []struct {
			kind   error
			op     stmt.ExpressionKind
			offset int
			want   bool
		}{
			{kind: expr.ErrDivisionByZero, op: stmt.ExprDivide, offset: 7, want: true},
			{kind: expr.ErrOverflow, op: stmt.ExprMultiply, offset: 15, want: true},
			{kind: expr.ErrOverflow, op: stmt.ExprAdd, offset: 7},
			{kind: expr.ErrDivisionByZero, op: stmt.ExprMultiply, offset: 15},
			{kind: expr.ErrNotFinite, op: stmt.ExprDivide, offset: 7},
		} {
			why := p.justify(s, nil, &expr.Error{Kind: c.kind, Op: c.op, Span: stmt.Span{Start: c.offset}})
			is.Equal(t, c.want, why == "", fmt.Sprint(c.kind, " at ", c.op, " ", c.offset, ": ", why))
		}
		// A row that the WHERE rules out justifies nothing.
		s, err = stmt.Check(src + " where k > 0")
		is.NotError(t, err)
		is.True(t, p.justify(s, nil, &expr.Error{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide, Span: stmt.Span{Start: 7}}) != "")
		// An expression without a column of a select from a table is computed only for a row that the
		// WHERE holds for, and one of a select without FROM for its one row.
		for src, want := range map[string]bool{"select 1 / (1 - 1) from t": true, "select 1 / (1 - 1) from t where k > 9223372036854775807": false, "select 1 / (1 - 1)": true} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			why := p.justify(s, nil, &expr.Error{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide, Span: stmt.Span{Start: 7}})
			is.Equal(t, want, why == "", src+": "+why)
		}
	})

	t.Run("should give SQLite's answer or a justified error for generated statements with arithmetic", func(t *testing.T) {
		n := 100
		if slow() {
			n = 8
		}
		y := tally{}
		for seed := range uint64(n) {
			i := newMemoryInstance(t)
			if seed%4 == 0 {
				i = newInstance(t, engine.Options{})
			}
			run(t, newPair(t, i, y), i, arithmeticCalls(rand.New(rand.NewPCG(seed, 0xa1)), 40))
		}
		t.Log(y)
		for _, kind := range []string{"excused: " + excusedArithmeticType, "excused: " + excusedEvaluation, comparedWithSQLite, "reached: " + modeledDue, "reached: " + writeOrderJudged, "reached: " + writeOrderCame} {
			is.True(t, y[kind] > 0, kind)
		}
	})
}

// arithmeticCalls draws n calls of arithmetic on the table n of [arithmeticSetUp] from r: selects,
// updates, which set the key too, and deletes, with a subquery one time in ten, in a transaction one
// time in ten, read-only one time in two of those, with expressions over the columns, literals at the
// edges of each type, and arguments. Each expression
// draws its operands from one class, integer or real, and one operand in twelve from the other, or
// from a TEXT or BLOB column or a text argument, so that most statements run and every pair of types
// meets.
func arithmeticCalls(r *rand.Rand, n int) []stmttest.Call {
	type pool struct {
		columns, literals []string
		arguments         []any
	}
	pools := []pool{
		{[]string{"k", "i", "j", "u"}, []string{"0", "1", "2", "-1", "3", "9223372036854775807", "-9223372036854775808", "4611686018427387904"},
			[]any{int64(0), int64(1), int64(-2), int64(math.MaxInt64), int64(math.MinInt64), nil}},
		{[]string{"r"}, []string{"0.5", "-2.5", "1e308", "0.0", "-0.0", "2.0", "1e-300"}, []any{0.5, math.Copysign(0, -1), 1e308, -1e308, 2.0, nil}},
	}
	var args []any
	var expression func(class, depth int, column bool) string
	leaf := func(class int, column bool) string {
		p := pools[class]
		if r.IntN(12) == 0 {
			if r.IntN(3) == 0 {
				return []string{"s", "b"}[r.IntN(2)]
			}
			p = pools[1-class]
		}
		switch k := r.IntN(10); {
		case column || k < 5:
			return p.columns[r.IntN(len(p.columns))]
		case k < 8:
			return p.literals[r.IntN(len(p.literals))]
		}
		a := p.arguments[r.IntN(len(p.arguments))]
		if r.IntN(40) == 0 {
			a = "1"
		}
		args = append(args, a)
		return "?"
	}
	expression = func(class, depth int, column bool) string {
		if depth == 0 || r.IntN(3) == 0 {
			return leaf(class, column)
		}
		if r.IntN(8) == 0 {
			operand := expression(class, depth-1, column)
			if strings.ContainsAny(operand[:1], "-0123456789") {
				// A literal takes no negation of its own, and a negation no second sign.
				return operand
			}
			return "-" + operand
		}
		left := expression(class, depth-1, column && r.IntN(2) == 0)
		op := []string{"+", "-", "*", "/"}[r.IntN(4)]
		right := expression(class, depth-1, column && !strings.ContainsAny(left, "kijrusb"))
		if op == "/" && strings.Trim(right, "-0.") == "" {
			right = "2"
		}
		return "(" + left + " " + op + " " + right + ")"
	}
	condition := func() string {
		op := []string{"=", "!=", "<", "<=", ">", ">="}[r.IntN(6)]
		class := r.IntN(2)
		column := pools[class].columns[r.IntN(len(pools[class].columns))]
		switch r.IntN(5) {
		case 0:
			return column + " " + op + " " + expression(class, 2, false)
		case 1:
			return expression(class, 2, true) + " " + op + " " + leaf(class, false)
		case 2:
			return expression(class, 2, false) + " " + op + " " + column
		case 3:
			return column + " " + op + " " + pools[class].columns[r.IntN(len(pools[class].columns))]
		}
		return expression(class, 2, true) + " " + op + " " + expression(class, 2, r.IntN(2) == 0)
	}
	where := func() string {
		w := " where " + condition()
		for r.IntN(3) == 0 {
			w += " and " + condition()
		}
		return w
	}
	assignment := func(column string) string {
		class := 0
		if column == "r" {
			class = 1
		}
		if r.IntN(6) == 0 {
			return column + " = " + pools[class].columns[r.IntN(len(pools[class].columns))]
		}
		return column + " = " + expression(class, 2, r.IntN(4) != 0)
	}
	var calls []stmttest.Call
	for len(calls) < n {
		args = nil
		var src string
		switch k := r.IntN(10); {
		case k < 4:
			src = "select k from n" + where()
			if r.IntN(4) == 0 {
				src += " order by k" + []string{"", " desc"}[r.IntN(2)] + " limit " + fmt.Sprint(r.IntN(3))
			}
		case k < 5:
			src = "select k from n where k = (select k from n" + where() + " order by j limit 1)"
		case k < 8:
			set := []string{"i", "j", "r", "u", "k"}
			first := r.IntN(len(set))
			src = "update n set " + assignment(set[first])
			if r.IntN(3) == 0 {
				src += ", " + assignment(set[(first+1+r.IntN(len(set)-1))%len(set)])
			}
			if r.IntN(3) != 0 {
				src += where()
			}
			if r.IntN(2) == 0 {
				src += " returning *"
			}
		default:
			src = "delete from n" + where()
			if r.IntN(2) == 0 {
				src += " returning k"
			}
		}
		if r.IntN(10) == 0 {
			calls = append(calls, stmttest.Call{Src: []string{"begin", "begin read only"}[r.IntN(2)]}, stmttest.Call{Src: src, Args: args}, stmttest.Call{Src: []string{"commit", "rollback"}[r.IntN(2)]})
			continue
		}
		calls = append(calls, stmttest.Call{Src: src, Args: args})
	}
	return calls
}

// reachArithmetic counts with count what the statement s with arithmetic or text, whose answer of the
// engine is got, reaches: each of its expressions by whether it is text, whether it has a column,
// where it is, and the kind of the statement, by the outcome, which names the kind of an evaluation
// error.
func reachArithmetic(s stmt.Statement, got answer, count func(string)) {
	outcome := "ok"
	switch {
	case got.eval != nil:
		outcome = "an evaluation error: " + got.eval.Kind.Error()
	case got.err != "":
		outcome = messageKind(got.err)
	}
	kind := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	for _, site := range stmttest.ArithmeticSites(s) {
		where := "WHERE"
		switch {
		case site.Result > 0:
			where = "the select list"
		case site.Set >= 0:
			where = "SET"
		case site.Sub > 0:
			where = "a subquery"
		}
		constant := map[bool]string{true: "with a column", false: "without a column"}[site.Root.HasColumn()]
		what := "arithmetic "
		if isTextExpression(site.Root) {
			what = "text "
		}
		count(fmt.Sprint(what, constant, " in ", where, " of a ", kind, ", ", outcome))
	}
}

// reachOfArithmetic counts what the call c of the statement s with arithmetic, whose answer of the
// engine is got, reaches, on the database of SQLite before the call: what [reachArithmetic] counts,
// and the cases of the generated checks of arithmetic, each under "arithmetic: ". An evaluation error
// by its kind, where it is, in SET, in WHERE, or in a subquery, whether its expression has a column,
// and in a write transaction, which [pair.reach] follows. A select with LIMIT that failed on a row, and
// one that gave its rows where a row that it did not read would fail, as SQLite's quirk shows. A
// condition computed for each row that rules a row out that the others of its select hold for. An
// update that sets a column from itself, one whose SET reads a column that it sets before, and one
// that computes its key from its row, each by whether it changed rows or broke the key. And what
// [reachCompared] counts.
func (p *pair) reachOfArithmetic(c stmttest.Call, s stmt.Statement, got answer) {
	t, o := p.t, p.o
	t.Helper()
	reachArithmetic(s, got, p.count)
	args := oracleArgs(c.Args)
	if len(args) != s.Parameters() || o.prepare(t, c.Src) != nil {
		return
	}
	reachCompared(s, got, p.count)
	if textIn(s) {
		p.reachOfText(c, s, args, got)
	}
	if ee := got.eval; ee != nil {
		for _, site := range stmttest.ArithmeticSites(s) {
			if !slices.ContainsFunc(stmttest.Operators(site.Root), func(n stmt.Expression) bool { return n.Span == ee.Span && n.Kind == ee.Op }) {
				continue
			}
			where := "WHERE"
			switch {
			case site.Result > 0:
				where = "the select list"
			case site.Set >= 0:
				where = "SET"
			case site.Sub > 0:
				where = "a subquery"
			}
			constant := map[bool]string{true: "with a column", false: "without a column"}[site.Root.HasColumn()]
			p.count(fmt.Sprint("arithmetic: ", ee.Kind.Error(), " in ", where))
			p.count(fmt.Sprint("arithmetic: ", ee.Kind.Error(), " in ", where, " of an expression ", constant))
			if sel, ok := s.(*stmt.Select); ok && sel.Limited() && site.Root.HasColumn() && site.Sub == 0 {
				p.count("arithmetic: select with LIMIT that failed on a row")
			}
			break
		}
		if p.inTx && !p.readOnly {
			p.count("arithmetic: evaluation error in a write transaction")
			p.evaluatedInTx = true
		}
		return
	}
	if got.err != "" {
		return
	}
	switch s := s.(type) {
	case *stmt.Select:
		if s.Subqueries != nil || !c.Query {
			return
		}
		// A row that the LIMIT kept the select from reading is one of the range of the model's access
		// that the conditions before the site hold for.
		access := accessGuard{must: true}
		if s.Limited() && len(got.rows) > 0 {
			access.conditions, access.modeled = p.accessRange(s, args)
		}
		if access.modeled {
			for _, site := range stmttest.ArithmeticSites(s) {
				if !site.Root.PerRow() {
					continue
				}
				if slices.ContainsFunc(stmttest.Operators(site.Root), func(n stmt.Expression) bool {
					return slices.ContainsFunc(stmttest.KindsOf(n), func(kind error) bool { return p.quirkRows(s, site, n, kind, args, access) })
				}) {
					p.count("arithmetic: select with LIMIT that gave rows where a row that it did not read fails")
					break
				}
			}
		}
		for i, c := range s.Where {
			if !c.Expression.Present() && !c.Value.Expression.PerRow() {
				continue
			}
			others := slices.Concat(s.Where[:i], s.Where[i+1:])
			all, allArgs := stmttest.FoundQuery(s.Table, others, nil, args)
			one, oneArgs := stmttest.FoundQuery(s.Table, slices.Concat(others, []stmt.Condition{c}), nil, args)
			if all := o.run(t, all, allArgs...); len(all.rows) > 0 {
				what := "rules out every row that the others hold for"
				if len(o.run(t, one, oneArgs...).rows) > 0 {
					what = "holds for a row that the others hold for"
				}
				p.count("arithmetic: condition computed for each row that " + what)
			}
		}
	case *stmt.Update:
		outcome := "that changed rows"
		switch {
		case got.err == "" && p.i.changes == 0:
			return
		case strings.Contains(got.err, "UNIQUE constraint failed"):
			outcome = "that broke the key"
		}
		_, columns := o.columns(t, s.Table.Value)
		for i, a := range s.Set {
			names := expressionColumns(a.Value.Expression)
			if a.Value.Expression.Kind == stmt.ExprColumn && a.Value.Expression.Column.Fold() != a.Column.Fold() {
				p.count("arithmetic: update that copies another column alone " + outcome)
			}
			if slices.ContainsFunc(names, func(n stmt.Name) bool { return n.Fold() == a.Column.Fold() }) && a.Value.Expression.Kind != stmt.ExprColumn {
				p.count("arithmetic: update that sets a column from itself " + outcome)
				if position := stmttest.ColumnOf(columns, a.Column); position >= 0 && columns[position].PrimaryKey {
					p.count("arithmetic: update that computes its key from its row " + outcome)
				}
			}
			if slices.ContainsFunc(s.Set[:i], func(b stmt.Assignment) bool {
				return slices.ContainsFunc(names, func(n stmt.Name) bool { return n.Fold() == b.Column.Fold() })
			}) {
				p.count("arithmetic: update whose SET reads a column that it sets before " + outcome)
			}
		}
	}
}

// classRefusals are the refusals of the classes of arithmetic that [reachCompared] counts, by the
// kind that it counts each as.
var classRefusals = []struct {
	pattern *regexp.Regexp
	kind    string
}{
	{regexp.MustCompile(`^s4ql: not supported: (an? [a-z]+ literal|argument \d+, which is [a-z ]+,) compared with an expression of type [a-z]+$`), "a plain value compared with an expression"},
	{regexp.MustCompile(`^s4ql: not supported: subquery \d+, of the column .+, compared with an expression of type [a-z]+$`), "a subquery compared with an expression"},
	{regexp.MustCompile(`^s4ql: not supported: an expression of type null compared with the column .+ of type (TEXT|BLOB)$`), "an expression of type null compared with a TEXT or BLOB column"},
	{regexp.MustCompile(`^s4ql: not supported: an expression of type null for the column .+ of type (TEXT|BLOB)$`), "an expression of type null for a TEXT or BLOB column"},
	{regexp.MustCompile(`^s4ql: not supported: an expression of type integer for the column .+ of type REAL$`), "an expression of type integer for a REAL column"},
}

// reachCompared counts with count, under "arithmetic: ", the comparisons of the statement s with
// arithmetic, which SQLite prepares, whose answer of the engine is got, of an expression that a
// condition tests, of the WHERE of the statement or of a subquery, with a plain value, a literal or a
// ?, and with a subquery, by whether the engine gave no error, and the refusals of the classes of
// [classRefusals] that the engine gave.
func reachCompared(s stmt.Statement, got answer, count func(string)) {
	if got.err == "not supported" {
		for _, r := range classRefusals {
			if r.pattern.MatchString(got.message) {
				count("arithmetic: refused " + r.kind)
			}
		}
	}
	if got.err != "" {
		return
	}
	_, where := tableWhere(s)
	for _, q := range subqueriesIn(s) {
		where = append(slices.Clone(where), q.Where...)
	}
	for _, c := range where {
		switch {
		case !c.Expression.Present() || c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull:
		case c.Value.Subquery > 0:
			count("arithmetic: expression compared with a subquery, ok")
		case !c.Value.Expression.Present():
			count("arithmetic: expression compared with a plain value, ok")
		}
	}
}

// reachServed counts how the constants of the select s with arithmetic or text serve its access, which
// is want, as [pair.checkAccess] checked it, on the table of the columns and of the indexes: where the
// model chooses another access without the conditions whose value is an arithmetic expression
// without a column, under "arithmetic: constant expression", or without those whose value is a text
// without a column, under "text: constant text", by whether want gets one key, pins columns of an
// index, or bounds the key or an index.
func (p *pair) reachServed(s *stmt.Select, args []any, columns []stmttest.TableColumn, indexes []stmttest.TableIndex, want stmttest.Access) {
	for _, served := range []struct {
		kind string
		text bool
	}{{"arithmetic: constant expression", false}, {"text: constant text", true}} {
		without, ok := p.reducedSelectOf(s, args, func(e stmt.Expression) bool { return isTextExpression(e) != served.text })
		if !ok {
			continue
		}
		if other, ok := stmttest.ChosenAccess(columns, indexes, without, nil); !ok || other.Same(want) {
			continue
		}
		of := "the key"
		if want.Index != "" {
			of = "an index"
		}
		switch {
		case want.None:
			p.count(served.kind + " that makes the access read no row")
		case want.Get:
			p.count(served.kind + " that serves a get of one key")
		case want.Lower != nil || want.Upper != nil:
			p.count(served.kind + " that serves a bound of " + of)
		case len(want.Pins) > 0:
			p.count(served.kind + " that serves the pins of " + of)
		}
	}
}

// textRefusals are the refusals of text that [pair.reachOfText] counts, by the kind that it counts
// each as.
var textRefusals = []struct {
	pattern *regexp.Regexp
	kind    string
}{
	{regexp.MustCompile(`^s4ql: not supported: column of type (INT|INTEGER|REAL) in a concatenation `), "a column of a number in a concatenation"},
	{regexp.MustCompile(`^s4ql: not supported: column of type BLOB in a concatenation `), "a BLOB column in a concatenation"},
	{regexp.MustCompile(`^s4ql: not supported: column of type (INT|INTEGER|REAL) in a call of lower `), "a column of a number in lower"},
	{regexp.MustCompile(`^s4ql: not supported: column of type BLOB in a call of lower `), "a BLOB column in lower"},
	{regexp.MustCompile(`^s4ql: not supported: column of type (INT|INTEGER|REAL) in a call of hex `), "a column of a number in hex"},
	{regexp.MustCompile(`^s4ql: not supported: argument \d+ in a concatenation, which is an? (integer|real) `), "an argument that is a number in a concatenation"},
	{regexp.MustCompile(`^s4ql: not supported: argument \d+ in a concatenation, which is a blob `), "an argument that is a blob in a concatenation"},
	{regexp.MustCompile(`^s4ql: not supported: argument \d+ in a call of lower, which is an? (integer|real) `), "an argument that is a number in lower"},
	{regexp.MustCompile(`^s4ql: not supported: argument \d+ in a call of lower, which is a blob `), "an argument that is a blob in lower"},
	{regexp.MustCompile(`^s4ql: not supported: argument \d+ in a call of hex, which is an? (integer|real) `), "an argument that is a number in hex"},
	{regexp.MustCompile(`^s4ql: not supported: (an? [a-z]+ literal|argument \d+, which is [a-z ]+,) compared with an expression of type text$`), "a plain value of another type compared with text"},
	{regexp.MustCompile(`^s4ql: not supported: subquery \d+, of the column .+, compared with an expression of type text$`), "a subquery of another type compared with text"},
	{regexp.MustCompile(`^s4ql: not supported: an expression of type text compared with the column .+ of type (INT|INTEGER|REAL|BLOB)$`), "text compared with a column of a number or a blob"},
	{regexp.MustCompile(`^s4ql: not supported: an expression of type text for the column .+ of type (INT|INTEGER|REAL|BLOB)$`), "text set for a column of a number or a blob"},
}

// reachOfText counts under "text: " what the call c of the statement s with text, with the arguments
// args as SQLite binds them, which SQLite prepares, whose answer of the engine is got, reaches, on the
// database of SQLite before the call: each refusal of [textRefusals]; under a lowered length limit,
// each operator of text whose result, of a constant or of a row that the rule may evaluate it on, is
// at the edge of the limit, one byte short of it, or one byte over it, as [textEdge] names it, by the
// outcome; and, where the engine gave no error, an argument that is NULL in a text, a text that is not
// ASCII, the empty text, a blob in hex, goqite's id, the key compared with a text, text beside
// arithmetic, and a text that runs again.
func (p *pair) reachOfText(c stmttest.Call, s stmt.Statement, args []any, got answer) {
	t, o := p.t, p.o
	t.Helper()
	again := p.lastText == c.Src
	p.lastText = c.Src
	if got.err == "not supported" {
		for _, r := range textRefusals {
			if r.pattern.MatchString(got.message) {
				p.count("text: refused " + r.kind)
			}
		}
		return
	}
	outcome := "ok"
	if got.err != "" {
		outcome = messageKind(got.err)
	}
	sites := stmttest.ArithmeticSites(s)
	table, where := tableWhere(s)
	if p.i.limit > 0 {
		subs := subqueriesIn(s)
		for _, site := range sites {
			if !isTextExpression(site.Root) {
				continue
			}
			of, inner := table, subs
			if site.Sub > 0 {
				of, inner = subs[site.Sub-1].Table, nil
			}
			rows, bound := stmttest.SelectText(&stmt.Select{Table: of, Where: stmttest.SiteGuard(s, site), Subqueries: inner}, args, "")
			rows, _ = stmttest.Unserved(rows)
			seen := map[string]bool{}
			for _, n := range stmttest.Operators(site.Root) {
				measured := n
				if n.Kind == stmt.ExprCall {
					measured = n.Operands[0]
				}
				text, textArgs := stmttest.ExpressionText(measured, args)
				query, queryArgs := "select length(cast("+text+" as blob))", textArgs
				if measured.HasColumn() {
					query, queryArgs = "with r as materialized ("+rows+") "+query+" from r", append(slices.Clone(bound), textArgs...)
				}
				for _, row := range o.unlimited(t, query, queryArgs...).rows {
					length, err := strconv.Atoi(row)
					if err != nil {
						continue
					}
					// A length at an edge counts where the generator wrote the text for it, and not where a
					// text runs again with an argument a byte longer or shorter, or where the text of another
					// row, or a value that an update stored, brings it there.
					function := n.Function
					if n.Kind == stmt.ExprConcat {
						function = 0
					}
					if !slices.Contains(c.TextEdges, stmttest.TextEdge{Function: function, Length: length}) {
						continue
					}
					if edge := textEdge(n, length, p.i.limit); edge != "" && !seen[edge] {
						seen[edge] = true
						p.count("text: " + edge + ", " + outcome)
					}
				}
			}
		}
	}
	if got.err != "" {
		return
	}
	notASCII := func(v string) bool { return strings.ContainsFunc(v, func(r rune) bool { return r > 0x7f }) }
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		switch e.Kind {
		case stmt.ExprParameter:
			switch v := args[e.Parameter-1].(type) {
			case nil:
				p.count("text: NULL as an argument in a text, ok")
			case string:
				if v == "" {
					p.count("text: the empty text in a text, ok")
				}
				if notASCII(v) {
					p.count("text: a text that is not ASCII in a text, ok")
				}
			case []byte:
				p.count("text: a blob in hex, ok")
			}
		case stmt.ExprValue:
			switch v := e.Value.(type) {
			case stmt.Text:
				if v == "" {
					p.count("text: the empty text in a text, ok")
				}
				if notASCII(string(v)) {
					p.count("text: a text that is not ASCII in a text, ok")
				}
			case stmt.Blob:
				p.count("text: a blob in hex, ok")
			}
		case stmt.ExprConcat:
			if goqiteID(e, args) {
				p.count("text: goqite's id, 'm_' || lower(hex(?)), ok")
			}
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	text, arithmetic := false, false
	for _, site := range sites {
		switch {
		case isTextExpression(site.Root):
			text = true
			walk(site.Root)
		case len(site.Root.Operands) > 0:
			arithmetic = true
		}
	}
	if text && arithmetic {
		p.count("text: text beside arithmetic in one statement, ok")
	}
	if again {
		p.count("text: a text that runs again, ok")
	}
	_, columns := o.columns(t, table.Value)
	for _, cond := range where {
		if position := stmttest.ColumnOf(columns, cond.Column); !cond.Expression.Present() && position >= 0 && columns[position].PrimaryKey && isTextExpression(cond.Value.Expression) {
			p.count("text: the key compared with a text, ok")
		}
	}
}

// goqiteID reports whether the concatenation e, with the arguments args, is goqite's id of a
// message: 'm_' and lower of hex of a blob of 16 bytes, each a literal or an argument.
func goqiteID(e stmt.Expression, args []any) bool {
	value := func(x stmt.Expression) any {
		switch x.Kind {
		case stmt.ExprParameter:
			return args[x.Parameter-1]
		case stmt.ExprValue:
			switch v := x.Value.(type) {
			case stmt.Text:
				return string(v)
			case stmt.Blob:
				return []byte(v)
			}
		}
		return nil
	}
	if e.Kind != stmt.ExprConcat || value(e.Operands[0]) != "m_" {
		return false
	}
	lower := e.Operands[1]
	if lower.Kind != stmt.ExprCall || lower.Function != stmt.FuncLower || lower.Operands[0].Kind != stmt.ExprCall || lower.Operands[0].Function != stmt.FuncHex {
		return false
	}
	b, ok := value(lower.Operands[0].Operands[0]).([]byte)
	return ok && len(b) == 16
}

// textEdge of the operator n of text whose result, for a concatenation, or argument, for a call, is
// length bytes long, under the length limit: the name of the operator, ||, lower, or hex, and "at the
// length limit" for the longest that SQLite gives a text of, "one byte short of the length limit"
// for one byte less, and "one byte over the length limit" for one byte more, or "" for another
// length. A concatenation fails for a result longer than the limit, lower for an argument as long as
// the limit, and hex where twice the length of its argument and one is longer than the limit.
func textEdge(n stmt.Expression, length, limit int) string {
	name, at := "||", limit
	switch n.Function {
	case stmt.FuncLower:
		name, at = "lower", limit-1
	case stmt.FuncHex:
		name, at = "hex", (limit-1)/2
	}
	switch length - at {
	case -1:
		return name + " one byte short of the length limit"
	case 0:
		return name + " at the length limit"
	case 1:
		return name + " one byte over the length limit"
	}
	return ""
}

func TestNewPlan_arithmetic(t *testing.T) {
	t.Run("should plan arithmetic as an Arithmetic, with each binary operator in parentheses, and a condition that tests an expression by it", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"update t set v = v + 1, w = -(? * 2.5) where k = 1 - ? returning *", "update t set v = (v + 1), w = -(?1 * 2.5) returning *\n  filter k = (1 - ?2)\n    scan t\n"},
			{"select * from t where a * 2 < b * 3 and 4 >= a - -1", "query\n  project *\n    filter (a * 2) < (b * 3) and (a - -1) <= 4\n      scan t\n"},
			{"delete from t where a = b and k + 1 = (select k from u where x / 2 = ?)", "delete from t\n  filter a = b and (k + 1) = (subquery 1)\n    scan t\n  subquery 1\n    project k\n      filter (x / 2) = ?1\n        scan u\n"},
			{"update t set a = b", "update t set a = b\n  scan t\n"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, engine.Format(engine.NewPlan(s)), c.src)
		}
	})
}

func TestEngine_arithmetic(t *testing.T) {
	setUp := func(t *testing.T, i *instance) {
		t.Helper()
		for _, src := range []string{
			"create table t (k int primary key, a int, b int, r real, s text, n int not null) strict, without rowid",
			"create index t_a on t (a)",
			"insert into t values (1, 10, 0, 1.5, 'x', 1)",
			"insert into t values (2, 20, 2, 2.5, 'y', 2)",
			"insert into t values (3, 30, 3, null, null, 3)",
			"insert into t values (4, null, 4, 4.5, 'z', 4)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
	}
	// read runs the query src with args, and gives the access of its event, the rows that it read,
	// and its rows, or its error.
	read := func(t *testing.T, i *instance, h *events, src string, args ...any) string {
		t.Helper()
		got := i.queryValues(src, values(args))
		if got.err != "" {
			return got.message
		}
		e, _ := h.last(t)
		access := e[engine.AttrAccess]
		if e[engine.AttrIndex] != "" {
			access += " " + e[engine.AttrIndex]
		}
		return fmt.Sprint(access, " reads ", e[engine.AttrRowsRead], " gives ", strings.Join(slices.Sorted(slices.Values(got.rows)), " "))
	}

	t.Run("should serve the key and the bounds of an index with an expression without a column, as with an argument, and read by neither with one with a column", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		setUp(t, i)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from t where k = 1 + 1", nil, "primary_key reads 1 gives 2"},
			{"select k from t where k = ? * 2", []any{int64(2)}, "primary_key reads 1 gives 4"},
			{"select k from t where 3 - 1 = k", nil, "primary_key reads 1 gives 2"},
			{"select k from t where k = 1 + ?", []any{nil}, "none reads 0 gives "},
			{"select k from t where k > 4 / 2", nil, "primary_key reads 2 gives 3 4"},
			{"select k from t where a = 5 * 4", nil, "index t_a reads 1 gives 2"},
			{"select k from t where a >= 10 + 5 and a < 2 * 20", nil, "index t_a reads 2 gives 2 3"},
			{"select k from t where k + 0 = 2", nil, "full_scan reads 4 gives 2"},
			{"select k from t where a = k * 10", nil, "full_scan reads 4 gives 1 2 3"},
			{"select k from t where k = a / 10", nil, "full_scan reads 4 gives 1 2 3"},
			{"select k from t where k = b", nil, "full_scan reads 4 gives 2 3 4"},
			{"select k from t where k = 3 and a + 0 = 30", nil, "primary_key reads 1 gives 3"},
			{"select k from t where a + 0 = 30 and k > 1 + 1", nil, "primary_key reads 2 gives 3"},
		} {
			is.Equal(t, c.want, read(t, i, h, c.src, c.args...), c.src)
		}
	})

	t.Run("should evaluate the conditions of a row in the order of the text and stop at the first that is not true, and a bound guards every condition", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		setUp(t, i)
		for _, c := range []struct{ src, want string }{
			// b is 0 in the row of k = 1.
			{"select k from t where b <> 0 and a / b > 1", "full_scan reads 4 gives 2 3"},
			{"select k from t where a / b > 1 and b <> 0", "s4ql: division by zero in / (at offset 22)"},
			// The key's bound reads no row with b = 0, wherever it stands.
			{"select k from t where a / b > 1 and k > 1", "primary_key reads 3 gives 2 3"},
			{"select k from t where a / b > 1 and k = 2", "primary_key reads 1 gives 2"},
			// An index's bound too.
			{"select k from t where a / b > 1 and a >= 20", "index t_a reads 2 gives 2 3"},
			// A NULL does not stop the other side of its comparison.
			{"select k from t where a + 1 > b / (b - b)", "s4ql: division by zero in / (at offset 30)"},
		} {
			is.Equal(t, c.want, read(t, i, h, c.src), c.src)
		}
		// By a path that reads every row, the bound does not guard.
		i.e.SetPath(engine.Path{Full: true})
		is.Equal(t, "s4ql: division by zero in / (at offset 22)", read(t, i, h, "select k from t where a / b > 1 and k > 1"))
		i.e.SetPath(engine.Path{})
	})

	t.Run("should read no row after the last that a LIMIT gives, so the order of its ORDER BY decides whether a row that fails is reached", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		setUp(t, i)
		is.Equal(t, "full_scan reads 1 gives 4", read(t, i, h, "select k from t where 10 / (k - 1) > 0 order by k desc limit 1"))
		is.Equal(t, "s4ql: division by zero in / (at offset 22)", read(t, i, h, "select k from t where 10 / (k - 1) > 0 order by k limit 1"))
	})

	t.Run("should compute an expression without a column once, after the checks, also where no row is read, but in a subquery only where the subquery is computed", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		setUp(t, i)
		maxInt := int64(math.MaxInt64)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from t where k = 99 and a = 1 + ?", []any{maxInt}, "s4ql: integer overflow in + (at offset 37)"},
			{"select k from t where k = 1 + ? order by k limit 0", []any{maxInt}, "s4ql: integer overflow in + (at offset 26)"},
			{"select k from t where k is null and a = ? * 2", []any{maxInt}, "s4ql: integer overflow in * (at offset 40)"},
			// A subquery is computed, with its expression, also beside a condition that is never true: a
			// test for NULL of the key, or a comparison with NULL; with LIMIT 0 it is not.
			{"select k from t where k = (select k from t where a = ? * 2)", []any{maxInt}, "s4ql: integer overflow in * (at offset 53)"},
			{"select k from t where k is null and k = (select k from t where a = ? * 2)", []any{maxInt}, "s4ql: integer overflow in * (at offset 67)"},
			{"select k from t where k = ? + 0 and k = (select k from t where k = 1 + ?)", []any{nil, maxInt}, "s4ql: integer overflow in + (at offset 67)"},
			{"select k from t where k = ? and k = (select k from t where k = 1 + ?)", []any{nil, maxInt}, "s4ql: integer overflow in + (at offset 63)"},
			{"select k from t where b = ? and k = (select k from t where k = 1 + ?)", []any{nil, maxInt}, "s4ql: integer overflow in + (at offset 63)"},
			{"select k from t where k + 0 = ? and k = (select k from t where k = 1 + ?)", []any{nil, maxInt}, "s4ql: integer overflow in + (at offset 67)"},
			{"select k from t where k = (select k from t where a = ? * 2) order by k limit 0", []any{maxInt}, "none reads 0 gives "},
			// The names, the lengths, and the types come before.
			{"select k from t where k = 1 + ? and x = 1", []any{maxInt}, "1/1: no such column: x"},
			{"select k from t where k = 1 + ? and s = 1", []any{maxInt}, "s4ql: not supported: an integer literal compared with the column t.s of type TEXT"},
			// So does the refusal of a LIMIT without a total order, of the select or of a subquery.
			{"select k from t where k = 1 + ? limit 1", []any{maxInt}, "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key k (at offset 38)"},
			{"select k from t where k = 1 + ? and k = (select k from t order by a limit 1)", []any{maxInt}, "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key k (at offset 74)"},
			{"select k from t where k = (select k from t where k = 1 + ? limit 1)", []any{maxInt}, "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key k (at offset 65)"},
			// The argument of the LIMIT is read and checked before that refusal, as the argument of the
			// LIMIT of a subquery is.
			{"select k from t where k = 1 + ? limit ?", []any{maxInt, int64(-1)}, "s4ql: not supported: argument 2, which is a negative integer, for LIMIT, which takes an integer from 0"},
		} {
			got := i.queryValues(c.src, values(c.args))
			text := got.message
			if got.err == "" {
				text = read(t, i, h, c.src, c.args...)
			} else if !strings.HasPrefix(text, "s4ql:") {
				text = got.err
			}
			is.Equal(t, c.want, text, c.src)
		}
		got := i.execValues("update t set a = 2 * ? where k = 99", values([]any{maxInt}))
		is.Equal(t, "s4ql: integer overflow in * (at offset 17)", got.message)
		got = i.execValues("delete from t where k = 99 and a = ? - 1", values([]any{int64(math.MinInt64)}))
		is.Equal(t, "s4ql: integer overflow in - (at offset 35)", got.message)
		// The refusal of a LIMIT of a subquery of the WHERE comes before the SET is computed.
		got = i.execValues("update t set n = ? + 1 where k = (select k from t order by a limit 1)", values([]any{maxInt}))
		is.Equal(t, "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key k (at offset 67)", got.message)
	})

	t.Run("should give SQLite's errors of the names of arithmetic where SQLite gives them, and the refusals of its types after them", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		setUp(t, i)
		for _, c := range []struct{ src, want string }{
			{"update t set z = x", "1/1: no such column: x"},
			{"update t set a = x, z = 1", "1/1: no such column: x"},
			{"update t set z = 1, a = x", "1/1: no such column: z"},
			{`update t set a = a + "x"`, `1/1: no such column: "x" - should this be a string literal in single-quotes?`},
			{"update t set a = x + 1 where y = 1", "1/1: no such column: x"},
			{"update t set a = 1 where a + x = 1", "1/1: no such column: x"},
			{"select k from t where x is null and a + y = 1", "1/1: no such column: x"},
			{"select k from t where k is null and a + y = 1", "1/1: no such column: y"},
			{"select k from t where y = a + x", "1/1: no such column: y"},
			{"select k from t where a + x = y", "1/1: no such column: x"},
			{"select k from t where s + 1 = x", "1/1: no such column: x"},
			{"select k from t where s + 1 = 1", "not supported: column of type TEXT in arithmetic (at offset 22)"},
			{"select k from t where k = ? + s", "not supported: column of type TEXT in arithmetic (at offset 30)"},
			{"select k from t where s = k + 1", "not supported: an expression of type integer compared with the column t.s of type TEXT"},
			{"select k from t where s = k + ?", "not supported: an expression of type null compared with the column t.s of type TEXT"},
			{"select k from t where r = k + 1", "not supported: an expression of type integer compared with the column t.r of type REAL"},
			{"select k from t where k = r * 1", "not supported: an expression of type real compared with the column t.k of type INT"},
			{"select k from t where k + 0 = 1.5", "not supported: a real literal compared with an expression of type integer"},
			{"select k from t where k + 0 = 'a'", "not supported: a string literal compared with an expression of type integer"},
			{"select k from t where k * 1 = r * 1", "not supported: an expression of type real compared with an expression of type integer"},
			{"select k from t where k = s", "not supported: the column t.s of type TEXT compared with the column t.k of type INT"},
			{"select k from t where k + 0 = (select s from t)", "not supported: subquery 1, of the column t.s of type TEXT, compared with an expression of type integer"},
			{"select k from t where k + ? = (select s from t)", "not supported: subquery 1, of the column t.s of type TEXT, compared with an expression of type null"},
			{"update t set s = k + 1", "not supported: an expression of type integer for the column t.s of type TEXT"},
			{"update t set a = r + 1", "not supported: an expression of type real for the column t.a of type INT"},
			{"update t set a = s", "not supported: the column t.s of type TEXT for the column t.a of type INT"},
			{"update t set a = 1.5, b = b + 1.5", "not supported: a real literal for the column t.a of type INT"},
			{"update t set b = b + 1.5, a = 1.5", "not supported: a real literal for the column t.a of type INT"},
		} {
			args := []any{}
			if strings.Contains(c.src, "?") {
				args = []any{nil}
			}
			got := i.execValues(c.src, values(args))
			text := got.err
			if got.err == "not supported" {
				text = strings.TrimPrefix(got.message, "s4ql: ")
			}
			is.Equal(t, c.want, text, c.src)
		}
		// The two sides of a comparison are checked in the order of the text: the column of type TEXT
		// on the left before the argument that is text on the right, and the other way round.
		for _, c := range []struct{ src, want string }{
			{"select k from t where s + 1 = k + ?", "s4ql: not supported: column of type TEXT in arithmetic (at offset 22)"},
			{"select k from t where k + ? = s + 1", "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 26)"},
		} {
			is.Equal(t, c.want, i.execValues(c.src, values([]any{"x"})).message, c.src)
		}
		// SQLite gives row value misused at the first leaf of the expression, after the sign of a
		// literal, as the shell shows it.
		is.Equal(t, "", i.exec("create table u (x int primary key, y int) strict, without rowid").err)
		for src, offset := range map[string]int{"select k from t where a + 1 = (select * from u)": 22, "select k from t where (a + 1) * 2 = (select * from u)": 23,
			"select k from t where -a = (select * from u)": 23, "select k from t where -1.5 * a = (select * from u)": 23,
			"select k from t where cast(s ->> '$.a' as text) = (select * from u)": 29, "select k from t where (s -> '$.a') || 'x' = (select * from u)": 25} {
			got := i.queryValues(src, nil)
			is.Equal(t, "1/1: row value misused", got.err, src)
			is.Equal(t, offset, got.offset, src)
		}
		got := i.queryValues("select k from t where k + ? = 1", values([]any{"1"}))
		is.Equal(t, "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 26)", got.message)
		got = i.queryValues("select k from t where k = 2 + ?", values([]any{nil}))
		is.Equal(t, "", got.err)
	})

	t.Run("should give SQLite's string or blob too big for an argument of arithmetic that is too long, after the names and before the refusal of its type", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table t (k int primary key, a int, s text) strict, without rowid",
			"insert into t values (1, 1, 'x')")
		long, longBlob := strings.Repeat("a", 2000), []byte(strings.Repeat("a", 2000))
		for _, arg := range []any{long, longBlob} {
			d.run("select k from t where k + ? = 1", arg).is("18/18: string or blob too big")
			d.run("select k from t where 1 = k + ?", arg).is("18/18: string or blob too big")
			d.run("select k from t where k = 1 + ?", arg).is("18/18: string or blob too big")
			d.run("select k from t where k = (select k from t where a * ? = 1)", arg).is("18/18: string or blob too big")
			d.run("update t set a = a + ? where k = 1", arg).is("18/18: string or blob too big")
			d.run("update t set a = 2 * ?", arg).is("18/18: string or blob too big")
			d.run("update t set s = 1, a = a + ?", arg).is("18/18: string or blob too big")
			d.run("delete from t where a - ? = 0", arg).is("18/18: string or blob too big")
			// The names come first.
			d.run("select k from t where k + ? = x", arg).is("1/1: no such column: x")
		}
		got := d.run("select k from t where k + ? = 1", strings.Repeat("a", 1000))
		got.is("not supported")
		is.Equal(t, "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 26)", got.got.message)
		d.same()
	})

	t.Run("should name the first column in the order of the table that gets NULL and does not take it, as SQLite does, whatever the order of SET", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, a int not null, b int not null) strict, without rowid",
			"insert into t values (1, 1, 1)")
		d.run("update t set b = a + ?, a = b + ?", nil, nil).is("19/1299: NOT NULL constraint failed: t.a")
		d.run("update t set a = b + ?, b = a + ?", nil, nil).is("19/1299: NOT NULL constraint failed: t.a")
		d.run("update t set b = ?, a = b + ?", nil, nil).is("19/1299: NOT NULL constraint failed: t.a")
		d.run("update t set b = a + ?, a = b", nil).is("19/1299: NOT NULL constraint failed: t.b")
		d.run("update t set b = a * 2, a = b + ?", nil).is("19/1299: NOT NULL constraint failed: t.a")
		d.run("update t set b = a + 1, a = b + 1 returning *").ok()
		d.same()
	})

	t.Run("should change the rows of an update that changes the key in the order of the key, as SQLite does, whatever the index that reads them", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table m (k int primary key, a int, b int) strict, without rowid",
			"create index m_a on m (a)",
			"create index m_b on m (b)",
			"insert into m values (1, 10, -1)",
			"insert into m values (2, 20, -2)",
			"insert into m values (3, 30, -3)")
		const unique = "19/1555: UNIQUE constraint failed: m.k"
		// In the order of the key, 1 becomes 2 while 2 is there; in the order of the index on b, 3
		// would become 4 first, and every row would move.
		d.run("update m set k = k + 1").is(unique)
		d.run("update m set k = k + 1 where b <= -1").is(unique)
		d.run("update m set k = k + 1 where a >= 10 returning *").is(unique)
		d.run("update m set k = 4 - k where b < 0").is(unique)
		// In the order of the key, 1 becomes 0 first, and every row moves; in the order of the index on
		// b, 3 would become 2 while 2 is there.
		d.run("update m set k = k - 1 where b <= -1").ok()
		d.run("update m set k = k + 1 where b <= -1 returning *").is(unique)
		d.run("update m set k = k + 10 where b <= -1 returning *").ok()
		d.run("update m set k = a, a = k").ok()
		d.run("update m set k = b where a < 20").ok()
		d.same()
	})

	t.Run("should compute the constants of SET, then of WHERE, then of each subquery, each in the order of the text, and the two sides of a comparison left to right", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		setUp(t, i)
		maxInt := int64(math.MaxInt64)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			// SET before WHERE, and the text's order within each.
			{"update t set a = ? + 1 where k = ? * 2", []any{maxInt, maxInt}, "s4ql: integer overflow in + (at offset 17)"},
			{"update t set a = 1, b = ? * 2 where k = ? + 1", []any{maxInt, maxInt}, "s4ql: integer overflow in * (at offset 24)"},
			{"update t set b = ? + 1, a = ? * 2", []any{maxInt, maxInt}, "s4ql: integer overflow in + (at offset 17)"},
			{"select k from t where k = ? + 1 and a = ? * 2", []any{maxInt, maxInt}, "s4ql: integer overflow in + (at offset 26)"},
			{"select k from t where a = ? * 2 and k = ? + 1", []any{maxInt, maxInt}, "s4ql: integer overflow in * (at offset 26)"},
			{"delete from t where k = 1 / ? and a = ? * 2", []any{int64(0), maxInt}, "s4ql: division by zero in / (at offset 24)"},
			// The constants of the WHERE of the statement before those of its subquery, wherever it stands.
			{"select k from t where k = (select k from t where k = ? + 1) and a = ? * 2", []any{maxInt, maxInt}, "s4ql: integer overflow in * (at offset 68)"},
			// The two sides of a comparison that are computed for each row, left to right, on every row.
			{"select k from t where k + 9223372036854775807 = k / (k - k)", nil, "s4ql: integer overflow in + (at offset 22)"},
			{"select k from t where k / (k - k) = k + 9223372036854775807", nil, "s4ql: division by zero in / (at offset 22)"},
			{"select k from t where k + 9223372036854775807 = (k - k) / k", nil, "s4ql: integer overflow in + (at offset 22)"},
		} {
			got := i.queryValues(c.src, values(c.args))
			if !strings.HasPrefix(c.src, "select") {
				got = i.execValues(c.src, values(c.args))
			}
			is.Equal(t, c.want, got.message, c.src)
		}
	})

	t.Run("should compute the values of SET of each row in the order of the text", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		setUp(t, i)
		// In the row of k = 1, a is 10 and b is 0, so a / b fails with a division by zero and a +
		// 9223372036854775807 with an overflow: the assignment that comes first in the text fails.
		for _, c := range []struct{ src, want string }{
			{"update t set a = a / b, b = a + 9223372036854775807", "s4ql: division by zero in / (at offset 17)"},
			{"update t set b = a + 9223372036854775807, a = a / b", "s4ql: integer overflow in + (at offset 17)"},
			{"update t set n = a / b, r = r * 1e308, a = a + 9223372036854775807 where k = 1", "s4ql: division by zero in / (at offset 17)"},
			{"update t set a = a + 9223372036854775807, n = a / b, r = r * 1e308 where k = 1", "s4ql: integer overflow in + (at offset 17)"},
			{"update t set r = r * 1e308 * 10, a = a / b where k = 1", "s4ql: real result that is not finite in * (at offset 17)"},
			{"update t set a = a / b, r = r * 1e308 * 10 where k = 1", "s4ql: division by zero in / (at offset 17)"},
		} {
			is.Equal(t, c.want, i.execValues(c.src, nil).message, c.src)
		}
	})

	t.Run("should give SQLite's attempt to write a readonly database for an update or a delete in a read-only transaction, and compute no constant there", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, a int, s text) strict, without rowid",
			"insert into t values (1, 1, 'x')")
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		for _, src := range oracleBegin(true) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		maxInt := int64(math.MaxInt64)
		const readOnly = "8/8: attempt to write a readonly database"
		d.run("delete from t where k = 1 + ?", maxInt).is(readOnly)
		d.run("delete from t where k = 99 and a = 1 + ?", maxInt).is(readOnly)
		d.run("update t set a = ? * 2", maxInt).is(readOnly)
		d.run("update t set a = ? * 2 where k = 1", maxInt).is(readOnly)
		d.run("update t set a = a + 1 where k = 1 + ?", maxInt).is(readOnly)
		d.run("update t set a = a + 1").is(readOnly)
		d.run("update t set a = a * 9223372036854775807 where k = 1").is(readOnly)
		d.run("delete from t where a / (a - a) = 1").is(readOnly)
		d.run("delete from t where k = (select k from t where a = 1 + ?)", maxInt).is(readOnly)
		// The write is refused before the values of SET are checked, as for a plain value.
		d.run("update t set a = s + 1").is(readOnly)
		d.run("update t set a = a + ?", "1").is(readOnly)
		d.run("update t set a = 'x'").is(readOnly)
		d.run("update t set s = a + 1").is(readOnly)
		// The names come first, the types of WHERE as in a select, and a select computes its constants
		// as outside a transaction.
		d.run("update t set a = x + 1").is("1/1: no such column: x")
		got := d.run("update t set a = s + 1 where s = k + 1")
		got.is("not supported")
		is.Equal(t, "s4ql: not supported: an expression of type integer compared with the column t.s of type TEXT", got.got.message)
		is.Equal(t, "s4ql: integer overflow in + (at offset 26)", d.i.queryValues("select k from t where k = 1 + ?", values([]any{maxInt})).message)
		is.NotError(t, d.i.c.Rollback(t.Context()))
		for _, src := range oracleEnd(true, false) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		d.same()
	})

	t.Run("should refuse the type of a value of SET before it computes anything, before the access and NOT NULL, on an empty table too, as DO UPDATE does", func(t *testing.T) {
		const table = "create table t (k int primary key, s text, n int, m int not null) strict, without rowid"
		for _, empty := range []bool{false, true} {
			setup := []string{table}
			if !empty {
				setup = append(setup, "insert into t values (1, 'a', 1, 1)", "insert into t values (2, 'b', 2, 2)")
			}
			d := newDuo(t, 0, setup...)
			sqliteNotNull := "19/1299: NOT NULL constraint failed: t.m"
			if empty {
				sqliteNotNull = ""
			}
			for _, c := range []struct {
				src          string
				args         []any
				want, sqlite string
			}{
				// SQLite's division by zero is NULL, which it stores in s.
				{"update t set s = ? / ?", []any{int64(1), int64(0)}, "an expression of type integer for the column t.s of type TEXT", ""},
				{"update t set s = ? / ? returning k", []any{int64(1), int64(0)}, "an expression of type integer for the column t.s of type TEXT", ""},
				// SQLite's comparison with NULL is never true, so it finds no row.
				{"update t set s = 1 where n = ? / ?", []any{int64(1), int64(0)}, "an integer literal for the column t.s of type TEXT", ""},
				{"update t set s = n * 2 where n = ? / ? and k = ? + 1", []any{int64(1), int64(0), int64(math.MaxInt64)}, "an expression of type integer for the column t.s of type TEXT", ""},
				// Before the constants of SET, wherever the refused value stands in the text.
				{"update t set n = ? / ?, s = 1.5", []any{int64(1), int64(0)}, "a real literal for the column t.s of type TEXT", ""},
				// Before NOT NULL of a constant NULL, which reads the table to find a row, and of a value per row.
				{"update t set m = null, s = 1", nil, "an integer literal for the column t.s of type TEXT", sqliteNotNull},
				{"update t set m = n + ?, s = n", []any{nil}, "the column t.n of type INT for the column t.s of type TEXT", sqliteNotNull},
			} {
				got := d.i.execValues(c.src, values(c.args))
				is.Equal(t, "s4ql: not supported: "+c.want, got.message, c.src)
				is.Equal(t, 0, len(got.rows), c.src)
				is.Equal(t, "", d.o.run(t, "savepoint s").err)
				is.Equal(t, c.sqlite, d.o.run(t, c.src, oracleArgs(c.args)...).err, "SQLite: "+c.src)
				is.Equal(t, "", d.o.run(t, "rollback to s").err)
				is.Equal(t, "", d.o.run(t, "release s").err)
			}
			d.same()
		}
	})

	t.Run("should refuse the type of a value of SET inside a write transaction, which goes on, and give the read-only error first in a read-only one", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, s text, n int) strict, without rowid",
			"insert into t values (1, 'a', 1)")
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.o.run(t, "begin").err)
		d.run("update t set n = n + 1").ok()
		got := d.run("update t set s = ? / ?", int64(1), int64(0))
		got.is("not supported")
		is.Equal(t, "s4ql: not supported: an expression of type integer for the column t.s of type TEXT", got.got.message)
		d.run("update t set n = n + 1").ok()
		is.NotError(t, d.i.c.Commit(t.Context()))
		is.Equal(t, "", d.o.run(t, "commit").err)
		is.Equal(t, `columns "k INT, s TEXT, n INT", rows ["1,\"a\",3"]`, d.i.queryValues("select * from t", nil).String())

		// SQLite refuses the write before it looks at a value of SET, and the engine checks no type of
		// SET there, as DO UPDATE does not.
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		for _, src := range oracleBegin(true) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		d.run("update t set s = ? / ?", int64(1), int64(0)).is("8/8: attempt to write a readonly database")
		d.run("update t set s = 1 where n = (select n from t)").is("8/8: attempt to write a readonly database")
		is.NotError(t, d.i.c.Rollback(t.Context()))
		for _, src := range oracleEnd(true, false) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		d.same()
	})

	t.Run("should set every column from the row as it was, check NOT NULL on each row with a value per row, change nothing where one row fails, and leave the count of changes then", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		setUp(t, i)
		is.Equal(t, `columns "k INT, a INT, b INT", rows ["1,0,10" "2,2,20" "3,3,30" "4,4,null"]`, i.queryValues("update t set a = b, b = a returning k, a, b", nil).String())
		is.Equal(t, `columns "k INT, n INT", rows ["1,10" "2,20" "3,30"]`, i.queryValues("update t set n = b where b is not null returning k, n", nil).String())
		before := i.state()
		changes := i.changes
		got := i.execValues("update t set n = b", nil)
		is.Equal(t, "19/1299: NOT NULL constraint failed: t.n", got.err)
		is.Equal(t, int64(0), i.changes)
		is.Equal(t, before, i.state())
		i.changes = changes
		got = i.execValues("update t set a = a * 4611686018427387904 returning a", nil)
		is.Equal(t, "s4ql: integer overflow in * (at offset 17)", got.message)
		is.Equal(t, changes, i.changes)
		is.Equal(t, before, i.state())
		e, _ := h.last(t)
		is.Equal(t, "evaluation_error", e[engine.AttrOutcome])
		is.Equal(t, "s4ql: integer overflow in * (at offset 17)", e[engine.AttrError])
		// A transaction goes on after the failure, with what it did before.
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", i.execValues("update t set n = n + 1 where k = 1", nil).err)
		is.Equal(t, evaluationError, i.execValues("update t set a = a / (k - 1)", nil).err)
		is.Equal(t, `columns "n INT", rows ["11"]`, i.queryValues("select n from t where k = 1", nil).String())
		// One that fails on its last row, in the order of the key, takes back the rows before it.
		is.Equal(t, "s4ql: division by zero in / (at offset 17)", i.execValues("update t set n = n / (k - 4)", nil).message)
		is.Equal(t, `columns "k INT, n INT", rows ["1,11" "2,20" "3,30" "4,4"]`, i.queryValues("select k, n from t", nil).String())
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, `columns "n INT", rows ["11"]`, i.queryValues("select n from t where k = 1", nil).String())
	})
}

// The differences of text from SQLite under the length limit that docs/todo/text-functions.md records,
// in "The engine and the driver", each a kind that [pair.textDifference] excuses, where the engine
// and SQLite part on whether a text too long is computed. Each rule checks the cause that the notes
// give, by SQLite's own result of the text that is too long.
const (
	// excusedTextSubquery is "a scalar subquery is computed whenever the statement runs, but with LIMIT
	// 0, where SQLite computes it when a row reaches it".
	excusedTextSubquery = "scalar subquery with a text too long, which the engine computes and SQLite does not"
	// excusedTextAccess is the general case of the three where s4ql is laxer: "more generally, the
	// rows that a statement evaluates are those of its access, and SQLite evaluates the terms that an
	// index covers before the others and those with a subquery last, so where the two read or order
	// differently, one fails and the other does not", where every text is short enough on the rows
	// that the access of the engine reads.
	excusedTextAccess = "text that SQLite finds too long only on rows that the access of the engine does not read"
	// excusedTextOrder is the general case where s4ql is stricter, of the sentence of
	// [excusedTextAccess]: the engine computes a text with a column on a row of its access in the
	// order of the text, which SQLite does not read, or rules out first by a term that an index covers.
	excusedTextOrder = "text with a column that SQLite finds too long on a row of the access of the engine, which SQLite reads otherwise and computes on no row"
	// excusedTextNull is the first of the cases where s4ql is laxer: "a condition with a value of NULL
	// makes the access read nothing, so a condition before it in the text is never evaluated, where
	// SQLite reads the rows and fails on the first".
	excusedTextNull = "comparison with NULL, which makes the engine read no row, beside a text that SQLite finds too long"
	// excusedTextPropagated is the second: "SQLite propagates a constant of an equality of the WHERE
	// of a select and of a scalar subquery into the other terms (propagateConstants), which turns them
	// into constants that it computes before any row".
	excusedTextPropagated = "text that SQLite makes a constant by an equality of its WHERE and finds too long before any row, which the engine computes for each row"
	// excusedTextHoisted is the third: "the constants of a subquery are computed with the subquery,
	// where SQLite computes one without a call before any row, also where it does not run the
	// subquery", for a subquery that the rules of order do not compute, as one of LIMIT 0, or in a
	// select of LIMIT 0.
	excusedTextHoisted = "text of a subquery without a call, too long, which SQLite computes before any row and the engine with the subquery"
	// excusedTextConstant is where s4ql is stricter by the rule of order of every expression without
	// a column: the engine computes a text without a column once, before the access and before any
	// row, also with LIMIT 0 and where the access reads no row, where SQLite computes a value of SET
	// for each row that the update changes, a side with a call only when a row reaches it, and a side
	// without a call that may serve its search only where the search uses it.
	excusedTextConstant = "text without a column, too long, which the engine computes before any row and SQLite only when a row reaches it"
	// excusedTextPart is where s4ql is laxer by the same rule: a part without a column of an
	// expression with a column is computed with it on each row, and SQLite computes a concatenation
	// without a column and without a call inside it once, before any row.
	excusedTextPart = "part without a column of a text with a column, too long, which SQLite computes before any row and the engine on each row"
)

// textDifference names the recorded difference of text from SQLite under the length limit that the
// call c of a statement s with text shows, where the engine gives got and SQLite want, one of them `string or blob too big` and the other no error, as one of
// the kinds of [excusedTextSubquery] and the seven after it; or "" where it shows none of them. Where
// the engine fails and SQLite does not, SQLite must have given no row and changed none, since a row
// that it gives is one whose every condition it computed, and the rules of order must compute a text
// too long that SQLite does not:
//
//   - a text without a column, of SET or of a side of a condition of the WHERE of the statement or of
//     a subquery that the rules compute, which SQLite finds too long alone, as [pair.constantTooLong]
//     says: [excusedTextConstant];
//   - a scalar subquery that the rules compute and that SQLite fails alone with `string or blob too
//     big`: [excusedTextSubquery];
//   - a text with a column that SQLite finds too long for a row that the rule may evaluate it on, as
//     [pair.textTooLongWithin] says, of the access of the engine where the model chooses it:
//     [excusedTextOrder].
//
// It judges only SQLite's answer: that the engine's error is the one that the rules give, whatever
// SQLite gives, is [pair.writeOrder]'s for an update or a delete without a subquery, and
// [pair.constantOrder]'s for the constants of a select or of a statement with a subquery.
//
// Where SQLite fails and the engine gives no row and changes none, the statement must have no text
// that [pair.constantTooLong] finds, since the engine computes it before any row and fails, and the
// engine must have had a reason to compute nothing that SQLite computed:
//
//   - a comparison of the WHERE of the statement or of a subquery with a value that is NULL, which no
//     row holds for: [excusedTextNull];
//   - an equality of the WHERE of a select or of a subquery of a column alone with a value without a
//     column, and another condition of that WHERE that has no column with the value in place of the
//     column, of which a side is a text that SQLite finds too long alone, as [pair.propagated] says:
//     [excusedTextPropagated];
//   - a condition of the WHERE of a subquery that the engine did not compute with a text without a
//     column and without a call, which SQLite finds too long alone: [excusedTextHoisted];
//   - a text of the statement that SQLite finds too long only on rows that the access of the engine,
//     as the model chooses it, does not read, as [pair.outsideAccess] says: [excusedTextAccess];
//   - a text with a column of which a part without a column is a text that SQLite finds too long
//     alone: [excusedTextPart].
func (p *pair) textDifference(c stmttest.Call, got, want answer) string {
	t, o := p.t, p.o
	t.Helper()
	// The statement of the call, with its subqueries, whose values the engine computed, where it did,
	// and not the statement with those values in their place, which SQLite ran.
	s, err := stmt.Check(c.Src)
	args := oracleArgs(c.Args)
	if p.i.limit == 0 || err != nil || s == nil || len(args) != s.Parameters() || !textIn(s) {
		return ""
	}
	// A count of changes is that of the last write, so a select keeps it.
	_, isSelect := s.(*stmt.Select)
	switch {
	case got.err == tooBig && want.err == "":
		if changes, _ := o.changes(t); len(want.rows) > 0 || !isSelect && changes > 0 {
			return ""
		}
		// The rules compute a text without a column before any row, of the statement and of each
		// subquery that they compute, whatever the rows.
		if p.constantTooLong(s, args) {
			return excusedTextConstant
		}
		// The rules compute each subquery whenever the statement runs, but with LIMIT 0, before any of
		// its own rows, where SQLite computes it when a row reaches it.
		uncomputed := uncomputedOf(s, args)
		for _, q := range subqueriesIn(s) {
			var bound []any
			for _, n := range parametersIn(q) {
				bound = append(bound, args[n-1])
			}
			if !uncomputed(q) && o.run(t, c.Src[q.Span.Start:q.Span.End], bound...).err == tooBig {
				return excusedTextSubquery
			}
		}
		access, _ := p.modelGuard(s, args)
		if !isSelect {
			access, _ = p.writeGuard(s, args)
		}
		if p.textTooLongWithin(s, args, access) {
			return excusedTextOrder
		}
	case want.err == tooBig && got.err == "" && len(got.rows) == 0 && (isSelect || p.i.changes == 0):
		// The rule computes such a text before any row, so the engine must have failed.
		if p.constantTooLong(s, args) {
			return ""
		}
		_, cs := tableWhere(s)
		wheres := [][]stmt.Condition{cs}
		for _, q := range subqueriesIn(s) {
			wheres = append(wheres, q.Where)
		}
		kind := p.laxerText(s, isSelect, wheres, args)
		if kind == excusedTextNull {
			return kind
		}
		// Of the others, the engine's answer is right only if SQLite gives it without the length
		// limit, as the run of SQLite that has no text too long gives it: of the statement that SQLite
		// ran, with the values of the subqueries that the engine computed in their place, where it
		// computed them.
		ran, ranArgs := c.Src, args
		if p.computed != nil {
			ran, ranArgs = p.sub.flatten(p.computed)
		}
		if kind != "" && p.noneUnlimited(ran, ranArgs, c.Query) {
			return kind
		}
	}
	return ""
}

// laxerText names the case where s4ql is laxer than SQLite that the select, the update, or the delete
// s with the arguments args shows, of the WHERE of s and those of its subqueries, wheres, where
// SQLite fails with `string or blob too big` and the engine gives no row and changes none:
// [excusedTextNull] or [excusedTextPropagated] of the first WHERE that has one, in that order, then
// [excusedTextHoisted], [excusedTextAccess], or [excusedTextPart]; or "" for none. Each names why the engine computed
// nothing too long; only [excusedTextNull] also says that no row holds for the WHERE.
func (p *pair) laxerText(s stmt.Statement, isSelect bool, wheres [][]stmt.Condition, args []any) string {
	for i, w := range wheres {
		for _, cond := range w {
			if p.nullValue(cond, args, i) {
				return excusedTextNull
			}
		}
		of, _ := tableWhere(s)
		if i > 0 {
			of = subqueriesIn(s)[i-1].Table
		}
		if (isSelect || i > 0) && p.propagated(of, w, args) {
			return excusedTextPropagated
		}
	}
	uncomputed := uncomputedOf(s, args)
	for _, q := range subqueriesIn(s) {
		// The engine computes no subquery of a select of LIMIT 0. SQLite runs the statement with the
		// values of the subqueries that the engine computed in their place, so a subquery that the
		// engine computed is not here.
		if p.computed != nil || !uncomputed(q) {
			continue
		}
		for _, cond := range q.Where {
			e := cond.Value.Expression
			if isTextExpression(e) && !e.PerRow() && !hasCall(e) && p.tooLongAlone(e, args) {
				return excusedTextHoisted
			}
		}
	}
	if p.outsideAccess(s, args) {
		return excusedTextAccess
	}
	if p.partTooLong(s, args) {
		return excusedTextPart
	}
	return ""
}

// constantTooLong reports whether the select, the update, or the delete s with the arguments args
// has a text without a column, of SET or of a side of a condition of its WHERE or of a subquery that
// the rules of order compute, which SQLite finds too long alone. The rule computes such a text once,
// before the access and before any row, so the engine fails the statement whatever the rows.
func (p *pair) constantTooLong(s stmt.Statement, args []any) bool {
	subs, uncomputed := subqueriesIn(s), uncomputedOf(s, args)
	for _, site := range unlistedSites(s) {
		if site.Sub > 0 && uncomputed(subs[site.Sub-1]) {
			continue
		}
		if isTextExpression(site.Root) && !site.Root.PerRow() && p.tooLongAlone(site.Root, args) {
			return true
		}
	}
	return false
}

// uncomputedOf gives a function that reports whether the rules of order compute no constant of a
// subquery q of the statement s with the arguments args: where q has a LIMIT of 0, which reads
// nothing, or s computes no subquery, as [computesNone] says, as for a select of LIMIT 0.
func uncomputedOf(s stmt.Statement, args []any) func(q stmt.Select) bool {
	none := computesNone(s, args)
	return func(q stmt.Select) bool {
		return none || limitZero(q.Limit, args)
	}
}

// partTooLong reports whether a text with a column of the select, the update, or the delete s, with
// the arguments args, has a part without a column and without a call that is a text that SQLite
// finds too long alone, which SQLite computes before any row, where the engine computes the site on
// no row: in a subquery that the rules of order do not compute, in a select of LIMIT 0, or where no
// row of the table of its site holds for the conditions of its access (for the statement, where the
// model chooses it) and those that may let a row reach it, as [stmttest.SiteGuard] gives them.
func (p *pair) partTooLong(s stmt.Statement, args []any) bool {
	t, o := p.t, p.o
	t.Helper()
	table, _ := tableWhere(s)
	subs, uncomputed := subqueriesIn(s), uncomputedOf(s, args)
	sel, isSelect := s.(*stmt.Select)
	var access []stmt.Condition
	switch {
	case isSelect && sel.Subqueries == nil && !p.i.e.ScansAll():
		access, _ = p.accessRange(sel, args)
	case !isSelect:
		access, _ = p.writeGuard(s, args)
	}
	var part func(e stmt.Expression) bool
	part = func(e stmt.Expression) bool {
		if !e.PerRow() {
			return e.Kind == stmt.ExprConcat && !hasCall(e) && p.tooLongAlone(e, args)
		}
		return slices.ContainsFunc(e.Operands, part)
	}
	for _, site := range unlistedSites(s) {
		if !isTextExpression(site.Root) || !site.Root.PerRow() || !part(site.Root) {
			continue
		}
		if site.Sub > 0 {
			if p.computed != nil {
				// SQLite ran the statement with the computed subquery values in their place, so no
				// site of a subquery ran in SQLite.
				continue
			}
			if uncomputed(subs[site.Sub-1]) {
				return true
			}
		} else if isSelect && limitZero(sel.Limit, args) {
			return true
		}
		of, inner, guard := table, subs, slices.Concat(access, stmttest.SiteGuard(s, site))
		if site.Sub > 0 {
			of, inner, guard = subs[site.Sub-1].Table, nil, stmttest.SiteGuard(s, site)
		}
		rows, bound := stmttest.SelectText(&stmt.Select{Table: of, Where: guard, Subqueries: inner}, args, "")
		// For s4ql's order, as [oracle.run] runs a statement, which the query around it would hide.
		rows, _ = stmttest.Unserved(rows)
		if a := o.unlimited(t, "select count(*) from ("+rows+")", bound...); a.err == "" && len(a.rows) == 1 && a.rows[0] == "0" {
			return true
		}
	}
	return false
}

// noneUnlimited reports whether SQLite, without the length limit, gives no error and no row for the
// select of src with the arguments args, and no error and no change for the update or the delete of
// src: no row of its table holds for its WHERE, as SQLite counts them in a select of its own, which
// changes nothing, also not SQLite's count of changes. A select that does not run as a query gives
// the engine no rows to compare, so it needs no error alone.
func (p *pair) noneUnlimited(src string, args []any, query bool) bool {
	t, o := p.t, p.o
	t.Helper()
	s, err := stmt.Check(src)
	if err != nil || s == nil || len(args) != s.Parameters() {
		return false
	}
	if _, ok := s.(*stmt.Select); ok {
		a := o.unlimited(t, src, args...)
		return a.err == "" && (len(a.rows) == 0 || !query)
	}
	table, where := tableWhere(s)
	if table.Value == "" {
		return false
	}
	rows, bound := stmttest.SelectText(&stmt.Select{Table: table, Where: where, Subqueries: subqueriesIn(s)}, args, "")
	// For s4ql's order, as [oracle.run] runs a statement, which the query around it would hide.
	rows, _ = stmttest.Unserved(rows)
	a := o.unlimited(t, "select count(*) from ("+rows+")", bound...)
	return a.err == "" && len(a.rows) == 1 && a.rows[0] == "0"
}

// outsideAccess reports whether SQLite finds a text of the select, the update, or the delete s, with
// the arguments args, too long only on rows that the access of the engine does not read: where the
// model chooses the access, as [pair.accessRange], for a select without subqueries, and
// [pair.writeGuard] give the conditions of its range, no text is too long for a row of that range that the rule may evaluate it on, and one is for
// a row outside it, as [pair.textTooLongWithin] says.
func (p *pair) outsideAccess(s stmt.Statement, args []any) bool {
	var guard []stmt.Condition
	ok := false
	switch sel, isSelect := s.(*stmt.Select); {
	case isSelect && sel.Subqueries == nil:
		// A LIMIT reads fewer of the rows of the range, which holds them all.
		guard, ok = p.accessRange(sel, args)
	case !isSelect:
		guard, ok = p.writeGuard(s, args)
	}
	return ok && guard != nil && !p.textTooLongWithin(s, args, guard) && p.textTooLong(s, args)
}

// textTooLong reports whether SQLite finds a text of the select, the update, or the delete s, with the
// arguments args, too long where the rules of order compute it, in the statement or in a subquery
// that they compute, as [uncomputedOf] says: a text without a column alone, which they compute
// before any row; or a text with a column for a row of the table of its site that its
// conditions before it may let reach it, as [stmttest.SiteGuard] gives them, which SQLite reads into
// a table of its own before it computes the text on each of its rows, so that it computes the text on
// no other row.
func (p *pair) textTooLong(s stmt.Statement, args []any) bool {
	return p.textTooLongWithin(s, args, nil)
}

// textTooLongWithin is [pair.textTooLong] for a statement whose access is known: a row of a site of
// the statement, not of a subquery, must also be one that every condition of access holds for, which
// are conditions of the table of s with literal values, as of the range of the rows that the access
// of s reads. Without conditions, it is [pair.textTooLong].
func (p *pair) textTooLongWithin(s stmt.Statement, args []any, access []stmt.Condition) bool {
	t, o := p.t, p.o
	t.Helper()
	table, _ := tableWhere(s)
	subs, uncomputed := subqueriesIn(s), uncomputedOf(s, args)
	sel, isSelect := s.(*stmt.Select)
	for _, site := range unlistedSites(s) {
		if !isTextExpression(site.Root) {
			continue
		}
		if site.Sub > 0 && uncomputed(subs[site.Sub-1]) {
			continue
		}
		if !site.Root.PerRow() {
			// Computed before any row.
			if p.tooLongAlone(site.Root, args) {
				return true
			}
			continue
		}
		if site.Sub == 0 && isSelect && limitZero(sel.Limit, args) {
			continue
		}
		// A text with a column, for each row of r. Even with `as materialized`, SQLite hoists a
		// constant concatenation inside site.Root before scanning r, so skip empty r first.
		of, inner, guard := table, subs, slices.Concat(access, stmttest.SiteGuard(s, site))
		if site.Sub > 0 {
			of, inner, guard = subs[site.Sub-1].Table, nil, stmttest.SiteGuard(s, site)
		}
		rows, bound := stmttest.SelectText(&stmt.Select{Table: of, Where: guard, Subqueries: inner}, args, "")
		// For s4ql's order, as [oracle.run] runs a statement, which the query around it would hide.
		rows, _ = stmttest.Unserved(rows)
		if a := o.unlimited(t, "select 1 from ("+rows+") limit 1", bound...); a.err != "" || len(a.rows) == 0 {
			continue
		}
		text, textArgs := stmttest.ExpressionText(site.Root, args)
		if o.run(t, "with r as materialized ("+rows+") select "+text+" from r", append(bound, textArgs...)...).err == tooBig {
			return true
		}
	}
	return false
}

// textIn reports whether the statement s has text of ||, lower, or hex: in the SET of an update, or on
// a side or an element of IN of a condition of its WHERE or of the WHERE of a subquery.
func textIn(s stmt.Statement) bool {
	var es []stmt.Expression
	if u, ok := s.(*stmt.Update); ok {
		for _, a := range u.Set {
			es = append(es, a.Value.Expression)
		}
	}
	_, where := tableWhere(s)
	for _, q := range subqueriesIn(s) {
		where = append(where[:len(where):len(where)], q.Where...)
	}
	for _, c := range where {
		es = append(es, c.Expression, c.Value.Expression)
		for _, e := range c.List {
			es = append(es, e.Expression)
		}
	}
	return slices.ContainsFunc(es, isTextExpression)
}

// isTextExpression reports whether e is text: a concatenation or a call at its root.
func isTextExpression(e stmt.Expression) bool {
	return e.Kind == stmt.ExprConcat || e.Kind == stmt.ExprCall
}

// hasCall reports whether the expression e has a call of a function.
func hasCall(e stmt.Expression) bool {
	return e.Kind == stmt.ExprCall || slices.ContainsFunc(e.Operands, hasCall)
}

// tooLongAlone reports whether SQLite gives `string or blob too big` for the expression e without a
// column alone, with the arguments args of its statement.
func (p *pair) tooLongAlone(e stmt.Expression, args []any) bool {
	text, bound := stmttest.ExpressionText(e, args)
	return p.o.run(p.t, "select "+text, bound...).err == tooBig
}

// nullValue reports whether the comparison c, of the WHERE of a statement for sub 0 or of its
// subquery sub otherwise, with the arguments args, has a value that is NULL, which no row holds for:
// a literal or an argument, a value without a column that SQLite computes as NULL, or a subquery
// whose value the engine computed as NULL.
func (p *pair) nullValue(c stmt.Condition, args []any, sub int) bool {
	v := c.Value
	switch {
	case c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull:
		return false
	case v.Subquery > 0:
		if sub != 0 || p.computed == nil {
			return false
		}
		kind := p.computed[v.Subquery-1].WhichKind()
		return kind == s4qlpb.Value_Null_case || kind == s4qlpb.Value_Kind_not_set_case
	case v.Expression.Present():
		if v.Expression.PerRow() {
			return false
		}
		text, bound := stmttest.ExpressionText(v.Expression, args)
		a := p.o.run(p.t, "select "+text+" is null", bound...)
		return a.err == "" && len(a.rows) == 1 && a.rows[0] == "1"
	}
	return stmttest.BoundValue(v, args) == nil
}

// propagated reports whether the conditions where, of a WHERE of the table with the arguments args,
// have what SQLite's propagation of a constant (propagateConstants) makes a text too long that it
// computes before any row: equalities of columns alone, not of type BLOB, whose affinity limits the
// propagation, each with a plain value or an expression whose every column has a constant of such an
// equality, and another condition, a comparison, that has no column with every constant in place of
// its column, which SQLite computes before any row as a constant, and of which a side is a text that
// SQLite finds too long alone. It may name a statement that SQLite does not fail, as one whose
// constant comparison before it is false: the rule that asks it requires SQLite's answer without the
// length limit too.
func (p *pair) propagated(table stmt.Name, where []stmt.Condition, args []any) bool {
	t, o := p.t, p.o
	t.Helper()
	_, columns := o.columns(t, table.Value)
	// SQLite collects every equality of a column with a constant at once, and puts each constant in
	// place of every other occurrence of its column; then it collects again, since an equality whose
	// value had only such columns, as `v = lower(u)` beside `u = 'q'`, is one with a constant now, and
	// stops where it finds no new one. A column that is in place of a constant is no longer one that
	// an equality may give a constant, and a column with two equalities gets that of the last in the
	// text, as findConstInWhere walks the terms from the last. A value that is a column alone has the
	// affinity of its column, which constInsert does not take.
	constants := map[string]stmt.Expression{}
	of := map[string]int{}
	for {
		found := map[string]int{}
		for i := len(where) - 1; i >= 0; i-- {
			eq := where[i]
			if eq.Operator != stmt.OpEqual || eq.Expression.Present() || eq.Value.Subquery > 0 || eq.Value.Expression.Kind == stmt.ExprColumn {
				continue
			}
			if position := stmttest.ColumnOf(columns, eq.Column); position < 0 || columns[position].Type == "BLOB" {
				continue
			}
			fold := eq.Column.Fold()
			if _, ok := constants[fold]; ok {
				continue
			}
			if _, ok := found[fold]; ok || substitutedAll(eq.Value.Expression, constants).PerRow() {
				continue
			}
			found[fold] = i
		}
		if len(found) == 0 {
			break
		}
		values := map[string]stmt.Expression{}
		for fold, i := range found {
			value := substitutedAll(where[i].Value.Expression, constants)
			if !value.Present() {
				value = valueOfTerm(where[i].Value, args)
			}
			values[fold] = value
		}
		for fold, value := range values {
			constants[fold], of[fold] = value, found[fold]
		}
	}
	if len(constants) == 0 {
		return false
	}
	for j, other := range where {
		// A subquery that is the value of the other condition has no column of the table, so it is a
		// constant beside a side that has none.
		if other.Operator == stmt.OpIsNull || other.Operator == stmt.OpIsNotNull {
			continue
		}
		left := substitutedAll(other.Expression, constants)
		if !other.Expression.Present() {
			fold := other.Column.Fold()
			value, ok := constants[fold]
			if !ok || of[fold] == j {
				// The column of the equality that gives its constant stays.
				continue
			}
			left = value
		}
		right := substitutedAll(other.Value.Expression, constants)
		if left.PerRow() || right.PerRow() {
			continue
		}
		for _, side := range []stmt.Expression{left, right} {
			if isTextExpression(side) && p.tooLongAlone(side, args) {
				return true
			}
		}
	}
	return false
}

// valueOfTerm of the plain value t, a literal or a parameter, with the arguments args, as an
// expression of the parameter or the literal.
func valueOfTerm(t stmt.Term, args []any) stmt.Expression {
	if t.Parameter > 0 {
		return stmt.Expression{Kind: stmt.ExprParameter, Parameter: t.Parameter}
	}
	return stmt.Expression{Kind: stmt.ExprValue, Value: t.Value}
}

// substitutedAll is the expression e with the constant of constants in place of each column whose fold
// it has.
func substitutedAll(e stmt.Expression, constants map[string]stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		if value, ok := constants[e.Column.Fold()]; ok {
			return value
		}
		return e
	}
	if len(e.Operands) == 0 {
		return e
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = substitutedAll(o, constants)
	}
	return e
}

func TestPair_text(t *testing.T) {
	// The cases of docs/todo/text-functions.md, under a limit of 1,000 with arguments of 600 bytes, on
	// a table t of one row and an empty table e, each with an index on s, and a table q of one row
	// with a key of text and an index on v, which does not take NULL.
	a, b, b450, long := strings.Repeat("a", 600), strings.Repeat("b", 600), strings.Repeat("b", 450), strings.Repeat("l", 1000)
	newSetUp := func(t *testing.T) (*pair, tally) {
		t.Helper()
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		for _, src := range []string{
			"create table t (k int primary key, s text, u text, v text) strict, without rowid",
			"create index t_s on t (s)",
			"insert into t values (1, 'a', 'b', 'c')",
			"create table e (k int primary key, s text, u text, v text) strict, without rowid",
			"create index e_s on e (s)",
			"create table q (id text primary key, v text not null) strict, without rowid",
			"create index q_v on q (v)",
			"insert into q values ('m_1', 'x')",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p, y
	}

	for _, c := range []struct {
		name, src string
		args      []any
		err       string
		kind      string
	}{
		{"should excuse a text with a call that may serve the access, which the engine computes before any row and SQLite does not", "select k from t where k = 99 and s = lower(? || ?)", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text without a call that serves the access in a select of LIMIT 0", "select k from t where s = ? || ? order by k limit 0", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text without a call on the upper bound of an index on an empty table", "select k from e where s <= ? || ?", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text without a call on the upper bound of an index above every row", "delete from t where s > 'z' and s < ? || ?", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text without a call on the key where SQLite searches an index", "select id from q where v is null and id = ? || ?", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text without a column of a subquery that the rules compute, which SQLite does not reach", "select k from t where k = 99 and u = (select s from t where s = ? || ?)", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a scalar subquery with a text with a column too long, which the rules compute and SQLite does not reach", "select k from t where k = 99 and u = (select s from t where s || ? = 'x')", []any{long}, tooBig, excusedTextSubquery},
		{"should excuse a comparison with NULL beside a text that SQLite finds too long", "select k from t where s || ? = 'x' and u = ?", []any{long, nil}, "", excusedTextNull},
		{"should excuse a comparison with NULL in a delete", "delete from t where s || ? = 'x' and u = ?", []any{long, nil}, "", excusedTextNull},
		{"should excuse a text that SQLite makes a constant by an equality", "select k from e where u = 'q' and u || ? = 'x'", []any{long}, "", excusedTextPropagated},
		{"should excuse a text that SQLite makes a constant by an equality of the column with a text", "select k from e where u = lower(?) and u || ? = 'x'", []any{a, b}, "", excusedTextPropagated},
		{"should excuse a text that SQLite makes a constant by two equalities at once", "select k from e where u = ? and v = 'A' and lower(v || 'x') <> lower(u || ?)", []any{a, b450}, "", excusedTextPropagated},
		{"should excuse a text that SQLite makes a constant by three equalities at once", "select k from e where u = ? and v = 'A' and s = 'B' and s || v || 'x' <> lower(u || ?)", []any{a, b450}, "", excusedTextPropagated},
		{"should excuse a text that SQLite makes a constant by an equality whose value has a column of another equality", "select k from e where u = ? and v = lower(u) and v || ? = 'x'", []any{a, b450}, "", excusedTextPropagated},
		{"should excuse a text that SQLite finds too long on a row that the access of the engine does not read", "update q set v = 'y' where id <= lower(?) || ? and id || ? >= ? and id <= ''", []any{"\U0010ffff", "", strings.Repeat("e", 998), "B"}, "", excusedTextAccess},
		{"should excuse a text of a subquery that may serve its access, which SQLite computes before any row", "select k from t where u = (select u from t where k = 5 and s = ? || ?) order by k limit 0", []any{a, b}, "", excusedTextHoisted},
		{"should excuse a text of a subquery that serves no access in a select of LIMIT 0, which SQLite computes before any row and the engine does not compute", "select k from t where u = (select u from t where u = ? || ?) order by k limit 0", []any{a, b}, "", excusedTextHoisted},
		{"should excuse a text with a call compared with !=, which the engine computes before any row and SQLite does not", "select k from t where k = 99 and s <> lower(? || ?)", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a text with a call of SET, which the engine computes before any row and SQLite does not", "update t set u = lower(? || ?) where k = 99", []any{a, b}, tooBig, excusedTextConstant},
		{"should excuse a part without a column of a text with a column, which SQLite computes before any row", "delete from t where k = 99 and ? || ? || s = 'x'", []any{a, b}, "", excusedTextPart},
		{"should excuse a part without a column of a value of SET, which SQLite computes before any row", "update t set u = s || (? || ?) where k = 99", []any{a, b}, "", excusedTextPart},
		{"should excuse a part without a column before an access condition that reads no row", "select k from t where ? || ? || u = 'x' and k = 99", []any{a, b}, "", excusedTextAccess},
		{"should excuse a part without a column in a select of LIMIT 0", "select k from t where ? || ? || u = 'x' order by k limit 0", []any{a, b}, "", excusedTextPart},
		{"should excuse a part without a column in a subquery of a select of LIMIT 0", "select k from t where u = (select s from t where ? || ? || v = 'x') order by k limit 0", []any{a, b}, "", excusedTextPart},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, y := newSetUp(t)
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Args: c.args, Query: strings.HasPrefix(c.src, "select"), Supported: true}), c.src)
			is.Equal(t, c.err, p.last.err, c.src)
			is.Equal(t, 1, y["excused: "+c.kind], c.src)
			is.Equal(t, p.o.state(t), p.i.state())
		})
	}

	t.Run("should reject an answer of the engine that is not the first failure of a constant, and decide nothing where SQLite refuses the walk", func(t *testing.T) {
		p, y := newSetUp(t)
		divide := func(src string) answer {
			return answer{err: evaluationError, eval: &expr.Error{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide, Span: stmt.Span{Start: strings.Index(src, "1 / ?")}}}
		}
		for _, c := range []struct {
			src  string
			args []any
			got  answer
			ok   bool
		}{
			{"select k from t where k = 99 and s = lower(? || ?)", []any{a, b}, answer{columns: "k INT"}, false},
			{"select k from t where k = 99 and s = lower(? || ?)", []any{a, b}, answer{err: tooBig}, true},
			{"select k from t where k = 1 / ? and u = ? || ?", []any{int64(0), a, b}, answer{err: tooBig}, false},
			{"select k from t where k = 1 / ? and u = ? || ?", []any{int64(0), a, b}, divide("select k from t where k = 1 / ? and u = ? || ?"), true},
			{"select k from t where u = ? || ? and k = 1 / ?", []any{a, b, int64(0)}, divide("select k from t where u = ? || ? and k = 1 / ?"), false},
			{"select k from t where k = 1 / ? and u = (select s from t where v = ? || ?)", []any{int64(1), a, b}, answer{err: evaluationError}, false},
			{"update t set u = 'x' where k = 99 and u = (select s from t where v = hex(?))", []any{a}, answer{}, false},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			decided, why := p.constantOrder(stmttest.Call{Src: c.src, Args: c.args}, s, c.args, c.got)
			is.True(t, decided, c.src)
			is.Equal(t, c.ok, why == "", c.src+": "+why)
		}
		for _, c := range []struct {
			src  string
			args []any
			got  answer
			ok   bool
		}{
			{"insert into q values ('m_9', 'x') on conflict (id) do update set v = lower(? || ?)", []any{a, b}, answer{}, false},
			{"insert into q values ('m_9', 'x') on conflict (id) do update set v = v || (? || ?)", []any{a, b}, answer{err: tooBig}, true},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			kind, why := p.upsertParts(stmttest.Call{Src: c.src, Args: c.args}, s.(*stmt.Insert), c.args, c.got, false)
			is.Equal(t, excusedUpsertPart, kind, c.src)
			is.Equal(t, c.ok, why == "", c.src+": "+why)
		}
		// The walk repeats the text of each operand, so a long chain of constant operators has more
		// arguments than SQLite takes, where the statement itself does not.
		src := "select k from t where k = 1" + strings.Repeat(" + 1", 100)
		s, err := stmt.Check(src)
		is.NotError(t, err)
		decided, why := p.constantOrder(stmttest.Call{Src: src}, s, nil, answer{columns: "k INT"})
		is.True(t, !decided, src)
		is.Equal(t, "", why)
		is.Equal(t, 1, y["reached: "+writeOrderRefused])
	})

	t.Run("should require the error of a constant that the rules compute before any row, whatever SQLite gives", func(t *testing.T) {
		p, y := newSetUp(t)
		for _, c := range []stmttest.Call{
			// SQLite gives no row: it computes the text only when a row reaches it.
			{Src: "select k from t where k = 99 and s = lower(? || ?)", Args: []any{a, b}, Query: true},
			// The constants of the statement in the order of the text, text and arithmetic in one sequence.
			{Src: "select k from t where k = 1 / ? and u = ? || ?", Args: []any{int64(0), a, b}, Query: true},
			{Src: "select k from t where u = ? || ? and k = 1 / ?", Args: []any{a, b, int64(0)}, Query: true},
			// The constants of the first subquery that the rules compute, after those of the statement and
			// before its rows.
			{Src: "select k from t where k = 99 and u = (select s from t where v = lower(? || ?))", Args: []any{a, b}, Query: true},
			{Src: "select k from t where k = 1 / ? and u = (select s from t where v = ? || ?)", Args: []any{int64(0), a, b}, Query: true},
			{Src: "update t set u = 'x' where k = 99 and u = (select s from t where v = hex(?))", Args: []any{a}},
		} {
			is.Equal(t, "", p.step(c), c.Src)
		}
		is.Equal(t, 6, y["reached: "+constantJudged])
	})

	t.Run("should name no difference where the cause that a rule names is not there", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
			got  answer
		}{
			// A text not too long.
			{"select k from t where k = 99 and s = lower(? || ?)", []any{a, "b"}, answer{err: tooBig}},
			// No NULL, no equality that SQLite propagates into a constant, and no part without a column
			// that is too long alone.
			{"select k from t where s || ? = 'x'", []any{long}, answer{}},
			{"select k from t where s || (? || ?) = 'x'", []any{a, "b"}, answer{}},
			// A part without a column that is too long on a row that the engine reads, a subquery that
			// the engine must compute, and a constant of a subquery that it must not.
			{"select k from t where ? || ? || u = 'x'", []any{a, b}, answer{}},
			{"select k from t where k = 1 and u || (? || ?) = 'x'", []any{a, b}, answer{}},
			{"select k from t where u = (select u from t where u = ? || ?)", []any{a, b}, answer{}},
			{"select k from e where u = (select s from e where v = lower(? || ?) order by k limit 0)", []any{a, b}, answer{err: tooBig}},
			{"select k from t where u = (select s from t where v = lower(? || ?)) order by k limit 0", []any{a, b}, answer{err: tooBig}},
			{"select k from t where u = (select s from t where v || ? = 'x') order by k limit 0", []any{long}, answer{err: tooBig}},
			{"select k from t where u = 'b' and v || ? = 'x'", []any{long}, answer{}},
			// One of the two equalities that would make the comparison a constant, and an equality with a
			// column alone, whose affinity SQLite does not propagate.
			{"select k from e where u = ? and lower(v || 'x') <> lower(u || ?)", []any{a, b450}, answer{}},
			{"select k from e where u = ? and v = u and v || ? = 'x'", []any{a, b450}, answer{}},
			// A text without a column, too long alone, that the rule computes before any row, beside the
			// cause of a laxer excuse: the engine must fail, so its empty answer is wrong.
			{"select k from t where v = lower(? || ?) and u = ?", []any{a, b, nil}, answer{}},
			{"select k from t where v = ? || ? and u = ?", []any{a, b, nil}, answer{}},
			{"delete from t where v = lower(? || ?) and u = ?", []any{a, b, nil}, answer{}},
			{"select k from t where v = ? || ? and u = (select u from t where u = ? || ?) order by k limit 0", []any{a, b, a, b}, answer{}},
			{"select k from t where v = lower(? || ?) and u = (select u from t where u = ? || ?) order by k limit 0", []any{a, b, a, b}, answer{}},
			{"delete from t where k = 99 and ? || ? || s = 'x' and v = ? || ?", []any{a, b, a, b}, answer{}},
			{"update t set u = ? || ? where k = 99 and ? || ? || s = 'x'", []any{a, b, a, b}, answer{}},
			{"select k from e where u = 'q' and u || ? = 'x' and v = lower(? || ?)", []any{long, a, b}, answer{}},
		} {
			p, _ := newSetUp(t)
			// The count of changes of the last write, which the setup's inserts leave at 1, is that of a
			// write that changed nothing.
			is.Equal(t, "", p.step(stmttest.Call{Src: "delete from e", Supported: true}))
			want := answer{}
			if c.got.err == "" {
				want = answer{err: tooBig}
			}
			is.Equal(t, "", p.textDifference(stmttest.Call{Src: c.src, Args: c.args, Supported: true}, c.got, want), c.src)
		}
	})

	t.Run("should name no difference where the engine gives no row and SQLite without the length limit gives one", func(t *testing.T) {
		p, _ := newSetUp(t)
		for _, src := range []string{"insert into e values (1, 'a', 'b', 'c')", "insert into e values (2, 'a', '" + strings.Repeat("x", 990) + "', 'c')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		for _, c := range []struct {
			src  string
			args []any
			kind string
		}{
			// SQLite propagates u = 'b' into u || ?, which is too long, and gives the row of k 1 without
			// the limit.
			{"select k from t where u = 'b' and u || ? >= 'b'", []any{long}, excusedTextPropagated},
			// The text is too long only on the row of k 2, outside the access of k <= 1, whose row of k 1
			// SQLite gives without the limit.
			{"select k from e where u || ? >= '' and k <= 1", []any{strings.Repeat("y", 20)}, excusedTextAccess},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			args := oracleArgs(c.args)
			// The cause that the rule names is there, and the engine's empty answer is still wrong.
			wheres := [][]stmt.Condition{func() []stmt.Condition { _, w := tableWhere(s); return w }()}
			for _, q := range subqueriesIn(s) {
				wheres = append(wheres, q.Where)
			}
			is.Equal(t, c.kind, p.laxerText(s, true, wheres, args), c.src)
			is.Equal(t, `columns "k INT", rows ["1"]`, p.o.unlimited(t, c.src, args...).String(), c.src)
			is.Equal(t, "", p.textDifference(stmttest.Call{Src: c.src, Args: c.args, Query: true, Supported: true}, answer{columns: "k INT"}, answer{err: tooBig}), c.src)
			// Through Exec the select gives no rows to compare, and SQLite without the limit gives no
			// error.
			is.Equal(t, c.kind, p.textDifference(stmttest.Call{Src: c.src, Args: c.args, Supported: true}, answer{}, answer{err: tooBig}), c.src)
		}
	})

	t.Run("should count goqite's id only in its own form, of a blob of 16 bytes", func(t *testing.T) {
		id := make([]byte, 16)
		for _, c := range []struct {
			src  string
			args []any
			want bool
		}{
			{"select k from t where s = 'm_' || lower(hex(?))", []any{id}, true},
			{"select k from t where s = ? || lower(hex(x'000102030405060708090a0b0c0d0e0f'))", []any{"m_"}, true},
			{"select k from t where s = 'm_' || lower(hex(?))", []any{"0123456789abcdef"}, false},
			{"select k from t where s = 'm_' || lower(hex(?))", []any{id[:15]}, false},
			{"select k from t where s = 'n_' || lower(hex(?))", []any{id}, false},
			{"select k from t where s = 'm_' || hex(?)", []any{id}, false},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, goqiteID(s.(*stmt.Select).Where[0].Value.Expression, c.args), c.src)
		}
	})

	t.Run("should excuse a text with a column that the engine computes on a row of its access only where SQLite finds it too long there", func(t *testing.T) {
		p, _ := newSetUp(t)
		e := strings.Repeat("e", 999)
		src := "select k from t where k > 0 and lower(u || ?) = 'x'"
		is.Equal(t, excusedTextOrder, p.textDifference(stmttest.Call{Src: src, Args: []any{e}, Supported: true}, answer{err: tooBig}, answer{}))
		src = "select k from t where k > 5 and lower(u || ?) = 'x'"
		is.Equal(t, "", p.textDifference(stmttest.Call{Src: src, Args: []any{e}, Supported: true}, answer{err: tooBig}, answer{}))
	})

	t.Run("should judge a text too long by another path by SQLite's text of a row that the rule evaluates", func(t *testing.T) {
		p, _ := newSetUp(t)
		s, err := stmt.Check("select k from t where k > 0 and s || ? = 'x'")
		is.NotError(t, err)
		is.True(t, p.textTooLong(s, []any{long}))
		is.True(t, !p.textTooLong(s, []any{"x"}))
		s, err = stmt.Check("select k from t where k > 5 and s || ? = 'x'")
		is.NotError(t, err)
		is.True(t, !p.textTooLong(s, []any{long}))
		// A constant concatenation inside a text with a column must not be treated as too long
		// when no row reaches the site, even though SQLite hoists it past `as materialized`.
		src := "select k from t where k > 5 and (? || ?) || u = 'x'"
		s, err = stmt.Check(src)
		is.NotError(t, err)
		is.True(t, !p.textTooLong(s, []any{a, b}))
		is.Equal(t, "", p.textDifference(stmttest.Call{Src: src, Args: []any{a, b}, Query: true, Supported: true}, answer{err: tooBig}, answer{}))
		// On a non-empty guard, the same expression is genuinely too long on the matching row.
		s, err = stmt.Check("select k from t where k > 0 and (? || ?) || u = 'x'")
		is.NotError(t, err)
		is.True(t, p.textTooLong(s, []any{a, b}))
		// Under LIMIT 0, no row reaches a text with a column.
		src = "select k from t where s || ? = 'x' order by k limit 0"
		s, err = stmt.Check(src)
		is.NotError(t, err)
		is.True(t, !p.textTooLong(s, []any{long}))
		is.Equal(t, "", p.textDifference(stmttest.Call{Src: src, Args: []any{long}, Query: true, Supported: true}, answer{err: tooBig}, answer{}))
		// partTooLong honors the access range when the part appears before an access condition.
		s, err = stmt.Check("select k from t where ? || ? || u = 'x' and k = 99")
		is.NotError(t, err)
		is.True(t, p.partTooLong(s, []any{a, b}))
		s, err = stmt.Check("select k from t where ? || ? || u = 'x' and k = 1")
		is.NotError(t, err)
		is.True(t, !p.partTooLong(s, []any{a, b}))
	})
}

func TestEngine_text(t *testing.T) {
	// The table of the tests of text: a key, three TEXT columns, a BLOB, an INT, and a REAL, with an
	// index on s, and rows with text that is not ASCII, empty, and NULL.
	textTable := []string{
		"create table t (k int primary key, s text, u text, v text, b blob, n int, r real) strict, without rowid",
		"create index t_s on t (s)",
		"insert into t values (1, 'AbC', 'abc', 'x', x'00ff', 1, 1.5)",
		"insert into t values (2, 'ÀBCé', 'Àbcé', '', x'', 2, 2.5)",
		"insert into t values (3, null, 'z', null, null, null, null)",
		"insert into t values (4, 'm_', 'm_00ff', 'Z', x'0aBc', 4, 4.5)",
	}

	t.Run("should compute ||, lower, and hex in SET and on either side of a comparison, also in a subquery, as SQLite does", func(t *testing.T) {
		d := newDuo(t, 0, textTable...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select k from t where lower(s) = 'abc'", nil},
			{"select k from t where lower(s) = u", nil},
			{"select k from t where u = lower(s)", nil},
			{"select k from t where 'abc' = lower(s)", nil},
			{"select k from t where lower(s) = lower(u)", nil},
			{"select k from t where lower(s) <> u", nil},
			{"select k from t where lower(s) < 'b'", nil},
			{"select k from t where lower(s) >= u", nil},
			{"select k from t where s || u = 'AbCabc'", nil},
			{"select k from t where s || v = s", nil},
			{"select k from t where 'm_' || lower(hex(b)) = u", nil},
			{"select k from t where hex(b) = '00FF'", nil},
			{"select k from t where hex(s) > '41'", nil},
			{"select k from t where hex(s) = 'C380424385'", nil},
			{"select k from t where hex(b) = ''", nil},
			{"select k from t where hex(v) = ''", nil},
			{"select k from t where s = lower(?)", []any{"ABC"}},
			{"select k from t where lower(s) = ?", []any{"àbcé"}},
			{"select k from t where lower(s) = ?", []any{nil}},
			{"select k from t where lower(s) = lower(?)", []any{nil}},
			{"select k from t where hex(?) = hex(b)", []any{nil}},
			{"select k from t where hex(?) = hex(b)", []any{[]byte{0, 255}}},
			{"select k from t where u = ? || ?", []any{"a", "bc"}},
			{"select k from t where u = ? || ?", []any{"a", nil}},
			{"select k from t where u > s || ''", nil},
			{"select k from t where s is null and u = 'z' || ''", nil},
			{"select k from t where u = (select u from t where lower(s) = 'abc')", nil},
			{"select k from t where k = (select k from t where s || u = 'm_m_00ff')", nil},
			{"select k from t where lower(s) = (select u from t where k = 1)", nil},
			{"select k from t where n + 1 = 2 and lower(s) = u", nil},
			{"select * from t where k > 1 and lower(s) = lower(u) order by k desc limit 1", nil},
		} {
			d.run(c.src, c.args...).ok()
		}
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"update t set v = s || '!' where k = 1 returning *", nil},
			{"update t set v = lower(hex(b)) returning *", nil},
			{"update t set v = hex(?) returning v", []any{nil}},
			{"update t set v = ? || s returning v", []any{nil}},
			{"update t set v = lower(s), s = u, u = v returning *", nil},
			{"update t set v = 'm_' || lower(hex(?)) where lower(u) = ? returning k, v", []any{[]byte("0123456789abcdef"), "abc"}},
			{"update t set v = 'x' where hex(b) = ? returning k", []any{"0ABC"}},
			{"delete from t where lower(s) || u = 'àbcéàbcé' returning k", nil},
			{"delete from t where s = lower(?) returning k", []any{"M_"}},
		} {
			d.run(c.src, c.args...).ok()
			d.same()
		}
		_, err := d.i.c.ExecAll(t.Context(), "update t set u = lower(u); update t set v = u || v where k = 4")
		is.NotError(t, err)
		for _, src := range []string{"update t set u = lower(u)", "update t set v = u || v where k = 4"} {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		d.same()
		is.NotError(t, engine.Check("update t set s = 'm_' || lower(hex(?)) where lower(s) = ?", 2))
	})

	t.Run("should refuse text against a number or a blob, and a number or a blob inside text, from the types, whatever the rows", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range textTable {
			is.Equal(t, "", i.exec(src).err, src)
		}
		before := i.state()
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from t where lower(s) = 1", nil, "an integer literal compared with an expression of type text"},
			{"select k from t where lower(s) > 1.5", nil, "a real literal compared with an expression of type text"},
			{"select k from t where lower(s) = x'00'", nil, "a blob literal compared with an expression of type text"},
			{"select k from t where lower(s) = ?", []any{int64(1)}, "argument 1, which is an integer, compared with an expression of type text"},
			{"select k from t where n = lower(s)", nil, "an expression of type text compared with the column t.n of type INT"},
			{"select k from t where b = hex(s)", nil, "an expression of type text compared with the column t.b of type BLOB"},
			{"select k from t where n = lower(?)", []any{nil}, "an expression of type text compared with the column t.n of type INT"},
			{"select k from t where k = 'm_' || ?", []any{nil}, "an expression of type text compared with the column t.k of type INT"},
			{"select k from t where lower(s) = n + 1", nil, "an expression of type integer compared with an expression of type text"},
			{"select k from t where n + 1 = lower(s)", nil, "an expression of type text compared with an expression of type integer"},
			{"select k from t where lower(s) = ? + 1", []any{nil}, "an expression of type null compared with an expression of type text"},
			{"select k from t where lower(s) = (select n from t)", nil, "subquery 1, of the column t.n of type INT, compared with an expression of type text"},
			{"select k from t where k = (select k from t where hex(b) = 1)", nil, "an integer literal compared with an expression of type text"},
			{"update t set n = lower(s)", nil, "an expression of type text for the column t.n of type INT"},
			{"update t set b = hex(b)", nil, "an expression of type text for the column t.b of type BLOB"},
			{"update t set n = lower(?)", []any{nil}, "an expression of type text for the column t.n of type INT"},
			{"update t set s = n || 'a'", nil, "column of type INT in a concatenation (at offset 17)"},
			{"update t set s = 'a' || r", nil, "column of type REAL in a concatenation (at offset 24)"},
			{"update t set s = b || 'a'", nil, "column of type BLOB in a concatenation (at offset 17)"},
			{"select k from t where lower(b) = 'a'", nil, "column of type BLOB in a call of lower (at offset 28)"},
			{"select k from t where hex(n) = '31'", nil, "column of type INT in a call of hex (at offset 26)"},
			{"select k from t where s || ? = 'a'", []any{int64(1)}, "argument 1 in a concatenation, which is an integer (at offset 27)"},
			{"select k from t where lower(?) = s", []any{[]byte("a")}, "argument 1 in a call of lower, which is a blob (at offset 28)"},
			{"select k from t where hex(?) = s", []any{1.5}, "argument 1 in a call of hex, which is a real (at offset 26)"},
			// Columns before arguments, each in the order of the text.
			{"select k from t where s || ? || n = 'a'", []any{int64(1)}, "column of type INT in a concatenation (at offset 32)"},
			{"select k from t where s || ? = n || 'a'", []any{int64(1)}, "argument 1 in a concatenation, which is an integer (at offset 27)"},
		} {
			got := i.queryValues(c.src, values(c.args))
			if !strings.HasPrefix(c.src, "select") {
				got = i.execValues(c.src, values(c.args))
			}
			is.Equal(t, "not supported", got.err, c.src)
			is.Equal(t, "s4ql: not supported: "+c.want, got.message, c.src)
		}
		is.Equal(t, before, i.state())
		// SQLite takes these, and gives true for lower(s) > 1 on every row whose s is not NULL.
		o := newOracle(t)
		for _, src := range textTable {
			is.Equal(t, "", o.run(t, src).err, src)
		}
		is.Equal(t, `columns "k INT", rows ["1" "2" "4"]`, o.run(t, "select k from t where lower(s) > 1").String())
	})

	t.Run("should give SQLite's errors of the names inside calls and concatenations in SQLite's order", func(t *testing.T) {
		d := newDuo(t, 0, append(slices.Clone(textTable), "create table w (a int primary key, x text) strict, without rowid")...)
		for _, src := range []string{
			"delete from t where hex(nosuch) = nosuch2",
			"delete from t where hex(nosuch) = s",
			"update t set s = lower(nosuch1) || nosuch2",
			"update t set s = lower(nosuch1) || s",
			"update t set s = lower(nosuch1), nosuch2 = 1",
			"update t set s = lower(s || nosuch1) || lower(nosuch2)",
			"update t set s = lower(hex(nosuch1) || nosuch2) || 'a'",
			"update t set s = lower(nosuch1) || 'a' || nosuch2",
			"select * from t where hex(nosuch) || s || x = 'a'",
			"select * from t where hex(nosuch) || 'a' || x = 'a'",
			"select * from t where lower(nosuch) = s and nosuch2 = 1",
			"select * from t where lower(nosuch) = s and nosuch2 is null",
			"select * from t where lower(nosuch) = s and k is null",
			"select * from t where lower(nosuch) = s and nosuch2 is null and nosuch3 = 1",
			"select * from t where lower(nosuch) = 'a' and nosuch2 is null",
			"select * from t where 'a' = lower(nosuch) and nosuch2 is null",
			"select * from t where nosuch is null and lower(nosuch2) = s",
			"select * from t where s = lower(nosuch) and nosuch2 is null",
			"select * from t where nosuch2 = lower(nosuch)",
			"select * from t where lower(nosuch) = nosuch2",
			"select * from t where lower(nosuch) = lower(nosuch2)",
			"select * from t where lower(nosuch) = n + nosuch2",
			"delete from t where lower(nosuch1) <> (select a from nosuch2)",
			"delete from t where lower(nosuch1) <> (select nosuch3 from w)",
			"delete from t where lower(nosuch1) <> (select x from w where nosuch3 = 1)",
			"delete from t where lower(nosuch1) <> (select x from w where lower(nosuch3) = x)",
			"select * from t where lower(nosuch1) <> (select a from nosuch2)",
			"select * from t where lower(nosuch1) <> (select nosuch3 from w)",
			"select * from t where lower(nosuch1) <> (select x from w)",
			"select * from t where u = (select x from w where lower(nosuch) = x) and nosuch2 is null",
			"select * from t where lower(nosuch1) = (select nosuch3 from w limit 1)",
			"select * from t where lower(nosuch1) = (select nosuch3 from w)",
			"select * from t where s || lower(nosuch) = u and nosuch2 is null",
			"select * from t where u = (select x from w where lower(nosuch) = x and nosuch2 is null)",
			"select * from t where lower(s) = (select * from w)",
			"update t set s = 'a' where lower(s) = (select * from w)",
			"update t set s = 'a' where (select * from w) = lower(s)",
		} {
			got := d.run(src)
			is.True(t, got.got.err != "" && got.got.err != "not supported", src)
		}
		d.same()
	})

	t.Run("should serve the key and the bounds of an index with text without a column, as with an argument, and read by neither with text with a column", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{
			"create table q (id text primary key, v text, w text) strict, without rowid",
			"create index q_v on q (v)",
			"insert into q values ('m_00', 'a', 'A')",
			"insert into q values ('m_0a', 'b', 'B')",
			"insert into q values ('m_ff', 'c', 'C')",
			"insert into q values ('n_00', 'd', 'D')",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		o := newOracle(t)
		for _, src := range []string{"create table q (id text primary key, v text, w text) strict, without rowid", "create index q_v on q (v)",
			"insert into q values ('m_00', 'a', 'A')", "insert into q values ('m_0a', 'b', 'B')", "insert into q values ('m_ff', 'c', 'C')", "insert into q values ('n_00', 'd', 'D')"} {
			is.Equal(t, "", o.run(t, src).err, src)
		}
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select id from q where id = 'm_' || ?", []any{"0a"}, "primary_key reads 1"},
			{"select id from q where id = 'm_' || lower(hex(?))", []any{[]byte{0x0a}}, "primary_key reads 1"},
			{"select id from q where id = lower(?)", []any{"M_FF"}, "primary_key reads 1"},
			{"select id from q where id > 'm_' || ? and id < 'n'", []any{"0"}, "primary_key reads 3"},
			{"select id from q where v = lower(?)", []any{"B"}, "index q_v reads 1"},
			{"select id from q where v >= lower(?) || ''", []any{"C"}, "index q_v reads 2"},
			{"select id from q where id = ? || ?", []any{"m_", nil}, "none reads 0"},
			{"select id from q where lower(id) = ?", []any{"m_0a"}, "full_scan reads 4"},
			{"select id from q where id = 'm_' || v", nil, "full_scan reads 4"},
			{"select id from q where v = lower(w)", nil, "full_scan reads 4"},
			{"select id from q where lower(w) = v and id = 'm_' || ?", []any{"ff"}, "primary_key reads 1"},
		} {
			got := i.queryValues(c.src, values(c.args))
			is.Equal(t, "", got.err, c.src)
			is.Equal(t, o.run(t, c.src, oracleArgs(c.args)...).String(), got.String(), c.src)
			e, _ := h.last(t)
			access := e[engine.AttrAccess]
			if e[engine.AttrIndex] != "" {
				access += " " + e[engine.AttrIndex]
			}
			is.Equal(t, c.want, fmt.Sprint(access, " reads ", e[engine.AttrRowsRead]), c.src)
		}
	})

	t.Run("should give SQLite's string or blob too big for a text without a column before the access and before any row, as for every constant, and for a part of an expression with a column on each row", func(t *testing.T) {
		const limit = 1000
		a60, b60 := strings.Repeat("a", 600), strings.Repeat("b", 600)
		long := []any{a60, b60, a60}
		const tooBig = "18/18: string or blob too big"
		// Each statement with the engine's answer on the empty table, empty, and on the tables with rows,
		// rows, and SQLite's answers on them, sqlite and sqliteRows. Where the engine fails and SQLite does
		// not, that is SQLite's answer or an error, by s4ql's rules of order; where SQLite fails and the
		// engine does not, SQLite computes a text that the rules of order compute on no row.
		cases := []struct {
			src                             string
			empty, rows, sqlite, sqliteRows string
		}{
			// A value of SET without a column, and a constant of the WHERE of an update, is computed before
			// any row, where SQLite computes a value of SET for each row that the update changes, or a
			// concatenation inside it before any row.
			{"update t set u = ? || ?", tooBig, tooBig, "", tooBig},
			{"update t set u = lower(? || ?)", tooBig, tooBig, "", tooBig},
			{"update t set u = ? || ? where k = 99", tooBig, tooBig, "", ""},
			{"update t set u = (? || ?) || lower(?)", tooBig, tooBig, tooBig, tooBig},
			{"update t set u = lower(?) || (? || ?) where k = 99", tooBig, tooBig, tooBig, tooBig},
			{"update t set u = 'x' where k = 2 and v = ? || ?", tooBig, tooBig, tooBig, tooBig},
			// A part without a column of a value of SET with a column is computed with it on each row
			// that the update changes, where SQLite computes a concatenation without a call before any
			// row.
			{"update t set u = ? || ? || s", "", tooBig, tooBig, tooBig},
			{"update t set u = s || (? || ?)", "", tooBig, tooBig, tooBig},
			{"update t set u = lower(? || ? || s)", "", tooBig, tooBig, tooBig},
			{"update t set u = ? || ? || s where k = 99", "", "", tooBig, tooBig},
			{"update t set u = s || ? || ?", "", tooBig, "", tooBig},
			// A side of a comparison without a column is computed before the access, also with LIMIT 0,
			// with a call, behind a condition that is false for every row, and whether it serves the
			// access or not, where SQLite computes one with a call only where its search uses it or a row
			// reaches it.
			{"select k from t where u = ? || ?", tooBig, tooBig, tooBig, tooBig},
			{"select k from t where u = ? || ? order by k limit 0", tooBig, tooBig, tooBig, tooBig},
			{"select k from t where u = lower(? || ?)", tooBig, tooBig, "", tooBig},
			{"select k from t where u = lower(? || ?) order by k limit 0", tooBig, tooBig, "", ""},
			{"select k from t where s = lower(? || ?)", tooBig, tooBig, tooBig, tooBig},
			{"select k from t where k = 99 and s = lower(? || ?)", tooBig, tooBig, "", ""},
			{"select k from t where u = 'zz' and v = lower(? || ?)", tooBig, tooBig, "", ""},
			{"select k from t where u <> lower(? || ?)", tooBig, tooBig, "", tooBig},
			{"select k from t where lower(u) = lower(? || ?)", tooBig, tooBig, "", tooBig},
			{"select s from e where s > lower(? || ?)", tooBig, tooBig, tooBig, tooBig},
			{"delete from e where s = hex(?)", tooBig, tooBig, tooBig, tooBig},
			{"delete from t where lower(? || ?) = u", tooBig, tooBig, "", tooBig},
			// A part without a column of a side with a column is computed with it on each row that the
			// statement evaluates it on.
			{"select k from t where ? || ? || u = 'x'", "", tooBig, tooBig, tooBig},
			{"delete from t where ? || ? || s = 'x'", "", tooBig, tooBig, tooBig},
			{"select k from t where k = 99 and ? || ? || u = 'x'", "", "", tooBig, tooBig},
			{"select k from t where lower(? || ?) || u = 'x'", "", tooBig, "", tooBig},
			{"select k from t where hex(?) || u = 'x'", "", tooBig, "", tooBig},
			// The constants of a subquery are computed when the subquery is, which the statement computes
			// also beside a condition that is never true, and not with LIMIT 0, in the subquery or in the
			// statement.
			{"select k from t where u = (select s from t where v = lower(? || ?))", tooBig, tooBig, "", tooBig},
			{"select k from t where k = 99 and u = (select s from t where s = ? || ?)", tooBig, tooBig, "", ""},
			{"select k from t where k is null and u = (select s from t where v = ? || ?)", tooBig, tooBig, tooBig, tooBig},
			{"select k from t where k is null and u = (select s from e where s = ? || ?)", tooBig, tooBig, "", ""},
			{"select k from t where k is null and u = (select s from t where v = lower(? || ?))", tooBig, tooBig, "", ""},
			{"select k from t where u = (select s from t where v = ? || ? order by k limit 0)", "", "", tooBig, tooBig},
			{"select k from t where u = (select s from t where v = ? || ?) order by k limit 0", "", "", tooBig, tooBig},
		}
		// On an empty table, a table with a row, and a table whose rows no condition reaches.
		for _, rows := range [][]string{nil, {"insert into t values (1, 'a', 'b', 'c')"}, {"insert into t values (1, 'a', 'b', 'c')", "insert into t values (2, 'x', 'y', 'z')"}} {
			setUp := append([]string{"create table t (k int primary key, s text, u text, v text) strict, without rowid", "create index t_s on t (s)",
				"create table e (s text primary key) strict, without rowid"}, rows...)
			d := newDuo(t, limit, setUp...)
			for _, c := range cases {
				if len(rows) > 0 {
					// A count of changes that is not 0, which SQLite sets to 0 for a write that fails when
					// it steps it, also before any row, and so does the engine.
					d.run("update t set v = v where k = 1").ok()
				}
				args := long[:strings.Count(c.src, "?")]
				want, sqliteWant := c.empty, c.sqlite
				if len(rows) > 0 {
					want, sqliteWant = c.rows, c.sqliteRows
				}
				if want == sqliteWant {
					d.run(c.src, args...).is(want)
					continue
				}
				var got answer
				if strings.HasPrefix(c.src, "select") {
					got = d.i.queryValues(c.src, values(args))
				} else {
					got = d.i.execValues(c.src, values(args))
				}
				is.Equal(t, want, got.err, c.src)
				is.Equal(t, 0, len(got.rows), c.src)
				if want != "" && !strings.HasPrefix(c.src, "select") {
					is.Equal(t, int64(0), d.i.changes, "the count of changes after "+c.src)
				}
				sqlite := d.o.run(t, c.src, oracleArgs(args)...)
				is.Equal(t, sqliteWant, sqlite.err, "SQLite: "+c.src)
				is.Equal(t, 0, len(sqlite.rows), "SQLite: "+c.src)
			}
			// Text with a column that is too long on a row fails on that row.
			for _, c := range []struct {
				src  string
				args []any
			}{
				{"update t set u = s || ?", []any{strings.Repeat("c", 1000)}},
				{"update t set v = ? where k = 1", []any{strings.Repeat("c", 600)}},
				{"select k from t where lower(v || v) = 'a'", nil},
				{"select k from t where hex(v) = 'a'", nil},
				{"select k from t where v || v = 'a'", nil},
				{"update t set u = v || v", nil},
				{"update t set v = ? where k = 1", []any{strings.Repeat("c", 500)}},
				{"select k from t where hex(v) = 'a'", nil},
				{"select k from t where k = 99 and hex(v) = 'a'", nil},
				{"update t set u = 'x' where hex(v) = 'a'", nil},
				{"update t set u = 'x' where s = 'x' and hex(v) = 'a'", nil},
			} {
				got := d.run(c.src, c.args...)
				is.True(t, got.got.err != "not supported", c.src)
			}
			d.same()
		}
	})

	t.Run("should compute the constants of SET, then of WHERE, then of each subquery, each in the order of the text, text and arithmetic alike", func(t *testing.T) {
		const limit = 1000
		a60, b60 := strings.Repeat("a", 600), strings.Repeat("b", 600)
		const tooBig = "18/18: string or blob too big"
		d := newDuo(t, limit, "create table t (k int primary key, s text, u text, n int) strict, without rowid", "insert into t values (1, 'a', 'b', 1)")
		for _, c := range []struct {
			src          string
			args         []any
			want, sqlite string
		}{
			// SQLite gives no error of arithmetic: its error, where it gives one, is that of a text that
			// it computes before any row, or of a text of SET or with a call on the row of k 1.
			{"update t set n = ? / ? where u = ? || ?", []any{int64(1), int64(0), a60, b60}, evaluationError, tooBig},
			{"update t set u = ? || ? where n = ? / ?", []any{a60, b60, int64(1), int64(0)}, tooBig, ""},
			{"update t set u = ? || ?, n = ? / ?", []any{a60, b60, int64(1), int64(0)}, tooBig, tooBig},
			{"update t set n = ? / ?, u = ? || ?", []any{int64(1), int64(0), a60, b60}, evaluationError, tooBig},
			{"update t set u = lower(? || ?) where s = lower(? || ?)", []any{a60, b60, a60, b60}, tooBig, tooBig},
			{"select k from t where n = ? / ? and u = ? || ?", []any{int64(1), int64(0), a60, b60}, evaluationError, tooBig},
			{"select k from t where u = ? || ? and n = ? / ?", []any{a60, b60, int64(1), int64(0)}, tooBig, tooBig},
			{"select k from t where n = (select n from t where n = ? / ?) and u = ? || ?", []any{int64(1), int64(0), a60, b60}, tooBig, tooBig},
			{"select k from t where u = (select u from t where u = ? || ?) and n = ? / ?", []any{a60, b60, int64(1), int64(0)}, evaluationError, tooBig},
			{"select k from t where u = (select u from t where u = ? || ?) and n = (select n from t where n = ? / ?)", []any{a60, b60, int64(1), int64(0)}, tooBig, tooBig},
			{"select k from t where n = (select n from t where n = ? / ?) and u = (select u from t where u = ? || ?)", []any{int64(1), int64(0), a60, b60}, evaluationError, tooBig},
			{"select k from t where u = (select u from t where n = ? / ? and u = ? || ?)", []any{int64(1), int64(0), a60, b60}, evaluationError, tooBig},
			{"select k from t where u = (select u from t where u = ? || ? and n = ? / ?)", []any{a60, b60, int64(1), int64(0)}, tooBig, tooBig},
			// A text for a column of a number is refused by its type before anything is computed, also a
			// text that is too long, which SQLite computes, and before a constant of WHERE that fails.
			{"update t set n = ? || ?", []any{a60, b60}, "not supported", tooBig},
			{"update t set n = lower(?) where u = ? || ?", []any{"a", a60, b60}, "not supported", tooBig},
			{"update t set u = ? || ?, n = ? || 'x' where n = ? / ?", []any{a60, b60, "a", int64(1), int64(0)}, "not supported", ""},
			// A literal that is too long inside an expression of WHERE is measured when the expression is
			// bound, after the types of SET, so the refusal of SET comes first; a literal alone is measured
			// with the lengths, before every refusal.
			{"update t set u = 1 where u = lower('" + strings.Repeat("a", 1001) + "')", nil, "not supported", tooBig},
			{"update t set u = 1 where u = '" + strings.Repeat("a", 1001) + "'", nil, tooBig, tooBig},
		} {
			var got answer
			if strings.HasPrefix(c.src, "select") {
				got = d.i.queryValues(c.src, values(c.args))
			} else {
				got = d.i.execValues(c.src, values(c.args))
			}
			is.Equal(t, c.want, got.err, c.src)
			is.Equal(t, c.sqlite, d.o.run(t, c.src, oracleArgs(c.args)...).err, "SQLite: "+c.src)
		}
		d.same()
	})

	t.Run("should take back a statement that fails with string or blob too big in a transaction, where SQLite keeps the rows that it changed before, and go on", func(t *testing.T) {
		d := newDuo(t, 1000, "create table t (k int primary key, s text) strict, without rowid", "insert into t values (1, 'a')", "insert into t values (2, 'b')")
		d.run("update t set s = ? where k = 2", strings.Repeat("b", 600)).ok()
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.o.run(t, "begin").err)
		d.run("update t set s = s || 'x'").ok()
		// Before any row, the count of changes goes to 0 as SQLite sets it.
		d.run("delete from t where s = ? || ?", strings.Repeat("a", 600), strings.Repeat("b", 600)).is("18/18: string or blob too big")
		d.run("update t set s = s || 'x'").ok()
		// A constant with a call fails before any row in the engine, where SQLite reads no row and
		// computes it on none, and the transaction goes on.
		is.Equal(t, "18/18: string or blob too big", d.i.execValues("update t set s = lower(? || ?) where k = 99", values([]any{strings.Repeat("a", 600), strings.Repeat("b", 600)})).err)
		is.Equal(t, "", d.o.run(t, "update t set s = lower(? || ?) where k = 99", strings.Repeat("a", 600), strings.Repeat("b", 600)).err)
		d.run("select k, s from t")
		const lengths = "select k, length(s) as n from t"
		is.Equal(t, `columns "k INT, n ", rows ["1,3" "2,602"]`, d.o.run(t, lengths).String())
		before := d.i.queryValues("select k, s from t", nil).String()
		d.run("update t set s = s || s").is("18/18: string or blob too big")
		is.Equal(t, before, d.i.queryValues("select k, s from t", nil).String())
		// SQLite changed the row of k = 1 before the row of k = 2 failed, and holds no statement journal
		// for an update that sets no column that does not take NULL, so the change stays.
		is.Equal(t, `columns "k INT, n ", rows ["1,6" "2,602"]`, d.o.run(t, lengths).String())
		d.run("update t set s = lower(s) || 'Y' where k = 2").ok()
		is.NotError(t, d.i.c.Rollback(t.Context()))
		is.Equal(t, "", d.o.run(t, "rollback").err)
		d.same()
	})

	t.Run("should give SQLite's attempt to write a readonly database for an update or a delete with text in a read-only transaction, and compute nothing there", func(t *testing.T) {
		d := newDuo(t, 1000, "create table t (k int primary key, s text, n int) strict, without rowid", "insert into t values (1, 'a', 1)")
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		for _, src := range oracleBegin(true) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		a60, b60 := strings.Repeat("a", 600), strings.Repeat("b", 600)
		const readOnly = "8/8: attempt to write a readonly database"
		d.run("update t set s = lower(s)").is(readOnly)
		d.run("update t set s = ? || ? || s", a60, b60).is(readOnly)
		d.run("update t set s = ? || ?", a60, b60).is(readOnly)
		d.run("update t set s = lower(? || ?) where k = 99", a60, b60).is(readOnly)
		d.run("delete from t where s = lower(? || ?)", a60, b60).is(readOnly)
		d.run("delete from t where s = ? || ?", a60, b60).is(readOnly)
		d.run("delete from t where ? || ? || s = 'x'", a60, b60).is(readOnly)
		d.run("update t set n = lower(s)").is(readOnly)
		d.run("update t set n = ? || ?", a60, b60).is(readOnly)
		d.run("update t set s = lower(x)").is("1/1: no such column: x")
		got := d.run("delete from t where n = lower(s)")
		got.is("not supported")
		d.run("select k from t where s = ? || ?", a60, b60).is("18/18: string or blob too big")
		is.NotError(t, d.i.c.Rollback(t.Context()))
		for _, src := range oracleEnd(true, false) {
			is.Equal(t, "", d.o.run(t, src).err, src)
		}
		d.same()
	})

	t.Run("should plan a concatenation and a call as an Arithmetic, and format them", func(t *testing.T) {
		s, err := stmt.Check("update t set s = 'm_' || lower(hex(b)) where lower(s) = ?")
		is.NotError(t, err)
		is.Equal(t, "update t set s = ('m_' || lower(hex(b)))\n  filter lower(s) = ?1\n    scan t\n", engine.Format(engine.NewPlan(s)))
	})
}

// setClock of the instance and of SQLite to at.
func (d *duo) setClock(at time.Time) {
	d.i.clock.set(at)
	d.o.setClock(at)
}

func TestEngine_strftime(t *testing.T) {
	const goqite = "%Y-%m-%dT%H:%M:%fZ"
	setUp := []string{
		"create table t (k int primary key, s text, n int, updated text not null default '') strict, without rowid",
		"create index t_updated on t (updated)",
		"insert into t (k, s, n) values (1, '%Y', 1)",
		"insert into t (k, s, n) values (2, '%f', 2)",
		"insert into t (k, s, n) values (3, null, 3)",
		"insert into t (k, s, n) values (4, '%H:%M %q', 4)",
	}
	instants := []time.Time{
		standing,
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2024, 2, 29, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2020, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2021, 1, 3, 12, 0, 0, 5_000_000, time.UTC),
		time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
	}

	t.Run("should give SQLite's text in each place that takes an expression, at each instant, and the same rows after a replay", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, at := range instants {
			d.setClock(at)
			for _, c := range []struct {
				src  string
				args []any
			}{
				{"select strftime(?)", []any{goqite}},
				{"select strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), strftime('%s %J %G-W%V-%u %j %U %W %w', 'NOW')", nil},
				{"select k, strftime(s), strftime(s, 'now'), lower(strftime('%p ' || s)), hex(strftime('%e')) from t", nil},
				{"update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = 1", nil},
				{"update t set updated = strftime(s, 'Now') where k >= 2", nil},
				{"select k, updated from t where updated <= strftime(?)", []any{goqite}},
				{"select k from t where updated = strftime('%Y-%m-%dT%H:%M:%fZ') and k = 1", nil},
				{"select k from t where updated = strftime(s)", nil},
				{"select k from t where k = (select k from t where updated <= strftime(?) order by updated desc, k limit 1)", []any{goqite}},
				{"select k from t where exists (select k from t where updated = strftime(?))", []any{goqite}},
				{"insert into t (k, s) values (1, 'x') on conflict (k) do update set updated = strftime(?) || excluded.s", []any{goqite}},
				{"insert into t (k, s) values (5, '%d') on conflict (k) do update set s = strftime('%f')", nil},
				{"update t set s = strftime(s) where k = 5 returning s", nil},
				{"delete from t where k = 5 and updated < strftime(?)", []any{goqite}},
			} {
				got := d.run(c.src, c.args...)
				is.True(t, got.got.err != "not supported", fmt.Sprint(c.src, ": ", got.got.message))
			}
			d.same()
		}
		d.i.restart(true, engine.Options{})
		d.same()
	})

	t.Run("should read the clock once for a statement, for every call, subquery, and row, and again for each statement, also in a transaction", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range setUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			i.clock.set(standing)
			i.clock.tick(time.Millisecond)
			reads := i.clock.count()
			// reads gives the reads of the clock since it was last called.
			read := func() int {
				n := i.clock.count() - reads
				reads += n
				return n
			}

			a := i.query("select strftime('%f'), strftime('%f') || '', k from t where k >= (select k from t where updated <= strftime('%f') order by k limit 1)")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 4, len(a.rows), fmt.Sprint(a.rows))
			for _, row := range a.rows {
				is.True(t, strings.HasPrefix(row, `"56.789","56.789",`), row)
			}
			is.Equal(t, 1, read())

			a = i.exec("update t set updated = strftime(?)")
			is.Equal(t, wrongArguments, a.err, "an error of the arguments comes before the clock is read")
			a = i.exec("update t set updated = strftime(?)", 1)
			is.Equal(t, "not supported", a.err, "and so does the refusal of the type of an argument")
			is.Equal(t, 0, read())
			a = i.execValues("update t set updated = strftime(?)", values([]any{goqite}))
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 1, read())
			a = i.query("select updated from t")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, `columns "updated TEXT", rows ["\"2026-12-03T12:34:56.790Z\"" "\"2026-12-03T12:34:56.790Z\"" "\"2026-12-03T12:34:56.790Z\"" "\"2026-12-03T12:34:56.790Z\""]`, a.String())
			is.Equal(t, 0, read(), "a statement without strftime reads no clock")
			a = i.query("select exists (select strftime('%f') from t)")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 0, read(), "nor does the select list of EXISTS, which is never computed")

			// Each statement of a text of several reads the clock again.
			_, err := i.execAll("update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = 1; update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = 2")
			is.NotError(t, err)
			is.Equal(t, 2, read())
			a = i.query("select k, updated from t where k <= 2")
			is.Equal(t, `columns "k INT, updated TEXT", rows ["1,\"2026-12-03T12:34:56.791Z\"" "2,\"2026-12-03T12:34:56.792Z\""]`, a.String())

			is.NotError(t, i.c.Begin(t.Context()))
			for k := range int64(4) {
				a = i.exec("update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = ?", k+1)
				is.Equal(t, "", a.err, a.message)
			}
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, 4, read())
			a = i.query("select k, updated from t")
			is.Equal(t, `columns "k INT, updated TEXT", rows ["1,\"2026-12-03T12:34:56.793Z\"" "2,\"2026-12-03T12:34:56.794Z\"" "3,\"2026-12-03T12:34:56.795Z\"" "4,\"2026-12-03T12:34:56.796Z\""]`, a.String())

			for _, want := range []string{"56.797", "56.798"} {
				a = i.query("select strftime('%f')")
				is.Equal(t, `columns "strftime('%f') ", rows ["\"`+want+`\""]`, a.String())
			}
			is.Equal(t, 2, read())
		}
	})

	t.Run("should give every call of strftime of a statement one time, where the clock moves at every read within the statement, in each place that takes an expression", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range append(setUp, "update t set updated = 'a'") {
				is.Equal(t, "", i.exec(src).err, src)
			}
			i.clock.set(standing)
			i.clock.moveWithin()
			reads := i.clock.count()
			// statements checks that the clock was read once for each of n statements since it was last
			// called, as the first read of each gives standing, and a second read a later time.
			statements := func(n int, what string) {
				t.Helper()
				got := i.clock.count() - reads
				reads += got
				is.Equal(t, n, got, what)
			}
			// rows checks that a gives the rows of want, in any order, since the engine draws the direction
			// of its scans.
			rows := func(a answer, want ...string) {
				t.Helper()
				is.Equal(t, "", a.err, a.message)
				got := slices.Sorted(slices.Values(a.rows))
				is.Equal(t, fmt.Sprintf("%q", want), fmt.Sprintf("%q", got))
			}
			const f = `"56.789"`

			rows(i.query("select strftime('%f'), lower(strftime('%f', 'now')), k from t"), f+","+f+",1", f+","+f+",2", f+","+f+",3", f+","+f+",4")
			statements(1, "the select list over four rows")
			rows(i.query("select k from t where strftime('%f') || '' < updated and k <= (select k from t where updated <> strftime('%f') order by k desc limit 1)"), "1", "2", "3", "4")
			statements(1, "an expression on the left of a comparison in WHERE, and a scalar subquery")
			rows(i.query("select k from t where strftime(s) = strftime('%f')"), "2")
			statements(1, "an expression with a column compared with one without")
			rows(i.query("select strftime('%f'), k from t where exists (select k from t where updated <> strftime('%f')) and k = 1"), f+",1")
			statements(1, "the WHERE of EXISTS")

			rows(i.query("update t set updated = strftime('%f') where updated >= strftime('%f') and k <= 2 returning updated"), f, f)
			statements(1, "the SET of an update against its WHERE, with RETURNING")
			rows(i.query("update t set updated = strftime('%f') || '' where updated = strftime('%f') returning k"), "1", "2")
			statements(1, "the SET of an update against its WHERE, where WHERE meets SET's time")

			a := i.exec("insert into t (k, s) values (3, 'x') on conflict (k) do update set updated = strftime('%f')")
			is.Equal(t, "", a.err, a.message)
			statements(1, "the DO UPDATE of an upsert")
			rows(i.query("insert into t (k, s) values (3, 'x') on conflict (k) do update set updated = strftime('%f') || '' where updated = strftime('%f') and excluded.s <> strftime('%f') returning updated"), f)
			statements(1, "the SET and the WHERE of a DO UPDATE")
			rows(i.query("select updated from t order by k"), f, f, f, `"a"`)
			statements(0, "a statement without strftime")

			_, err := i.execAll("update t set updated = strftime('%f') where k = 4; update t set s = strftime('%f') where updated = strftime('%f')")
			is.NotError(t, err)
			statements(2, "two statements of a text of several")
			rows(i.query("select s from t order by k"), f, f, f, f)
			for range 2 {
				rows(i.query("select strftime('%f') from t where k = 1 and updated = strftime('%f')"), f)
			}
			statements(2, "one text run twice")
			is.NotError(t, i.c.Begin(t.Context()))
			for range 2 {
				rows(i.query("update t set updated = strftime('%f') || 'x' where updated <= strftime('%f') returning k"), "1", "2", "3", "4")
				rows(i.query("update t set updated = strftime('%f') where updated > strftime('%f') returning k"), "1", "2", "3", "4")
			}
			is.NotError(t, i.c.Commit(t.Context()))
			statements(4, "four statements of a transaction")
		}
	})

	t.Run("should refuse a format with NUL, at which SQLite's format ends and the evaluator's does not, before it reads the clock", func(t *testing.T) {
		i := newMemoryInstance(t)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		reads := i.clock.count()
		format := s4qlpb.Value_builder{Text: new("%Y\x00%d")}.Build()
		for _, src := range []string{"select strftime(?)", "select strftime(? || s, 'now') from t", "update t set updated = strftime(?)"} {
			_, err := i.c.Query(t.Context(), src, format)
			is.True(t, errors.Is(err, stmt.ErrNotSupported), src)
			is.Equal(t, "s4ql: not supported: argument 1, which is text that holds the character NUL", fmt.Sprint(err), src)
			_, err = i.c.Exec(t.Context(), src, format)
			is.Equal(t, "s4ql: not supported: argument 1, which is text that holds the character NUL", fmt.Sprint(err), src)
		}
		is.Equal(t, reads, i.clock.count())
	})

	t.Run("should fail with an evaluation error for a time outside the range of SQLite's date and time functions, where SQLite gives NULL", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, at := range []time.Time{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-4714, 11, 24, 12, 0, 0, 0, time.UTC)} {
			d.setClock(at)
			want := d.o.run(t, "select strftime('%Y', 'now')")
			is.Equal(t, `columns "strftime('%Y', 'now') ", rows ["null"]`, want.String())
			for _, src := range []string{"select strftime('%Y', 'now')", "select strftime('%Y')", "update t set updated = strftime('%Y')"} {
				got := d.i.exec(src)
				if strings.HasPrefix(src, "select") {
					got = d.i.query(src)
				}
				is.Equal(t, evaluationError, got.err, src)
				is.True(t, errors.Is(got.eval, expr.ErrTimeRange), got.message)
				is.Equal(t, "s4ql: time outside the range of the date and time functions in strftime (at offset 7)", strings.Replace(got.message, "offset 23", "offset 7", 1), src)
			}
		}
		d.setClock(standing)
		d.same()
	})

	t.Run("should refuse each form that s4ql does not take, with its own message, before it reads the clock, and give SQLite's errors for the others", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		reads := d.i.clock.count()
		for src, want := range map[string]string{
			"select strftime('%Y', 'now', 'utc')":                "modifier of a date and time function; compute the value in the application and pass it as a ?",
			"select strftime('%Y', 'now', '+1 day', 'start of')": "modifier of a date and time function; compute the value in the application and pass it as a ?",
			"select strftime('%Y', '2026-12-03')":                "time value other than 'now'",
			"select strftime('%Y', ' now')":                      "time value other than 'now'",
			"select strftime('%Y', ?)":                           "time value other than 'now'",
			"select strftime('%Y', 1764763200)":                  "time value other than 'now'",
			"select strftime()":                                  "strftime without a format",
			"select strftime(1)":                                 "number as an argument",
			"select strftime(n) from t":                          "column of type INT in a call of strftime",
			"create table u (k int primary key, c text default (strftime('%s', 'now', 'utc'))) strict, without rowid": "modifier of a date and time function; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT",
			"create index t_now on t (strftime('%Y'))":                            "index on an expression",
			"insert into t (k, updated) values (9, strftime('%s', 'now', 'utc'))": "modifier of a date and time function; compute the value in the application and pass it as a ?",
		} {
			got := d.run(src)
			is.Equal(t, "not supported", got.got.err, src)
			is.True(t, strings.Contains(got.got.message, want), fmt.Sprint(src, ": ", got.got.message))
		}
		d.run("select strftime(?)", int64(1)).is("not supported")
		is.Equal(t, reads, d.i.clock.count(), "no refusal reads the clock")
		d.run("select strftime(").is("1/1: incomplete input")
		d.run("select strftime('%Y', 'now'").is("1/1: incomplete input")
		d.run("select strftime(k) from nosuch").is("1/1: no such table: nosuch")
		d.run("select strftime(x) from t").is("1/1: no such column: x")
		// SQLite's only error of the number of arguments of strftime is for more than 1,000, where s4ql
		// has refused the second already.
		got := d.run("select strftime('%Y', 'now'" + strings.Repeat(", 'now'", 999) + ")")
		is.Equal(t, "s4ql: not supported: modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 29)", got.got.message)
		is.Equal(t, "1/1: too many arguments on function strftime", d.o.run(t, "select strftime('%Y', 'now'"+strings.Repeat(", 'now'", 999)+")").err)
		d.same()
	})

	t.Run("should put the time of the statement on neither its span nor its event", func(t *testing.T) {
		sr := tracetest.NewSpanRecorder()
		var log strings.Builder
		i := newInstance(t, engine.Options{Tracer: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)).Tracer("maragu.dev/s4ql"), Logger: slog.New(slog.NewTextHandler(&log, nil))})
		at := time.Date(1987, 6, 5, 4, 3, 2, 1_000_000, time.UTC)
		i.clock.set(at)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		is.Equal(t, "", i.exec("update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ')").err)
		a := i.query("select strftime('%s %J'), updated from t where k = 1")
		is.Equal(t, `columns "strftime('%s %J') , updated TEXT", rows ["\"549864182 2446951.66877316\",\"1987-06-05T04:03:02.001Z\""]`, a.String())
		is.Equal(t, "", i.exec("create table u (k int primary key, at text default current_timestamp, day text default (date())) strict, without rowid").err)
		is.Equal(t, "", i.exec("insert into u (k) values (1)").err)
		a = i.query("select at, day, current_time, unixepoch(), julianday() from u where at = datetime('now')")
		is.Equal(t, `columns "at TEXT, day TEXT, current_time , unixepoch() , julianday() ", rows ["\"1987-06-05 04:03:02\",\"1987-06-05\",\"04:03:02\",549864182,real 2.44695166877316e+06"]`, a.String())
		var b strings.Builder
		b.WriteString(log.String())
		for _, s := range sr.Ended() {
			for _, kv := range s.Attributes() {
				b.WriteString(kv.Value.String())
			}
			for _, ev := range s.Events() {
				for _, kv := range ev.Attributes {
					b.WriteString(kv.Value.String())
				}
			}
		}
		// Texts of the time that no seed or identifier of the log holds by chance.
		for _, text := range []string{"1987-06-05", "04:03:02", "549864182", "2446951.66", "2.44695166"} {
			is.True(t, !strings.Contains(b.String(), text), text, b.String())
		}
	})
}

func TestEngine_currentTime(t *testing.T) {
	setUp := []string{
		"create table t (k int primary key, s text, n integer, r real, updated text not null default '') strict, without rowid",
		"create index t_updated on t (updated)",
		"insert into t (k, s, n, r) values (1, '2026-12-03', 1796301296, 0.5)",
		"insert into t (k, s, n, r) values (2, '12:34:56', 0, 2461378.0)",
		"insert into t (k, s, n, r) values (3, null, null, null)",
		"insert into t (k, s, n, r) values (4, '2026-12-03 12:34:56', -1, -0.5)",
	}
	instants := []time.Time{
		standing,
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(2024, 2, 29, 23, 59, 59, 999_000_000, time.UTC),
		time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(0, 2, 29, 0, 0, 0, 0, time.UTC),
		// A year before 0 is a sign and four digits, where %Y of strftime writes -005.
		time.Date(-5, 3, 1, 1, 2, 3, 4_000_000, time.UTC),
		time.Date(-4712, 1, 1, 12, 0, 0, 0, time.UTC),
		time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
	}

	// both runs src, a statement that writes and gives rows, on both engines, and gives the answer.
	both := func(t *testing.T, d *duo, src string, args ...any) answer {
		t.Helper()
		got := d.i.queryValues(src, values(args))
		is.Equal(t, d.o.run(t, src, oracleArgs(args)...).String(), got.String(), src)
		return got
	}

	t.Run("should give SQLite's value of each form in each place that takes an expression, at each instant, and the same rows after a replay", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, at := range instants {
			d.setClock(at)
			for _, c := range []struct {
				src  string
				args []any
			}{
				{"select current_timestamp, current_date, current_time", nil},
				{"select CURRENT_TIMESTAMP as a, Current_Date as b, current_TIME as c from t", nil},
				{"select datetime(), date(), time(), unixepoch(), julianday()", nil},
				{"select datetime('now'), DATE('NOW'), \"time\"('Now'), unixepoch('nOw'), julianday('now')", nil},
				{"select k, s || current_date, lower(current_timestamp), hex(current_time), strftime(date()) from t", nil},
				{"select n - unixepoch(), unixepoch() / 60, -unixepoch(), julianday() - r, -julianday(), unixepoch() + 0.5 from t", nil},
				{"select current_date = strftime('%F'), unixepoch() > ?, julianday() is null, current_time in ('12:34:56', s) from t", []any{0}},
				{"select max(current_timestamp), min(unixepoch()), sum(unixepoch()), avg(julianday()), count(date()) from t", nil},
				{"select k from t where s = current_date and s <> current_time", nil},
				{"select k from t where s = current_date and unixepoch() > n", nil},
				{"select k from t where current_timestamp > s", nil},
				{"select k from t where n <= unixepoch() - 86400", nil},
				{"select k from t where r < julianday()", nil},
				{"update t set updated = current_timestamp where k = 1", nil},
				{"update t set updated = date() || 'T' || time() where k >= 2 returning updated", nil},
				{"update t set n = unixepoch(), r = julianday() where k = 3", nil},
				{"select k, updated from t where updated <= current_timestamp", nil},
				{"select k from t where updated = current_timestamp and k = 1", nil},
				{"select k from t where k = (select k from t where updated <= current_timestamp order by updated desc, k limit 1)", nil},
				{"select k from t where exists (select k from t where updated = datetime('now'))", nil},
				{"insert into t (k, s) values (1, 'x') on conflict (k) do update set updated = current_date || excluded.s where excluded.s < current_time", nil},
				{"insert into t (k, s) values (5, 'y') on conflict (k) do update set n = unixepoch()", nil},
				{"update t set s = current_time where k = 5 returning s", nil},
				{"delete from t where k = 5 and s = current_time returning k", nil},
			} {
				got := d.run(c.src, c.args...)
				is.True(t, got.got.err != "not supported", fmt.Sprint(c.src, ": ", got.got.message))
			}
			d.same()
		}
		d.i.restart(true, engine.Options{})
		d.same()
	})

	t.Run("should give every form in a statement one time, where the clock moves at every read within the statement", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range setUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			// A second read in one statement gives the next second, minute, hour, and day.
			i.clock.set(time.Date(2026, 12, 3, 23, 59, 59, 999_000_000, time.UTC))
			i.clock.moveWithin()
			reads := i.clock.count()
			a := i.query("select current_timestamp, current_date, current_time, unixepoch(), julianday(), strftime('%f') from t where updated < current_timestamp and k <> (select count(*) from t where s > current_date)")
			is.Equal(t, "", a.err, a.message)
			is.True(t, len(a.rows) >= 3, fmt.Sprint(a.rows))
			for _, row := range a.rows {
				is.Equal(t, `"2026-12-03 23:59:59","2026-12-03","23:59:59",1796342399,real 2.4613784999999884e+06,"59.999"`, row)
			}
			is.Equal(t, 1, i.clock.count()-reads)
			a = i.query("update t set updated = datetime(), n = unixepoch() where updated < current_timestamp returning updated, n, date('now', '+1 day')")
			is.Equal(t, "not supported", a.err)
			is.Equal(t, 1, i.clock.count()-reads, "a refusal reads no clock")
			a = i.query("update t set updated = datetime(), n = unixepoch() where updated < current_timestamp returning updated, n, updated = current_timestamp, strftime('%f')")
			is.Equal(t, 4, len(a.rows), a.message)
			for _, row := range a.rows {
				is.Equal(t, `"2026-12-03 23:59:59",1796342399,1,"59.999"`, row)
			}
			is.Equal(t, 2, i.clock.count()-reads)
		}
	})

	t.Run("should compute each form in a default at the time of each insert, and keep the rows after a replay and a restart at another time", func(t *testing.T) {
		d := newDuo(t, 0)
		created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		d.setClock(created)
		d.run("create table d (k int primary key, a text not null default current_timestamp, b text default CURRENT_DATE, c text default (current_time), " +
			"e integer default (unixepoch()), f int default (unixepoch('now') - 86400), g real default (julianday()), h text default (date() || 'T' || time('now'))) strict, without rowid").ok()
		d.run("create table key (at text primary key default current_timestamp, v int) strict, without rowid").ok()
		is.Equal(t, `d (k INT, a TEXT DEFAULT datetime(), b TEXT NULL DEFAULT date(), c TEXT NULL DEFAULT time(), e INTEGER NULL DEFAULT unixepoch(), `+
			`f INT NULL DEFAULT (unixepoch() - 86400), g REAL NULL DEFAULT julianday(), h TEXT NULL DEFAULT ((date() || "T") || time())): `+"\nkey (at TEXT DEFAULT datetime(), v INT): \n", strings.ReplaceAll(d.same(), "v INT NULL", "v INT"))
		for n, at := range instants {
			d.setClock(at)
			both(t, d, "insert into d (k) values (?) returning *", int64(n))
			both(t, d, "insert into d (k, a, g) values (?, 'given', null) returning *", int64(100+n))
			both(t, d, "insert into d (k) values (0) on conflict (k) do update set a = excluded.a, h = current_time || excluded.h returning *")
			both(t, d, "insert into key (v) values (?) returning at", int64(n))
			d.run("insert into key (v) values (?)", int64(n)).is("19/1555: UNIQUE constraint failed: key.at")
		}
		want := d.same()
		for _, empty := range []bool{true, false} {
			d.i.clock.set(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
			d.i.restart(empty, engine.Options{})
			is.Equal(t, want, d.i.state(), fmt.Sprint("after a restart, with an empty cache: ", empty))
		}
		d.setClock(time.Date(2031, 6, 7, 8, 9, 10, 0, time.UTC))
		is.Equal(t, `50,"2031-06-07 08:09:10","2031-06-07","08:09:10",1938586150,1938499750,real 2.463024839699074e+06,"2031-06-07T08:09:10"`,
			strings.Join(both(t, d, "insert into d (k) values (50) returning *").rows, " "))
		d.same()
	})

	t.Run("should fail with an evaluation error for a time outside the range of SQLite's date and time functions, where SQLite gives NULL", func(t *testing.T) {
		d := newDuo(t, 0, append(setUp, "create table d (k int primary key, a text default current_timestamp) strict, without rowid")...)
		for _, at := range []time.Time{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-4714, 11, 24, 12, 0, 0, 0, time.UTC)} {
			d.setClock(at)
			for _, f := range []string{"date", "time", "datetime", "unixepoch", "julianday"} {
				src := "select " + f + "('now')"
				is.Equal(t, `["null"]`, fmt.Sprintf("%q", d.o.run(t, src).rows), src)
				got := d.i.query(src)
				is.Equal(t, evaluationError, got.err, src)
				is.True(t, errors.Is(got.eval, expr.ErrTimeRange), got.message)
				is.Equal(t, "s4ql: time outside the range of the date and time functions in "+f+" (at offset 7)", got.message, src)
			}
			got := d.i.exec("insert into d (k) values (1)")
			is.Equal(t, "s4ql: time outside the range of the date and time functions in datetime in the DEFAULT of the column d.a", got.message)
		}
		d.setClock(standing)
		d.same()
	})

	t.Run("should refuse each other form with the rewrite that gives SQLite's rows for it, before it reads the clock", func(t *testing.T) {
		app := func(v any) []any { return []any{v} }
		const (
			modifier  = "modifier of a date and time function; "
			timeValue = "time value other than 'now'; "
			argument  = "compute the value in the application and pass it as a ?"
		)
		// The table as the refused statement and its rewrite leave it, for a write.
		const table = "create table w (k int primary key, at text) strict, without rowid"
		for _, c := range []struct {
			// src that s4ql refuses with what, and the statements to write instead, the last of which
			// gives what SQLite gives for src, or leaves the table w as src does.
			src, what string
			instead   []string
			args      []any
		}{
			{"select date('now', 'subsec')", modifier + "leave it out, which gives the same value", []string{"select date('now')"}, nil},
			{"select julianday('now', 'subsecond')", modifier + "leave it out, which gives the same value", []string{"select julianday('now')"}, nil},
			{"select time('now', 'subsec')", modifier + "write strftime('%H:%M:%f')", []string{"select strftime('%H:%M:%f')"}, nil},
			{"select datetime('now', 'subsec')", modifier + "write date() || ' ' || strftime('%H:%M:%f')", []string{"select date() || ' ' || strftime('%H:%M:%f')"}, nil},
			{"select unixepoch('now', '-1 day')", modifier + "add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + argument, []string{"select unixepoch() - 86400"}, nil},
			{"select unixepoch('now', '+90 minutes')", modifier + "add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + argument, []string{"select unixepoch() + 5400"}, nil},
			{"select unixepoch('now', 'start of month')", modifier + "add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + argument,
				[]string{"select ?"}, app(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix())},
			{"select unixepoch('now', 'subsec')", modifier + argument, []string{"select ?"}, app(float64(standing.UnixMilli()) / 1000)},
			{"select date('now', '+1 month', '-1 day')", modifier + argument, []string{"select ?"}, app(standing.AddDate(0, 1, -1).Format(time.DateOnly))},
			{"select datetime('now', '-7 days')", modifier + argument, []string{"select ?"}, app(standing.AddDate(0, 0, -7).Format(time.DateTime))},
			{"select strftime('%Y', 'now', 'utc')", modifier + argument, []string{"select ?"}, app(standing.Format("2006"))},
			{"select k from t where s < date('now', '+1 day')", modifier + argument, []string{"select k from t where s < ?"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"select date('2024-02-30')", timeValue + argument, []string{"select ?"}, app(time.Date(2024, 2, 30, 0, 0, 0, 0, time.UTC).Format(time.DateOnly))},
			{"select unixepoch('2026-12-23 01:02:03')", timeValue + argument, []string{"select ?"}, app(time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC).Unix())},
			{"select datetime(1796301296, 'unixepoch')", timeValue + argument, []string{"select ?"}, app(time.Unix(1796301296, 0).UTC().Format(time.DateTime))},
			{"select unixepoch(s) from t where k = 1", timeValue + "select the column and compute the value in the application", []string{"select s from t where k = 1", "select ?"},
				app(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).Unix())},
			{"select timediff('now', '2026-12-02 12:34:56.789')", "timediff; compute the difference in the application", []string{"select ?"}, app("+0000-00-01 00:00:00.000")},
			{"insert into w (k, at) values (1, date('now', '+1 day'))", modifier + argument, []string{"insert into w (k, at) values (1, ?)"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"select date('now', '+' || k || ' day') from t where k = 1", modifier + "select the column and compute the value in the application", []string{"select k from t where k = 1", "select ?"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"select k from t where s < (select current_timestamp)", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
				[]string{"select k from t where s < current_timestamp"}, nil},
			{"select k from t where s < (select date() from t where k = 1)", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
				[]string{"select k from t where s < (select max(date()) from t where k = 1)"}, nil},
			{"select k from t where s < (select date() from t where k > 1 order by k desc limit 1)", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
				[]string{"select k from t where s < (select max(date()) from t where k > 1)"}, nil},
			{"select k from t where s < (select strftime('%Y', 'now') from t limit 1)", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
				[]string{"select k from t where s < (select max(strftime('%Y', 'now')) from t)"}, nil},
			{"select k from t where s < (select date('now', '+1 day') from t where k = 1)", "date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM",
				[]string{"select k from t where s < (select max(?) from t where k = 1)"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"select k from t where s < (select date('now', '+1 day') from t where k = 100)", "date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM",
				[]string{"select k from t where s < (select max(?) from t where k = 100)"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"delete from t where k = 1 returning unixepoch('now', '-1 day')", modifier + "add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + argument, []string{"delete from t where k = 1 returning unixepoch() - 86400"}, nil},
			{"delete from t where k = 1 returning date('now', '+1 day')", modifier + argument, []string{"delete from t where k = 1 returning ?"}, app(standing.AddDate(0, 0, 1).Format(time.DateOnly))},
			{"select k from t where s < (select date('2026-12-23'))", "date or time in the select list of a subquery; compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM",
				[]string{"select k from t where s < ?"}, app("2026-12-23")},
			{"select k from t where s < (select date(s, '+1 day') from t where k = 1)", "date or time in the select list of a subquery; select the column in a statement of its own, compute the value in the application, and pass it as a ? in place of the subquery",
				[]string{"select s from t where k = 1", "select k from t where s < ?"}, app(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC).Format(time.DateOnly))},
			{"delete from t where k = 1 returning date(s)", timeValue + "return the column and compute the value in the application", []string{"delete from t where k = 1 returning s", "select ?"}, app("2026-12-03")},
			{"select k from t where s < (select date() from t where k = 100)", "date or time in the select list of a subquery; write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM",
				[]string{"select k from t where s < (select max(date()) from t where k = 100)"}, nil},
		} {
			d := newDuo(t, 0, append(setUp, table)...)
			reads := d.i.clock.count()
			got := d.i.query(c.src)
			is.Equal(t, "not supported", got.err, c.src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.what+" (at offset "), fmt.Sprint(c.src, ": ", got.message))
			is.Equal(t, reads, d.i.clock.count(), c.src)
			want := d.o.run(t, c.src)
			is.Equal(t, "", want.err, c.src)
			var rewritten answer
			for n, src := range c.instead {
				if n == len(c.instead)-1 && c.args != nil {
					rewritten = d.i.queryValues(src, values(c.args))
				} else {
					rewritten = d.i.query(src)
				}
				is.Equal(t, "", rewritten.err, fmt.Sprint(src, ": ", rewritten.message))
			}
			// The engine draws the direction of its scans, and no statement here has an order.
			slices.Sort(want.rows)
			slices.Sort(rewritten.rows)
			is.Equal(t, fmt.Sprintf("%q", want.rows), fmt.Sprintf("%q", rewritten.rows), c.src)
			for _, src := range []string{"select * from t order by k", "select * from w order by k"} {
				is.Equal(t, fmt.Sprintf("%q", d.o.run(t, src).rows), fmt.Sprintf("%q", d.i.query(src).rows), c.src)
			}
		}
	})

	t.Run("should refuse each other form in a DEFAULT with the rewrite that stores what SQLite stores for it", func(t *testing.T) {
		const without = "leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT"
		for _, c := range []struct {
			// The type and the default of the column v that s4ql refuses with what, and the column to
			// write instead, with the argument of v in the insert, or nil.
			column, what, instead string
			arg                   any
		}{
			{"text default (date('now', '+1 day'))", "modifier of a date and time function; " + without, "text", standing.AddDate(0, 0, 1).Format(time.DateOnly)},
			{"text default (date('2026-02-30'))", "time value other than 'now'; " + without, "text", "2026-03-02"},
			{"int default (unixepoch('now', '-1 day'))", "modifier of a date and time function; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + without, "int default (unixepoch() - 86400)", nil},
			{"int default (unixepoch('now', 'start of day'))", "modifier of a date and time function; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + without, "int",
				time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).Unix()},
			{"text default (time('now', 'subsec'))", "modifier of a date and time function; write strftime('%H:%M:%f')", "text default (strftime('%H:%M:%f'))", nil},
			{"text default (timediff('now', '2026-12-02 12:34:56.789'))", "timediff; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT", "text", "+0000-00-01 00:00:00.000"},
		} {
			d := newDuo(t, 0)
			table := func(column string) string {
				return "create table d (k int primary key, v " + column + ") strict, without rowid"
			}
			got := d.i.exec(table(c.column))
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.what+" (at offset "), fmt.Sprint(c.column, ": ", got.message))
			is.Equal(t, "", d.o.run(t, table(c.column)).err)
			is.Equal(t, "", d.o.run(t, "insert into d (k) values (1)").err)
			is.Equal(t, "", d.i.exec(table(c.instead)).err)
			if c.arg == nil {
				is.Equal(t, "", d.i.exec("insert into d (k) values (1)").err)
			} else {
				is.Equal(t, "", d.i.execValues("insert into d (k, v) values (1, ?)", values([]any{c.arg})).err)
			}
			const rows = "select k, v from d"
			is.Equal(t, fmt.Sprintf("%q", d.o.run(t, rows).rows), fmt.Sprintf("%q", d.i.query(rows).rows), c.column)
		}
	})

	t.Run("should refuse or fail as every other expression does where the form is of another type, and give SQLite's errors", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for src, want := range map[string]string{
			"update t set n = current_timestamp":          "an expression of type text for the column t.n of type INTEGER",
			"update t set updated = unixepoch()":          "an expression of type integer for the column t.updated of type TEXT",
			"update t set n = julianday()":                "an expression of type real for the column t.n of type INTEGER",
			"update t set r = unixepoch()":                "an expression of type integer for the column t.r of type REAL",
			"select k from t where r < unixepoch()":       "an expression of type integer compared with the column t.r of type REAL",
			"select k from t where s = unixepoch()":       "an expression of type integer compared with the column t.s of type TEXT",
			"select unixepoch() = julianday()":            "an integer compared with a real",
			"select sum(current_date) from t":             "text in sum",
			"select k from t order by current_timestamp":  "value in ORDER BY; leave out the term, which orders nothing",
			"select current_date + 1":                     "text in arithmetic",
			"create index t_now on t (current_timestamp)": "index on an expression",
		} {
			got := d.run(src)
			is.Equal(t, "not supported", got.got.err, src)
			is.True(t, strings.Contains(got.got.message, want), fmt.Sprint(src, ": ", got.got.message))
		}
		d.run("select current_timestamp()").is(`1/1: near "(": syntax error`)
		d.run("select date(").is("1/1: incomplete input")
		d.run("select current_date from nosuch").is("1/1: no such table: nosuch")
		d.run("update t set nosuch = current_date").is("1/1: no such column: nosuch")
		d.run("select unixepoch() + nosuch from t").is("1/1: no such column: nosuch")
		// An error of an operation on the time is that of every other.
		is.Equal(t, "s4ql: integer overflow in + (at offset 7)", d.i.query("select unixepoch() + 9223372036854775807").message)
		is.Equal(t, "s4ql: division by zero in / (at offset 7)", d.i.query("select unixepoch() / (n - n) from t where k = 1").message)
		d.same()
	})

	t.Run("should show each form in the plan as the function that it calls", func(t *testing.T) {
		s, err := stmt.Check("update t set updated = current_timestamp where s < date('now') and n = unixepoch() - 1")
		is.NotError(t, err)
		is.Equal(t, "update t set updated = datetime()\n  filter s < date() and n = (unixepoch() - 1)\n    scan t\n", engine.Format(engine.NewPlan(s)))
	})
}

func TestEngine_randomblob(t *testing.T) {
	setUp := []string{
		"create table t (k int primary key, n int, m int, b blob, h text not null default '', r real) strict, without rowid",
		"create index t_b on t (b)",
		"insert into t (k, n) values (1, 1)",
		"insert into t (k, n) values (2, 4)",
		"insert into t (k, n) values (3, null)",
		"insert into t (k, n) values (4, 16)",
	}

	t.Run("should give SQLite's blobs in each place that takes an expression, with the bytes of one stream on both sides, and the same rows after a replay", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select randomblob(16)", nil},
			{"select hex(randomblob(4)), lower(hex(randomblob(?))), 'm_' || lower(hex(randomblob(16)))", []any{int64(3)}},
			{"select k, randomblob(n), hex(randomblob(n + 1)), randomblob(-(-n)) from t where n is not null", nil},
			{"select k, randomblob(? * 2 - 1) from t", []any{int64(3)}},
			{"update t set b = randomblob(4) where k <= 2", nil},
			{"update t set h = 'm_' || lower(hex(randomblob(16))) where k = 3", nil},
			{"select k from t where b = randomblob(4)", nil},
			{"select k from t where randomblob(4) = b and k > 1", nil},
			{"select k from t where b >= randomblob(4)", nil},
			{"select k from t where n > 0 and b = randomblob(n)", nil},
			{"select k from t where h = 'm_' || lower(hex(randomblob(16)))", nil},
			{"select k from t where k = (select k from t where b = randomblob(4) order by k desc limit 1)", nil},
			{"select k from t where exists (select k from t where b = randomblob(?))", []any{int64(4)}},
			{"select exists (select randomblob(4) from t where b = randomblob(4)), k from t", nil},
			{"insert into t (k, n) values (1, 2) on conflict (k) do update set b = randomblob(excluded.n + 1)", nil},
			{"insert into t (k, n) values (5, 2) on conflict (k) do update set b = randomblob(4)", nil},
			{"insert into t (k, n) values (5, 2) on conflict (k) do update set b = randomblob(? + 1) where b is null and n = 2 returning k, b", []any{int64(4)}},
			{"update t set b = randomblob(n), n = n + 1 where n > 2 returning b", nil},
			{"update t set b = randomblob(2) where b = randomblob(5) returning k", nil},
			{"delete from t where k = 5 and b = randomblob(5) returning k", nil},
			{"select hex(randomblob(2)) as a, k from t order by a, k", nil},
			{"select randomblob(n) from t order by k limit 0", nil},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		}
		d.same()
		d.i.restart(true, engine.Options{})
		d.same()
	})

	t.Run("should give SQLite's `string or blob too big` for a length above the limit, before it draws, and a blob of the limit", func(t *testing.T) {
		d := newDuo(t, 1000, setUp...)
		d.run("select randomblob(1000)").ok()
		d.run("select randomblob(?)", int64(1000)).ok()
		d.run("select randomblob(n * 62 + 8) from t where k = 4").ok()
		drawn, _ := d.i.random.drawn()
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select randomblob(1001)", nil},
			{"select randomblob(?)", []any{int64(math.MaxInt64)}},
			{"select k, randomblob(n * 63) from t where k = 4", nil},
			{"update t set b = randomblob(n + 985) where k = 4", nil},
			{"select hex(randomblob(500))", nil},
		} {
			d.run(c.src, c.args...).is(tooBig)
		}
		got, _ := d.i.random.drawn()
		is.Equal(t, drawn+1, got, "only the blob that hex makes too long is drawn")
		d.same()
	})

	t.Run("should take a length of any integer expression, and fail with an evaluation error for NULL and a length below 1, where SQLite gives one byte", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, arg := range []any{nil, int64(0), int64(-1), int64(math.MinInt64)} {
			is.Equal(t, `columns "length(randomblob(?)) ", rows ["1"]`, d.o.run(t, "select length(randomblob(?))", arg).String(), fmt.Sprint(arg))
		}
		for _, c := range []struct {
			src  string
			args []any
			at   int
		}{
			{src: "select randomblob(?)", args: []any{int64(0)}, at: 7},
			{src: "select randomblob(?)", args: []any{int64(-1)}, at: 7},
			{src: "select randomblob(?)", args: []any{int64(math.MinInt64)}, at: 7},
			{src: "select randomblob(?)", args: []any{nil}, at: 7},
			{src: "select randomblob(1 - 1)", at: 7},
			{src: "select hex(randomblob(-?))", args: []any{int64(3)}, at: 11},
			{src: "select k, randomblob(n) from t", at: 10},
			{src: "select k, randomblob(n - 1) from t where k = 1", at: 10},
			{src: "update t set b = randomblob(n) where k = 3", at: 17},
			{src: "select k from t where b = randomblob(n - 5)", at: 26},
			{src: "insert into t (k, n) values (1, 0) on conflict (k) do update set b = randomblob(excluded.n)", at: 69},
		} {
			got := d.i.queryValues(c.src, values(c.args))
			is.Equal(t, evaluationError, got.err, c.src)
			is.True(t, errors.Is(got.eval, expr.ErrRandomLength), got.message)
			is.Equal(t, fmt.Sprintf("s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset %v)", c.at), got.message, c.src)
		}
		d.same()
	})

	t.Run("should refuse each form that s4ql does not take, with its own message, before it draws, and give SQLite's errors for the others", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "select randomblob(0)", want: "length of randomblob below 1 (at offset 18)"},
			{src: "select randomblob(-5) from t", want: "length of randomblob below 1 (at offset 18)"},
			{src: "select randomblob(2.5)", want: "real as the length of randomblob (at offset 18)"},
			{src: "select randomblob('16')", want: "text as the length of randomblob (at offset 18)"},
			{src: "select randomblob(x'10')", want: "blob as the length of randomblob (at offset 18)"},
			{src: "select randomblob(null)", want: "NULL as the length of randomblob (at offset 18)"},
			{src: "select randomblob(r) from t", want: "column of type REAL as the length of randomblob (at offset 18)"},
			{src: "select randomblob(h) from t", want: "column of type TEXT as the length of randomblob (at offset 18)"},
			{src: "select randomblob(n + r) from t", want: "real as the length of randomblob (at offset 18)"},
			{src: "select randomblob(?)", args: []any{1.5}, want: "argument 1 as the length of randomblob, which is a real"},
			{src: "select randomblob(?)", args: []any{"16"}, want: "argument 1 as the length of randomblob, which is text"},
			{src: "select randomblob(? + 1)", args: []any{1.5}, want: "real as the length of randomblob (at offset 18)"},
			{src: "select randomblob()", want: "wrong number of arguments"},
			{src: "select randomblob(1, 2)", want: "wrong number of arguments"},
			{src: "select random()", want: "random other than randomblob"},
			{src: "select randomblob(4) + 1", want: "blob in arithmetic"},
			{src: "update t set h = randomblob(4)", want: "an expression of type blob for the column t.h of type TEXT"},
			{src: "insert into t (k, b) values (9, randomblob(0))", want: "length of randomblob below 1; compute the value in the application and pass it as a ?"},
			{src: "update t set b = randomblob(4) returning randomblob(4) + 1", want: "blob in arithmetic"},
			{src: "create index t_r on t (randomblob(4))", want: "index on an expression"},
			{src: "create table u (k int primary key, b blob default (randomblob(0))) strict, without rowid", want: "length of randomblob below 1"},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "not supported", got.got.err, c.src)
			is.True(t, strings.Contains(got.got.message, c.want), fmt.Sprint(c.src, ": ", got.got.message))
		}
		d.run("select randomblob(").is("1/1: incomplete input")
		d.run("select randomblob(k) from nosuch").is("1/1: no such table: nosuch")
		d.run("select randomblob(x) from t").is("1/1: no such column: x")
		drawn, _ := d.i.random.drawn()
		is.Equal(t, 0, drawn, "no refusal and no error before the statement runs draws")
		d.same()
	})

	t.Run("should draw anew for each call and each row, and for each subquery once, and nothing for LIMIT 0 or a statement that fails before a row", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range setUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			i.random.count()
			draws, bytes := i.random.drawn()
			// drawn checks the draws and their bytes since it was last called.
			drawn := func(n, b int, what string) {
				t.Helper()
				gotDraws, gotBytes := i.random.drawn()
				is.Equal(t, n, gotDraws-draws, what)
				is.Equal(t, b, gotBytes-bytes, what)
				draws, bytes = gotDraws, gotBytes
			}
			// distinct checks that the values of the column of the rows of a are n distinct ones, and
			// gives them in the order of the rows.
			distinct := func(a answer, column int, n int) []string {
				t.Helper()
				is.Equal(t, "", a.err, a.message)
				var vs []string
				for _, row := range a.rows {
					vs = append(vs, strings.Split(row, ",")[column])
				}
				is.Equal(t, n, len(slices.Compact(slices.Sorted(slices.Values(vs)))), fmt.Sprint(a.rows))
				return vs
			}

			distinct(i.query("select randomblob(4), k from t"), 0, 4)
			drawn(4, 16, "the select list over four rows")
			a := i.query("select randomblob(4), randomblob(4) from t where k = 1")
			is.Equal(t, 1, len(a.rows))
			distinct(answer{rows: strings.Split(a.rows[0], ",")}, 0, 2)
			drawn(2, 8, "two calls of one row")
			a = i.query("select randomblob(3)")
			b := i.query("select randomblob(3)")
			is.True(t, a.rows[0] != b.rows[0], a.rows[0])
			drawn(2, 6, "a statement run twice")

			is.Equal(t, "", i.exec("update t set b = randomblob(4)").err)
			drawn(4, 16, "the SET of an update of every row")
			distinct(i.query("select hex(b) from t"), 0, 4)
			is.Equal(t, "", i.exec("update t set b = randomblob(n), h = hex(randomblob(2)) where n > 1").err)
			drawn(4, 24, "two calls of SET for each row that the WHERE holds for")
			distinct(i.query("select h from t where n > 1"), 0, 2)

			is.Equal(t, 0, len(i.query("select k from t where b = randomblob(4)").rows))
			drawn(4, 16, "the WHERE of each row, and not a bound of the index")
			is.Equal(t, 0, len(i.query("select k from t where k = 2 and b = randomblob(4)").rows))
			drawn(1, 4, "the WHERE of the one row of the key")
			is.Equal(t, 0, len(i.query("select k from t where n > 1 and b = randomblob(4)").rows))
			drawn(2, 8, "the WHERE of the rows that the conditions before it hold for")
			is.Equal(t, 0, len(i.query("select k from t where randomblob(4) = b").rows))
			drawn(4, 16, "a value written first, once for each row")
			is.Equal(t, 4, len(i.query("select k from t where k >= (select k from t where k = 1 and b <> randomblob(4))").rows))
			drawn(1, 4, "a scalar subquery, once")
			is.Equal(t, 4, len(i.query("select k from t where exists (select k from t where k = 1 and b <> randomblob(4))").rows))
			drawn(1, 4, "the WHERE of EXISTS, once")
			is.Equal(t, 4, len(i.query("select exists (select randomblob(4) from t), k from t").rows))
			drawn(0, 0, "the select list of EXISTS, which is never computed")
			for _, src := range []string{
				"select randomblob(4) from t order by k limit 0",
				"select k from t where b = randomblob(4) order by k limit 0",
				"select k from t where k >= (select k from t where b <> randomblob(4) order by k limit 1) order by k limit 0",
			} {
				a := i.query(src)
				is.Equal(t, "", a.err, a.message)
				is.Equal(t, 0, len(a.rows), src)
			}
			drawn(0, 0, "LIMIT 0")

			is.Equal(t, "", i.exec("insert into t (k, n) values (1, 0) on conflict (k) do update set b = randomblob(4), h = hex(randomblob(excluded.n + 2))").err)
			drawn(2, 6, "the DO UPDATE of a conflict")
			is.Equal(t, "", i.exec("insert into t (k, n) values (5, 0) on conflict (k) do update set b = randomblob(4) where b <> randomblob(4)").err)
			drawn(0, 0, "an upsert that inserts")
			is.Equal(t, "", i.exec("insert into t (k, n) values (5, 0) on conflict (k) do update set b = randomblob(4) where n = 1 and b <> randomblob(4)").err)
			drawn(0, 0, "a DO UPDATE whose WHERE fails before it draws")
			is.Equal(t, "", i.exec("insert into t (k, n) values (5, 0) on conflict (k) do update set b = randomblob(4) where b is null and h <> hex(randomblob(4))").err)
			drawn(2, 8, "a DO UPDATE whose WHERE holds")
			is.Equal(t, "", i.exec("update t set h = null where b = randomblob(4)").err)
			drawn(5, 20, "an update of NULL for a column that does not take it, whose WHERE draws, which reads its rows once")

			// The alias of ORDER BY sorts by the value that its column shows, computed once for each row.
			for _, c := range []struct {
				src    string
				column int
				desc   bool
				draws  int
			}{
				{src: "select hex(randomblob(4)) as a, k from t order by a", draws: 5},
				{src: "select hex(randomblob(4)) as a from t order by a desc, k", desc: true, draws: 5},
				{src: "select hex(randomblob(4)) as a, k, hex(randomblob(4)) as b from t order by b desc, a", column: 2, desc: true, draws: 10},
			} {
				a := i.query(c.src)
				is.Equal(t, "", a.err, a.message)
				drawn(c.draws, 4*c.draws, c.src)
				vs := distinct(a, c.column, 5)
				sorted := slices.Sorted(slices.Values(vs))
				if c.desc {
					slices.Reverse(sorted)
				}
				is.EqualSlice(t, sorted, vs, c.src)
			}

			_, err := i.execAll("update t set b = randomblob(1) where k = 1; update t set b = randomblob(2) where k <= 2")
			is.NotError(t, err)
			drawn(3, 5, "the statements of a text of several")
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", i.exec("update t set b = randomblob(4) where k = 1").err)
			is.Equal(t, "", i.exec("update t set b = randomblob(4) where k = 1").err)
			is.NotError(t, i.c.Commit(t.Context()))
			drawn(2, 8, "two statements of a transaction")

			is.Equal(t, "not supported", i.query("select randomblob(4), randomblob(2.5) from t").err)
			is.Equal(t, "not supported", i.exec("update t set b = randomblob(4), n = 'x'").err)
			is.Equal(t, "not supported", i.queryValues("select randomblob(?) from t", []*s4qlpb.Value{s4qlpb.Value_builder{Real: new(1.5)}.Build()}).err)
			is.Equal(t, wrongArguments, i.exec("update t set b = randomblob(4) where k = ?").err)
			is.Equal(t, evaluationError, i.exec("update t set b = randomblob(4) where k = 9223372036854775807 + k").err)
			drawn(0, 0, "a refused statement, one with the wrong arguments, and one that fails before a row")
		}
	})

	t.Run("should give a length past the limit in a comparison of the key or of an index only where a row reaches it, where SQLite's plan computes it once as the bound of its search", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table t (k text primary key, a text, b blob, n int) strict, without rowid",
			"create index t_a on t (a)",
			"create table bb (k blob primary key) strict, without rowid",
		)
		type form struct {
			src  string
			args []any
		}
		// bound runs f, whose value SQLite's plan computes once as the bound of a search of the key or
		// of t_a, which is (a, k), before any row, where no row reaches the call: s4ql and SQLite for
		// s4ql's order give no error, and SQLite as written gives `string or blob too big`.
		bound := func(f form) {
			t.Helper()
			d.run(f.src, f.args...).ok()
			is.Equal(t, tooBig, d.o.runAsWritten(t, f.src, oracleArgs(f.args)...).err, "SQLite as written: "+f.src)
		}
		// On empty tables.
		for _, f := range []form{
			{src: "select * from t where k > hex(randomblob(1000))"},
			{src: "select * from t where hex(randomblob(?)) <= k", args: []any{int64(600)}},
			{src: "select k from t where a = hex(randomblob(600))"},
			{src: "select k from t where a = 'q' and k > 'x' || lower(hex(randomblob(?)))", args: []any{int64(500)}},
			{src: "select * from bb where k = randomblob(1001)"},
			{src: "select * from bb where randomblob(?) < k", args: []any{int64(1001)}},
			{src: "update t set n = 1 where k = hex(randomblob(600))"},
			{src: "update t set b = randomblob(4) where a = 'q' and k >= hex(randomblob(600))"},
			{src: "update t set k = hex(randomblob(2)) where k = hex(randomblob(?))", args: []any{int64(600)}},
			{src: "delete from t where k >= hex(randomblob(600))"},
			{src: "delete from bb where k <> x'00' and k = randomblob(1001)"},
		} {
			bound(f)
		}
		// SQLite as written gives no error for these either: it computes a value of SET, a comparison
		// of a column of neither the key nor an index, and one of an expression of the column for each
		// row; and of a length that is NULL or below 1, which it may still compute once as the bound of
		// its search, it makes a blob of one byte, which fails nowhere, where s4ql gives an evaluation
		// error for each row that reaches it.
		perRow := []form{
			{src: "update t set b = randomblob(1001) where k = 'z'"},
			{src: "select * from t where b = randomblob(1001)"},
			{src: "select * from bb where hex(k) = hex(randomblob(600))"},
			{src: "select * from bb where k = randomblob(?)", args: []any{nil}},
			{src: "select * from bb where k = randomblob(?)", args: []any{int64(0)}},
			{src: "select * from bb where randomblob(1 - ?) >= k", args: []any{int64(3)}},
		}
		for _, f := range perRow {
			d.run(f.src, f.args...).ok()
			is.Equal(t, "", d.o.runAsWritten(t, f.src, oracleArgs(f.args)...).err, "SQLite as written: "+f.src)
		}

		// On rows that the conditions before the call, or the access of s4ql, keep from it.
		d.run("insert into t values ('a', 'b', x'01', 1)").ok()
		d.run("insert into t values ('b', 'c', x'02', 2)").ok()
		for _, f := range []form{
			{src: "select k from t where a = 'q' and k > 'x' || lower(hex(randomblob(?)))", args: []any{int64(500)}},
			{src: "select * from t where k >= hex(randomblob(1000)) and k < 'a'"},
			{src: "select * from t where k < 'a' and hex(randomblob(1000)) < k"},
			// The end of the search by t_a, which SQLite computes once its seek lands on the entry of
			// a = 'b', outside the range.
			{src: "select k from t where a = 'a' and k < hex(randomblob(600))"},
			{src: "update t set b = randomblob(4) where a = 'q' and k >= hex(randomblob(600))"},
			{src: "delete from t where k > hex(randomblob(600)) and k < 'a'"},
		} {
			bound(f)
		}
		d.run("update t set b = randomblob(1001) where k = 'z'").ok()
		d.same()

		// Where a row reaches the call, s4ql and SQLite fail alike, as written and for s4ql's order.
		for _, f := range []form{
			{src: "select * from t where k > hex(randomblob(1000))"},
			{src: "select k from t where a = 'b' and k >= hex(randomblob(600))"},
			{src: "update t set n = 1 where k = hex(randomblob(600))"},
			{src: "delete from t where hex(randomblob(?)) <> k", args: []any{int64(600)}},
		} {
			d.run(f.src, f.args...).is(tooBig)
			is.Equal(t, tooBig, d.o.runAsWritten(t, f.src, oracleArgs(f.args)...).err, f.src)
		}
		d.run("insert into bb values (x'01')").ok()
		for _, f := range perRow[3:] {
			is.Equal(t, evaluationError, d.i.queryValues(f.src, values(f.args)).err, f.src)
		}
		d.same()

		// + drops the affinity of the column, which would convert only a value of another class than the
		// column's, and s4ql refuses those.
		for _, src := range []string{
			"select * from t where n = hex(randomblob(2))",
			"select * from t where n > randomblob(2)",
			"select * from t where a >= randomblob(2)",
			"delete from t where b = hex(randomblob(2))",
		} {
			d.run(src).is("not supported")
		}
	})

	t.Run("should judge an update whose WHERE compares the key with randomblob by the order in which SQLite changes its rows for s4ql's order", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		y := tally{}
		p := newPair(t, i, y)
		for _, src := range []string{
			"create table t (k text primary key, a int, x int not null, y int not null, nx int, ny int) strict, without rowid",
			"create index ia on t (a)",
			"insert into t values ('p', 20, 1, 1, null, 1)",
			"insert into t values ('q', 10, 1, 1, 1, null)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
		}
		// Without the comparison for its search, SQLite's plan reads the rows by ia, where the row of
		// k = 'q' fails first, at y; in the order of the key, the row of k = 'p' fails first, at x.
		for _, src := range []string{
			"update t set x = nx, y = ny where k > hex(randomblob(2))",
			"update t set x = nx, y = ny where hex(randomblob(2)) < k",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
		}
		is.Equal(t, 2, y["excused: "+excusedPlannerOrder])
	})

	t.Run("should run an update that draws in SQLite's order, once, without a replay, and take it back where it fails", func(t *testing.T) {
		d := newDuo(t, 0, append(slices.Clone(setUp), "create index t_n on t (n desc)")...)
		before := d.same()
		d.i.random.count()
		// SQLite changes the rows of n >= 1 as it reads them by t_n, k = 4 and then k = 2, which fails;
		// in the order of the key, k = 1 and then k = 2 would fail, and a replay would draw again.
		got := d.i.exec("update t set b = randomblob(4), m = 1 / (n - 4) where n >= 1")
		is.Equal(t, evaluationError, got.err, got.message)
		is.True(t, errors.Is(got.eval, expr.ErrDivisionByZero), got.message)
		drawn, _ := d.i.random.drawn()
		is.Equal(t, 2, drawn, "a draw for each row up to the one that fails, once")
		is.Equal(t, before, d.same(), "nothing changed")
		d.run("update t set b = randomblob(4), m = 1 / (n - 3) where n >= 1 returning k").ok()
	})

	// ordered is a table whose rows fail an update in another way in SQLite's order, by t_n, than in
	// the order of the key: by t_n the row of k = 3 comes first, whose n is too long for a blob and
	// whose w is NULL; by the key the row of k = 1, whose s is NULL.
	ordered := []string{
		"create table t (k int primary key, n int, s text, w text, h text not null default '', g text not null default '', b blob, u text) strict, without rowid",
		"create index t_n on t (n desc)",
		"insert into t (k, n, s, w, u) values (1, 1, null, 'a', 'a')",
		"insert into t (k, n, s, w, u) values (2, 2, 'x', 'b', 'b')",
		"insert into t (k, n, s, w, u) values (3, 2000, 'y', null, 'c')",
		"insert into t (k, n, s, w, u) values (4, 5, 'z', 'd', 'd')",
	}
	// inBoth begins a transaction or commits it on both sides of d.
	inBoth := func(t *testing.T, d *duo, begin bool) {
		t.Helper()
		if begin {
			is.NotError(t, d.i.c.Begin(t.Context()))
			is.Equal(t, "", d.o.run(t, "begin").err)
			return
		}
		is.NotError(t, d.i.c.Commit(t.Context()))
		is.Equal(t, "", d.o.run(t, "commit").err)
	}

	t.Run("should change the rows of an update that draws in SQLite's order, so that it fails with SQLite's error of the first row in that order, alone and in a transaction", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			want string
		}{
			// The row of k = 3 is too long by t_n, where the row of k = 1 would fail NOT NULL of h first.
			{"update t set b = randomblob(n), h = s where n >= 1", tooBig},
			// The row of k = 3 fails NOT NULL of g by t_n, where the row of k = 1 would fail that of h.
			{"update t set b = randomblob(4), h = s, g = w where n >= 1", "19/1299: NOT NULL constraint failed: t.g"},
			// The same with the call in the WHERE alone, on either side.
			{"update t set h = s, g = w where n >= 1 and u <> hex(randomblob(4))", "19/1299: NOT NULL constraint failed: t.g"},
			{"update t set h = s, g = w where n >= 1 and hex(randomblob(4)) <> u", "19/1299: NOT NULL constraint failed: t.g"},
			// And without a call, which the engine runs in the order of the key and replays in SQLite's.
			{"update t set h = s, g = w where n >= 1", "19/1299: NOT NULL constraint failed: t.g"},
		} {
			for _, tx := range []bool{false, true} {
				d := newDuo(t, 1000, ordered...)
				before := d.same()
				if tx {
					inBoth(t, d, true)
				}
				d.run(c.src).is(c.want)
				if tx {
					inBoth(t, d, false)
				}
				is.Equal(t, before, d.same(), c.src)
			}
		}
	})

	t.Run("should check NOT NULL on each row that an update whose WHERE draws changes, and give SQLite's error for a NULL that the row does not take", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			want string
		}{
			{"update t set h = null where u <> hex(randomblob(4))", "19/1299: NOT NULL constraint failed: t.h"},
			{"update t set h = null where k = 2 and u <> hex(randomblob(4))", "19/1299: NOT NULL constraint failed: t.h"},
			{"update t set k = null where u <> hex(randomblob(4))", "19/1299: NOT NULL constraint failed: t.k"},
			// The row of k = 2 has the blob of randomblob(4) of the stream.
			{"update t set h = null where b = randomblob(4)", "19/1299: NOT NULL constraint failed: t.h"},
			// No row to change, so no error.
			{"update t set h = null where u = hex(randomblob(4))", ""},
			{"update t set h = null, b = randomblob(4) where k = 9", ""},
		} {
			for _, tx := range []bool{false, true} {
				d := newDuo(t, 1000, ordered...)
				d.run("update t set b = randomblob(4) where k = 2").ok()
				before := d.same()
				if tx {
					inBoth(t, d, true)
				}
				d.run(c.src).is(c.want)
				if tx {
					inBoth(t, d, false)
				}
				is.Equal(t, before, d.same(), c.src)
			}
		}
	})

	// tested is a table of five rows of which four have n >= 1, whose row of n = 4 fails 1 / (n - 4)
	// and comes second by t_n, after the row of n = 7.
	tested := []string{
		"create table t (k int primary key, n int, m int, u text, h text not null default '', b blob) strict, without rowid",
		"create index t_n on t (n desc)",
		"insert into t (k, n, u) values (1, 1, 'a')",
		"insert into t (k, n, u) values (2, 4, 'b')",
		"insert into t (k, n, u) values (3, 2, 'c')",
		"insert into t (k, n, u) values (4, 7, 'd')",
		"insert into t (k, n, u) values (5, 0, 'e')",
	}

	t.Run("should read the rows of an update that calls randomblob on the side of a condition with the column once, and not replay it", func(t *testing.T) {
		const notNull = "19/1299: NOT NULL constraint failed: t.h"
		for _, c := range []struct {
			src  string
			want string
		}{
			{"update t set m = 1 / (n - 4) where n >= 1 and randomblob(k) > x''", evaluationError},
			{"update t set m = 1 / (n - 4) where n >= 1 and x'' < randomblob(k)", evaluationError},
			{"update t set m = 1 / (n - 4) where n >= 1 and hex(randomblob(k)) <> u", evaluationError},
			{"update t set m = 1 / (n - 4) where n >= 1 and u <> hex(randomblob(k))", evaluationError},
			{"update t set h = null where n >= 1 and randomblob(k) > x''", notNull},
			// The call as the value of the condition, which the planted fault of the tested side does
			// not reach.
			{"update t set m = 1 / (n - 4) where n >= 1 and u <> hex(randomblob(2))", evaluationError},
			{"update t set h = null where n >= 1 and u <> hex(randomblob(2))", notNull},
		} {
			src := c.src
			for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
				for _, s := range tested {
					is.Equal(t, "", i.exec(s).err, s)
				}
				before := i.state()
				i.random.count()
				got := i.exec(src)
				is.Equal(t, c.want, got.err, src+": "+got.message)
				draws, _ := i.random.drawn()
				// The WHERE of each of the four rows of n >= 1, once; a replay would draw for them again.
				is.Equal(t, 4, draws, src+": "+got.message)
				is.Equal(t, before, i.state(), src)
			}
		}
	})

	t.Run("should compute the WHERE of every row of an update that draws before it changes the first, also where the update fails at that row", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, s := range tested {
				is.Equal(t, "", i.exec(s).err, s)
			}
			i.random.count()
			// SQLite's one pass would draw once and fail at its first row; the engine reads the keys of
			// the five rows first, and so draws five times.
			got := i.exec("update t set h = null where u <> hex(randomblob(2))")
			is.Equal(t, "19/1299: NOT NULL constraint failed: t.h", got.err)
			draws, bytes := i.random.drawn()
			is.Equal(t, 5, draws)
			is.Equal(t, 10, bytes)
		}
	})

	t.Run("should fail with SQLite's UNIQUE error where an update that draws gives two rows one key, and leave the table as SQLite does, alone and in a transaction", func(t *testing.T) {
		keyed := []string{
			"create table bt (b blob primary key, c blob, n int, h text not null default '') strict, without rowid",
			"create index bt_n on bt (n desc)",
			"insert into bt (b, n) values (x'01', 1)",
			"insert into bt (b, n) values (x'02', 3)",
			"insert into bt (b, n) values (x'03', 4)",
			"insert into bt (b, n) values (x'ec814c72', 2)",
			"insert into bt (b, n) values (x'05', 2)",
		}
		for _, c := range []struct {
			src  string
			want string
		}{
			// The stream gives both rows of n >= 3 the same 8 bytes: the second fails.
			{"update bt set b = randomblob(8) where n >= 3", "19/1555: UNIQUE constraint failed: bt.b"},
			{"update bt set b = randomblob(n) where n >= 2", "19/1555: UNIQUE constraint failed: bt.b"},
			{"update bt set b = randomblob(8), c = randomblob(2) where n >= 1 and c is null", "19/1555: UNIQUE constraint failed: bt.b"},
			// One row: a new key, and the key that the row has, x'ec814c72', which randomblob(4) gives.
			{"update bt set b = randomblob(8) where n = 4", ""},
			{"update bt set b = randomblob(4) where b = randomblob(4)", ""},
			{"update bt set b = randomblob(4), n = 9 where b >= randomblob(4)", ""},
			// The key of another row.
			{"update bt set b = randomblob(4) where n = 1", "19/1555: UNIQUE constraint failed: bt.b"},
		} {
			// Alone.
			d := newDuo(t, 0, keyed...)
			d.run(c.src).is(c.want)
			d.same()
			// In a transaction, after another change, and with a change after it.
			d = newDuo(t, 0, keyed...)
			inBoth(t, d, true)
			d.run("update bt set h = 'x' where n <= 2").ok()
			d.run(c.src).is(c.want)
			d.run("select b, c, n, h from bt order by b").ok()
			d.run("update bt set c = x'00' where n >= 3").ok()
			inBoth(t, d, false)
			d.same()
			d.i.restart(true, engine.Options{})
			d.same()
		}
	})

	t.Run("should compare drawn blobs with columns, literals, arguments, and other draws by their bytes, unsigned, and a prefix first, as SQLite does", func(t *testing.T) {
		// The stream gives randomblob(4) x'ec814c72', randomblob(1) x'af', and randomblob(2) x'f465'.
		// The rows are blobs on either side of it: in its last byte, in its first byte with the high bit
		// cleared, a prefix of it and a blob that it prefixes, the empty blob, shorter blobs that sort
		// after it and a longer one that sorts before, and bytes above and below 0x7f.
		blobs := []string{"x'ec814c72'", "x'ec814c73'", "x'ec814c71'", "x'6c814c72'", "x'ec814c'", "x'ec814c7200'", "x''", "null",
			"x'7f'", "x'14'", "x'80'", "x'ff'", "x'f4'", "x'0000000000'", "x'ffffffffff'", "x'af'", "x'f465'"}
		setUp := []string{
			"create table c (k int primary key, n int, b blob) strict, without rowid",
			"create index c_b on c (b)",
		}
		for k, b := range blobs {
			setUp = append(setUp, fmt.Sprintf("insert into c (k, n, b) values (%v, %v, %v)", k+1, k%6, b))
		}
		d := newDuo(t, 0, setUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select k from c where b = randomblob(4) order by k"},
			{src: "select k from c where b <> randomblob(4) order by k"},
			{src: "select k from c where b < randomblob(4) order by k"},
			{src: "select k from c where b <= randomblob(4) order by k"},
			{src: "select k from c where b > randomblob(4) order by k"},
			{src: "select k from c where b >= randomblob(4) order by k"},
			{src: "select k from c where randomblob(4) < b order by k"},
			{src: "select k from c where randomblob(4) >= b order by k"},
			{src: "select k from c where b > randomblob(1) and b <= randomblob(4) order by k"},
			{src: "select k from c where b < randomblob(2) order by k"},
			{src: "select k from c where b >= randomblob(5) order by k"},
			{src: "select k from c where n > 0 and randomblob(n) < x'80' order by k"},
			{src: "select k from c where n > 0 and randomblob(n) >= x'ec814c' order by k"},
			{src: "select k from c where n > 0 and randomblob(n) > x'' order by k"},
			{src: "select k from c where n > 0 and randomblob(n) = ? order by k", args: []any{[]byte{0xec, 0x81, 0x4c, 0x72}}},
			{src: "select k from c where n > 0 and randomblob(n) < ? order by k", args: []any{[]byte{0x7f}}},
			{src: "select k from c where n > 0 and ? >= randomblob(n) order by k", args: []any{[]byte{0xf4, 0x65, 0x00}}},
			{src: "select k from c where n > 0 and randomblob(n) < randomblob(3) order by k"},
			{src: "select k, b < randomblob(4), randomblob(4) > b, b = randomblob(4), b >= randomblob(4) from c order by k"},
			{src: "select randomblob(2) = randomblob(2), randomblob(2) < randomblob(3), randomblob(3) < randomblob(2), randomblob(1) >= randomblob(9)"},
			// A sort by drawn blobs of every length, and by the comparison of a column with a draw.
			{src: "select randomblob(n + 1) as a, k from c order by a, k"},
			{src: "select randomblob(n + 1) as a, k from c order by a desc, k"},
			{src: "select b < randomblob(4) as a, k from c order by a, k"},
		} {
			got := d.run(c.src, c.args...)
			is.Equal(t, "", got.got.err, fmt.Sprint(c.src, ": ", got.got.message))
		}
		d.same()
	})

	t.Run("should give each row its own value of a call inside two others, in SET and in the select list", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			for _, src := range setUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			i.random.count()
			is.Equal(t, "", i.exec("update t set h = 'm_' || lower(hex(randomblob(4)))").err)
			draws, bytes := i.random.drawn()
			is.Equal(t, 4, draws)
			is.Equal(t, 16, bytes)
			a := i.query("select h from t")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 4, len(slices.Compact(slices.Sorted(slices.Values(a.rows)))), fmt.Sprint(a.rows))
			for _, row := range a.rows {
				is.True(t, strings.HasPrefix(row, `"m_`), row)
			}
			a = i.query("select 'm_' || lower(hex(randomblob(4))) from t")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 4, len(slices.Compact(slices.Sorted(slices.Values(a.rows)))), fmt.Sprint(a.rows))
			draws, _ = i.random.drawn()
			is.Equal(t, 8, draws)
		}
	})

	t.Run("should give a query inside a transaction random bytes, SQLite's with the stream and a draw for each row when counted", func(t *testing.T) {
		d := newDuo(t, 0, setUp...)
		inBoth(t, d, true)
		d.run("update t set b = randomblob(4) where k = 1").ok()
		d.run("select k, randomblob(4), hex(randomblob(n)) from t where n is not null order by k").ok()
		d.run("select k from t where b = randomblob(4)").ok()
		inBoth(t, d, false)
		d.same()

		i := newInstance(t, engine.Options{})
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		i.random.count()
		is.NotError(t, i.c.Begin(t.Context()))
		a := i.query("select randomblob(4) from t")
		is.Equal(t, "", a.err, a.message)
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, 4, len(slices.Compact(slices.Sorted(slices.Values(a.rows)))), fmt.Sprint(a.rows))
		draws, _ := i.random.drawn()
		is.Equal(t, 4, draws)
	})
}

// TestEngine_rewrites follows what the message of a refusal says to write, to SQLite's answer to the statement
// that it refuses.
func TestEngine_rewrites(t *testing.T) {
	const (
		alone    = "column with the name of a table; write the name of the column alone"
		out      = "parentheses; leave them out, which gives the same value"
		onePair  = "parentheses; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value"
		signs    = "parentheses; write + for the two signs between two values, and no sign elsewhere"
		comment  = "parentheses; write the sign and then the value, without a comment between them"
		operand  = "value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place"
		length   = "value of a condition in parentheses; write a length of 1 or more in their place"
		tested   = "parentheses; select the value in them as a result column, without LIMIT, and test it for NULL outside the statement"
		chosen   = "condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END"
		inPlace  = "result column other than a column or *; write the value in place of the subquery"
		maximum  = "result column other than a column or *; write max() of the value, which is the same for every row, without DISTINCT, ORDER BY, and LIMIT"
		orNull   = "result column other than a column or *; pass its value as a ?, or NULL where its WHERE or LIMIT leaves no row"
		itsOwn   = "result column other than a column or *; read the value in a statement of its own, and bind it"
		upserted = "insert into t values (1, 10, 'x', 0.5), (7, 1, 'y', 1.5) on conflict (k) do update "
		quoted   = "column with the name of a table; write the name of the column alone, in double quotes"
		eachRow  = "result column other than a column or *; read the rows of the outer table, and then the value for each of them, in statements of one transaction"
		bound    = "parentheses; pass -9223372036854775808 as a ?"
		text     = "value of a condition in parentheses; write CASE WHEN it is true THEN '1' WHEN its opposite is true THEN '0' END in their place"
		apart    = "value of a condition in parentheses; select each condition as a result column of its own"
		counted  = "value of a condition in parentheses; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row"
		eitherOf = "OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN"
	)
	for _, step := range []huntStep{
		{refused: quoted, src: "update w set s = w.current_date", rewrite: "update w set s = \"current_date\""},
		{refused: quoted, src: "update w set s = 'x' where w.true = 5", rewrite: "update w set s = 'x' where \"true\" = 5"},
		{refused: alone, src: "update w set s = w.\"current_date\"", rewrite: "update w set s = \"current_date\""},
		// A value of a subquery that can have no row, or that one part of it does not decide.
		{refused: orNull, src: "select k from t where n = (select 5 where 0 = 1)", rewrite: "select k from t where n = ?", rewriteArgs: []any{nil}},
		{refused: orNull, src: "select k from t where n = (select 5 limit 0)", rewrite: "select k from t where n = ?", rewriteArgs: []any{nil}},
		{refused: orNull, src: "select k from t where n = (select 5 where 1 = 1 limit 1)", rewrite: "select k from t where n = ?", rewriteArgs: []any{int64(5)}},
		// Without FROM, a column of the subquery is one of the statement around it.
		{refused: eachRow, src: "select k from t where n = (select 5 where k = 1)"},
		{refused: eachRow, src: "delete from t where n = (select 5 where k = 1)"},
		{refused: itsOwn, src: "select k from t where n = (select 5 where exists (select * from u where v = 7))"},
		// A test for another value, and a condition of a join that keeps rows without it.
		{refused: "parentheses", src: "select k from t where (n + 1) is 6"},
		{refused: "parentheses", src: "select t.k from t left join u on t.k = u.k and (u.v + 1) is null"},
		{refused: "LIMIT of an expression", src: "select k from t order by k limit (1.0)"},
		{refused: out, src: "select k from t order by k limit (2)", rewrite: "select k from t order by k limit 2"},
		{refused: quoted, src: "update x set k = x.cast", rewrite: "update x set k = \"cast\""},
		{refused: onePair, src: "select -((-5 & 3)) from t"},
		{refused: "parentheses; write 9223372036854775808.0 in place of the two signs and the value", src: "select all -(-9223372036854775808) from t", rewrite: "select all 9223372036854775808.0 from t"},
		{refused: "COLLATE", src: "select k in ((k collate binary), 5) from t"},
		{refused: text, src: "select k from t where s in ((k = 1), 'a')", rewrite: "select k from t where s in (case when k = 1 then '1' when k <> 1 then '0' end, 'a')"},
		// The value of a call is no column of texts, so SQLite compares the condition as a number, which the rewrite then says too.
		{refused: "value of a condition in parentheses; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place", src: "select k from t where lower(s) in ((k = 1), 'a')"},
		// Where a statement has no result column to add.
		{refused: "condition as a value of CASE or a function; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction", src: "update t set n = coalesce(randomblob(1) < x'80', 2)"},
		{refused: "condition as a value of CASE or a function; write it as a condition of its own, or its opposite where the comparison needs it false, or compute it outside the statement where NULL counts as true", src: "select k from t where coalesce(randomblob(1) < x'80', 0) = 5"},
		{refused: maximum, src: "select k from t where n = (select distinct 5 from u)", rewrite: "select k from t where n = (select max(5) from u)"},
		// Alone, a name in single quotes is a value.
		{refused: quoted, src: "update t set s = t.'s'", rewrite: "update t set s = \"s\""},
		// A sign before several values.
		{refused: onePair, src: "select -(((-2) + 1)) from t", rewrite: "select -(-2 + 1) from t"},
		{refused: "parentheses; write 9223372036854775808.0 in place of the two signs and the value", src: "select -(-9223372036854775808) from t", rewrite: "select 9223372036854775808.0 from t"},
		{refused: "condition as a value of CASE or a function; select each condition as a result column of its own", src: "select coalesce((randomblob(1) < x'80'), 2) from t"},
		{refused: "condition as a value of CASE or a function; select each condition as a result column of its own", src: "select case when k = 1 then randomblob(1) < x'80' else 2 end from t"},
		{refused: itsOwn, src: "select k from t where n = (select 5 from u limit 0)"},
		{refused: itsOwn, src: "select k from t where n = (select 5 from u limit 1 offset 5)"},
		{refused: itsOwn, src: "select k from t where n = (select 5 from u limit ?)", args: []any{int64(0)}},
		{refused: itsOwn, src: "select k from t where n = (select 8 union select 5)"},
		{refused: maximum, src: "select k from t where n = (select 5 from u limit 2)", rewrite: "select k from t where n = (select max(5) from u)"},
		{refused: eachRow, src: "select k from t where n < (select v + 1 from u where u.k = t.k)"},
		// A column of the subquery and one of the table around it, both with their tables.
		{src: "select k from t where exists (select 1 from u where u.k = t.k)"},
		{src: "select k from t where exists (select 1 from u where k = t.k)"},
		{src: "delete from t where n < (select v from u where t.k = k)"},
		// Beside FROM, a column without a table can be one of two.
		{refused: "column with the name of a table", src: "update t set n = t.k from u where u.k = t.k"},
		// Parentheses around what the place does not take in any case.
		{refused: "LIMIT of an expression", src: "select k from t order by k limit (1 + 1)"},
		{refused: "index on an expression", src: "create index tn on t ((n + 1))"},
		{refused: "conflict target other than a column", src: "insert into t values (1, 10, 'x', 0.5) on conflict ((k + 1)) do nothing"},
		{refused: out, src: "create index tn on t ((n))", rewrite: "create index tn on t (n)"},
		// A condition in a list of IN.
		{refused: operand, src: "select n in ((k = 1), 5) from t", rewrite: "select n in (case when k = 1 then 1 when k <> 1 then 0 end, 5) from t"},
		// Signs that are not of the whole value in the parentheses, or whose value has no literal.
		{refused: onePair, src: "select -((-2 + n)) from t", rewrite: "select -(-2 + n) from t"},
		{refused: onePair, src: "select -((-n * 2)) from t", rewrite: "select -(-n * 2) from t"},
		{refused: onePair, src: "select -((-9223372036854775808 + k)) from t", rewrite: "select -(-9223372036854775808 + k) from t"},
		{refused: signs, src: "select 1 - ((-n)) from t", rewrite: "select 1 + n from t"},
		{refused: bound, src: "select -k - (-9223372036854775808) from t"},
		// A condition in a WHEN, which is no value.
		{refused: out, src: "select case when (n = 5 and k = 1) then 1 else 0 end from t", rewrite: "select case when n = 5 and k = 1 then 1 else 0 end from t"},
		{refused: out, src: "select sum(case when k > 0 and (n = 5 and r > 0.1) then 1 end) from t", rewrite: "select sum(case when k > 0 and n = 5 and r > 0.1 then 1 end) from t"},
		{refused: out, src: "select iif((n = 5 and k = 1), 'a', 'b') from t", rewrite: "select iif(n = 5 and k = 1, 'a', 'b') from t"},
		{refused: eitherOf, src: "select iif((n = 5 or k = 2), 'a', 'b') from t", rewrite: "select case when n = 5 then 'a' when k = 2 then 'a' else 'b' end from t"},
		// A condition beside an operator of text, or as a length.
		{refused: text, src: "select (n = 5) || 'x' from t", rewrite: "select case when n = 5 then '1' when n <> 5 then '0' end || 'x' from t"},
		{refused: text, src: "select '1' like (n = 5) from t", rewrite: "select '1' like case when n = 5 then '1' when n <> 5 then '0' end from t"},
		{refused: length, src: "select randomblob((k > 0)) from t"},
		// A condition that CASE does not take, or whose two readings are two draws.
		{refused: apart, src: "select (s like 'a' and k = 1) from t"},
		{refused: apart, src: "select lower((s like 'a')) from t"},
		{refused: apart, src: "select (randomblob(1) < x'80') + 1 from t"},
		{refused: counted, src: "select sum((s like 'a')) from t", rewrite: "select count(*) from t where s like 'a'"},
		{src: "select s like 'a', exists (select * from u) from t"},
		// A test for NULL.
		{refused: out, src: "select k from t where (n) is null", rewrite: "select k from t where n is null"},
		{refused: tested, src: "select k from t where (n + 1) is not null"},
		{refused: tested, src: "select k from t where (n = 5) is null"},
		{refused: tested, src: "select t.k from t join u on (u.k = t.k) is not null"},
		{src: "select k, n + 1, n = 5 from t"},
		// A column with the name of its table, where a bare one is the same.
		{refused: alone, src: upserted + "set n = t.n + excluded.n", rewrite: upserted + "set n = n + excluded.n"},
		{refused: alone, src: upserted + "set n = excluded.n where T.n < excluded.n returning k, n", rewrite: upserted + "set n = excluded.n where n < excluded.n returning k, n"},
		{refused: alone, src: "insert into t values (1, 10, 'x', 0.5) on conflict (t.k) do nothing", rewrite: "insert into t values (1, 10, 'x', 0.5) on conflict (k) do nothing"},
		{refused: alone, src: "update t set n = t.n + 1, s = lower(\"t\".s) where t.k > 1", rewrite: "update t set n = n + 1, s = lower(s) where k > 1"},
		{refused: alone, src: "delete from t where t.k = 7", rewrite: "delete from t where k = 7"},
		{src: "select k from t where n = (select max(u.v) from u)"},
		{src: "select k from t where n > (select u.v from u where k = 1)"},
		{src: "select k from t where exists (select 1 from u where u.v = 7)"},
		// A value of a subquery that is no column.
		{refused: maximum, src: "select k from t where r < (select unixepoch() + 0.5 from u)", rewrite: "select k from t where r < (select max(unixepoch() + 0.5) from u)"},
		{refused: maximum, src: "select k from t where r < (select 1 + 0.5 from u where v = 100)", rewrite: "select k from t where r < (select max(1 + 0.5) from u where v = 100)"},
		{refused: maximum, src: "select k from t where n >= (select ? from u limit 1)", args: []any{int64(2)}, rewrite: "select k from t where n >= (select max(?) from u)"},
		{refused: inPlace, src: "select k from t where r < (select 1 + 0.5)", rewrite: "select k from t where r < 1 + 0.5"},
		{refused: inPlace, src: "select k from t where n = (select 5)", rewrite: "select k from t where n = 5"},
		{refused: itsOwn, src: "select k from t where n < (select v + 1 from u where k = 1)"},
		{refused: itsOwn, src: "select k from t where n < (select u.* from u)"},
		// Parentheses that hold nothing of their own.
		{refused: out, src: "select -(k), (k), (n) + 1, (1), (?), ('a') || (s) from t", args: []any{int64(3)}, rewrite: "select -k, k, n + 1, 1, ?, 'a' || s from t"},
		{refused: out, src: "select k from t where (k) = 1", rewrite: "select k from t where k = 1"},
		{refused: out, src: "select k from t where n = (5)", rewrite: "select k from t where n = 5"},
		{refused: out, src: "select k from t where n in ((5), 6)", rewrite: "select k from t where n in (5, 6)"},
		{refused: out, src: "select k from t where s like ('A')", rewrite: "select k from t where s like 'A'"},
		{refused: out, src: "select lower((s)), coalesce((n), 0), count((n)) from t group by s, n", rewrite: "select lower(s), coalesce(n, 0), count(n) from t group by s, n"},
		{refused: out, src: "select (n = 5), (n is null), (n in (5)), (exists (select * from u)) from t", rewrite: "select n = 5, n is null, n in (5), exists (select * from u) from t"},
		{refused: out, src: "select case (n) when 5 then ('a') else (s) end, case when (n = 5) then 1 end from t", rewrite: "select case n when 5 then 'a' else s end, case when n = 5 then 1 end from t"},
		{refused: out, src: "select max((n)), count(distinct (s)) from t", rewrite: "select max(n), count(distinct s) from t"},
		{refused: out, src: "select 2 * (-3), n - (3) from t", rewrite: "select 2 * -3, n - 3 from t"},
		{refused: out, src: "select k from t order by k limit (1)", rewrite: "select k from t order by k limit 1"},
		{refused: out, src: "update t set n = (n) returning n", rewrite: "update t set n = n returning n"},
		{refused: out, src: "update t set n = n returning (n), (n = 5)", rewrite: "update t set n = n returning n, n = 5"},
		{refused: out, src: "insert into t values (1, 10, 'x', 0.5) on conflict ((k)) do nothing", rewrite: "insert into t values (1, 10, 'x', 0.5) on conflict (k) do nothing"},
		{refused: out, src: "select k from t where n > (select (v) from u where k = 1)", rewrite: "select k from t where n > (select v from u where k = 1)"},
		{refused: onePair, src: "select ((n + 1)) * 2 from t", rewrite: "select (n + 1) * 2 from t"},
		{refused: onePair, src: "select ((n)) from t", rewrite: "select n from t"},
		{refused: signs, src: "select n - (-3), 2 * -(-3) from t", rewrite: "select n + 3, 2 * 3 from t"},
		{refused: signs, src: "select -(-5) from t", rewrite: "select 5 from t"},
		{refused: comment, src: "select -(/* - */ 5) from t", rewrite: "select -5 from t"},
		{refused: comment, src: "select -(9223372036854775808) from t", rewrite: "select -9223372036854775808 from t"},
		// Parentheses that decide which value it is, and need another way to write it.
		{refused: operand, src: "select (n = 5) + 1 from t", rewrite: "select case when n = 5 then 1 when n <> 5 then 0 end + 1 from t"},
		{refused: text, src: "select lower((n in (5))) from t", rewrite: "select lower(case when n in (5) then '1' when n not in (5) then '0' end) from t"},
		{refused: operand, src: "select sum((n = 5)), count((k in (1))) from t", rewrite: "select sum(case when n = 5 then 1 when n <> 5 then 0 end), count(case when k in (1) then 1 when k not in (1) then 0 end) from t"},
		{refused: operand, src: "select n from t group by n having (n = 5) = 1", rewrite: "select n from t group by n having case when n = 5 then 1 when n <> 5 then 0 end = 1"},
		{refused: chosen, src: "select coalesce((n = 5), 2) from t", rewrite: "select coalesce(case when n = 5 then 1 when n <> 5 then 0 end, 2) from t"},
		{refused: chosen, src: "select case when k = 1 then (n = 5) end from t", rewrite: "select case when k = 1 then case when n = 5 then 1 when n <> 5 then 0 end end from t"},
		{refused: operand, src: "select (n = 5 or k = 2) from t", rewrite: "select case when n = 5 then 1 when k = 2 then 1 when n <> 5 and k <> 2 then 0 end from t"},
		{refused: operand, src: "select (n = 5 and k = 2) from t", rewrite: "select case when n = 5 and k = 2 then 1 when n <> 5 then 0 when k <> 2 then 0 end from t"},
		{refused: operand, src: "select max((n = 5 and k = 2)) from t", rewrite: "select max(case when n = 5 and k = 2 then 1 when n <> 5 then 0 when k <> 2 then 0 end) from t"},
		// CASE names what to write in place of a subquery.
		{refused: apart, src: "select (exists (select * from u)) + 1 from t"},
		{refused: "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x", src: "select case when exists (select * from u) then 1 end + 1 from t",
			rewrite: "select case when x.v = 1 then 1 end + 1 from (select exists (select * from u) as v from t) as x"},
	} {
		d := newDuo(t, 0,
			"create table t (k int primary key, n int, s text, r real) strict, without rowid",
			"create table u (k int primary key, v int) strict, without rowid",
			"insert into t values (1, 5, 'a', 0.5), (2, null, 'B', 2.0), (7, 8, null, null)",
			"insert into u values (1, 7), (2, 8)",
			"create table w (k int primary key, s text, \"current_date\" text, \"true\" int) strict, without rowid",
			"insert into w values (1, 'a', 'today', 5), (2, 'b', 'never', 0)",
			"create table x (k int primary key, \"cast\" int not null) strict, without rowid",
			"insert into x values (1, 5)")
		if step.refused != "" {
			step.refused += " (at offset "
		}
		is.Equal(t, "", d.hunt(step, false), step.src)
	}
}
