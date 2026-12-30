package drivercheck_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// returnsMore reports whether s has a RETURNING with more than columns, which [stmttest.PlanReturning] holds
// and [pair.returningOutcome] judges.
func returnsMore(s stmt.Statement) bool {
	return stmttest.ReturningOf(s).Results != nil && stmttest.HoldsReturning(s)
}

// tried runs f on o and takes back what it changes: in a transaction of a pool, or in a savepoint of a
// connection, on which a transaction can be open.
func (p *pair) tried(o runner, f func(o runner)) {
	tb := p.tb
	tb.Helper()
	if pool, ok := o.(*sql.DB); ok {
		tx, err := pool.BeginTx(tb.Context(), nil)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, tx.Rollback()) }()
		f(tx)
		return
	}
	is.Equal(tb, "", mattnError(tb, o, "savepoint s4ql_returning"))
	defer func() {
		is.Equal(tb, "", mattnError(tb, o, "rollback to s4ql_returning"))
		is.Equal(tb, "", mattnError(tb, o, "release s4ql_returning"))
	}()
	f(o)
}

// returningDue is the error of evaluation that s4ql must give for the write s of the text src, with the
// arguments args as SQLite binds them, on o, or "", and counts what the statement reaches: that of
// [stmttest.ReturningWrite.Early], or the one that SQLite raises for its text there. It gives what is wrong,
// or "".
func (p *pair) returningDue(src string, s stmt.Statement, args []any, o runner) (due, why string) {
	tb := p.tb
	tb.Helper()
	w, err := stmttest.PlanReturning(firstStatement(src), s, args, p.joinQuery(o))
	if err != nil {
		return "", fmt.Sprintf("the model does not hold it: %v", err)
	}
	failed, rows := w.Early, []string(nil)
	if w.Early == "" {
		p.tried(o, func(o runner) {
			if rows, err = p.joinQuery(o)(w.Text, nil); err != nil {
				failed = stmttest.ReturningError(err.Error())
			}
		})
	}
	w.Kinds(failed, rows, p.returningReached)
	if failed == "" && p.join.Follows != "" && p.returnings {
		p.returningReached("follows a refusal: " + p.join.Follows)
	}
	if _, ok := stmttest.EvaluationOf(failed); ok {
		return failed, ""
	}
	return "", ""
}

func (p *pair) returningReached(kind string) { p.y.reached("returning: " + kind) }

// returningRefusals are the messages with which s4ql refuses the write s of the text src, with the
// arguments args as SQLite binds them, for its types.
func (p *pair) returningRefusals(src string, s stmt.Statement, args []any, o runner) []string {
	p.tb.Helper()
	table, _ := tableWhere(s)
	refusals := p.arithmeticRefusals(src, s, args, o)
	insert, ok := s.(*stmt.Insert)
	if ok {
		table = insert.Table
		refusals = append(refusals, p.upsertRefusals(src, insert, args, o)...)
	}
	if rule := p.typeRefusal(src, s, args, o); rule != "" {
		refusals = append(refusals, rule)
	}
	_, columns := p.columnsIn(o, table.Value)
	return append(refusals, stmttest.ReturningRefusals(columns, s, args)...)
}

