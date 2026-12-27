package drivercheck_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// valuesPlan of the insert s of the text src, which has expressions in VALUES, with the arguments args as
// SQLite binds them, on o, as [stmttest.PlanValues] gives it, through the pool in a transaction that is
// rolled back. SQLite's count of changes stays as it was. tooBig is whether s4ql gave `string or blob too
// big`, for which the inserts run [journaled].
func (p *pair) valuesPlan(src string, s *stmt.Insert, args []any, o runner, tooBig bool) (*stmttest.ValuesPlan, error) {
	tb := p.tb
	tb.Helper()
	if db, ok := o.(*sql.DB); ok {
		tx, err := db.BeginTx(tb.Context(), nil)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, tx.Rollback()) }()
		o = tx
	}
	defer keepChanges(tb, o)()
	if tooBig {
		defer journaled(tb, o, s.Table)()
	}
	table, columns := p.columnsIn(o, s.Table.Value)
	query := p.joinQuery(o)
	return stmttest.PlanValues(firstStatement(src), s, args, table, columns, 1_000_000_000, query, func(src string, args []any) ([]string, int64, string) {
		tb.Helper()
		first, _ := stmttest.Unserved(firstStatement(src))
		rows, err := query(first, args)
		if err != nil {
			return nil, 0, err.Error()
		}
		var n int64
		is.NotError(tb, o.QueryRowContext(tb.Context(), "select changes()").Scan(&n))
		return rows, n, ""
	})
}

// journaled gives an insert into the table on o a statement journal, by a trigger that does nothing, until
// the function that it gives runs. Without one, SQLite rolls the whole transaction back when an insert of one
// row fails with `string or blob too big`, where s4ql takes back the statement alone.
func journaled(tb testing.TB, o runner, table stmt.Name) func() {
	tb.Helper()
	exec := func(src string) {
		_, err := o.ExecContext(tb.Context(), src)
		is.NotError(tb, err)
	}
	exec(`create temp trigger s4ql_journal after insert on main."` + strings.ReplaceAll(table.Value, `"`, `""`) + `" when 0 begin select raise(abort, ''); end`)
	return func() { exec("drop trigger temp.s4ql_journal") }
}

// valuesOutcome judges the run r of the call c of src, the insert s with expressions in VALUES, with the
// arguments args as SQLite binds them, and raw as the call gave them, on o, by [stmttest.ValuesPlan].
// SQLite then runs the text, unless a rule of s4ql's own refuses it or fails, and must give what s4ql
// gives. It gives what is wrong, or "".
func (p *pair) valuesOutcome(src string, c call, s *stmt.Insert, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	first := firstStatement(src)
	reached := func(kind string) { p.y.reached("values: " + kind) }
	if p.tx != nil && p.tx.readOnly {
		_, err := o.ExecContext(tb.Context(), first, raw...)
		if err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		reached("a read-only transaction")
		return ""
	}
	tooBig := strings.HasSuffix(r.err, "string or blob too big")
	plan, err := p.valuesPlan(src, s, args, o, tooBig)
	if err != nil {
		return fmt.Sprintf("the model of the values: %v", err)
	}
	failed := r.err
	if c == callQueryRow && r.failed == "scan" && r.err == "no rows" {
		failed = ""
	}
	if failure := plan.Judge(stmttest.ValuesAnswer{Err: failed, Event: r.event}); failure != "" {
		return failure
	}
	plan.Kinds(reached)
	if failed != "" && r.failed != before {
		return fmt.Sprintf("an insert fails at the step %q", before)
	}
	if len(plan.Refusals) > 0 || len(plan.Failures) > 0 || plan.DefaultMessage != "" {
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
	if _, pool := o.(*sql.DB); tooBig && !pool {
		defer journaled(tb, o, s.Table)()
	}
	var want outcome
	if returns(s) {
		want = execByQuery(tb, o, single, first, [][]any{raw})
	} else {
		want = run(tb, o, single, first, [][]any{raw}, mattnText)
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

// valuesOpen judges the first row that s4ql gave of src, the insert s with expressions in VALUES and
// RETURNING, with the arguments args, whose rows [pair.openWrite] leaves open: no row fails.
func (p *pair) valuesOpen(src string, s *stmt.Insert, args []any, o runner) string {
	p.tb.Helper()
	err := errors.New("the transaction is read-only")
	var plan *stmttest.ValuesPlan
	if p.tx == nil || !p.tx.readOnly {
		plan, err = p.valuesPlan(src, s, boundArgs(args), o, false)
	}
	if err == nil {
		if failure := plan.Judge(stmttest.ValuesAnswer{}); failure != "" {
			err = errors.New(failure)
		}
	}
	if err != nil {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives a row, and %v", src, args, err)
	}
	plan.Kinds(func(kind string) { p.y.reached("values: " + kind) })
	return ""
}

// TestPair_insertValues runs inserts with expressions in VALUES through every call, and compares them
// with SQLite.
func TestPair_insertValues(t *testing.T) {
	w := newWorld(t)
	const table = "create table t (k int primary key, s text, at text not null default current_timestamp, b blob, n int default (2 * 3)) strict, without rowid"
	for _, pinned := range []bool{true, false} {
		for _, c := range calls {
			if c == callBegin || c == callBeginReadOnly || c == callCommit || c == callRollback {
				continue
			}
			t.Run(fmt.Sprint(c, ", pinned ", pinned), func(t *testing.T) {
				y := tally{}
				p := newPair(t, w, pinned, y)
				for _, s := range []struct {
					src  string
					args []any
				}{
					{table, nil},
					{"insert into t (k, s, at) values (1 + 1, 'm_' || lower('ABC'), current_timestamp)", nil},
					{"insert into t (k, s, b) values (?, 'id_' || lower(hex(randomblob(4))), randomblob(8)), (? + 1, ? || 'x', randomblob(? * 2)) returning k, s, at, b, n", []any{int64(3), int64(3), "a", int64(2)}},
					{"insert into t (k, n) values (5, -?), (-?, 1), (? - 1, 2)", []any{int64(1), int64(6), int64(5)}},
					{"insert into t (k, n) values (6, 1), (7, 1 / ?)", []any{int64(0)}},
					{"insert into t (k, n) values (6, 1 + ?)", []any{"a"}},
					{"insert into t (k, s) values (6, 1 + ?)", []any{int64(1)}},
					{"insert into t (k, at) values (6, lower(?))", []any{nil}},
					{"insert into t (k, n) values (1 + 1, 8), (9, 9) on conflict (k) do update set n = excluded.n + 1, s = excluded.s", nil},
					{"insert into t (k, s) values (2 * 1, 'a' || 'b') on conflict (k) do nothing returning *", nil},
					{"insert into t (k, s) values (2 * 1, 'a' || 'b') on conflict (k) do update set s = excluded.s returning *", nil},
					{"insert into t (k, n) values (10, k)", nil},
				} {
					call := c
					if s.src == table {
						call = callExec
					}
					_, failure := p.stepRuns(s.src, call, true, [][]any{s.args})
					is.Equal(t, "", failure)
				}
				is.True(t, y["reached: values: excluded.c of a computed value"] > 0, fmt.Sprint(y))
				is.Equal(t, "", p.finish())
				is.Equal(t, "", p.compareTables())
				p.close()
			})
		}
	}
}
