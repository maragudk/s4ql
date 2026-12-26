package drivercheck_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

// excusedListedRefusal is a statement with a select list of values or aliases, or with EXISTS, that
// s4ql refuses as its rules say, which SQLite would run: see [pair.checkListed].
const excusedListedRefusal = "a statement with a select list or EXISTS that s4ql's rules refuse, judged by the rules"

// defaultLengthLimit is SQLite's compile-time SQLITE_MAX_LENGTH, enforced by both s4ql and SQLite.
const defaultLengthLimit = 1_000_000_000

// listedNeed is the number of rows of the select list that [pair.listedGiven] needs from SQLite:
// the passing rows before the first failure in codes, capped by limit when it is non-negative.
func listedNeed(codes []string, limit int64) int {
	n := len(codes)
	if limit >= 0 && int64(n) > limit {
		n = int(limit)
	}
	for i := range n {
		if codes[i] != "null" {
			return i
		}
	}
	return n
}

// listedWantLimit is the effective row limit of the call c for fetching expected rows from SQLite:
// at most 1 for [callQueryRow], and limit otherwise.
func listedWantLimit(c call, limit int64) int64 {
	if c == callQueryRow && (limit < 0 || limit > 1) {
		return 1
	}
	return limit
}

// hasAggregateSubquery reports whether s has a grouped or aggregate scalar subquery in its WHERE.
func hasAggregateSubquery(s stmt.Statement) bool {
	return slices.ContainsFunc(subqueriesIn(s), func(q stmt.Select) bool { return q.HasAggregate() || len(q.GroupBy) > 0 })
}

// listedStatement reports whether s is one that [pair.checkListed] judges: a select whose select list
// has a value or an alias, a select without FROM, a DISTINCT, a select over a body, a join, or a select, an update, or a delete with
// EXISTS, an aggregate scalar subquery, an OR, or a LIKE, or a write with an expression in its RETURNING or in VALUES, or an insert of the rows of a select.
func listedStatement(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && (sel.Results != nil || sel.Table.Raw == "" || modelled(s)) || hasExists(s) || hasAggregateSubquery(s) || filterChange(s) || returnsMore(s) || stmttest.HasValueExpressions(s) || insertsSelect(s)
}

// stages of the call c: the step that fails where a run fails before it gives a row, and the one that
// fails where it fails at a row: the Exec of an exec, the Scan of a QueryRow, and the Query and then
// Next, through [sql.Rows.Err], of a query.
func stages(c call) (before, at string) {
	switch c {
	case callExec, callExecArgument, callPrepareExec, callPrepareExecRuns, callStmtExec:
		return "exec", "exec"
	case callQueryRow:
		return "scan", "scan"
	}
	return "query", "rows"
}

// checkListed judges the outcome got of the call c of the text src, the statement s that
// [listedStatement] reports, with the arguments of each run, on o, where the call runs in SQLite, by
// s4ql's rules, independently of s4ql, with what SQLite gives on o before each run, as
// [pair.listedRun] says. A run of a write that s4ql ran runs in SQLite too, so that both sides keep
// the same tables. It gives what is wrong, or "".
func (p *pair) checkListed(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) string {
	p.tb.Helper()
	if got.failed == "prepare" {
		return fmt.Sprintf("%q: s4ql's Prepare gives %v, for a text whose statement its check takes", src, got)
	}
	if len(got.runs()) != len(runs) {
		return fmt.Sprintf("%q with %v runs: s4ql gives %v", src, len(runs), got)
	}
	p.y.compared()
	_, inTransaction := o.(inTx)
	for i, r := range got.runs() {
		r.next = nil
		if why := p.listedRun(src, c, s, runs[i], r, o); why != "" {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and %v", src, runs[i], r.full(), why)
		}
		if i > 0 {
			p.y.reached("listed: a prepared statement run again")
		}
		if p.tx != nil && (inTransaction || p.pinned) {
			p.y.reached("listed: in a " + p.tx.kind())
		}
	}
	return ""
}

// listedRun judges the outcome r of one run of the call c of the text src, the statement s, with the
// arguments args, on o, as SQLite has the tables before the run, in this order, as s4ql gives its
// errors:
//
//   - Another number of arguments than SQLite counts parameters, as [pair.sqliteParameters] counts
//     them, gives s4ql's error of the wrong number of arguments with both numbers, and an argument
//     that s4ql does not support its refusal, as [argumentRefusal] gives it.
//   - A text that the pinned build of SQLite does not prepare on the tables of o gives its error, as
//     [pair.pinnedPrepare] gives it, unless [pair.listedPrepare] finds an overriding s4ql refusal.
//   - A select of the profile of the schema gives what [pair.schemaOutcome] says.
//   - A statement that [pair.lateral] reports gives what [pair.lateralOutcome] says.
//   - A join, a DISTINCT, or a select over a body gives what [pair.joinOutcome] says.
//   - Where s4ql's rules refuse it, as [stmttest.ArithmeticRefusals] and
//     [stmttest.SelectListRefusals] say, it gives one of their refusals, in an order of s4ql's own,
//     and where they do not, none.
//   - A write in a read-only transaction gives SQLite's error.
//   - Otherwise it fails or gives what [pair.listedOutcome] says.
//
// It gives what is wrong, or "".
func (p *pair) listedRun(src string, c call, s stmt.Statement, args []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	if n, known := p.sqliteParameters(src, o); known && n != len(args) || !known && len(args) != s.Parameters() {
		if !known {
			n = s.Parameters()
		}
		want := fmt.Sprintf("%v: %v for a statement with %v %v", wrongArguments[:len(wrongArguments)-2], len(args), n, parameterNoun(n))
		if r.failed != before || r.err != want {
			return fmt.Sprintf("SQLite counts %v parameters, and s4ql's error of the wrong number is %q", n, want)
		}
		p.y.excused(excusedArguments)
		return ""
	}
	if want := argumentRefusal(args); want != "" {
		if r.failed != before || r.err != want {
			return fmt.Sprintf("the rule refuses the arguments with %q", want)
		}
		p.y.excused(excusedArgument)
		return ""
	}
	bound := boundArgs(args)
	// SQLite refuses the ON of a left join that names a later table once the names are right, and s4ql refuses
	// it with advice, which the model of joins judges.
	if want, refusals := p.listedPrepare(src, s, bound, o); want != "" && (!joined(s) || want != "1/1: ON clause references tables to its right") {
		sel, isSelect := s.(*stmt.Select)
		agg := isSelect && sel.HasAggregate()
		if len(refusals) > 0 {
			if r.failed != before || !slices.Contains(refusals, r.err) {
				return fmt.Sprintf("the rules refuse it with one of %q", refusals)
			}
			p.y.excused(excusedListedRefusal)
			p.y.reached("listed: refused by the rules")
			if agg && strings.Contains(r.err, ": alias in WHERE ") {
				p.y.reached("count(*): refused for alias in WHERE")
			}
			if strings.Contains(r.err, ": competing subquery errors in WHERE") {
				p.y.reached("aggregates: refused for competing subquery errors in WHERE")
			}
			return ""
		}
		if r.failed != before || r.err != want {
			return fmt.Sprintf("the pinned build of SQLite gives %q when it prepares the text", want)
		}
		p.y.reached("listed: SQLite's error when it prepares the text")
		if p.join.Names && p.join.Src == src {
			p.y.reached("names: an error of SQLite")
		}
		switch {
		case strings.Contains(r.err, "misuse of aliased aggregate"):
			p.y.reached("aggregates: SQLite misuse of aliased aggregate")
		case agg && strings.Contains(r.err, "misuse of aggregate:"):
			p.y.reached("count(*): SQLite misuse of aggregate in WHERE")
		case agg && strings.Contains(r.err, "misuse of aggregate function"):
			p.y.reached("aggregates: SQLite nested aggregate misuse")
		case !agg && stmttest.HasAggregateIn(s) && strings.Contains(r.err, "misuse of aggregate function"):
			p.y.reached("aggregate misuse in non-aggregate statement: misuse of aggregate function")
		}
		return ""
	}
	if sel, ok := s.(*stmt.Select); ok && p.schemas {
		return p.schemaOutcome(src, c, sel, bound, args, r, o)
	}
	if p.crosses && stmttest.CrossedForm(s) != "" {
		return p.textOutcome(src, c, s, bound, args, r, o)
	}
	if sel, ok := s.(*stmt.Select); p.lateral(s, o) || p.correlated && ok && sel.Body != nil {
		return p.lateralOutcome(src, c, s, bound, args, r, o)
	}
	if p.modelled(s) || p.valued(s) {
		return p.joinOutcome(src, c, s.(*stmt.Select), bound, args, r, o)
	}
	if insertsSelect(s) {
		return p.selectedOutcome(src, c, s.(*stmt.Insert), bound, args, r, o)
	}
	if returnsMore(s) {
		return p.returningOutcome(src, c, s, bound, args, r, o)
	}
	if filterChange(s) {
		return p.filterOutcome(src, c, s, bound, args, r, o)
	}
	if insert, ok := s.(*stmt.Insert); ok {
		return p.valuesOutcome(src, c, insert, bound, args, r, o)
	}
	refusals := p.listedRefusals(src, s, bound, o)
	if len(refusals) > 0 || r.notSupported() {
		if r.failed != before || !slices.Contains(refusals, r.err) {
			return fmt.Sprintf("the rules refuse it with one of %q", refusals)
		}
		p.y.excused(excusedListedRefusal)
		p.y.reached("listed: refused by the rules")
		return ""
	}
	_, isSelect := s.(*stmt.Select)
	if p.tx != nil && p.tx.readOnly && !isSelect {
		_, err := o.ExecContext(tb.Context(), firstStatement(src), args...)
		if err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		p.y.reached("listed: a write in a read-only transaction")
		return ""
	}
	return p.listedOutcome(src, c, s, bound, args, r, o)
}

