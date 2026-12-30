package drivercheck_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// filterChange reports whether s is an update or a delete with an OR, a LIKE, or IN of a subquery, which [pair.filterOutcome] judges.
func filterChange(s stmt.Statement) bool {
	switch s.(type) {
	case *stmt.Update, *stmt.Delete:
		return stmttest.FormOf(s) != ""
	}
	return false
}

// filterWrite of the write s of the text src with the arguments args on o, as [stmttest.PlanOrWrite] gives it.
func (p *pair) filterWrite(src string, s stmt.Statement, args []any, o runner) (*stmttest.OrWrite, error) {
	columns, indexes := p.tableOf(stmttest.OrTable(s).Value, o)
	return stmttest.PlanOrWrite(src, s, args, stmttest.JoinTable{Columns: columns, Indexes: indexes, Others: p.tablesOf(o)}, nil, p.joinQuery(o))
}

// tablesOf gives the tables that a subquery of IN reads on o, for [stmttest.JoinTable.Others].
func (p *pair) tablesOf(o runner) func(stmt.Name) stmttest.JoinTable {
	return func(n stmt.Name) stmttest.JoinTable {
		columns, indexes := p.tableOf(n.Value, o)
		return stmttest.JoinTable{Columns: columns, Indexes: indexes, Reals: p.forward || p.uniqueOrders}
	}
}

// filterOutcome judges the run r of the call c of src, the update or the delete s with an OR or a LIKE, with the
// arguments args as SQLite binds them, and raw as the call gave them, on o, by [stmttest.OrWrite]: it
// fails where the select of its rows does, and then the write does not run in SQLite. Otherwise SQLite
// runs it, or, where it fails because it tests a subquery last, the write of the rows of the model by
// their keys, and must give what s4ql gives. It gives what is wrong, or "".
func (p *pair) filterOutcome(src string, c call, s stmt.Statement, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	// The refusal of a subquery of IN comes before the error of a write in a read-only transaction.
	if p.tx != nil && p.tx.readOnly && (!r.notSupported() || !stmttest.HasSet(s) && !p.lateral(s, o)) {
		_, err := o.ExecContext(tb.Context(), firstStatement(src), raw...)
		if err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		p.joinReached(src)("write in a read-only transaction")
		return ""
	}
	w, err := p.filterWrite(src, s, args, o)
	if err != nil {
		return fmt.Sprintf("the model of joins does not hold it: %v", err)
	}
	failed, refused := r.err, ""
	switch {
	case c == callQueryRow && r.failed == "scan" && r.err == "no rows":
		failed = ""
	case r.notSupported():
		failed, refused = "", r.err
	}
	if failure := w.Judge(failed, refused, r.event); failure != "" {
		return failure
	}
	w.Kinds(p.joinReached(src))
	if p.correlated && p.join.Src == src && p.join.Follows != "" && failed == "" && refused == "" {
		p.joinReached(src)("follows a refusal: " + p.join.Follows)
	}
	if refused != "" {
		if r.failed != before {
			return fmt.Sprintf("a write that is refused so fails at the step %q", before)
		}
		p.y.excused(excusedListedRefusal)
		return ""
	}
	if failed != "" {
		if r.failed != before {
			return fmt.Sprintf("a write that fails so fails at the step %q", before)
		}
		if _, ok := stmttest.EvaluationOf(failed); ok {
			return ""
		}
		// An error of SQLite sets changes() to 0, and one of evaluation leaves it.
		_, err := o.ExecContext(tb.Context(), "delete from "+stmttest.Quote(stmttest.OrTable(s).Value)+" where 0")
		is.NotError(tb, err)
		return ""
	}
	return p.writeOutcome(src, c, s, raw, r, o, w)
}

// writeOutcome judges the run r of the call c of src, the update or the delete s, with the arguments raw, on o, as
// SQLite runs it, or, where SQLite fails, as it runs the write of the rows of w by their keys, unless w is nil.
func (p *pair) writeOutcome(src string, c call, s stmt.Statement, raw []any, r outcome, o runner, w *stmttest.OrWrite) string {
	tb := p.tb
	tb.Helper()
	first := firstStatement(src)
	// One run, prepared where it runs, as in [pair.listedWrite].
	single := c
	switch c {
	case callPrepareExecRuns, callStmtExec:
		single = callPrepareExec
	case callStmtQuery:
		single = callPrepareQuery
	}
	runOne := func(text string, args []any) outcome {
		if returns(s) {
			return execByQuery(tb, o, single, text, [][]any{args})
		}
		return run(tb, o, single, text, [][]any{args}, mattnText)
	}
	want := runOne(first, raw)
	if want.failed != "" && want.err != "no rows" && w != nil {
		p.joinReached(src)("write that SQLite fails in its own order")
		want = runOne(w.Keyed, raw[:len(w.Args)])
	}
	want.call, r.call = "", ""
	if c == callQueryRow && r.failed == "" && want.failed == "" && p.gaveFirst(s, r, want.rows, o) {
		want.rows = r.rows
	}
	if got, want := p.poolAffected(s, r), p.poolAffected(s, want); got.full() != want.full() {
		return fmt.Sprintf("SQLite gives %v", want.full())
	}
	if failure := p.returnedAs(s, r, want, o); failure != "" {
		return failure
	}
	return ""
}

