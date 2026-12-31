package drivercheck_test

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/jsondoc/jsondoctest"
	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// joined reports whether s is a select from two tables or more, or one with an OR, a LIKE, or IN of a subquery, which [pair.joinOutcome]
// judges.
func joined(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && (sel.Joins != nil || sel.HasTable() && stmttest.FormOf(sel) != "")
}

// ordersStar reports whether s is a select of one table with a * and an ORDER BY that the profile of joins
// drew for its names, which [pair.joinOutcome] judges.
func (p *pair) ordersStar(s stmt.Statement) bool {
	q, ok := s.(*stmt.Select)
	return ok && p.join.Names && q.Joins == nil && q.OrderBy != nil && q.Table.Fold() == "posts" && q.Columns == nil && (q.Results == nil || slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Star }))
}

// valued reports whether s is a select of the profile of the time with a condition between values or with
// GROUP BY, whose WHERE [stmttest.PlanGroups] does not hold, which [pair.timeJoinOutcome] judges as it
// does a join, or one that [pair.ordersStar] knows. In the profile of JSON it is every select of a table.
func (p *pair) valued(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && p.json && sel.HasTable() || ok && p.timed && (len(sel.GroupBy) > 0 || slices.ContainsFunc(sel.Where, stmt.Condition.TestsValue)) || p.ordersStar(s)
}

// joinedPrefix is that of the kinds of a join of a body.
const joinedPrefix = "bodyjoins: "

// modelled reports whether s is a join, a SELECT DISTINCT, or a select over a body, whose model [pair.joinOutcome] judges it by.
func modelled(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && (sel.Distinct || sel.Body != nil || joined(s) || stmttest.JoinsBodies(sel))
}

// modelled reports whether [pair.joinOutcome] judges s: it is [modelled], or, in the profile of
// count(distinct x) or of window functions, has one of its own, or, in that of keys of several columns or of the
// schema, is a select of a table.
func (p *pair) modelled(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return modelled(s) || ok && (p.countDistinct && stmttest.CountsDistinct(sel) || p.windows && stmttest.HasWindow(sel) || (p.keys || p.schemas || p.forward) && sel.HasTable())
}

// judgeRefusal of the outcome got of the generated join, SELECT DISTINCT, or select over a body that runs, as [stmttest.Call.JudgeRefusal] says.
func (p *pair) judgeRefusal(got outcome) string {
	refused := ""
	if got.opens() || drawnRows(p.join.Src) {
		// [pair.rowOrder] judges a select whose rows are left open.
		return ""
	} else if got.notSupported() {
		refused = got.err
	} else if p.join.Supported {
		// An index may serve the join by now.
		return ""
	} else if strings.Contains(got.err, "no such table: ") {
		// A rollback took the table back, whose error comes before a refusal.
		return ""
	}
	reached := p.joinReached(p.join.Src)
	switch {
	case p.drops:
		if refused != "" {
			// A rollback can bring back the index that a statement after a refusal dropped, and [pair.dropRefusal] judges the refusal.
			return ""
		}
		reached = func(kind string) { p.y.reached("alterdrop: " + kind) }
	case p.uniqueOrders:
	case p.timed:
		reached = p.timeReached
	case p.countDistinct:
		reached = func(kind string) { p.y.reached("countdistinct: " + kind) }
	case p.windows:
		reached = func(kind string) { p.y.reached("windows: " + kind) }
	case p.exprs:
		reached = func(kind string) { p.y.reached("values: " + kind) }
	case p.insertErrors:
		reached = func(kind string) { p.y.reached("insert errors: " + kind) }
	case p.distinct:
		reached = func(kind string) { p.y.reached(prefixOf(true, false, false) + kind) }
	case p.keys, p.answers, stmttest.FormsOf(p.refusalPrefix) != nil:
		reached = func(kind string) { p.y.reached(p.refusalPrefix + kind) }
	case p.returnings:
		reached = p.returningReached
	case p.correlated, p.schemas, p.nested:
	case p.filters == "":
		reached = func(kind string) { p.y.reached(p.join.RefusalKind(prefixOf(false, p.body, p.union), kind)) }
	}
	if p.refusalPrefix == joinedPrefix {
		reached = func(kind string) { p.y.reached(joinedPrefix + kind) }
	}
	return p.join.JudgeRefusal(refused, reached)
}

// joinReached counts what the text src reached, of a select over a body, of a DISTINCT, or of an OR or a LIKE where
// it has one or stands for one, and else of a count(distinct x) in the profile of those. All of those of the orders by
// unique sets and of the limits by the text have their prefix.
func (p *pair) joinReached(src string) func(string) {
	if p.uniqueOrders {
		return func(kind string) { p.y.reached(p.refusalPrefix + kind) }
	}
	switch {
	case p.correlated:
		return func(kind string) { p.y.reached("correlated: " + kind) }
	case p.schemas:
		return func(kind string) { p.y.reached("schema: " + kind) }
	}
	if p.forward {
		return func(kind string) { p.y.reached("forward: " + kind) }
	}
	if p.nested {
		return func(kind string) { p.y.reached("nested: " + kind) }
	}
	s, _ := stmt.Check(src)
	sel, _ := s.(*stmt.Select)
	if sel != nil && stmttest.JoinsBodies(sel) || s == nil && p.refusalPrefix == joinedPrefix {
		return func(kind string) { p.y.reached(joinedPrefix + kind) }
	}
	body := sel != nil && sel.Body != nil || s == nil && p.body
	what := prefixOf(sel != nil && sel.Distinct || s == nil && p.distinct, body, p.union && (s == nil || body))
	if body {
		switch {
		case p.windows:
			what = "windows: "
		case p.answers:
			what = p.refusalPrefix
		}
		return func(kind string) { p.y.reached(what + kind) }
	}
	if sel == nil || !sel.Distinct || p.sets {
		form := ""
		if s != nil {
			form = stmttest.FormOf(s)
		}
		switch {
		case p.filters != "" && !p.sets:
			what = p.filters + ": "
		case form != "":
			what = form
		case p.sets:
			what = "in: "
		case p.countDistinct || p.keys && sel != nil && stmttest.CountsDistinct(sel):
			what = "countdistinct: "
		case p.windows:
			what = "windows: "
		case p.keys:
			what = p.refusalPrefix
		}
	}
	return func(kind string) { p.y.reached(what + kind) }
}

func (p *pair) timeReached(kind string) { p.y.reached("time: " + kind) }

// reachTime counts what the call of src of the profile of the time, with the outcome got, reached.
func (p *pair) reachTime(src string, got outcome) {
	s, _ := stmt.Check(src)
	if !p.timed || s == nil || got.failed != "" {
		return
	}
	for _, kind := range stmttest.TimeKinds(s) {
		p.timeReached(kind)
	}
	if _, ok := s.(*stmt.Insert); ok {
		p.timeReached("default computed by an insert")
	}
	if p.join.Src == src && p.join.Follows != "" {
		p.timeReached("follows a refusal: " + p.join.Follows)
	}
}