// listedPrepare checks the refusals that precede a SQLite prepare error.
// A SELECT stops at a wide scalar before checking competing errors or
// deferred names. On writes competing errors precede deferred names.
func (p *pair) listedPrepare(src string, s stmt.Statement, bound []any, o runner) (want string, refusals []string) {
	p.tb.Helper()
	want, _ = p.pinnedPrepare(src, o)
	if want == "" {
		return "", nil
	}
	_, isSelect := s.(*stmt.Select)
	tooBigName := want == "18/18: string or blob too big"
	aggMisuse := strings.HasPrefix(want, "1/1: misuse of aggregate: ")
	wideErr := want == "1/1: row value misused" || strings.HasPrefix(want, "1/1: sub-select returns ")
	lookup := func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }
	table, _ := tableWhere(s)
	var name string
	var columns []stmttest.TableColumn
	if table.Raw != "" {
		name, columns = p.columnsIn(o, table.Value)
	}
	named := func(refusals []string) string {
		var best string
		bestOff := -1
		for _, r := range refusals {
			if !strings.Contains(r, ": alias in WHERE ") && !strings.Contains(r, ": alias of the select list in a subquery; ") {
				continue
			}
			_, rest, ok := strings.Cut(r, "(at offset ")
			if !ok {
				continue
			}
			off, err := strconv.Atoi(strings.TrimSuffix(rest, ")"))
			if err != nil {
				continue
			}
			if bestOff < 0 || off < bestOff {
				best, bestOff = r, off
			}
		}
		return best
	}
	listed := func() []string { return stmttest.SelectListRefusals(name, columns, s, bound, lookup) }
	scoped := strings.HasPrefix(want, "1/1: misuse of aggregate function ") || strings.HasPrefix(want, "1/1: misuse of aliased aggregate ")
	if (aggMisuse || scoped || wideErr) && table.Raw != "" {
		// SQLite takes the aggregate for one of the statement, which then misuses another.
		if refusals := stmttest.OuterAggregateRefusals(s, columns, lookup); len(refusals) > 0 {
			if r := named(listed()); r != "" && !slices.Contains(refusals, r) {
				refusals = append(refusals, r)
			}
			return want, refusals
		}
	}
	if tooBigName || aggMisuse {
		if best := named(slices.Concat(stmttest.ArithmeticRefusals(name, columns, s, bound, p.tx != nil && p.tx.readOnly, lookup, p.uniqueOn(o)), listed())); best != "" {
			if aggMisuse {
				if rule := stmttest.CompetingWriteRefusal(s, lookup); rule != "" {
					return want, []string{rule}
				}
			}
			return want, []string{best}
		}
	}
	if aggMisuse || scoped && p.lateral(s, o) || !isSelect && wideErr {
		if rule := stmttest.CompetingSubqueryRefusal(s, lookup); rule != "" {
			return want, []string{rule}
		}
	}
	if !isSelect && wideErr {
		if rule := p.subqueryRefusal(src, s, bound, o); rule != "" {
			return want, []string{rule}
		}
	}
	return want, nil
}

// listedRefusals of the statement s of src, which SQLite prepares, with the bound arguments on o: the
// refusals of [pair.arithmeticRefusals], [stmttest.SelectListRefusals], and [stmttest.TwiceRule].
func (p *pair) listedRefusals(src string, s stmt.Statement, bound []any, o runner) []string {
	p.tb.Helper()
	table, _ := tableWhere(s)
	name, columns := p.columnsIn(o, table.Value)
	refusals := slices.Concat(p.arithmeticRefusals(src, s, bound, o),
		stmttest.SelectListRefusals(name, columns, s, bound, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }))
	if q, ok := s.(*stmt.Select); ok && q.HasTable() && q.Joins == nil {
		if rule := stmttest.TwiceRule(columns, q); rule != "" {
			refusals = append(refusals, rule)
		}
	}
	return refusals
}

// listedAggregateSubquery evaluates the aggregate scalar subquery q with bound arguments on o by
// s4ql's exact two-phase aggregate order (forward over its chosen access): constant WHERE
// expressions, per-row WHERE and distinct aggregate arguments, outer expressions over finalized
// aggregate results, and finally the single scalar value. It also returns the failure phase ("arg",
// "final", "outer", or "") and whether zero inner rows passed.
func (p *pair) listedAggregateSubquery(src string, s stmt.Statement, j int, q stmt.Select, bound []any, o runner) (stmt.Term, *stmttest.Failure, string, bool) {
	if len(q.GroupBy) > 0 {
		return p.groupedScalar(src, s, j, q, bound, o)
	}
	tb := p.tb
	tb.Helper()
	walk := p.walkQuery(o)
	f, err := stmttest.ConstantFailure(&q, bound, defaultLengthLimit, walk)
	is.NotError(tb, err)
	if f != nil {
		return stmt.Term{}, f, "", false
	}
	columns, indexes := p.tableOf(q.Table.Value, o)
	a, chosen := p.listedAccess(&stmt.Select{Table: q.Table, Where: q.Where}, bound, o)
	is.True(tb, chosen, q.Table.Value)
	rangeText, rangeArgs, read, ok := stmttest.AccessText(columns, indexes, a, false)
	is.True(tb, ok)
	rw := stmttest.NewRowWalk(defaultLengthLimit)
	where, whereArgs := rw.Where(q.Where, bound)
	from := " from " + stmttest.Quote(q.Table.Value)
	passing, passingArgs := " where ("+where+") = 0", whereArgs
	if rangeText != "" {
		passing, passingArgs = rangeText+" and ("+where+") = 0", slices.Concat(rangeArgs, whereArgs)
	}
	argCodes, argArgs := rw.Values(stmttest.AggregateTerms(q.Results), bound)
	walked, err := walk("select "+where+", case when ("+where+") = 0 then "+argCodes+" end"+from+rangeText+read,
		slices.Concat(whereArgs, whereArgs, argArgs, rangeArgs))
	is.NotError(tb, err)
	var matched int64
	for _, row := range walked {
		w, ac, _ := strings.Cut(row, ",")
		if w != "null" && w != "0" {
			code, err := strconv.Atoi(w)
			is.NotError(tb, err)
			fail := rw.Failure(code)
			return stmt.Term{}, &fail, "", false
		}
		if w == "0" {
			matched++
			if ac != "null" && ac != "0" {
				code, err := strconv.Atoi(ac)
				is.NotError(tb, err)
				fail := rw.Failure(code)
				return stmt.Term{}, &fail, "arg", false
			}
		}
	}
	input := stmttest.AggregateInput(from, passing, read)
	fail, err := stmttest.AggregateFailure(q.Results, bound, input, passingArgs, walk)
	is.NotError(tb, err)
	if fail != nil {
		return stmt.Term{}, fail, "final", matched == 0
	}
	outerCodes, outerArgs := rw.AggregateValues([]stmt.Expression{q.Results[0].Value.Expression}, bound)
	if outerCodes != "null" {
		outer, err := walk("select "+outerCodes+", count(*)"+input, slices.Concat(outerArgs, passingArgs))
		is.NotError(tb, err)
		if len(outer) == 1 {
			codeText, _, _ := strings.Cut(outer[0], ",")
			if codeText != "null" && codeText != "0" {
				code, err := strconv.Atoi(codeText)
				is.NotError(tb, err)
				fail := rw.Failure(code)
				return stmt.Term{}, &fail, "outer", matched == 0
			}
		}
	}
	resText, resArgs := stmttest.TermText(q.Results[0].Value, nil, bound)
	var v any
	is.NotError(tb, o.QueryRowContext(tb.Context(), "select "+resText+input, slices.Concat(resArgs, passingArgs)...).Scan(&v))
	return stmttest.LiteralTerm(v), nil, "", matched == 0
}

// rawRows runs src with args on o and returns each row's raw Go values (int64, float64, string,
// []byte, or nil), cloning byte slices so no buffer is shared across rows.
func rawRows(tb testing.TB, o runner, src string, args ...any) [][]any {
	tb.Helper()
	rows, err := o.QueryContext(tb.Context(), src, args...)
	is.NotError(tb, err, src)
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	is.NotError(tb, err, src)
	var out [][]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		is.NotError(tb, rows.Scan(ptrs...), src)
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = slices.Clone(b)
			}
		}
		out = append(out, vals)
	}
	is.NotError(tb, rows.Err(), src)
	return out
}

func isExecCall(c call) bool {
	return c == callExec || c == callExecArgument || c == callPrepareExec || c == callPrepareExecRuns || c == callStmtExec
}

// listedExists walks the EXISTS subquery q with bound arguments on o, returning whether a row passes
// and any first evaluation failure.
func (p *pair) listedExists(q stmt.Select, bound []any, o runner) (bool, *stmttest.Failure) {
	p.tb.Helper()
	access := stmttest.WriteAccess{Access: stmttest.Access{Full: true}}
	access.Columns, access.Indexes = p.tableOf(q.Table.Value, o)
	if a, ok := p.listedAccess(&stmt.Select{Table: q.Table, Where: q.Where}, bound, o); ok {
		access.Access = a
		access.Range, _ = stmttest.AccessRange(access.Columns, access.Indexes, a)
	}
	found, f, err := stmttest.ExistsWalk(&access, &stmt.Select{Table: q.Table, Where: q.Where, Limit: q.Limit}, bound, defaultLengthLimit, p.walkQuery(o))
	is.NotError(p.tb, err)
	return found, f
}

// listedPrimaryKey of the table of s on o, or the zero Name where s has no table or primary key.
func (p *pair) listedPrimaryKey(s stmt.Statement, o runner) stmt.Name {
	if table, _ := tableWhere(s); table.Raw != "" {
		_, columns := p.columnsIn(o, table.Value)
		if k := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.PrimaryKey }); k >= 0 {
			return stmt.Name{Raw: stmttest.Quote(columns[k].Name), Value: columns[k].Name}
		}
	}
	return stmt.Name{}
}

// listedWriteWalk runs [stmttest.FirstFailure] on the flattened write flat of s with terms, key,
// and bound arguments on o.
func (p *pair) listedWriteWalk(s, flat stmt.Statement, terms []stmt.Term, key stmt.Name, bound []any, o runner) (stmttest.WriteWalk, error) {
	p.tb.Helper()
	var access *stmttest.WriteAccess
	// The select of the WHERE of s, whose parameters are numbered with those of its subqueries, which
	// flat leaves out, with their values in their places.
	if sel, selArgs := stmttest.SelectOf(s, bound); sel != nil {
		if a, ok := p.listedAccess(stmttest.Flatten(sel, terms, key).(*stmt.Select), selArgs, o); ok {
			columns, indexes := p.tableOf(sel.Table.Value, o)
			guard, _ := stmttest.AccessRange(columns, indexes, a)
			access = &stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: a, Range: guard, TwoPass: true}
		}
	}
	return stmttest.FirstFailure(access, flat, bound, defaultLengthLimit, p.walkQuery(o))
}