// returningOutcome judges the run r of the call c of src, the write s of [returnsMore], with the arguments
// args as SQLite binds them, and raw as the call gave them, on o. It fails with an error of evaluation
// exactly where [pair.returningDue] says, and then it does not run in SQLite. Otherwise SQLite runs it, and
// must give what s4ql gives. It gives what is wrong, or "".
func (p *pair) returningOutcome(src string, c call, s stmt.Statement, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	first := firstStatement(src)
	if r.notSupported() {
		var refusals []string
		if !p.returnings {
			refusals = p.returningRefusals(src, s, args, o)
		} else {
			// The profile writes no value of a type that its place does not take.
			table, _ := tableWhere(s)
			if insert, ok := s.(*stmt.Insert); ok {
				table = insert.Table
			}
			_, columns := p.columnsIn(o, table.Value)
			refusals = []string{stmttest.WholeRealRule(columns, s)}
		}
		if r.failed != before || !slices.Contains(refusals, r.err) {
			return fmt.Sprintf("the rules refuse it with one of %q", refusals)
		}
		p.returningReached("refused for its types")
		return ""
	}
	if p.tx != nil && p.tx.readOnly {
		_, err := o.ExecContext(tb.Context(), first, raw...)
		if err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		p.returningReached("write in a read-only transaction")
		return ""
	}
	restore := keepChanges(tb, o)
	due, why := p.returningDue(src, s, args, o)
	if why != "" {
		return why
	}
	if due != "" {
		restore()
		if r.failed != before || r.err != due {
			return fmt.Sprintf("the error %q was due", due)
		}
		return ""
	}
	// One run, prepared where it runs, as in [pair.listedWrite].
	single := c
	switch c {
	case callPrepareExecRuns, callStmtExec:
		single = callPrepareExec
	case callStmtQuery:
		single = callPrepareQuery
	}
	if strings.HasPrefix(r.err, negativeZeroOf) {
		// It leaves the count of changes as it was.
		restore()
	}
	want := execByQuery(tb, o, single, first, [][]any{raw})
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

// returningOpenWrite judges that s4ql gave a first row in r of src, the write s of [returnsMore] with the
// arguments args, whose rows [pair.openWrite] leaves open: no row fails. It gives what is wrong, or "".
func (p *pair) returningOpenWrite(src string, s stmt.Statement, args []any, r outcome, o runner) string {
	p.tb.Helper()
	due, why := "", "the transaction is read-only"
	if !p.tx.readOnly {
		if due, why = p.returningDue(src, s, boundArgs(args), o); due != "" {
			why = fmt.Sprintf("the error %q was due", due)
		}
	}
	if why != "" {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and %v", src, args, r, why)
	}
	return ""
}

func TestPair_returningExpressions(t *testing.T) {
	setUp := []string{"create table t (k int primary key, i int, s text not null default 'd', at text default (strftime('%f'))) strict, without rowid",
		"insert into t (k, i, s) values (1, 10, 'a'), (2, 20, 'b'), (3, null, 'c')"}
	writes := []string{
		"insert into t (i, k) values (?, 5) returning k + 1 as next, i * 2, s || '!', at = strftime('%f'), hex(randomblob(3)), *",
		"insert into t (k, i) values (?, 5), (8, 6) on conflict (k) do update set i = i + excluded.i returning -i, t.k, s",
		"update t set i = i + 1, k = k + 100 where k = ? returning k - 100, i, i + 1 as more",
		"update t set i = 1 where k >= ? returning 10 / i, 'x', null",
		"delete from t where k = ? returning lower(s) || s, i is null, k in (1, ?)",
		"delete from t returning ?, k + 0",
		// Errors: of a row, of a part without a column, of a constraint after a row, and of a name.
		"delete from t where k >= ? returning 10 / (k - 3)",
		"delete from t where k = ? + 90 returning k, 1 / (2 - 2)",
		"insert into t (k, i) values (7, 1), (?, 2) returning k * 2",
		"update t set i = 1 where k = ? returning nope + 1",
	}
	t.Run("should give through each call of database/sql what SQLite gives for expressions in RETURNING, alone and in a transaction, and its rows left open", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			for _, src := range writes {
				for _, c := range []call{callExec, callQuery, callQueryRow, callPrepareExec, callPrepareQuery, callPrepareExecRuns, callStmtExec, callStmtQuery, callQueryOpen} {
					for _, begin := range []call{"", callBegin, callBeginReadOnly} {
						if c == callQueryOpen && begin == "" || begin == "" && (c == callStmtExec || c == callStmtQuery) {
							continue
						}
						p := newPair(t, w, pinned, nil)
						for _, s := range setUp {
							_, failure := p.stepRuns(s, callExec, true, [][]any{nil})
							is.Equal(t, "", failure)
						}
						if begin != "" {
							_, failure := p.stepRuns("", begin, false, nil)
							is.Equal(t, "", failure)
						}
						runs := [][]any{slices.Repeat([]any{int64(1)}, strings.Count(src, "?"))}
						if c == callPrepareExecRuns {
							runs = append(runs, slices.Repeat([]any{int64(2)}, strings.Count(src, "?")))
						}
						_, failure := p.stepRuns(src, c, true, runs)
						is.Equal(t, "", failure, fmt.Sprintf("%v %v pinned %v", begin, c, pinned))
						is.Equal(t, "", p.finish())
						is.Equal(t, "", p.compareTables())
						p.close()
					}
				}
			}
		}
	})
}