// timeJoinOutcome judges the run r of the call c of src, a join or a condition between values of the
// profile of the time, or a join or a select over a body of that of JSON, whose functions and types
// [stmttest.JoinModel] does not hold, against SQLite's rows in their order: a QueryRow gives the first. [pair.timeQuirk] and [pair.jsonQuirk] judge an
// evaluation error of s4ql.
func (p *pair) timeJoinOutcome(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if e, ok := stmttest.EvaluationOf(r.err); ok {
		if p.json && p.join.Sound && fmt.Sprint(raw) == fmt.Sprint(p.join.Args) {
			return "no value of the sequence fails it"
		}
		if p.json && !p.jsonQuirk(src, s, args, e, o) || p.timed && !p.timeQuirk(firstStatement(src), s, args, e, o) {
			return "SQLite's result of the operator of the error justifies it for no row"
		}
		p.y.excused(excusedEvaluation)
		return ""
	}
	if p.json && strings.Contains(r.err, "join without a lookup on tags") && p.sideOf(s.Joins[0].Table, o).Indexes == nil {
		// A rollback took the index that the profile creates.
		return ""
	}
	want, err := p.joinQuery(o)(firstStatement(src), args)
	if err != nil {
		if p.json && r.failed == "" && r.err == "" && err.Error() == "1/1: malformed JSON" {
			var lists [][]string
			if c == callQueryRow || s.Limited() || s.Joins != nil || s.Body != nil || len(s.Subqueries) > 0 || len(s.Where) > 1 || len(s.Where) == 1 && s.Where[0].Operator == stmt.OpOr {
				// s4ql can leave out the row that fails in SQLite.
				lists = p.withoutMalformed(src, args, o)
			}
			if r.affected != "" && len(lists) > 0 {
				// An Exec gives no rows.
				return ""
			}
			if c == callQueryRow {
				lists = append(lists, want)
			}
			got := joinTexts(tb, r.rows)
			if slices.ContainsFunc(lists, func(rows []string) bool {
				if c == callQueryRow {
					rows = rows[:min(1, len(rows))]
				}
				return slices.Equal(got, rows)
			}) {
				return ""
			}
		}
		if r.err != err.Error() {
			return fmt.Sprintf("SQLite fails with %v after %q", err, want)
		}
		return ""
	}
	if c == callQueryRow && r.err == "no rows" && len(want) == 0 {
		return ""
	}
	if p.json && (s.Joins != nil || s.Body != nil || len(s.Subqueries) > 0) && r.err == "1/1: malformed JSON" {
		// s4ql tests the conditions of a join, a subquery, and a body in the order of the text, and SQLite by its
		// plan, which can leave out the row whose text is no JSON.
		bad, err := p.joinQuery(o)("select 1 from docs where not json_valid(d, 2) or not json_valid(j, 2) union all select 1 from tags where not json_valid(d, 2)", nil)
		is.NotError(tb, err)
		if len(bad) > 0 {
			p.y.excused(excusedJSON)
			return ""
		}
	}
	if r.failed != "" {
		return fmt.Sprintf("SQLite gives the rows %q", want)
	}
	got := joinTexts(tb, r.rows)
	if c == callQueryRow {
		if len(got) != 1 || len(want) == 0 || got[0] != want[0] {
			return fmt.Sprintf("the row is not the first of SQLite's %q", want)
		}
		return ""
	}
	if r.columns == "" && r.types == "" && r.affected != "" {
		return ""
	}
	if !slices.Equal(got, want) {
		return fmt.Sprintf("SQLite gives the rows %q", want)
	}
	return p.listedColumns(src, c, args, raw, r, o)
}

// jsonQuirk reports whether the select s of the text src, of the profile of JSON, can have the evaluation error e, by
// [stmttest.JoinFailure] for a join, by [stmttest.RowFailure] for a select of a table or of none, and by
// [pair.hasFault] for one with an aggregate, a group, a subquery, or a body.
func (p *pair) jsonQuirk(src string, s *stmt.Select, args []any, e *expr.Error, o runner) bool {
	p.tb.Helper()
	switch {
	case s.HasAggregate() || len(s.GroupBy) > 0 || len(s.Subqueries) > 0 || s.Body != nil:
		return p.hasFault(src, args, e.Kind, o)
	case s.Joins == nil:
		return stmttest.RowFailure(s, args, e, p.finds(o)) == ""
	}
	tables := []stmttest.JoinTable{p.sideOf(s.Table, o), p.sideOf(s.Joins[0].Table, o)}
	return stmttest.JoinFailure(s, tables, args, e, p.finds(o)) == ""
}

// withoutMalformed gives the rows of the select of the text src, of the profile of JSON, over tables with NULL in
// place of the texts that are no JSON: in all columns, and in each alone. SQLite reads the tables in the order of its
// plan, and computes the select list of every row that it sorts, so that it can fail for a row that s4ql leaves out
// without having read such a text.
func (p *pair) withoutMalformed(src string, args []any, o runner) [][]string {
	const without = "case when json_valid(%[1]v, 2) then %[1]v end as %[1]v"
	src = firstStatement(src)
	var lists [][]string
	for _, columns := range [][]string{{"d", "j"}, {"d"}, {"j"}} {
		read := map[string]string{"d": "d", "j": "j"}
		for _, c := range columns {
			read[c] = fmt.Sprintf(without, c)
		}
		with := "with docs as (select k, " + read["d"] + ", " + read["j"] + ", n, s, r from main.docs), tags as (select k, doc, " + fmt.Sprintf(without, "d") + " from main.tags)"
		if rest, ok := strings.CutPrefix(src, "with "); ok {
			with += ", " + rest
		} else {
			with += " " + src
		}
		if rows, err := p.joinQuery(o)(with, args); err == nil {
			lists = append(lists, rows)
		}
	}
	return lists
}

// hasFault reports whether a document of the tables of the profile of JSON, one within a string of another, an
// argument, or a string of the text src is one that the kind of an evaluation error names. An error of the type of a value in a document is
// not looked for.
func (p *pair) hasFault(src string, args []any, kind error, o runner) bool {
	p.tb.Helper()
	reasons := map[error]string{expr.ErrJSON5: jsondoctest.ReasonJSON5, expr.ErrJSONDuplicate: jsondoctest.ReasonDuplicate, expr.ErrJSONSurrogate: jsondoctest.ReasonSurrogate, expr.ErrJSONName: jsondoctest.ReasonNUL}
	reason, ok := reasons[kind]
	if !ok {
		return true
	}
	docs := "select d as x from docs union all select j from docs union all select case when json_valid(j, 2) then j ->> '$.in' end from docs union all select s from docs union all select d from tags"
	args = slices.Clone(args)
	for _, text := range regexp.MustCompile("'(?:[^']|'')*'").FindAllString(src, -1) {
		args = append(args, strings.ReplaceAll(text[1:len(text)-1], "''", "'"))
	}
	var texts []any
	for _, a := range args {
		if text, ok := a.(string); ok {
			docs, texts = docs+" union all select ?", append(texts, text)
		}
	}
	rows, err := p.joinQuery(o)("select 1 from ("+docs+") where "+jsondoctest.Reason("x")+" = '"+reason+"' limit 1", texts)
	is.NotError(p.tb, err)
	return len(rows) > 0
}