// listedOpenWrite checks the rules of [pair.listedRun], [pair.listedOutcome], and [pair.listedWrite]
// for a write with subqueries and RETURNING whose [callQueryOpen] returned a first row r, before SQLite
// runs it. It gives the checked terms for replay or what is wrong.
func (p *pair) listedOpenWrite(src string, s stmt.Statement, args []any, r outcome, o runner) ([]stmt.Term, string) {
	tb := p.tb
	tb.Helper()
	bound := boundArgs(args)
	if want, refusals := p.listedPrepare(src, s, bound, o); want != "" {
		if len(refusals) > 0 {
			return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it with one of %q", src, args, r, refusals)
		}
		return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the pinned build of SQLite gives %q when it prepares the text", src, args, r, want)
	}
	if refusals := p.listedRefusals(src, s, bound, o); len(refusals) > 0 {
		return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it with one of %q", src, args, r, refusals)
	}
	if p.tx != nil && p.tx.readOnly {
		return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v in a read-only transaction", src, args, r)
	}
	f, err := stmttest.ConstantFailure(s, bound, defaultLengthLimit, p.walkQuery(o))
	is.NotError(tb, err)
	if f != nil {
		return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and by the rules of order an expression without a column fails first, %v", src, args, r, f)
	}
	subs := subqueriesIn(s)
	terms := make([]stmt.Term, len(subs))
	for j, q := range subs {
		if !hasExistsAt(s, j) {
			if q.HasAggregate() || len(q.GroupBy) > 0 {
				term, f, _, _ := p.listedAggregateSubquery(src, s, j, q, bound, o)
				if f != nil {
					return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and by the rules of order subquery %v fails first, %v", src, args, r, j+1, f)
				}
				terms[j] = term
				continue
			}
			term, many, known := p.scalarOf(q, bound, o)
			if !known {
				return nil, fmt.Sprintf("%q with the arguments %#v: SQLite does not give the rows of subquery %v alone", src, args, j+1)
			}
			if many {
				return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and by the rules subquery %v fails first, as it finds two rows", src, args, r, j+1)
			}
			terms[j] = term
			continue
		}
		found, f := p.listedExists(q, bound, o)
		if f != nil {
			return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and by the rules of order subquery %v fails first, %v", src, args, r, j+1, f)
		}
		terms[j] = stmt.Term{Value: stmt.Integer(map[bool]int64{false: 0, true: 1}[found])}
	}
	key := p.listedPrimaryKey(s, o)
	flat := stmttest.Flatten(s, terms, key)
	walked, err := p.listedWriteWalk(s, flat, terms, key, bound, o)
	if errors.Is(err, stmttest.ErrNoAccess) {
		return nil, fmt.Sprintf("%q with the arguments %#v: the rules choose no access for its WHERE", src, args)
	}
	is.NotError(tb, err)
	if walked.First != nil {
		return nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and by the rules of order %v was due", src, args, r, walked.First)
	}
	return terms, ""
}

// listedOutcome judges the outcome r of a run of the call c of the text src, the statement s, with
// the arguments args as SQLite binds them, and as the call gave them, raw, which s4ql's rules refuse
// nothing of, on o, by s4ql's rules of order:
//
//   - The expressions without a column of the WHERE are computed first, once, as
//     [stmttest.ConstantFailure] says.
//   - A select of LIMIT 0 computes no subquery and gives no row.
//   - Every other statement computes each subquery once, in the order of the text, before any row:
//     an EXISTS as [stmttest.ExistsWalk] says, forward, by the access that the rules choose for its
//     select, as [pair.listedAccess] gives it, and a scalar subquery as SQLite finds its rows, as
//     [pair.subqueryRows] gives them, which fails where it finds two.
//   - Then the rows of the statement with the values of its subqueries in their places, as
//     [stmttest.Flatten] gives it: those of a select as [pair.listedSelect] says, and those of an
//     update or a delete as [pair.listedWrite] says.
//
// It gives what is wrong, or "".
func (p *pair) listedOutcome(src string, c call, s stmt.Statement, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	origSel, origIsSelect := s.(*stmt.Select)
	agg := origIsSelect && origSel.HasAggregate()
	walk := p.walkQuery(o)
	f, err := stmttest.ConstantFailure(s, args, defaultLengthLimit, walk)
	is.NotError(tb, err)
	if f != nil {
		if !gaveFailure(r, before, *f) {
			return fmt.Sprintf("by the rules of order an expression without a column fails first, %v", f)
		}
		p.y.reached("listed: an expression without a column failed first")
		if agg && f.Kind != expr.ErrTooLong {
			p.y.reached("count(*): evaluation error")
		}
		return ""
	}
	if sel, ok := s.(*stmt.Select); ok && sel.Limited() && stmttest.BoundValue(sel.Limit, args) == int64(0) {
		empty := r.failed == "" && len(r.rows) == 0
		if c == callQueryRow {
			empty = r.failed == "scan" && r.err == "no rows"
		}
		if !empty {
			return "a select of LIMIT 0 computes nothing and gives no row"
		}
		if r.affected != "" {
			if why := p.execChanges(r, o); why != "" {
				return why
			}
		}
		if why := p.listedColumns(src, c, args, raw, r, o); why != "" {
			return why
		}
		if _, at := stages(c); at == "rows" {
			is.NotError(tb, stmttest.GroupLimitZero(sel, args, walk, p.y.reached))
		}
		p.y.reached("listed: a select of LIMIT 0")
		return ""
	}
	_, where := tableWhere(s)
	terms := make([]stmt.Term, len(subqueriesIn(s)))
	aggSubEmpty := false
	for j, q := range subqueriesIn(s) {
		if !hasExistsAt(s, j) {
			if q.HasAggregate() || len(q.GroupBy) > 0 {
				term, f, failurePhase, empty := p.listedAggregateSubquery(src, s, j, q, args, o)
				if empty {
					aggSubEmpty = true
				}
				if f != nil {
					if !gaveFailure(r, before, *f) {
						return fmt.Sprintf("by the rules of order subquery %v fails first, %v", j+1, f)
					}
					if f.Kind == stmttest.ErrSubqueryRows {
						stmttest.GroupScalarKinds(s, true, p.groupWrote(o), p.y.reached)
					}
					if !origIsSelect && f.Op == stmt.ExprAggregate && f.Kind == expr.ErrOverflow {
						// The failed write sets changes() to zero. Replaying the
						// original SQL might skip or reorder the aggregate.
						table, _ := tableWhere(s)
						_, err := o.ExecContext(tb.Context(), "delete from "+stmttest.Quote(table.Value)+" where 0")
						is.NotError(tb, err)
					}
					p.y.reached("listed: a scalar subquery failed before any row")
					if _, ok := stmttest.EvaluationOf(r.err); ok {
						if agg {
							p.y.reached("count(*): evaluation error")
						}
						switch failurePhase {
						case "arg":
							p.y.reached("aggregates: evaluation error in argument")
						case "outer":
							p.y.reached("aggregates: evaluation error over results")
						}
					}
					return ""
				}
				terms[j] = term
				continue
			}
			// An evaluation error of the WHERE of a scalar subquery, whose rows SQLite gives without it, is
			// not walked: it must be one that SQLite's own result of its operator justifies.
			if e, ok := stmttest.EvaluationOf(r.err); ok && r.failed == before && e.Kind != stmttest.ErrSubqueryRows && e.Span.Start >= q.Span.Start && e.Span.Start < q.Span.End {
				if why := p.justify(src, s, raw, r.err, o); why != "" {
					return fmt.Sprintf("subquery %v fails, and the error %v", j+1, why)
				}
				p.y.reached("listed: loose, a scalar subquery failed by its own WHERE")
				if agg {
					p.y.reached("count(*): evaluation error")
				}
				return ""
			}
			term, many, known := p.scalarOf(q, args, o)
			if !known {
				return fmt.Sprintf("SQLite does not give the rows of subquery %v alone", j+1)
			}
			if many {
				at := where[slices.IndexFunc(where, func(c stmt.Condition) bool { return c.Value.Subquery == j+1 })].Value.Span.Start
				if !gaveFailure(r, before, stmttest.Failure{Kind: stmttest.ErrSubqueryRows, Offset: at}) {
					return fmt.Sprintf("by the rules subquery %v fails first, as it finds two rows", j+1)
				}
				p.y.reached("listed: a scalar subquery failed before any row")
				if agg {
					p.y.reached("count(*): evaluation error")
				}
				return ""
			}
			terms[j] = term
			continue
		}
		found, f := p.listedExists(q, args, o)
		if f != nil {
			if !gaveFailure(r, before, *f) {
				return fmt.Sprintf("by the rules of order subquery %v fails first, %v", j+1, f)
			}
			p.y.reached("listed: EXISTS failed before any row")
			if agg && f.Kind != expr.ErrTooLong {
				p.y.reached("count(*): evaluation error")
			}
			return ""
		}
		terms[j] = stmt.Term{Value: stmt.Integer(map[bool]int64{false: 0, true: 1}[found])}
		p.y.reached(fmt.Sprint("listed: EXISTS gave ", map[bool]int{false: 0, true: 1}[found]))
	}
	key := p.listedPrimaryKey(s, o)
	flat := stmttest.Flatten(s, terms, key)
	if sel, ok := flat.(*stmt.Select); ok {
		return p.listedSelect(src, c, s, sel, args, raw, r, o, len(where) > 0, aggSubEmpty)
	}
	return p.listedWrite(src, c, s, flat, terms, key, args, raw, r, o, aggSubEmpty)
}

// hasExistsAt reports whether the subquery of the index j of s is of EXISTS.
func hasExistsAt(s stmt.Statement, j int) bool {
	if sel, ok := s.(*stmt.Select); ok && slices.ContainsFunc(sel.Results, func(r stmt.ResultColumn) bool {
		return r.Value.Expression.Kind == stmt.ExprExists && r.Value.Expression.Subquery == j+1
	}) {
		return true
	}
	_, where := tableWhere(s)
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.Operator == stmt.OpExists && c.Value.Subquery == j+1 })
}

// gaveFailure reports whether the run r failed at the step stage with the failure f, as the rules of
// order find it: SQLite's own error where it has one, as [stmttest.Failure.Own] says, and otherwise
// s4ql's evaluation error of the kind of f at its offset, at its operator or its function, but for a
// subquery that found two rows.
func gaveFailure(r outcome, stage string, f stmttest.Failure) bool {
	if r.failed != stage || f.Kind == stmttest.ErrSubqueryRows && (len(r.before) != 0 || len(r.rows) != 0) {
		return false
	}
	if f.Op == stmt.ExprAggregate {
		return len(r.before) == 0 && r.err == f.String()
	}
	if own := f.Own(); own != "" {
		return r.err == own
	}
	e, ok := stmttest.EvaluationOf(r.err)
	return ok && e.Kind == f.Kind && e.Span.Start == f.Offset && (f.Kind == stmttest.ErrSubqueryRows || e.Op.String() == f.Op.String() && e.Function == f.Function)
}

// scalarOf the scalar subquery q, with the arguments args of its statement as SQLite binds them, on
// o: the value that SQLite finds for it, NULL where it finds no row, as a literal, whether it finds
// two rows or more, after its LIMIT, and whether its rows are known, as [pair.subqueryRows] says.
func (p *pair) scalarOf(q stmt.Select, args []any, o runner) (stmt.Term, bool, bool) {
	tb := p.tb
	tb.Helper()
	rows, known := p.subqueryRows(q, args, o)
	switch {
	case !known:
		return stmt.Term{}, false, false
	case len(rows) > 1:
		return stmt.Term{}, true, true
	case len(rows) == 0:
		return stmt.Term{Value: stmt.Null{}}, false, true
	}
	text, bound := stmttest.SelectText(&stmt.Select{Distinct: q.Distinct, Table: q.Table, Columns: q.Columns, Where: q.Where}, args, orderByClause(q.OrderBy))
	var v any
	is.NotError(tb, o.QueryRowContext(tb.Context(), text, bound...).Scan(&v))
	return stmttest.LiteralTerm(v), false, true
}