// filterOpenWrite judges the first row that s4ql gave in r of src, the update or the delete s with an OR or a LIKE and
// RETURNING, with the arguments args, whose rows [pair.openWrite] leaves open: no row fails. It gives the
// text and the arguments of the write that SQLite runs, as [pair.filterOutcome] says, and what is wrong, or "".
func (p *pair) filterOpenWrite(src string, s stmt.Statement, args []any, r outcome, o runner) (string, []any, string) {
	tb := p.tb
	tb.Helper()
	fail := func(format string, more ...any) (string, []any, string) {
		return "", nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and %v", src, args, r, fmt.Sprintf(format, more...))
	}
	if p.tx != nil && p.tx.readOnly {
		return fail("the transaction is read-only")
	}
	w, err := p.filterWrite(src, s, boundArgs(args), o)
	if err != nil {
		return fail("the model of joins does not hold it: %v", err)
	}
	if failure := w.Judge("", "", nil); failure != "" {
		return fail("%v", failure)
	}
	w.Kinds(p.joinReached(src))
	first := firstStatement(src)
	is.Equal(tb, "", mattnError(tb, o, "savepoint s4ql_or"))
	rows, err := o.QueryContext(tb.Context(), first, args...)
	if err == nil {
		for rows.Next() {
		}
		err = rows.Err()
		is.NotError(tb, rows.Close())
	}
	is.Equal(tb, "", mattnError(tb, o, "rollback to s4ql_or"))
	is.Equal(tb, "", mattnError(tb, o, "release s4ql_or"))
	if err != nil {
		p.joinReached(src)("write that SQLite fails in its own order")
		return w.Keyed, args[:len(w.Args)], ""
	}
	return first, args, ""
}

// mattnError runs src on o, and gives SQLite's error, or "".
func mattnError(tb testing.TB, o runner, src string) string {
	tb.Helper()
	if _, err := o.ExecContext(tb.Context(), src); err != nil {
		return mattnText(tb, err)
	}
	return ""
}

// beyondRules reports whether s is an update or a delete of the profile of JSON with a condition between values,
// an OR, or a LIKE, which no rule of the tests holds with a -> or ->>, or one of the profile of accesses with an OR,
// whose table may have a primary key of several columns, which [stmttest.PlanOrWrite] does not hold.
func (p *pair) beyondRules(s stmt.Statement) bool {
	if p.accesses {
		return filterChange(s)
	}
	if !p.json {
		return false
	}
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Update:
		where = s.Where
	case *stmt.Delete:
		where = s.Where
	default:
		return false
	}
	return filterChange(s) || slices.ContainsFunc(where, stmt.Condition.TestsValue)
}

// malformedArgument reports whether the outcomes got of s4ql and want of SQLite of the write src of the profile
// of JSON differ only in runs that fail in s4ql for an argument that is the document of an operator and no JSON, and
// change nothing in SQLite.
func (p *pair) malformedArgument(src string, runs [][]any, got, want outcome, o runner) bool {
	p.tb.Helper()
	gots, wants := got.runs(), want.runs()
	if !p.json || len(gots) != len(wants) || len(gots) != len(runs) {
		return false
	}
	for i, r := range gots {
		w := wants[i]
		if r.next, w.next = nil, nil; r.full() == w.full() {
			continue
		}
		if r.err != "1/1: malformed JSON" || w.failed != "" || w.affected != "0" || len(w.rows) > 0 {
			return false
		}
		malformed := false
		for _, at := range regexp.MustCompile(`\? ->`).FindAllStringIndex(src, -1) {
			bad, _ := p.finds(o)("select 1 where not json_valid(?, 2)", []any{boundArgs(runs[i])[strings.Count(src[:at[0]], "?")]})
			malformed = malformed || bad
		}
		if !malformed {
			return false
		}
	}
	return true
}

// compareBeyond is [pair.compare] for a change s of [pair.beyondRules]: SQLite gives the same outcome of each run, but
// for one with an evaluation error, which changes nothing, does not run in SQLite, is none of a sound call, and is
// one that [stmttest.RowFailure] takes.
func (p *pair) compareBeyond(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) string {
	p.tb.Helper()
	first := firstStatement(src)
	if !slices.ContainsFunc(got.runs(), evaluated) {
		p.y.compared()
		want := p.poolAffected(s, p.runSQLite(o, c, s, first, runs))
		got = p.poolAffected(s, got)
		if failure := p.matchQueryRow(src, c, s, runs, got, &want, o); failure != "" {
			return failure
		}
		if got.full() != want.full() && !atPrepare(c, got, want) && !p.malformedArgument(src, runs, got, want, o) {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite\n%v", src, runs, got.full(), want.full())
		}
		return ""
	}
	for i, r := range got.runs() {
		if r.call, r.next = "", nil; evaluated(r) {
			if p.join.Sound && i == 0 {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and no value of the sequence fails it", src, runs[i], r)
			}
			if p.tx != nil && p.tx.readOnly {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v in a read-only transaction, which computes nothing for a write", src, runs[i], r)
			}
			e, ok := stmttest.EvaluationOf(r.err)
			is.True(p.tb, ok, r.err)
			if why := stmttest.RowFailure(s, boundArgs(runs[i]), e, p.finds(o)); why != "" {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, which is %v", src, runs[i], r, why)
			}
			p.y.excused(excusedEvaluation)
			continue
		}
		want := run(p.tb, o, callPrepareExec, first, runs[i:i+1], mattnText)
		if returns(s) {
			want = execByQuery(p.tb, o, callPrepareExec, first, runs[i:i+1])
		}
		if want.call, want.next = "", nil; r.full() != want.full() && !p.malformedArgument(src, runs[i:i+1], r, want, o) {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite\n%v", src, runs[i], r.full(), want.full())
		}
	}
	return ""
}