// finds gives the [stmttest.Finds] of o.
func (p *pair) finds(o runner) stmttest.Finds {
	return func(src string, args []any) (found, malformed bool) {
		p.tb.Helper()
		rows, err := p.joinQuery(o)(src, args)
		if malformed = err != nil && err.Error() == "1/1: malformed JSON"; !malformed {
			is.NotError(p.tb, err, src)
		}
		return len(rows) > 0, malformed
	}
}

// timeQuirk reports whether the select s of the text src, of the profile of the time, has the operator
// of the evaluation error e, in any of its expressions, and SQLite's own result of that operator, on o,
// shows the quirk of its kind, as [stmttest.Quirk] says: in the select list, for a row that SQLite finds
// by the FROM and the WHERE of src; in any other place, for a row of the table of s, since s4ql may
// evaluate it before the other conditions.
func (p *pair) timeQuirk(src string, s *stmt.Select, args []any, e *expr.Error, o runner) bool {
	tb := p.tb
	tb.Helper()
	from, rest := "", ""
	if s.HasTable() {
		from = " from " + stmttest.Quote(s.Table.Value)
		rest = src[outside(src, " from "):]
		for _, clause := range []string{" group by ", " order by ", " limit "} {
			rest = rest[:outside(rest, clause)]
		}
	}
	shows := func(n stmt.Expression, from string, after []any) bool {
		if n.Span.Start != e.Span.Start || n.Kind.String() != e.Op.String() {
			return false
		}
		quirk, bound := stmttest.Quirk(n, e.Kind, args)
		rows, err := p.joinQuery(o)("select "+quirk+from, append(slices.Clone(bound), after...))
		is.NotError(tb, err)
		return slices.Contains(rows, "1")
	}
	// The arguments of the FROM and the WHERE follow those of the select list.
	first := strings.Count(src[:outside(src, " from ")], "?")
	for _, r := range s.Results {
		for _, n := range stmttest.Operators(r.Value.Expression) {
			if shows(n, rest, args[first:first+strings.Count(rest, "?")]) {
				return true
			}
		}
	}
	var roots []stmt.Expression
	var walk func(q *stmt.Select)
	walk = func(q *stmt.Select) {
		for _, c := range slices.Concat(q.Where, q.On()) {
			roots = append(roots, c.Expression, c.Tested.Expression, c.Value.Expression)
			for _, t := range c.List {
				roots = append(roots, t.Expression)
			}
		}
		roots = append(roots, q.Having...)
		for i := range q.Subqueries {
			for _, r := range q.Subqueries[i].Results {
				roots = append(roots, r.Value.Expression)
			}
			walk(&q.Subqueries[i])
		}
	}
	walk(s)
	for _, root := range roots {
		of := from
		if !root.PerRow() {
			of = ""
		}
		for _, n := range stmttest.Operators(root) {
			if shows(n, of, nil) {
				return true
			}
		}
	}
	return false
}

// outside gives the offset of the first clause in src that is in no parentheses, or the length of src.
func outside(src, clause string) int {
	depth := 0
	for i := range len(src) {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && strings.HasPrefix(src[i:], clause) {
			return i
		}
	}
	return len(src)
}

// prefixOf the kinds that a compound select, a select over a body, a SELECT DISTINCT, or a join reaches.
func prefixOf(distinct, body, union bool) string {
	switch {
	case union:
		return "union: "
	case body:
		return "cte: "
	case distinct:
		return "distinct: "
	}
	return "joins: "
}