// listedAccess of the select s, with the arguments args as SQLite binds them, on o: the access that
// [stmttest.ChosenAccess] chooses for its table, its indexes, its ORDER BY as [stmttest.AccessOrder]
// resolves its aliases, and those of its conditions that may serve an access, each with a literal
// value, an expression without a column with the value that SQLite gives it, since by the rules of
// order such an expression is computed once, before any row; or false where the rules choose none.
func (p *pair) listedAccess(s *stmt.Select, args []any, o runner) (stmttest.Access, bool) {
	tb := p.tb
	tb.Helper()
	chosen := &stmt.Select{Table: s.Table, OrderBy: s.OrderBy}
	if s.Results != nil {
		chosen.OrderBy = stmttest.AccessOrder(s)
	}
	if s.Limited() {
		chosen.Limit = stmttest.LiteralTerm(stmttest.BoundValue(s.Limit, args))
	}
	// literal of the term, or false where SQLite fails to compute it.
	literal := func(term stmt.Term) (stmt.Term, bool) {
		if !term.Expression.Present() {
			return stmttest.LiteralTerm(stmttest.BoundValue(term, args)), true
		}
		text, bound := stmttest.ExpressionText(term.Expression, args)
		var v any
		if err := o.QueryRowContext(tb.Context(), "select "+text, bound...).Scan(&v); err != nil {
			return stmt.Term{}, false
		}
		return stmttest.LiteralTerm(v), true
	}
	for _, c := range s.Where {
		perRow := func(e stmt.Term) bool { return e.Expression.PerRow() }
		if c.Expression.Present() || perRow(c.Value) || c.List != nil && (c.Operator != stmt.OpIn || slices.ContainsFunc(c.List, perRow)) {
			continue
		}
		switch {
		case c.List != nil:
			var list []stmt.Term
			for _, e := range c.List {
				v, ok := literal(e)
				if !ok {
					return stmttest.Access{}, false
				}
				list = append(list, v)
			}
			c.List = list
		case c.Value.Expression.Present():
			v, ok := literal(c.Value)
			if !ok {
				return stmttest.Access{}, false
			}
			c.Value = v
		case c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull:
			c.Value = stmttest.LiteralTerm(stmttest.BoundValue(c.Value, args))
		}
		chosen.Where = append(chosen.Where, c)
	}
	columns, indexes := p.tableOf(s.Table.Value, o)
	return stmttest.ChosenAccess(columns, indexes, chosen, nil)
}

// tableOf the name on o: the columns of the table, in its order, and its indexes, in the order in
// which they were created, each with the directions of its columns; or nil for a table that o does
// not have.
func (p *pair) tableOf(name string, o runner) ([]stmttest.TableColumn, []stmttest.TableIndex) {
	tb := p.tb
	tb.Helper()
	table, columns := p.columnsIn(o, name)
	if table == stmttest.SchemaTable {
		return columns, stmttest.SchemaIndexes()
	}
	rows, err := o.QueryContext(tb.Context(), `select m.name, x.cid, x."desc", (select l."unique" from pragma_index_list(?1) l where l.name = m.name) from sqlite_schema m, pragma_index_xinfo(m.name) x
		where m.type = 'index' and m.tbl_name = ?1 and x.key and m.name in (select name from pragma_index_list(?1) where origin <> 'pk') order by m.rowid, x.seqno`, table)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	var indexes []stmttest.TableIndex
	for rows.Next() {
		var index string
		var unique bool
		var c stmttest.IndexKeyColumn
		is.NotError(tb, rows.Scan(&index, &c.Position, &c.Descending, &unique))
		if len(indexes) == 0 || indexes[len(indexes)-1].Name != index {
			indexes = append(indexes, stmttest.TableIndex{Name: index, Unique: unique})
		}
		indexes[len(indexes)-1].Columns = append(indexes[len(indexes)-1].Columns, c)
	}
	is.NotError(tb, rows.Err())
	return columns, indexes
}

// walkQuery gives the query of the walks of [stmttest]: a select on o, whose rows it gives each as
// its values joined by a comma, an integer as its digits, NULL as null, a real as "real" and its
// digits, a text in quotes, and a blob in hex, or SQLite's error.
func (p *pair) walkQuery(o runner) func(src string, args []any) ([]string, error) {
	return func(src string, args []any) ([]string, error) {
		tb := p.tb
		rows, err := o.QueryContext(tb.Context(), src, args...)
		if err != nil {
			return nil, errors.New(mattnText(tb, err))
		}
		defer func() { is.NotError(tb, rows.Close()) }()
		names, err := rows.Columns()
		is.NotError(tb, err)
		var out []string
		for rows.Next() {
			values := make([]any, len(names))
			dest := make([]any, len(names))
			for i := range values {
				dest[i] = &values[i]
			}
			is.NotError(tb, rows.Scan(dest...))
			texts := make([]string, len(values))
			for i, v := range values {
				switch v := v.(type) {
				case nil:
					texts[i] = "null"
				case int64:
					texts[i] = fmt.Sprint(v)
				case float64:
					texts[i] = "real " + strconv.FormatFloat(v, 'g', -1, 64)
				case []byte:
					texts[i] = fmt.Sprintf("x'%X'", v)
				default:
					texts[i] = strconv.Quote(fmt.Sprint(v))
				}
			}
			out = append(out, strings.Join(texts, ","))
		}
		if err := rows.Err(); err != nil {
			return nil, errors.New(mattnText(tb, err))
		}
		return out, nil
	}
}

// pinnedPrepare of the first statement of src in the pinned build of SQLite, which s4ql runs, on an
// empty database with the schema of o: its error, as [mattnText] writes one, or "" where it prepares
// the statement, and then the number of its parameters. mattn's build reads a name in double quotes
// that is no column as a string, where the pinned build gives `no such column`.
func (p *pair) pinnedPrepare(src string, o runner) (string, int) {
	tb := p.tb
	tb.Helper()
	conn, err := sqlite.Open(":memory:")
	is.NotError(tb, err)
	defer func() { is.NotError(tb, conn.Close()) }()
	rows, err := o.QueryContext(tb.Context(), "select sql from sqlite_schema where sql is not null order by rowid")
	is.NotError(tb, err)
	var schema []string
	for rows.Next() {
		var text string
		is.NotError(tb, rows.Scan(&text))
		schema = append(schema, text)
	}
	is.NotError(tb, rows.Err())
	is.NotError(tb, rows.Close())
	for _, text := range schema {
		s, _, err := conn.PrepareFirst(text)
		is.NotError(tb, err)
		_, err = s.Step()
		is.NotError(tb, err)
		is.NotError(tb, s.Finalize())
	}
	s, _, err := conn.PrepareFirst(firstStatement(src))
	if e, ok := errors.AsType[*sqlite.Error](err); ok {
		return fmt.Sprint(int(e.Code)&0xff, "/", int(e.Code), ": ", e.Message), 0
	}
	is.NotError(tb, err)
	defer func() { is.NotError(tb, s.Finalize()) }()
	// SQLite refuses to bind a parameter past the last with SQLITE_RANGE, 25.
	for i := 1; ; i++ {
		err := s.BindNull(i)
		if err == nil {
			continue
		}
		if e, ok := errors.AsType[*sqlite.Error](err); !ok || int(e.Code)&0xff != 25 {
			tb.Fatalf("%q: SQLite gives %v when it binds parameter %v", src, err, i)
		}
		return "", i - 1
	}
}

// sqliteParameters of the first statement of src, as the pinned build of SQLite counts them on the
// schema of o, and whether it prepares the statement, as [pair.pinnedPrepare] says.
func (p *pair) sqliteParameters(src string, o runner) (int, bool) {
	text, n := p.pinnedPrepare(src, o)
	return n, text == ""
}

// listedColumns judges the names and the database types of the columns of the run r of a query of
// the call c of src, with the arguments args, raw as the call gave them, that succeeded: SQLite's.
func (p *pair) listedColumns(src string, c call, args, raw []any, r outcome, o runner) string {
	if c == callQueryRow || r.failed != "" || r.columns == "" && r.types == "" && r.affected != "" {
		return ""
	}
	// Read metadata without stepping through an unordered aggregate.
	first := firstStatement(src)
	if s, err := stmt.Check(src); err == nil {
		if sel, ok := s.(*stmt.Select); ok && (sel.HasAggregate() || len(sel.GroupBy) > 0 || hasAggregateSubquery(s) || modelled(s)) {
			switch {
			case !sel.Limited():
				first = strings.TrimSuffix(first, ";") + "\nlimit 0"
			case sel.Limit.Parameter != 0:
				raw = slices.Clone(raw)
				raw[sel.Limit.Parameter-1] = int64(0)
			default:
				first = first[:sel.Limit.Span.Start] + " 0 " + first[sel.Limit.Span.End:]
			}
		}
	}
	want := run(p.tb, o, callQuery, first, [][]any{raw}, mattnText)
	if want.failed != "" && p.crosses {
		// SQLite fails for a row, in an order of its own, and has the columns before it.
		rows, err := o.QueryContext(p.tb.Context(), first, raw...)
		is.NotError(p.tb, err, src)
		want = outcome{}
		want.columns, want.types = columnsOf(p.tb, rows)
		is.NotError(p.tb, rows.Close())
	}
	if want.failed != "" {
		p.tb.Fatalf("%q with %#v: SQLite gives %v", src, args, want)
	}
	if r.columns != want.columns || r.types != want.types {
		return fmt.Sprintf("the columns are %q of types %q, and SQLite's %q of types %q", r.columns, r.types, want.columns, want.types)
	}
	return ""
}