// joinOutcome judges the run r of the call c of src, the join, the SELECT DISTINCT, or the select over a
// body s, with the arguments args as SQLite binds them, and raw as the call gave them, on o, by
// [stmttest.JoinModel], [stmttest.DistinctModel], or [stmttest.BodyModel], with its columns as SQLite has them. A QueryRow reads up to the first row. It gives what is wrong, or "".
// It judges a select with a count(distinct x) of the profile of those by [stmttest.CountDistinctModel], and
// one with a window function of the profile of those by [stmttest.WindowModel].
func (p *pair) joinOutcome(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if p.timed || p.json {
		return p.timeJoinOutcome(src, c, s, args, raw, r, o)
	}
	if subqueries := *s; subqueries.Subqueries != nil {
		// The model does not judge the order of a subquery under its LIMIT, which comes before that of the select.
		subqueries.Limit = stmt.Term{}
		before, _ := stages(c)
		switch rule := p.orderRefusal(&subqueries, args, o); {
		case rule == "":
		case r.err != rule || r.failed != before:
			return fmt.Sprintf("the rules refuse it with %q", rule)
		default:
			if p.join.Src == src {
				if why := p.join.JudgeRefusal(r.err, p.joinReached(src)); why != "" {
					return why
				}
			}
			p.y.excused(excusedListedRefusal)
			return ""
		}
	}
	if p.answers && strings.Contains(src, "randomblob(") {
		// The rows that a transaction leaves open are judged when a later call of the sequence is current.
		return p.drawsOutcome(src, c, s, args, raw, r, o)
	}
	side := func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }
	tables := []stmttest.JoinTable{side(s.Table)}
	for _, j := range s.Joins {
		tables = append(tables, side(j.Table))
	}
	var m interface {
		Judge(got stmttest.JoinOutcome, count func(kind string)) (string, error)
	}
	var early bool
	if stmttest.JoinsBodies(s) {
		b, err := stmttest.PlanBodyJoin(s, args, side, nil, p.joinQuery(o))
		if err != nil || r.affected != "" {
			// Exec gives no rows for the model to judge.
			return p.bodyJoinOutcome(src, s, c, args, raw, r, o)
		}
		m, early = b, b.Early()
	} else if stmttest.Compounds(s) {
		b, err := stmttest.PlanCompound(s, args, side, nil, p.joinQuery(o))
		if err != nil {
			return fmt.Sprintf("the model of compounds does not hold it: %v", err)
		}
		if p.union && p.join.Src == src && p.join.Refusal != "" && r.notSupported() {
			// The model has no types, for which s4ql can refuse the arms.
			if why := p.join.JudgeRefusal(r.err, p.joinReached(src)); why != "" {
				return why
			}
			p.y.excused(excusedListedRefusal)
			return ""
		}
		if r.notSupported() && slices.Contains(stmttest.TiedLimitRefusals(s, side, args), r.err) {
			// The model says the first of the refusals of the text, and this can come before it.
			p.y.excused(excusedListedRefusal)
			return ""
		}
		if !p.union && !p.uniqueOrders && !p.forward {
			return p.unorderedOutcome(src, c, args, raw, r, o, "listed: a compound select outside its profile")
		}
		refusals, err := b.Refusals()
		if err != nil {
			return fmt.Sprintf("the model fails: %v", err)
		}
		want, first, err := b.Result()
		switch {
		case err != nil:
			return fmt.Sprintf("the model fails: %v", err)
		case r.affected != "" && (refusals != nil || want.Err != ""):
			// Exec gives no rows for the model to judge, and none of its errors either.
			return fmt.Sprintf("Exec runs a statement that the rules refuse with %q, or that fails with %q", refusals, want.Err)
		case r.affected != "" && p.forward:
			return p.forwardExec(src, c, args, raw, r, o)
		case r.affected != "":
			return p.unorderedOutcome(src, c, args, raw, r, o, "union: compound select through Exec")
		}
		m, early = b, first
	} else if s.Body != nil || p.forward && !p.lateral(s, o) {
		b, err := stmttest.PlanBody(s, args, side, nil, p.joinQuery(o))
		if err != nil && (p.body || p.windows || p.forward) {
			return fmt.Sprintf("the model of bodies does not hold it: %v", err)
		}
		if err != nil {
			return p.unorderedOutcome(src, c, args, raw, r, o, "listed: a select over a body outside its profile")
		}
		var want stmttest.JoinOutcome
		if b.Refusal() == "" {
			if want, early, err = b.Result(); err != nil {
				return fmt.Sprintf("the model fails: %v", err)
			}
		}
		if r.affected != "" {
			// Exec gives no rows for the model to judge, and none of its errors either.
			if b.Refusal() != "" || want.Err != "" {
				return fmt.Sprintf("Exec runs a statement that the rules refuse with %q, or that fails with %q", b.Refusal(), want.Err)
			}
			if p.forward {
				return p.forwardExec(src, c, args, raw, r, o)
			}
			return p.unorderedOutcome(src, c, args, raw, r, o, map[bool]string{true: "windows: ", false: "cte: "}[p.windows]+"select over a body through Exec")
		}
		m = b
	} else if s.Distinct {
		d, err := stmttest.PlanDistinct(s, args, tables, nil, p.joinQuery(o))
		if err != nil && (p.distinct || p.keys) {
			return fmt.Sprintf("the model of DISTINCT does not hold it: %v", err)
		}
		if err == nil && r.affected != "" {
			// Exec gives no rows for the model to judge, and none of its errors either.
			if d.Refusal() != "" || d.Early() {
				return fmt.Sprintf("Exec runs a statement that the rules refuse with %q, or that fails before it reads a row", d.Refusal())
			}
			want, _, _, err := d.Outcome(false)
			if err != nil {
				return fmt.Sprintf("the model fails: %v", err)
			}
			if want.Err != "" {
				return fmt.Sprintf("Exec runs a statement that fails with %q", want.Err)
			}
		}
		if err != nil || r.affected != "" {
			return p.unorderedOutcome(src, c, args, raw, r, o, "listed: a DISTINCT outside its profile")
		}
		m, early = d, d.Early()
	} else if (p.countDistinct || p.keys) && stmttest.CountsDistinct(s) || p.windows && stmttest.HasWindow(s) {
		var d interface {
			Judge(got stmttest.JoinOutcome, count func(kind string)) (string, error)
			Failure() (string, error)
			Early() bool
		}
		var err error
		if p.windows {
			d, err = stmttest.PlanWindow(s, args, tables, nil, p.joinQuery(o))
		} else {
			d, err = stmttest.PlanCountDistinct(s, args, tables, nil, p.joinQuery(o))
		}
		if err != nil {
			return fmt.Sprintf("its model does not hold it: %v", err)
		}
		if r.affected != "" {
			// Exec gives no rows for the model to judge.
			switch want, err := d.Failure(); {
			case err != nil:
				return fmt.Sprintf("the model fails: %v", err)
			case want != "":
				return fmt.Sprintf("Exec runs a statement that fails with %q", want)
			}
			if why := p.execChanges(r, o); why != "" {
				return why
			}
			return p.listedColumns(src, c, args, raw, r, o)
		}
		m, early = d, d.Early()
	} else {
		columns := stmttest.ColumnsOf(tables)
		if p.join.Names && p.join.Src == src && r.failed == "" {
			names := "joins: names: "
			if len(s.Joins) > 1 {
				names = "joins: chain: names: "
			}
			for _, kind := range stmttest.NameKinds(src, s, columns...) {
				p.y.reached(names + kind)
			}
		}
		j, err := stmttest.PlanJoin(stmttest.Named(s, columns...), args, tables, nil, p.joinQuery(o))
		if err != nil {
			return fmt.Sprintf("the model of joins does not hold it: %v", err)
		}
		m, early = j, j.Failed != ""
	}
	if p.keys && r.event == nil {
		return "the statement has no event"
	}
	if p.lookups && p.y != nil {
		for _, kind := range stmttest.LookupKinds(s, args, r.event, r.failed != "") {
			p.y.reached(p.refusalPrefix + kind)
		}
	}
	if p.accesses && p.y != nil && !r.notSupported() {
		for _, kind := range stmttest.AccessKinds(s, r.event, r.failed != "") {
			p.y.reached(p.refusalPrefix + kind)
		}
	}
	reached := p.joinReached(src)
	got := stmttest.JoinOutcome{Event: r.event, First: c == callQueryRow, Needs: stmttest.OrderNeeds(s, side, args)}
	before, at := stages(c)
	want := at
	switch {
	case r.failed == "":
		got.Rows, want = joinTexts(tb, r.rows), ""
	case got.First && r.err == "no rows":
	case r.notSupported():
		got.Refused, want = strings.TrimPrefix(r.err, "s4ql: not supported: "), before
	default:
		got.Rows, got.Err = joinTexts(tb, r.before), r.err
		if early {
			want = before
		}
	}
	if r.failed != want {
		return fmt.Sprintf("a statement that fails so fails at the step %q", want)
	}
	failure, err := m.Judge(got, reached)
	switch {
	case err != nil:
		return fmt.Sprintf("the model fails: %v", err)
	case failure != "":
		return failure
	case r.notSupported():
		p.y.excused(excusedListedRefusal)
		return ""
	case r.failed == "" && p.join.Follows != "":
		reached("follows a refusal: " + p.join.Follows)
	}
	if p.join.Carries && p.join.Src == src {
		failure := r.err
		if e, ok := stmttest.EvaluationOf(r.err); ok {
			failure = e.Kind.Error()
		}
		if r.failed == "" || failure != "no rows" {
			stmttest.CountAnswer(s, failure, reached)
		}
	}
	if r.failed == "" {
		if why := p.textRows(src, c, args, r, o); why != "" {
			return why
		}
	}
	return p.listedColumns(src, c, args, raw, r, o)
}

// forwardExec judges the run r of a select of the profile of what reads forward that ran through Exec, which gives
// no rows, and that its model has run without an error. SQLite can fail for the text, in its own order of the rows.
func (p *pair) forwardExec(src string, c call, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	if why := p.execChanges(r, o); why != "" {
		return why
	}
	p.y.reached("forward: select through Exec")
	return p.listedColumns(src, c, args, raw, r, o)
}