// listedSelect judges the run r, of the call c of src, of the select f, flat, without subqueries,
// with the arguments args as SQLite binds them, and raw as the call gave them, on o, by s4ql's rules
// of order, on the access that the rules choose for it, as [pair.listedAccess] gives it, read in each
// direction that s4ql may draw for it: in the one of an access that delivers the ORDER BY, and either
// otherwise.
//
//   - The access reads the rows of its range in the order of its key, or in its reverse, or, where it
//     sorts them, in the order of the ORDER BY and then of the primary key, or of its reverse. On each
//     row the WHERE is computed, as [stmttest.RowWalk.Where] says.
//   - Without an ORDER BY of an alias of an expression, each row that the WHERE holds for is given as
//     it is read, and its result columns are computed then, in the order of the text, as
//     [stmttest.RowWalk.Values] says, until the LIMIT has as many rows.
//   - With one, the key of each such expression is computed for every row that the WHERE holds for,
//     in the order of the ORDER BY, before any row is given; the rows are sorted by the ORDER BY, and
//     then by the primary key, or its reverse, and the other result columns are computed as each row
//     is given, until the LIMIT has as many rows.
//
// The rows that come before a failure, or all of them, must be SQLite's, in that order, each with
// its values of their Go types, and the failure the first that the walk finds, as
// [pair.listedGiven] says. A select without FROM gives its one row so.
func (p *pair) listedSelect(src string, c call, orig stmt.Statement, f *stmt.Select, args, raw []any, r outcome, o runner, hasWhere, aggSubEmpty bool) string {
	if f.HasTable() {
		columns, _ := p.tableOf(f.Table.Value, o)
		if p.join.Names && p.join.Src == src && r.failed == "" {
			for _, kind := range stmttest.NameKinds(src, f, columns) {
				p.y.reached("names: " + kind)
			}
		}
		f = stmttest.Named(f, columns)
	}
	if len(f.GroupBy) > 0 {
		return p.grouped(src, c, f, args, raw, r, o)
	}
	tb := p.tb
	tb.Helper()
	limit := int64(-1)
	if f.Limited() {
		limit = stmttest.BoundValue(f.Limit, args).(int64)
	}
	rw := stmttest.NewRowWalk(defaultLengthLimit)
	walk := p.walkQuery(o)
	// keyed are the items of the select list that the ORDER BY sorts by through their alias, and keys
	// their expressions, in the order of the ORDER BY.
	keyed := map[int]bool{}
	var keys []stmt.Expression
	for _, ob := range f.OrderBy {
		if ob.Result > 0 && f.Results[ob.Result-1].Value.Expression.Present() {
			keyed[ob.Result-1] = true
			keys = append(keys, f.Results[ob.Result-1].Value.Expression)
		}
	}
	var listed []stmt.Expression
	var texts []string
	var textArgs []any
	for k, rc := range f.Results {
		switch {
		case rc.Star:
			texts = append(texts, "*")
		case rc.Column.Raw != "":
			texts = append(texts, stmttest.Quote(rc.Column.Value))
		default:
			text, bound := stmttest.TermText(rc.Value, nil, args)
			texts, textArgs = append(texts, text), append(textArgs, bound...)
			if !keyed[k] {
				listed = append(listed, rc.Value.Expression)
			}
		}
	}
	if f.Results == nil {
		texts = []string{"*"}
		if f.Columns != nil {
			texts = nil
			for _, n := range f.Columns {
				texts = append(texts, stmttest.Quote(n.Value))
			}
		}
	}
	results, resultArgs := rw.Values(listed, args)
	wantLimit := listedWantLimit(c, limit)
	if !f.HasTable() {
		codes, err := walk("select "+results, resultArgs)
		is.NotError(tb, err)
		var want outcome
		if listedNeed(codes, wantLimit) > 0 {
			want = run(tb, o, callQuery, "select "+strings.Join(texts, ", "), [][]any{textArgs}, mattnText)
		}
		kind, why := p.listedGiven(src, c, args, raw, r, rw, codes, want, limit, o)
		if why == "" {
			p.y.reached("listed: a select without FROM")
			if kind != "listed: rows" {
				p.y.reached(kind)
			}
		}
		return why
	}
	columns, indexes := p.tableOf(f.Table.Value, o)
	a, ok := p.listedAccess(f, args, o)
	if !ok {
		return "the rules choose no access for it"
	}
	directions := []bool{false, true}
	if f.HasAggregate() {
		directions = []bool{false}
	} else if a.Delivered || a.Get || a.None {
		directions = []bool{a.Backward}
	}
	var primary []string
	for _, name := range stmttest.KeyNames(columns) {
		primary = append(primary, stmttest.Quote(name))
	}
	where, whereArgs := rw.Where(f.Where, args)
	from := " from " + stmttest.Quote(f.Table.Value)
	var whys []string
	for _, backward := range directions {
		rangeText, rangeArgs, read, ok := stmttest.AccessText(columns, indexes, a, backward)
		if !ok {
			tb.Fatalf("%q: the access %v of the rules", src, a)
		}
		tie := slices.Clone(primary)
		if backward {
			for i := range tie {
				tie[i] += " desc"
			}
		}
		if keys == nil && a.Sorted {
			var by []string
			for _, ob := range f.OrderBy {
				name := stmttest.OrderedName(f, ob)
				if name.Raw == "" {
					continue
				}
				term := stmttest.Quote(name.Value)
				if ob.Descending {
					term += " desc"
				}
				by = append(by, term)
			}
			read = " order by " + strings.Join(append(by, tie...), ", ")
		}
		passing, passingArgs := " where ("+where+") = 0", whereArgs
		if rangeText != "" {
			passing, passingArgs = rangeText+" and ("+where+") = 0", slices.Concat(rangeArgs, whereArgs)
		}
		var kind, why string
		if f.HasAggregate() {
			argCodes, argArgs := rw.Values(stmttest.AggregateTerms(f.Results), args)
			walked, err := walk("select "+where+", case when ("+where+") = 0 then "+argCodes+" end"+from+rangeText+read,
				slices.Concat(whereArgs, whereArgs, argArgs, rangeArgs))
			is.NotError(tb, err)
			codes := []string{"null"}
			var want outcome
			var matched int64
			failed, argFailed, outerFailed := false, false, false
			for _, row := range walked {
				w, ac, _ := strings.Cut(row, ",")
				if w == "0" {
					matched++
					if ac != "null" && ac != "0" {
						codes, failed, argFailed = []string{ac}, true, true
						break
					}
				} else if w != "null" {
					codes, failed = []string{w}, true
					break
				}
			}
			input := stmttest.AggregateInput(from, passing, read)
			if !failed {
				fail, err := stmttest.AggregateFailure(f.Results, args, input, passingArgs, walk)
				is.NotError(tb, err)
				if fail != nil {
					_, at := stages(c)
					if !gaveFailure(r, at, *fail) || len(r.before) > 0 {
						return fmt.Sprintf("aggregate finalization requires %v", fail)
					}
					if !isExecCall(c) {
						p.y.reached(stmttest.AggregateFailureKind(*fail))
					}
					return ""
				}
			}
			if !failed {
				outerCodes, outerArgs := rw.AggregateValues(listed, args)
				if outerCodes != "null" {
					outer, err := walk("select "+outerCodes+", count(*)"+input, slices.Concat(outerArgs, passingArgs))
					is.NotError(tb, err)
					if len(outer) == 1 {
						codeText, _, _ := strings.Cut(outer[0], ",")
						if codeText != "null" && codeText != "0" {
							codes, failed, outerFailed = []string{codeText}, true, true
						}
					}
				}
			}
			if !failed {
				want = run(tb, o, callQuery, "select "+strings.Join(texts, ", ")+input, [][]any{slices.Concat(textArgs, passingArgs)}, mattnText)
			}
			kind, why = p.listedGiven(src, c, args, raw, r, rw, codes, want, -1, o)
			if why == "" {
				if failed {
					if _, ok := stmttest.EvaluationOf(r.err); ok {
						p.y.reached("count(*): evaluation error")
						if argFailed {
							p.y.reached("aggregates: evaluation error in argument")
						} else if outerFailed {
							p.y.reached("aggregates: evaluation error over results")
						}
					}
				} else {
					if isExecCall(c) {
						p.y.reached("count(*): ok through Exec")
					} else {
						var total int64
						is.NotError(tb, o.QueryRowContext(tb.Context(), "select count(*)"+from).Scan(&total))
						var perRow [][]any
						if calls := stmttest.AggregateTerms(f.Results); matched > 0 && len(calls) > 0 {
							var exprs []string
							var exprArgs []any
							for _, e := range calls {
								et, eb := stmttest.ExpressionText(e, args)
								exprs, exprArgs = append(exprs, et), append(exprArgs, eb...)
							}
							perRow = rawRows(tb, o, "select "+strings.Join(exprs, ", ")+from+passing+read, slices.Concat(exprArgs, passingArgs)...)
						}
						_, inTxNow := o.(inTx)
						numeric, err := stmttest.NumericKinds(f.Results, perRow, a, p.tx != nil && (inTxNow || p.pinned) && !p.tx.readOnly && p.tx.written, walk)
						is.NotError(tb, err)
						for _, k := range numeric {
							p.y.reached(k)
						}
						for _, k := range stmttest.AggregateKinds(f.Results, matched, total, hasWhere, perRow) {
							p.y.reached(k)
						}
						p.y.reached("count(*): by " + stmttest.AggregateAccessKind(a))
						if c == callQueryRow {
							p.y.reached("count(*): ok through QueryRow")
						} else {
							p.y.reached("count(*): ok through Query")
						}
						if len(f.Results) > 1 {
							p.y.reached("count(*): ok with multiple count(*) columns")
						}
						if slices.ContainsFunc(f.Results, func(rc stmt.ResultColumn) bool { return rc.Alias.Raw != "" }) {
							p.y.reached("count(*): ok with alias")
						}
						if slices.ContainsFunc(f.Results, func(rc stmt.ResultColumn) bool { return rc.Alias.Raw == "" }) {
							p.y.reached("count(*): ok without alias")
						}
						_, inTransaction := o.(inTx)
						if p.tx != nil && (inTransaction || p.pinned) {
							switch {
							case p.tx.readOnly:
								p.y.reached("count(*): ok in a read-only transaction")
							case p.tx.written:
								p.y.reached("count(*): ok in a write transaction after its own writes")
								p.y.reached("aggregates: ok in a write transaction after its own writes")
							default:
								p.y.reached("count(*): ok in a write transaction before writes")
							}
						}
						p.reachAggregateSubquery(orig, a, columns, indexes, aggSubEmpty, o)
					}
				}
			}
		} else if keys == nil {
			// The WHERE and then the select list of each row, in the order of the access, as it is given.
			walked, err := walk("select "+where+", "+results+from+rangeText+read, slices.Concat(whereArgs, resultArgs, rangeArgs))
			is.NotError(tb, err)
			var codes []string
			for _, row := range walked {
				w, rest, _ := strings.Cut(row, ",")
				if w == "null" {
					continue
				}
				if w != "0" {
					codes = append(codes, w)
					break
				}
				codes = append(codes, rest)
			}
			var want outcome
			if need := listedNeed(codes, wantLimit); need > 0 {
				want = run(tb, o, callQuery, "select "+strings.Join(texts, ", ")+from+passing+read+" limit "+fmt.Sprint(need), [][]any{slices.Concat(textArgs, passingArgs)}, mattnText)
			}
			kind, why = p.listedGiven(src, c, args, raw, r, rw, codes, want, limit, o)
			if why == "" && r.failed == "" && !isExecCall(c) {
				p.reachAggregateSubquery(orig, a, columns, indexes, aggSubEmpty, o)
			}
		} else {
			kind, why = p.listedSorted(src, c, f, args, raw, r, rw, o, sorted{
				where: where, whereArgs: whereArgs, from: from, rangeText: rangeText, rangeArgs: rangeArgs, read: read,
				passing: passing, passingArgs: passingArgs, keys: keys, tie: tie, results: results, resultArgs: resultArgs,
				texts: texts, textArgs: textArgs, limit: limit,
			})
			if why == "" && r.failed == "" && !isExecCall(c) {
				p.reachAggregateSubquery(orig, a, columns, indexes, aggSubEmpty, o)
			}
		}
		if why == "" {
			p.y.reached(kind)
			return ""
		}
		whys = append(whys, fmt.Sprintf("read %v by %v: %v", map[bool]string{false: "forward", true: "backward"}[backward], a, why))
	}
	return strings.Join(whys, "; and ")
}

// sorted holds the texts of the queries of [pair.listedSorted], as [pair.listedSelect] builds them.
type sorted struct {
	where, from, rangeText, read, passing, results string
	whereArgs, rangeArgs, passingArgs, resultArgs  []any
	keys                                           []stmt.Expression
	tie, texts                                     []string
	textArgs                                       []any
	limit                                          int64
}