// drawsOutcome judges the run r of the call c of src, the select s whose aggregates call randomblob, which SQLite
// can compute at once, as [stmttest.SharesDraw] says: it is refused then, and otherwise gives SQLite's rows.
func (p *pair) drawsOutcome(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	at := stmttest.SharesDraw(s)
	switch {
	case at >= 0 != r.notSupported() || at >= 0 && !strings.HasSuffix(r.err, fmt.Sprintf("(at offset %v)", at)):
		return fmt.Sprintf("SQLite computes the aggregate at %v with another, or none for -1", at)
	case at >= 0:
		p.y.excused(excusedListedRefusal)
		return ""
	}
	// The arguments of a write that ran again can leave any length. SQLite takes one that is NULL, below 1, or a real,
	// which a sum that does not fit is, and s4ql fails with either: unfit is SQLite's error where a row that the select reads
	// has one, and failure that of a length that is too big. Either can come first.
	_, failure := p.joinQuery(o)(firstStatement(src), args)
	_, unfit := p.joinQuery(o)(randomLength.ReplaceAllString(firstStatement(src), "iif($1 >= 1 and typeof($1) = 'integer', randomblob(min($1, 99)), abs(-9223372036854775807 - 1))"), args)
	_, evaluated := stmttest.EvaluationOf(r.err)
	switch {
	case r.failed == "" && (failure != nil || unfit != nil) && (c != callQueryRow || s.GroupBy == nil):
		// A QueryRow reads the first group, and a later one can fail.
		return fmt.Sprintf("SQLite fails with %v, and with %v where a length does not fit", failure, unfit)
	case evaluated && (unfit == nil || !strings.Contains(r.err, "randomblob") && (!strings.Contains(r.err, "integer overflow in +") || !strings.Contains(src, "randomblob(c + 1)"))):
		return "SQLite finds no length that does not fit, or the error is of something else"
	case r.failed != "" && !evaluated && failure != nil && failure.Error() != r.err:
		return fmt.Sprintf("SQLite fails with %v", failure)
	case failure != nil || unfit != nil:
		p.y.reached("answers: a length of randomblob that fails")
		return ""
	}
	return p.unorderedOutcome(src, c, args, raw, r, o, "answers: two aggregates of randomblob that SQLite computes one by one")
}

// randomLength finds the calls of randomblob over a column, or a sum of one.
var randomLength = regexp.MustCompile(`randomblob\(([\w +]+)\)`)

// textRows compares the rows of the run r of the call c of the select src, with the arguments args, which a model
// has taken, with those that SQLite gives for the text on o, so that the model cannot drift from the text. Where
// SQLite fails, by its own order of evaluation, they are those of the text with NULL for what fails, and
// where a sum of it overflows even so, those with sums that do not. It gives what differs, or "".
func (p *pair) textRows(src string, c call, args []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	got := joinTexts(tb, r.rows)
	want, err := p.joinQuery(o)(firstStatement(src), args)
	if err != nil {
		raised, err := stmttest.Raise(firstStatement(src), 0)
		is.NotError(tb, err, src)
		form := stmttest.RaisedForm{Hard: []int{}, Escapes: true, Quiet: func(text string) bool { return p.trial(o, text, args) != "" }}
		soft := raised.Text(form)
		want, err = p.joinQuery(o)(soft, stmttest.Used(soft, args))
		if err != nil && err.Error() == "1/1: integer overflow" {
			// SQLite adds up a group or the rows of a subquery that s4ql leaves out.
			form.Totals = true
			soft = raised.Text(form)
			want, err = p.joinQuery(o)(soft, stmttest.Used(soft, args))
		}
		is.NotError(tb, err, soft)
	}
	if c == callQueryRow && len(got) == 1 {
		want = want[:min(1, len(want))]
	}
	if slices.Equal(got, want) {
		return ""
	}
	return fmt.Sprintf("SQLite gives the rows %q for the text", want)
}

// lateral reports whether s, on the tables of o, is a statement that [pair.lateralOutcome] judges, as
// [stmttest.Lateral] says.
func (p *pair) lateral(s stmt.Statement, o runner) bool {
	return s != nil && stmttest.Lateral(s, func(n stmt.Name) []stmttest.TableColumn {
		_, columns := p.columnsIn(o, n.Value)
		return columns
	})
}

// lateralOutcome judges the run r of the call c of src, the statement s that [pair.lateral] reports, with
// the arguments args as SQLite binds them, and raw as the call gave them, on o: an update or a delete by
// [pair.filterOutcome], a select of the profile of JSON by [pair.timeJoinOutcome], one that [stmttest.JoinModel] holds by [pair.joinOutcome], and another by
// SQLite's rows. It gives what is wrong, or "".
func (p *pair) lateralOutcome(src string, c call, s stmt.Statement, args, raw []any, r outcome, o runner) string {
	sel, ok := s.(*stmt.Select)
	before, at := stages(c)
	what := map[bool]string{true: "schema: ", false: "correlated: "}[p.schemas]
	if r.notSupported() && r.failed == before && (p.correlated && p.join.Refusal != "" || !p.correlated && (stmttest.IsCorrelatedRefusal(r.err) || strings.Contains(r.err, " compared with "))) {
		// In its profile, [pair.judgeRefusal] compares the refusal with the one that it draws.
		p.y.excused(excusedListedRefusal)
		return ""
	}
	if ok && p.json {
		return p.timeJoinOutcome(src, c, sel, args, raw, r, o)
	}
	// fails reports whether the run fails with an error of s4ql alone that a row has. A write of a read-only
	// transaction fails before it reads one, and SQLite does not try its texts there.
	fails := (r.failed == at || r.failed == before) && (ok || p.tx == nil || !p.tx.readOnly) && p.textFails(src, s, args, r.err, o)
	if !ok {
		if _, err := p.filterWrite(src, s, args, o); err == nil || p.tx != nil && p.tx.readOnly {
			return p.filterOutcome(src, c, s, args, raw, r, o)
		}
		if fails {
			p.y.excused(excusedEvaluation)
			return ""
		}
		p.joinReached(src)("write beyond the model")
		return p.writeOutcome(src, c, s, raw, r, o, nil)
	}
	if sel.HasTable() && !sel.Distinct && sel.Body == nil {
		tables := []stmttest.JoinTable{p.sideOf(sel.Table, o)}
		for _, j := range sel.Joins {
			tables = append(tables, p.sideOf(j.Table, o))
		}
		m, err := stmttest.PlanJoin(stmttest.Named(sel, stmttest.ColumnsOf(tables)...), args, tables, nil, p.joinQuery(o))
		if err == nil && r.affected == "" {
			return p.joinOutcome(src, c, sel, args, raw, r, o)
		}
		if err == nil {
			// Exec gives no rows for the model to judge, and none of its errors either.
			want, err := m.Outcome(nil)
			if refusal := m.Refusal(); err != nil || refusal != "" || want.Err != "" {
				return fmt.Sprintf("Exec runs a statement that the rules refuse with %q, or that fails with %q (%v)", refusal, want.Err, err)
			}
			return p.unorderedOutcome(src, c, args, raw, r, o, what+"select through Exec")
		}
	}
	if r.notSupported() {
		return "no rule refuses the select"
	}
	if fails {
		p.y.excused(excusedEvaluation)
		return ""
	}
	if failure := p.unorderedOutcome(src, c, args, raw, r, o, what+"select beyond the model"); failure != "" {
		return failure
	}
	if p.join.Follows != "" && p.join.Src == src && r.failed == "" {
		p.joinReached(src)("follows a refusal: " + p.join.Follows)
	}
	return ""
}