// listedSorted is [pair.listedSelect] of a select f with an ORDER BY of an alias of an expression,
// with the texts of q, whose keys are computed for every row that the WHERE holds for, in the order of
// the access, before any row is given. It gives the kind of the outcome and what is wrong, or "".
func (p *pair) listedSorted(src string, c call, f *stmt.Select, args, raw []any, r outcome, rw *stmttest.RowWalk, o runner, q sorted) (string, string) {
	tb := p.tb
	tb.Helper()
	walk := p.walkQuery(o)
	keyCodes, keyArgs := rw.Values(q.keys, args)
	walked, err := walk("select "+q.where+", case when ("+q.where+") = 0 then "+keyCodes+" end"+q.from+q.rangeText+q.read,
		slices.Concat(q.whereArgs, q.whereArgs, keyArgs, q.rangeArgs))
	is.NotError(tb, err)
	for _, row := range walked {
		w, k, _ := strings.Cut(row, ",")
		if w != "null" && w != "0" {
			kind, why := p.listedGiven(src, c, args, raw, r, rw, []string{w}, outcome{}, -1, o)
			return kind, why
		}
		if k != "null" && k != "0" {
			_, why := p.listedGiven(src, c, args, raw, r, rw, []string{k}, outcome{}, -1, o)
			return "listed: a key of the sort failed", why
		}
	}
	var by []string
	var orderArgs []any
	for _, ob := range f.OrderBy {
		var term string
		switch name := stmttest.OrderedName(f, ob); {
		case ob.Result > 0 && f.Results[ob.Result-1].Value.Expression.Present():
			text, bound := stmttest.ExpressionText(f.Results[ob.Result-1].Value.Expression, args)
			term, orderArgs = text, append(orderArgs, bound...)
		case name.Raw == "":
			continue
		default:
			term = stmttest.Quote(name.Value)
		}
		if ob.Descending {
			term += " desc"
		}
		by = append(by, term)
	}
	given := " order by " + strings.Join(append(by, q.tie...), ", ")
	codes, err := walk("select "+q.results+q.from+q.passing+given, slices.Concat(q.resultArgs, q.passingArgs, orderArgs))
	is.NotError(tb, err)
	var want outcome
	if need := listedNeed(codes, listedWantLimit(c, q.limit)); need > 0 {
		want = run(tb, o, callQuery, "select "+strings.Join(q.texts, ", ")+q.from+q.passing+given+" limit "+fmt.Sprint(need), [][]any{slices.Concat(q.textArgs, q.passingArgs, orderArgs)}, mattnText)
	}
	kind, why := p.listedGiven(src, c, args, raw, r, rw, codes, want, q.limit, o)
	if why == "" {
		p.y.reached("listed: a select sorted by an alias of an expression")
	}
	return kind, why
}

// listedGiven judges the run r of the call c of src, with the arguments args as SQLite binds them,
// and raw as the call gave them, of a select whose rows, in the order in which they are given, have
// the codes of the walk rw, "null" for a row whose result columns all succeed, and otherwise the code
// of its first failure, which ends the walk, and are SQLite's rows of want, up to the LIMIT of limit
// rows, or none where it is negative. A query gives the rows before the failure, each with its values
// of their Go types, and fails at Next; a QueryRow computes its first row only, and gives it, its
// failure, or no rows; an Exec computes every row and gives SQLite's count of changes on a pinned
// connection or in a transaction. It gives the kind of the outcome and what is wrong, or "".
func (p *pair) listedGiven(src string, c call, args, raw []any, r outcome, rw *stmttest.RowWalk, codes []string, want outcome, limit int64, o runner) (string, string) {
	if want.failed != "" {
		p.tb.Fatalf("%q with %#v: the rows of the rules: %v", src, args, want)
	}
	_, at := stages(c)
	if c == callQueryRow && (limit < 0 || limit > 1) && want.columns != "" {
		limit = 1
	}
	wanted := want.pairs()
	for n, code := range codes {
		if limit >= 0 && int64(n) >= limit {
			break
		}
		if code == "null" {
			continue
		}
		number, err := strconv.Atoi(code)
		if err != nil {
			p.tb.Fatalf("%q: a code %q of the walk", src, code)
		}
		f := rw.Failure(number)
		if !gaveFailure(r, at, f) {
			return "", fmt.Sprintf("by the rules of order the first failure is %v, after %v rows", f, n)
		}
		if at == "rows" && !slices.Equal(r.before, wanted[:min(n, len(wanted))]) {
			return "", fmt.Sprintf("s4ql gives the rows %v before its failure, and the rules %v", r.before, wanted[:min(n, len(wanted))])
		}
		return fmt.Sprint("listed: a failure ", map[bool]string{true: "at the first row", false: "at a later row"}[n == 0]), ""
	}
	if limit >= 0 && int64(len(wanted)) > limit {
		wanted, want.rows = wanted[:limit], want.rows[:limit]
	}
	kind := map[bool]string{true: "listed: no row", false: "listed: rows"}[len(wanted) == 0]
	switch c {
	case callQueryRow:
		switch {
		case len(want.rows) == 0 && (r.failed != "scan" || r.err != "no rows"):
			return "", "by the rules it gives no row"
		case len(want.rows) > 0 && (r.failed != "" || !slices.Equal(r.rows, want.rows[:1])):
			return "", fmt.Sprintf("by the rules it gives the row %v", want.rows[0])
		}
		return kind, ""
	case callExec, callExecArgument, callPrepareExec, callPrepareExecRuns, callStmtExec:
		if r.failed != "" {
			return "", "by the rules of order the select fails nowhere"
		}
		if why := p.execChanges(r, o); why != "" {
			return "", why
		}
		p.y.reached("listed: a select through Exec")
		return kind, ""
	}
	if r.failed != "" {
		return "", "by the rules of order the select fails nowhere"
	}
	if got := r.pairs(); !slices.Equal(got, wanted) {
		return "", fmt.Sprintf("s4ql gives the rows %v, and the rules, in their order, %v", got, wanted)
	}
	return kind, p.listedColumns(src, c, args, raw, r, o)
}

// execChanges judges the count of changes and the last insert id of the run r of an Exec of a select,
// which changes nothing: SQLite's, on a pinned connection or in a transaction, and not checked through
// the pool, whose connection for the Exec need not be the one that SQLite's count is read on.
func (p *pair) execChanges(r outcome, o runner) string {
	if _, ok := o.(inTx); !ok && !p.pinned {
		return ""
	}
	var changes, id int64
	is.NotError(p.tb, o.QueryRowContext(p.tb.Context(), "select changes(), last_insert_rowid()").Scan(&changes, &id))
	if r.affected != fmt.Sprint(changes) || r.lastID != fmt.Sprint(id) {
		return fmt.Sprintf("SQLite counts %v changes and the last insert id %v", changes, id)
	}
	return ""
}

// listedWriteSQL binds the aggregate results checked in scan order for replay.
func listedWriteSQL(src string, s stmt.Statement, args, raw []any, terms []stmt.Term) (string, []any) {
	first := firstStatement(src)
	if hasAggregateSubquery(s) {
		vals := make([]any, len(terms))
		for j, q := range subqueriesIn(s) {
			if q.HasAggregate() || len(q.GroupBy) > 0 {
				vals[j] = stmttest.BoundValue(terms[j], args)
			}
		}
		return stmttest.AggregateWrite(first, s, raw, vals)
	}
	return first, raw
}

// listedWrite judges the run r, of the call c of src, of the update or the delete s, flat without
// subqueries, whose subqueries give terms, as [stmttest.Flatten] takes them with the key, with the
// arguments args as SQLite binds them, and raw as the call gave them, on o, by s4ql's rules of order,
// as [stmttest.FirstFailure] walks its rows by the access that the rules choose for its WHERE, as
// [pair.listedAccess] gives it, in two passes, as s4ql reads a write with a subquery: s4ql's
// evaluation error must be the walk's first failure, and then the statement does not run in SQLite,
// whose count of changes stays that before it on both sides. A NOT NULL constraint that s4ql gives
// must be the walk's first failure too, and the run runs in SQLite, which must give the same error.
// Where the walk finds no failure, the run runs in SQLite, and must give what SQLite gives. An update
// that sets the key and fails with `UNIQUE constraint failed` after it changed a row before the
// walk's first failure is judged loosely, since the walk does not look up its new key: it runs in
// SQLite, which must fail with a constraint too.
func (p *pair) listedWrite(src string, c call, s, flat stmt.Statement, terms []stmt.Term, key stmt.Name, args, raw []any, r outcome, o runner, aggSubEmpty bool) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	walked, err := p.listedWriteWalk(s, flat, terms, key, args, o)
	if errors.Is(err, stmttest.ErrNoAccess) {
		return "the rules choose no access for its WHERE"
	}
	is.NotError(tb, err)
	f := walked.First
	u, isUpdate := flat.(*stmt.Update)
	setsKey := isUpdate && key.Raw != "" && slices.ContainsFunc(u.Set, func(a stmt.Assignment) bool { return a.Column.Fold() == key.Fold() })
	kind := "listed: a write as SQLite runs it"
	switch {
	case evaluated(r):
		if f == nil || f.Kind == nil || !gaveFailure(r, before, *f) {
			return fmt.Sprintf("by the rules of order the first failure is %v", f)
		}
		p.y.reached("listed: a write failed by the rules")
		return ""
	case f != nil && f.Kind == nil && r.failed == before && strings.HasPrefix(r.err, "19/1299: ") && strings.HasSuffix(r.err, "."+f.NotNull):
		// SQLite's error, which SQLite must give too: the statement runs there, so that the count of
		// changes after it is SQLite's on both sides.
		kind = "listed: a write failed by the rules"
	case f != nil && f.Own() != "" && gaveFailure(r, before, *f):
		// An error of SQLite's own, which SQLite must give too.
		kind = "listed: a write failed by the rules"
	case f != nil && setsKey && f.Changed > 0 && r.failed == before && strings.HasPrefix(r.err, "19/1555: "):
		// Loose, as the walk does not look up a new key: it runs in SQLite, which must fail with a
		// constraint of its own, so that the count of changes after it is 0 on both sides.
		kind = "listed: loose, an update that changed its key failed with UNIQUE"
	case f != nil:
		return fmt.Sprintf("by the rules of order %v was due", f)
	}
	// One run, prepared where it runs: mattn's Prepare outside a transaction would look the names up
	// in the tables there, and s4ql's Prepare looks up none.
	single := c
	switch c {
	case callPrepareExecRuns, callStmtExec:
		single = callPrepareExec
	case callStmtQuery:
		single = callPrepareQuery
	}
	first, raw := listedWriteSQL(src, s, args, raw, terms)
	var w outcome
	if returns(s) {
		w = execByQuery(tb, o, single, first, [][]any{raw})
	} else {
		w = run(tb, o, single, first, [][]any{raw}, mattnText)
	}
	w.call, r.call = "", ""
	if c == callQueryRow && r.failed == "" && w.failed == "" && len(r.rows) == 1 && slices.Contains(w.rows, r.rows[0]) {
		w.rows = r.rows
	}
	if strings.HasPrefix(kind, "listed: loose") {
		if w.failed == "" || !strings.HasPrefix(w.err, "19/") {
			return fmt.Sprintf("by the rules of order %v was due, and SQLite gives %v", f, w.full())
		}
		p.y.reached(kind)
		return ""
	}
	if got, want := p.poolAffected(s, r), p.poolAffected(s, w); got.full() != want.full() {
		return fmt.Sprintf("SQLite gives %v", want.full())
	}
	p.y.reached(kind)
	if r.failed == "" && w.failed == "" && hasAggregateSubquery(s) && (c == callExec || returns(s)) {
		table, flatWhere := tableWhere(flat)
		cols, indexes := p.tableOf(table.Value, o)
		var outerAccess stmttest.Access
		if chosen, ok := p.listedAccess(&stmt.Select{Table: table, Where: flatWhere}, args, o); ok {
			outerAccess = chosen
		}
		p.reachAggregateSubquery(s, outerAccess, cols, indexes, aggSubEmpty, o)
	}
	return ""
}