// textOutcome judges the run r of the call c of src, the statement s of the profile of the pair, with the arguments args as
// SQLite binds them, and raw as the call gave them, on o, by its text alone: a refusal by the rules, an error by
// [pair.textFails], and rows and writes by SQLite's, or, where SQLite fails in an order of its own, by those of the text
// with NULL for what fails. Where s4ql succeeds, no text of [stmttest.Raised.Demands] fails. It gives what is wrong, or
// "".
func (p *pair) textOutcome(src string, c call, s stmt.Statement, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, at := stages(c)
	count := func(outcome string) string {
		p.y.reached(p.crosses.Name + ": " + p.crosses.TextForm(s) + ": " + outcome)
		return ""
	}
	sel, isSelect := s.(*stmt.Select)
	leaves := stmttest.WithLeaves(s)
	rules := append(p.listedRefusals(src, leaves, args, o), stmttest.MergedRefusals(leaves, args, p.tx != nil && p.tx.readOnly, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) })...)
	if insert, ok := s.(*stmt.Insert); ok && insert.Select != nil && (p.tx == nil || !p.tx.readOnly) {
		rules = append(rules, stmttest.CascadeRefusals(leaves, keyed{p, o})...)
		meets, sure := stmttest.MeetRefusal(insert, args, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, p.joinQuery(o))
		switch {
		case r.notSupported() && meets != "" && stmttest.Meets(r.err) && strings.HasPrefix(r.err, meets):
			rules = append(rules, r.err)
		case meets != "" && sure:
			rules = append(rules, meets)
		}
		if insert.Returning.Present() {
			open, err := stmttest.OpenRefusal(insert.Select, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, args)
			switch {
			case err == nil && open != "":
				rules = append(rules, "s4ql: not supported: "+open)
			case r.opens() && (err != nil || stmttest.ReadsNested(insert.Select)):
				rules = append(rules, r.err)
			}
		}
	}
	if len(rules) > 0 && !r.notSupported() {
		return fmt.Sprintf("the rules refuse it with one of %q", rules)
	}
	if r.notSupported() {
		rules = append(rules, stmttest.UnionJoinRefusals(leaves)...)
		rules = append(rules, stmttest.ExtremeCallRefusals(leaves)...)
		if isSelect || p.tx == nil || !p.tx.readOnly {
			rules = append(rules, stmttest.BodiesTiedRefusals(leaves)...)
			reads := sel
			if insert, ok := s.(*stmt.Insert); ok {
				reads = insert.Select
			}
			if reads != nil {
				rules = append(rules, stmttest.TiedLimitRefusals(reads, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, args)...)
			}
		}
		if r.failed != before || !slices.Contains(rules, r.err) {
			failure := fmt.Sprintf("the rules refuse it with one of %q", rules)
			if !isSelect || p.crosses != stmttest.RowOrder {
				return failure
			}
			// The rules know less of the forms of the profile of the order of rows than their models.
			if model := p.modelRefuses(src, c, sel, args, raw, r, o); model != "" {
				return fmt.Sprintf("%v, and %v", failure, model)
			}
		}
		p.y.excused(excusedListedRefusal)
		return count("refused")
	}
	if p.tx != nil && p.tx.readOnly && !isSelect {
		if _, err := o.ExecContext(tb.Context(), firstStatement(src), raw...); err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		return count("refused in a read-only transaction")
	}
	raised, err := stmttest.Raise(firstStatement(src), 0)
	is.NotError(tb, err, src)
	if isSelect {
		// The rows without an error, or those before it.
		if failure := p.strayRows(src, raised, args, r, o, sel); failure != "" {
			return failure
		}
	}
	// A sum whose ORDER BY in the call leaves rows tied fails where some order of them does.
	_, tied := p.openSums(src, s, args, o)
	if len(tied) > 0 && (r.failed == at || r.failed == before) && r.err == stmttest.GivenOverflow && p.trial(o, stmttest.AnyOrder(firstStatement(src), tied), args) == r.err {
		if p.trial(o, firstStatement(src), args) != r.err {
			p.y.excused(excusedLike)
		}
		return count(r.err)
	}
	if !isSelect && (strings.HasPrefix(r.err, "19/") || strings.HasPrefix(r.err, negativeZeroOf)) {
		if failure := p.writeOutcome(src, c, s, raw, r, o, nil); failure != "" {
			return failure
		}
		return count(r.err)
	}
	if (r.failed == at || r.failed == before) && r.err != "no rows" {
		if !p.textFails(src, s, args, r.err, o) {
			ofBody := false
			for i := range raised.Operators {
				ofBody = ofBody || slices.ContainsFunc(raised.Bodies(i), func(text string) bool {
					got := p.trial(o, text, args)
					return got != "" && (got == r.err || raised.Raised(got) == r.err)
				})
			}
			if isSelect && stmttest.ComputesGroups(sel) && ofBody {
				// Of the rows of a group that tie, one whose body fails can stand for it by another access than SQLite's.
				p.y.excused(excusedEvaluation)
				return count("failed by another row of a group")
			}
			return "no operator of the text has the error for a row that SQLite reaches"
		}
		if e, ok := stmttest.EvaluationOf(r.err); ok {
			p.y.excused(excusedEvaluation)
			return count(e.Kind.Error())
		}
		if p.trial(o, firstStatement(src), args) != r.err {
			p.y.excused(excusedLike)
		}
		return count(r.err)
	}
	soft := raised.Text(stmttest.RaisedForm{Hard: []int{}})
	limit, limited := int64(0), false
	if isSelect && sel.Limited() {
		limit, limited = stmttest.BoundValue(sel.Limit, args).(int64)
		limited = limited && limit >= 0
	}
	// QueryRow reads one row, and a LIMIT can stop s4ql at the last one that it allows. A window function reads all first.
	all := (c != callQueryRow || r.err == "no rows") && (!limited || int64(len(r.rows)) < limit)
	if all || isSelect && stmttest.HasWindow(sel) {
		form := stmttest.RaisedForm{Sorted: true, Windowed: !all, Quiet: func(text string) bool { return p.trial(o, text, args) != "" }}
		for _, text := range raised.Demands(form) {
			failure := p.trial(o, text, args)
			if failure == stmttest.GivenOverflow && raised.Raised(failure) == "" && len(tied) > 0 && stmttest.ReadsBody(s) && p.trial(o, firstStatement(src), args) == "" {
				// A body can give its rows in another order in this text than in the statement, whose sum does not overflow.
				continue
			}
			if failure != "" {
				return fmt.Sprintf("a value of the text has the error %q", cmp.Or(raised.Raised(failure), failure))
			}
		}
	}
	if p.trial(o, firstStatement(src), args) != "" {
		p.y.excused(excusedRows)
	}
	if !isSelect {
		if failure := p.writeOutcome(src, c, s, raw, r, o, &stmttest.OrWrite{Keyed: soft, Args: args}); failure != "" {
			return failure
		}
		return count("ran")
	}
	want, err := p.joinQuery(o)(firstStatement(src), args)
	if err != nil {
		want, err = p.joinQuery(o)(soft, stmttest.Used(soft, args))
		if err != nil && err.Error() == stmttest.GivenOverflow && !all {
			// The sum of a group overflows that nobody read, and [pair.strayRows] has judged the row before it.
			return count("ran")
		}
		is.NotError(tb, err, soft)
	}
	return p.rowsOutcome(src, c, args, raw, r, o, p.crosses.Name+": "+p.crosses.TextForm(s)+": ran", want)
}