// reachAggregateSubquery records coverage kinds for a compared SELECT, UPDATE, or DELETE with an
// aggregate scalar subquery.
func (p *pair) reachAggregateSubquery(s stmt.Statement, outerAccess stmttest.Access, columns []stmttest.TableColumn, indexes []stmttest.TableIndex, aggSubEmpty bool, o runner) {
	if !hasAggregateSubquery(s) {
		return
	}
	switch s.(type) {
	case *stmt.Select:
		p.y.reached("aggregates: subquery in SELECT")
	case *stmt.Update:
		p.y.reached("aggregates: subquery in UPDATE")
	case *stmt.Delete:
		p.y.reached("aggregates: subquery in DELETE")
	default:
		return
	}
	if !aggSubEmpty {
		stmttest.GroupScalarKinds(s, false, p.groupWrote(o), p.y.reached)
	}
	_, inTxNow := o.(inTx)
	for _, k := range stmttest.NumericSubqueryKinds(s, p.tx != nil && (inTxNow || p.pinned) && !p.tx.readOnly && p.tx.written) {
		p.y.reached(k)
	}
	if aggSubEmpty {
		p.y.reached("aggregates: subquery with empty inner result")
	}
	if stmttest.AggregateSubqueryUsesIndex(s, outerAccess, columns, indexes) {
		p.y.reached("aggregates: subquery with index used by outer access")
	}
	_, inTransaction := o.(inTx)
	if p.tx != nil && (inTransaction || p.pinned) && !p.tx.readOnly && p.tx.written {
		p.y.reached("aggregates: subquery in a write transaction after its own writes")
	}
}

func TestPair_selectList(t *testing.T) {
	t.Run("should check competing aggregate errors before those of a correlated filter", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, tally{})
		defer p.close()
		for _, src := range []string{"create table t(x int primary key) strict, without rowid", "create table u(y int primary key) strict, without rowid", "create table v(a int primary key, b int) strict, without rowid"} {
			_, failure := p.step(src, callExec, true)
			is.Equal(t, "", failure, src)
		}
		wide := "x=(select * from v)"
		terms := []string{
			"x=(select sum(x+y) from u where avg(y)>0)",
			"x=(select count(*) from u where sum(x)>0)",
			"x=(select count(*) from u where sum(y)>0)",
			"x=(select sum(y) as m from u where m>0)",
			"exists (select x from u)",
			"x=(select x from u)",
		}
		check := func(filter string) {
			t.Helper()
			src := "select x from t where " + filter
			_, failure := p.step(src, callQuery, true)
			is.Equal(t, "", failure, src)
		}
		for _, left := range terms {
			check(left + " and " + wide)
			check(wide + " and " + left)
			for _, right := range terms {
				check(left + " and " + right + " and " + wide)
				check(left + " and " + wide + " and " + right)
				check(wide + " and " + left + " and " + right)
			}
		}
		for _, head := range []string{"update t set x=1", "delete from t"} {
			wide := "x=(select * from v)"
			corr := "x=(select sum(x+y) from u where avg(y)>0)"
			for _, filter := range []string{wide + " and " + corr, corr + " and " + wide} {
				src := head + " where " + filter
				t.Run(src, func(t *testing.T) {
					want := fmt.Sprintf("s4ql: not supported: competing subquery errors in WHERE (at offset %d)", strings.LastIndex(src, "(select"))
					got, failure := p.step(src, callExec, true)
					is.Equal(t, "", failure, src)
					is.Equal(t, want, got.err, src)
				})
			}
		}
		for _, fn := range []string{"count", "sum", "avg"} {
			local := "x=(select count(*) from t where count(*)>0)"
			correlated := "x=(select count(*) from u where " + fn + "(x)>0)"
			for _, head := range []string{"select x from t", "update t set x=1", "delete from t"} {
				for _, filter := range []string{
					local + " and " + correlated,
					correlated + " and " + local,
					local + " and x=(select " + fn + "(x+y) from u where avg(y)>0)",
					correlated,
					local + " and x=(select " + fn + "(x) from u where avg(y)>0)",
				} {
					src := head + " where " + filter
					t.Run(src, func(t *testing.T) {
						want := fmt.Sprintf("s4ql: not supported: competing subquery errors in WHERE (at offset %d)", strings.LastIndex(src, "(select"))
						if filter == correlated {
							want = "1/1: misuse of aggregate: " + fn + "()"
						} else if at := strings.Index(src, fn+"(x) from u"); at >= 0 {
							want = fmt.Sprintf("s4ql: not supported: aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application (at offset %d)", at+len(fn)+1)
						}
						c := callExec
						if strings.HasPrefix(head, "select") {
							c = callQuery
						}
						got, failure := p.step(src, c, true)
						is.Equal(t, "", failure, src)
						is.Equal(t, want, got.err, src)
					})
				}
			}
		}
	})
	for _, src := range []string{
		"select sum(i) from t",
		"select k from t where k < (select sum(i) from t)",
		"delete from t where k < (select sum(i) from t) returning k",
	} {
		t.Run("should keep the aggregate order when leaving rows open for "+src, func(t *testing.T) {
			p := newPair(t, newWorld(t), true, tally{})
			defer p.close()
			for _, setup := range []string{
				"create table t (k int primary key, j int, i int, a text, b text, c text) strict, without rowid",
				"create index by_j on t (j, i)",
				"insert into t(k,j,i) values (1,1,9223372036854775807)",
				"insert into t(k,j,i) values (2,3,-1)",
				"insert into t(k,j,i) values (3,2,1)",
			} {
				_, failure := p.step(setup, callExec, false)
				is.Equal(t, "", failure, setup)
			}
			_, failure := p.step("", callBegin, false)
			is.Equal(t, "", failure)
			got, failure := p.step(src, callQueryOpen, false)
			is.Equal(t, "", failure, src)
			is.Equal(t, "", got.failed, src)
			is.Equal(t, "", p.closeRows())
			_, failure = p.step("", callRollback, false)
			is.Equal(t, "", failure)
		})
	}

	t.Run("should count an evaluation error only when the argument of the sum overflows", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), true, y)
		defer p.close()
		for _, src := range []string{
			"create table t (k int primary key) strict, without rowid",
			"insert into t values (1)",
			"insert into t values (2)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		_, failure := p.step("select count(*) from t where k = (select sum(9223372036854775807) from t)", callQuery, false)
		is.Equal(t, "", failure)
		is.Equal(t, 1, y["reached: listed: a scalar subquery failed before any row"])
		is.Equal(t, 0, y["reached: count(*): evaluation error"])

		_, failure = p.step("select count(*) from t where k = (select sum(9223372036854775807 + k) from t)", callQuery, false)
		is.Equal(t, "", failure)
		is.Equal(t, 1, y["reached: count(*): evaluation error"])
		is.Equal(t, 1, y["reached: aggregates: evaluation error in argument"])
	})

	t.Run("should compare changes after a write whose aggregate subquery overflows", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, tally{})
		defer p.close()
		for _, src := range []string{
			"create table t (k int primary key) strict, without rowid",
			"insert into t values (1)",
			"insert into t values (2)",
			"delete from t where k = (select sum(9223372036854775807) from t)",
			"select sum(k) from t",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
	})

	t.Run("should read metadata without stepping a limited query with an aggregate subquery", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		for _, src := range []string{
			"create table t (k int primary key, i int) strict, without rowid",
			"insert into t values (1, 9223372036854775807)",
			"insert into t values (2, 1)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		want := run(t, p.o, callQuery, "select k from t limit 0", [][]any{nil}, mattnText)
		for _, limit := range []string{"1", "?"} {
			src := "select k from t where k < (select sum(i) from t) order by k limit " + limit
			_, err := stmt.Check(src)
			is.NotError(t, err)
			var args []any
			if limit == "?" {
				args = []any{int64(1)}
			}
			is.Equal(t, "", p.listedColumns(src, callQuery, args, args, want, p.o))
		}
	})

	t.Run("should handle SQLite's default 1 GB length limit in listedSelect", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		for _, src := range []string{
			"create table t (k int primary key, a int, b int) strict, without rowid",
			"create table u (k int primary key, b int) strict, without rowid",
			"insert into t values (1, 1, 4)",
			"insert into t values (2, 2, 1000000001)",
			"insert into u values (1, 1000000001)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		for _, c := range []struct {
			src    string
			call   call
			tooBig bool
		}{
			{src: "select randomblob(1000000001)", call: callQuery, tooBig: true},
			{src: "select randomblob(1000000001)", call: callQueryRow, tooBig: true},
			{src: "select randomblob(1000000001)", call: callExec, tooBig: true},
			{src: "select randomblob(1000000001) from t", call: callQuery, tooBig: true},
			{src: "select randomblob(1000000001) from t", call: callQueryRow, tooBig: true},
			{src: "select randomblob(1000000001) from t", call: callExec, tooBig: true},
			{src: "select k, randomblob(b) from t order by k", call: callQuery, tooBig: true},
			{src: "select k, randomblob(b) from t order by k", call: callQueryRow, tooBig: false},
			{src: "select k, randomblob(b) from t order by k", call: callExec, tooBig: true},
			{src: "select a + 0 as e, randomblob(b) from t order by e", call: callQuery, tooBig: true},
			{src: "select a + 0 as e, randomblob(b) from t order by e", call: callQueryRow, tooBig: false},
			{src: "select randomblob(b) as e from t order by e", call: callQuery, tooBig: true},
			{src: "select k + 0 from t where randomblob(b) = x'00' order by k", call: callQuery, tooBig: true},
			{src: "select k from t where exists (select 1 from u where randomblob(b) = x'00')", call: callQuery, tooBig: true},
		} {
			got, failure := p.step(c.src, c.call, false)
			is.Equal(t, "", failure, c.src)
			is.Equal(t, c.tooBig, strings.HasSuffix(got.err, "string or blob too big"), c.src+": "+got.full())
		}
	})

	t.Run("should judge aggregate prepare refusals before SQLite's aggregate misuse error", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		for _, src := range []string{
			"create table e (k int primary key, a int) strict, without rowid",
			"create table t (k int primary key, a int) strict, without rowid",
			"create table u (k int primary key, b int) strict, without rowid",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		for _, c := range []struct {
			src, wantSub string
		}{
			{"select count(*) as n from e where n > 0", "alias in WHERE"},
			{"select count(*) from t where a = count(*) and k = COUNT(*)", "second aggregate in WHERE"},
			{"select count(*) from t where a = count(*) and k = count(*)", "second aggregate in WHERE"},
			{"select count(*) from t where count(*) > 0 and exists (select k from u where a = 1)", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where count(*) > 0 and k = (select k from u where a = 1)", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where a < (select max(a) as m from u where min(m) is not null)", "aggregate of columns outside a subquery alone"},
			{"select count(*) from t where a = count(*)", "1/1: misuse of aggregate: count()"},
		} {
			got, failure := p.step(c.src, callQuery, false)
			is.Equal(t, "", failure, c.src)
			is.True(t, strings.Contains(got.err, c.wantSub), fmt.Sprint(c.src, ": ", got.full()))
		}

		// A regression that returns SQLite's prepare error in place of a deliberate refusal must fail
		// at listedRun / listedPrepare (not earlier on run-count or stage mismatch).
		for _, tc := range []struct {
			src, err string
		}{
			{"select count(*) as n from e where n > 0", "1/1: misuse of aggregate: count()"},
			{"select count(*) from t where a < (select max(a) as m from u where min(m) is not null)", "1/1: misuse of aggregate function min()"},
			{"select count(*) from t where a < (select max(a) as m from u where min(m) is not null)", "1/1: misuse of aliased aggregate m"},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			regressed := outcome{failed: "query", err: tc.err}
			why := p.checkListed(tc.src, callQuery, s, [][]any{nil}, regressed, p.o)
			is.True(t, strings.Contains(why, "the rules refuse it with one of"), fmt.Sprint(tc.src, ": ", why))
		}
	})

	t.Run("should demand aggregate misuse before later missing names in RETURNING or WHERE", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		_, failure := p.step("create table t (k int primary key, a int) strict, without rowid", callExec, false)
		is.Equal(t, "", failure)

		cases := []struct {
			src       string
			call      call
			regressed string
		}{
			{`delete from t where count(*) > 0 returning nope`, callQuery, `1/1: no such column: nope`},
			{`delete from t where count(*) > 0 returning "nope"`, callQuery, `1/1: no such column: "nope" - should this be a string literal in single-quotes?`},
			{`insert into t values (1, 1) on conflict (k) do update set nope = count(*) returning "missing"`, callQuery, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`insert into t values (1, 1) on conflict (k) do update set a = 2 where count(*) > 0 returning "missing"`, callQuery, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`update t set a = count(*) where "missing" = 1 and k = (select k from t)`, callExec, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`update t set a = 1 where count(*) = (select "missing" from t)`, callExec, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`select k from t where k = (select k from t) and count(*) > 0 and k = (select "missing" from t)`, callQuery, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`select k from t where count(*) = (select k from t where "missing" = 1)`, callQuery, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
			{`delete from t where count(*) > 0 and "missing" = 1 and k = (select k from t)`, callExec, `1/1: no such column: "missing" - should this be a string literal in single-quotes?`},
		}
		for _, tc := range cases {
			got, failure := p.step(tc.src, tc.call, false)
			is.Equal(t, "", failure, tc.src)
			is.Equal(t, "1/1: misuse of aggregate function count()", got.err, tc.src)

			// A regression returning a missing-column error in place of aggregate misuse must be rejected.
			bad := outcome{call: tc.call, failed: got.failed, err: tc.regressed}
			why := p.compare(tc.src, tc.call, true, [][]any{nil}, bad, p.o)
			is.True(t, why != "", fmt.Sprintf("%q: oracle accepted regressed error %q", tc.src, tc.regressed))
		}
	})

	t.Run("should count count(*) row buckets and tx visibility only when rows are read and a row actually changed", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), false, y)
		defer p.close()
		_, failure := p.step("create table t (k int primary key, a int) strict, without rowid", callExec, false)
		is.Equal(t, "", failure)
		_, failure = p.step("insert into t values (1, 10)", callExec, false)
		is.Equal(t, "", failure)

		// Exec of count(*) or min(a) must NOT satisfy row-count, aggregate class, or tx visibility kinds.
		_, failure = p.step("select count(*) from t", callExec, false)
		is.Equal(t, "", failure)
		_, failure = p.step("select min(a) from t", callExec, false)
		is.Equal(t, "", failure)
		_, failure = p.step("select k from t where a = (select max(a) from t)", callExec, false)
		is.Equal(t, "", failure)
		is.Equal(t, 2, y["reached: count(*): ok through Exec"])
		is.Equal(t, 0, y["reached: count(*): ok, all rows without WHERE"])
		is.Equal(t, 0, y["reached: aggregates: min(x) integer"])
		is.Equal(t, 0, y["reached: aggregates: subquery in SELECT"])

		// Begin a write transaction and run writes that change 0 rows (0-row UPDATE through Query,
		// 0-row DELETE through Query, and DO NOTHING upsert that changes nothing).
		_, failure = p.begin("", callBegin)
		is.Equal(t, "", failure)
		_, failure = p.step("update t set a = 20 where k = 999", callQuery, false)
		is.Equal(t, "", failure)
		_, failure = p.step("delete from t where k = 999", callQuery, false)
		is.Equal(t, "", failure)
		_, failure = p.step("insert into t values (1, 99) on conflict (k) do nothing", callExec, false)
		is.Equal(t, "", failure)
		_, failure = p.step("select count(*) from t", callQuery, false)
		is.Equal(t, "", failure)
		is.Equal(t, 0, y["reached: count(*): ok in a write transaction after its own writes"])
		is.Equal(t, 1, y["reached: count(*): ok in a write transaction before writes"])
		is.Equal(t, 1, y["reached: count(*): ok, all rows without WHERE"])

		// Now actually change a row (through Query without RETURNING), then run count(*) through Exec
		// (must NOT count as after its own writes) and then through Query (MUST count).
		_, failure = p.step("update t set a = 20 where k = 1", callQuery, false)
		is.Equal(t, "", failure)
		_, failure = p.step("select count(*) from t", callExec, false)
		is.Equal(t, "", failure)
		is.Equal(t, 0, y["reached: count(*): ok in a write transaction after its own writes"])
		_, failure = p.step("select count(*) from t", callQuery, false)
		is.Equal(t, "", failure)
		is.Equal(t, 1, y["reached: count(*): ok in a write transaction after its own writes"])
		is.Equal(t, "", p.finish())

		// A row-changing write run via QueryRow without RETURNING also marks the tx as written.
		_, failure = p.begin("", callBegin)
		is.Equal(t, "", failure)
		_, failure = p.step("update t set a = 30 where k = 1", callQueryRow, false)
		is.Equal(t, "", failure)
		_, failure = p.step("select count(*) from t", callQuery, false)
		is.Equal(t, "", failure)
		is.Equal(t, 2, y["reached: count(*): ok in a write transaction after its own writes"])
		is.Equal(t, "", p.finish())
	})

	t.Run("should check aggregate argument errors, outer expression errors, and aggregate scalar subqueries", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		for _, src := range []string{
			"create table t (k int primary key, a int, r real, s text) strict, without rowid",
			"create table e (k int primary key, a int) strict, without rowid",
			"insert into t values (1, 0, 1.5, 'a')",
			"insert into t values (2, 2, 2.5, 'b')",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}

		for _, tc := range []struct {
			src     string
			c       call
			wantSub string
		}{
			{"select min(1 / a) from t", callQuery, "division by zero"},
			{"select min(1 / (2 - 2)) from e", callQuery, ""},
			{"select min(1 / (2 - 2)) from t", callQuery, "division by zero"},
			{"select count(*) / (2 - 2) from e", callQuery, "division by zero"},
			{"select min(k) + 9223372036854775807 from t", callQuery, "integer overflow"},
			{"select min(k) + 9223372036854775807 from e", callQuery, ""},
			{"select k from t where k = (select max(k) from t)", callQuery, ""},
			{"select k from t where a = (select min(1 / a) from t)", callQuery, "division by zero"},
			{"select k from t where a = (select count(*) / (2 - 2) from e)", callQuery, "division by zero"},
			{"select k from t where s = (select count(*) from t)", callQuery, "not supported"},
			{"update t set a = 5 where k = (select max(k) from t)", callExec, ""},
			{"delete from t where k = (select min(k) from e)", callExec, ""},
			{"select k from t where a = (select count(*) from t where count(*) > 0) and k = (select min(a) from t where min(a) > 0)", callQuery, "competing subquery errors in WHERE"},
			{"update t set a = 1 where a = (select count(*) from t where count(*) > 0) and k = (select * from t)", callExec, "competing subquery errors in WHERE"},
			{"select count(*) from t where a = (select count(*) from t where count(*) > 0) and k = (select min(a) from t where min(a) > 0) and count(*) > 0", callQuery, "1/1: misuse of aggregate: count()"},
			{"update t set a = 1 where a = (select count(*) from t) and k = (select * from t)", callExec, "1/1: sub-select returns 4 columns - expected 1"},
			{"select min(a) as m from t where min(m) > 0", callQuery, "1/1: misuse of aliased aggregate m"},
		} {
			got, failure := p.step(tc.src, tc.c, false)
			is.Equal(t, "", failure, tc.src)
			if tc.wantSub == "" {
				is.Equal(t, "", got.failed, fmt.Sprint(tc.src, ": ", got.full()))
			} else {
				is.True(t, strings.Contains(got.err, tc.wantSub), fmt.Sprint(tc.src, ": ", got.full()))
			}
		}

		// Verify the oracle rejects bogus answers on aggregate argument errors, outer errors, and
		// aggregate scalar subqueries.
		for _, tc := range []struct {
			src string
			got outcome
		}{
			{"select min(1 / a) from t", outcome{call: callQuery, columns: "min(1 / a)", rows: []string{"null"}, scans: []string{"null"}}},
			{"select count(*) / (2 - 2) from e", outcome{call: callQuery, columns: "count(*) / (2 - 2)", rows: []string{"null"}, scans: []string{"null"}}},
			{"select k from t where a = (select min(1 / a) from t)", outcome{call: callQuery, columns: "k"}},
			{"select k from t where a = (select count(*) / (2 - 2) from e)", outcome{call: callQuery, columns: "k"}},
			{"select k from t where k = (select max(k) from t)", outcome{call: callQuery, columns: "k", rows: []string{"int 1"}, scans: []string{"int 1"}}},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			why := p.checkListed(tc.src, callQuery, s, [][]any{nil}, tc.got, p.o)
			is.True(t, why != "", fmt.Sprintf("%q: oracle accepted bogus outcome %v", tc.src, tc.got.full()))
		}
	})
}