// strayRows is [stmttest.Strays] of the rows of r, those of the select sel of the text src and of raised with the arguments args as SQLite
// binds them, or those before its error, against those of o with NULL for what fails.
func (p *pair) strayRows(src string, raised *stmttest.Raised, args []any, r outcome, o runner, sel *stmt.Select) string {
	tb := p.tb
	tb.Helper()
	if len(r.before) == 0 && len(r.rows) == 0 {
		return ""
	}
	form := stmttest.RaisedForm{Hard: []int{}, Quiet: func(text string) bool { return p.trial(o, text, args) != "" }}
	text, keys := raised.Keyed(form)
	if text == "" {
		text = raised.Text(form)
	}
	valuesOf := func(rows []string) [][]string {
		var all [][]string
		for _, row := range rows {
			var values []string
			for rest := row[1:]; rest[0] != ']'; rest = strings.TrimPrefix(rest, " ") {
				quoted, err := strconv.QuotedPrefix(rest)
				is.NotError(tb, err, row)
				value, err := strconv.Unquote(quoted)
				is.NotError(tb, err, row)
				values, rest = append(values, value), rest[len(quoted):]
			}
			all = append(all, values)
		}
		return all
	}
	want := run(tb, o, callQuery, text, [][]any{stmttest.Used(text, args)}, mattnText)
	if _, tied := p.openSums(src, sel, args, o); want.err == stmttest.GivenOverflow && len(tied) > 0 && sel.Body != nil && stmttest.AddsUpAll(sel) && len(r.before) == 0 && p.trial(o, firstStatement(src), args) == "" {
		// The body gives its rows in another order in the text than in the statement, whose sum does not overflow. SQLite's own row is
		// what the one of s4ql is compared with next.
		return ""
	}
	if want.err == stmttest.GivenOverflow && !stmttest.AddsUpAll(sel) {
		// A group or an arm has a sum that overflows, whose row s4ql can reach after others.
		form.Totals = true
		if text, keys = raised.Keyed(form); text == "" {
			text = raised.Text(form)
		}
		want = run(tb, o, callQuery, text, [][]any{stmttest.Used(text, args)}, mattnText)
	}
	if want.failed != "" {
		return fmt.Sprintf("SQLite gives %v for %q", want, text)
	}
	all := valuesOf(want.rows)
	for _, values := range all {
		values[len(values)-1] = strings.TrimPrefix(values[len(values)-1], "int64:")
	}
	if keys == 0 {
		all = valuesOf(want.rows)
	}
	return stmttest.Strays(valuesOf(append(slices.Clone(r.before), r.rows...)), all, keys)
}

// textFails reports whether an operator, a LIKE, or a subquery of the statement s of the text src has the error message
// on o for a row that s4ql computes it for, as [stmttest.Raised.Dues] and [stmttest.Raised.LikeDues] find it.
func (p *pair) textFails(src string, s stmt.Statement, args []any, message string, o runner) bool {
	p.tb.Helper()
	r, err := stmttest.Raise(firstStatement(src), 0)
	is.NotError(p.tb, err, src)
	fails := func(text string) bool {
		got := p.trial(o, text, args)
		return got != "" && (got == message || r.Raised(got) == message)
	}
	// SQLite's error of a LIKE whose ESCAPE is not one character.
	const escapeError = "1/1: ESCAPE expression must be a single character"
	if message == escapeError {
		always := func(constants []string, bound [][]any) bool {
			for i, text := range constants {
				if p.trial(o, "select "+text, bound[i]) == message {
					return true
				}
			}
			return false
		}
		for _, later := range []bool{false, true} {
			if always(stmttest.LikeConstants(s, args, later, func(n stmt.Name) []stmttest.TableColumn {
				_, columns := p.columnsIn(o, n.Value)
				return columns
			})) {
				return true
			}
		}
		if always(stmttest.MergedLikeConstants(s, args)) {
			return true
		}
		return slices.ContainsFunc(r.LikeDues(), fails)
	}
	for i := range r.Operators {
		if slices.ContainsFunc(r.Dues(i, s), func(text string) bool {
			if p.trial(o, text, args) == escapeError {
				// s4ql can have read another row before the one with the error of the LIKE.
				text = r.Text(stmttest.RaisedForm{Hard: []int{i}, Quiet: func(src string) bool { return p.trial(o, src, args) != "" }})
			}
			return fails(text)
		}) {
			return true
		}
	}
	return false
}

// trial runs the text on o with those of the arguments that it has a parameter for, changes nothing, and gives the error,
// or "".
func (p *pair) trial(o runner, text string, args []any) string {
	tb := p.tb
	tb.Helper()
	args = stmttest.Used(text, args)
	parsed, _, err := parser.Parse(text)
	is.NotError(tb, err, text)
	if _, ok := parsed.Cmd.(*ast.SelectCmd); ok {
		if _, err := p.joinQuery(o)(text, args); err != nil {
			return err.Error()
		}
		return ""
	}
	db, ok := o.(queryer)
	switch {
	case p.tx != nil && p.tx.readOnly:
		// SQLite refuses a write there before it changes a row, and the begin of a transaction too.
	case ok && p.tx == nil:
		tx, err := db.BeginTx(tb.Context(), nil)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, tx.Rollback()) }()
		o = tx
	default:
		_, err := o.ExecContext(tb.Context(), "savepoint s4ql_trial")
		is.NotError(tb, err)
		defer func() {
			for _, end := range []string{"rollback to s4ql_trial", "release s4ql_trial"} {
				_, err := o.ExecContext(tb.Context(), end)
				is.NotError(tb, err)
			}
		}()
	}
	if _, err := o.ExecContext(tb.Context(), text, args...); err != nil {
		return mattnText(tb, err)
	}
	return ""
}

// sideOf gives the table of the name n on o, for a model of joins.
func (p *pair) sideOf(n stmt.Name, o runner) stmttest.JoinTable {
	columns, indexes := p.tableOf(n.Value, o)
	if !p.asIntegers {
		return stmttest.JoinTable{Columns: columns, Indexes: indexes, Others: p.tablesOf(o), Reals: p.forward || p.uniqueOrders}
	}
	columns = slices.Clone(columns)
	for i, c := range columns {
		if c.Type == "REAL" {
			columns[i].Type = "INTEGER"
		}
	}
	return stmttest.JoinTable{Columns: columns, Indexes: indexes, Others: func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }}
}

// modelRefuses judges the refusal r of the select s by the model of its form, as [pair.joinOutcome] does, and gives what is wrong with it,
// or "". The models hold no REAL column, and their refusals of a form follow the names and the keys, so one of integers stands for it.
func (p *pair) modelRefuses(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	y, join := p.y, p.join
	p.y, p.join, p.asIntegers = nil, stmttest.Call{}, true
	defer func() { p.y, p.join, p.asIntegers = y, join, false }()
	return p.joinOutcome(src, c, s, args, raw, r, o)
}

// unorderedOutcome judges the run r of a SELECT DISTINCT or a select over a body that no profile wrote for
// the model, or that ran through Exec, as [pair.joinOutcome] does, by SQLite's rows for the text. No such
// statement fails but by its names. It counts the statement as the kind.
func (p *pair) unorderedOutcome(src string, c call, args, raw []any, r outcome, o runner, kind string) string {
	tb := p.tb
	tb.Helper()
	want, err := p.joinQuery(o)(firstStatement(src), args)
	is.NotError(tb, err, src)
	return p.rowsOutcome(src, c, args, raw, r, o, kind, want)
}

// rowsOutcome is [pair.unorderedOutcome] for the rows want.
func (p *pair) rowsOutcome(src string, c call, args, raw []any, r outcome, o runner, kind string, want []string) string {
	tb := p.tb
	tb.Helper()
	switch got := joinTexts(tb, r.rows); {
	case r.failed == "scan" && r.err == "no rows" && c == callQueryRow && len(want) == 0:
	case r.failed != "":
		return fmt.Sprintf("SQLite gives the rows %q", want)
	case r.affected != "":
		if why := p.execChanges(r, o); why != "" {
			return why
		}
	case c == callQueryRow && (len(got) != 1 || len(want) == 0 || got[0] != want[0]), c != callQueryRow && !slices.Equal(got, want):
		return fmt.Sprintf("SQLite gives the rows %q", want)
	}
	p.y.reached(kind)
	return p.listedColumns(src, c, args, raw, r, o)
}

// bodyJoinOutcome judges the run r of a join of a body that [stmttest.BodyJoinModel] does not hold, or that ran through
// Exec, as [pair.unorderedOutcome] does, or by SQLite's error.
func (p *pair) bodyJoinOutcome(src string, s *stmt.Select, c call, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	const kind = joinedPrefix + "compared with SQLite's rows alone"
	if e, ok := stmttest.EvaluationOf(r.err); ok {
		ok, err := stmttest.CanFail(s, e, args, p.joinQuery(o))
		is.NotError(p.tb, err, src)
		if !ok {
			return "no row of the operator of the error gives it"
		}
		p.y.excused(excusedEvaluation)
		p.y.reached(kind)
		return ""
	}
	switch _, err := p.joinQuery(o)(firstStatement(src), args); {
	case r.notSupported():
		p.y.excused(excusedListedRefusal)
	case err == nil:
		return p.unorderedOutcome(src, c, args, raw, r, o, kind)
	case r.err != err.Error() && r.failed != "":
		return fmt.Sprintf("SQLite fails with %v", err)
	case r.failed == "" && c != callQueryRow:
		return fmt.Sprintf("SQLite fails with %v", err)
	}
	p.y.reached(kind)
	return ""
}

// joinQuery gives the [stmttest.JoinQuery] of o.
func (p *pair) joinQuery(o runner) stmttest.JoinQuery {
	return func(src string, args []any) ([]string, error) {
		tb := p.tb
		tb.Helper()
		rows, err := o.QueryContext(tb.Context(), src, args...)
		if err != nil {
			return nil, errors.New(mattnText(tb, err))
		}
		defer func() { is.NotError(tb, rows.Close()) }()
		names, err := rows.Columns()
		is.NotError(tb, err)
		var texts []string
		for rows.Next() {
			values, dest := make([]any, len(names)), make([]any, len(names))
			for i := range values {
				dest[i] = &values[i]
			}
			is.NotError(tb, rows.Scan(dest...))
			texts = append(texts, rowText(values))
		}
		if err := rows.Err(); err != nil {
			return joinTexts(tb, texts), errors.New(mattnText(tb, err))
		}
		return joinTexts(tb, texts), nil
	}
}

// joinTexts gives rows, each a [rowText] or a [pairText], as a [stmttest.JoinQuery] writes them.
func joinTexts(tb testing.TB, rows []string) []string {
	tb.Helper()
	var texts []string
	for _, row := range rows {
		var values []string
		for rest := row[1:]; rest[0] != ']'; rest = strings.TrimPrefix(rest, " ") {
			quoted, err := strconv.QuotedPrefix(rest)
			is.NotError(tb, err, row)
			value, err := strconv.Unquote(quoted)
			is.NotError(tb, err, row)
			switch kind, text, _ := strings.Cut(value, ":"); kind {
			case "<nil>":
				values = append(values, "null")
			case "int64":
				values = append(values, text)
			case "string":
				values = append(values, strconv.Quote(text))
			case "float64":
				// As the models write it.
				values = append(values, "real "+text)
			default:
				values = append(values, value)
			}
			rest = rest[len(quoted):]
		}
		texts = append(texts, strings.Join(values, ","))
	}
	return texts
}

// The judge of a statement by its text, over a select of LIMIT 0, which starts no body that it does not merge.
func TestPair_textOutcome(t *testing.T) {
	for _, test := range []struct{ name, src, want string }{
		{"take the error of a LIKE in a merged body", "select x.k, x.b from (select k, k + 1 as b from a where s like 'a' escape 'ab') as x order by x.k limit 0", "1/1: ESCAPE expression must be a single character"},
		{"take no row for a LIKE that fails in a streamed body", "select x.k from (select distinct k from a where s like 'a' escape 'ab') as x order by x.k limit 0", ""},
	} {
		t.Run("should "+test.name, func(t *testing.T) {
			p := newPair(t, newWorld(t), false, tally{})
			defer p.close()
			for _, src := range []string{"create table a (k int primary key, s text) strict, without rowid", "insert into a values (1, 'a')"} {
				_, failure := p.step(src, callExec, true)
				is.Equal(t, "", failure)
			}
			p.crosses = stmttest.Crossed
			got, failure := p.step(test.src, callQuery, true)
			is.Equal(t, "", failure)
			is.Equal(t, test.want, got.err)
		})
	}
}

func TestPair_joins(t *testing.T) {
	t.Run("should leave the rows of a join under a LIMIT open each time that it runs again", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		step := func(src string, c call) outcome {
			t.Helper()
			got, failure := p.step(src, c, true)
			is.Equal(t, "", failure)
			return got
		}
		for _, src := range []string{
			"create table a (k int primary key) strict, without rowid", "create table b (k int primary key, h int not null) strict, without rowid",
			"insert into a values (1)", "insert into a values (2)", "insert into b values (1, 1)", "insert into b values (2, 0)",
		} {
			step(src, callExec)
		}
		step("", callBegin)
		// Backward, the row that divides by zero would be the first for a while. A LIMIT reads forward, whatever
		// is drawn.
		for range 40 {
			got := step("select a.k, b.k, 6 / b.h from a join b on b.k = a.k order by b.k, a.k limit 1", callQueryOpen)
			is.True(t, got.failed == "" && len(got.rows) == 1 && p.tx.sRows != nil, got.full())
			step("select k from a", callQuery)
		}
		step("", callCommit)
	})
}
