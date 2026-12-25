package drivercheck_test

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// insertsSelect reports whether s is an insert of the rows of a select.
func insertsSelect(s stmt.Statement) bool {
	insert, ok := s.(*stmt.Insert)
	return ok && insert.Select != nil
}

func (p *pair) selectedReached(kind string) {
	if !p.inserting {
		kind = "outside its profile: " + kind
	}
	p.y.reached("insertselect: " + kind)
}

// selectedPlan of the insert s of the text src, of the rows of a select, with the arguments args as SQLite binds them, on o, as
// [stmttest.PlanSelected] gives it for an insert that logged the event, or nil, through the pool in a transaction that is
// rolled back. SQLite's count of changes stays as it was.
func (p *pair) selectedPlan(src string, s *stmt.Insert, args []any, event map[string]string, o runner) (*stmttest.SelectedPlan, error) {
	tb := p.tb
	tb.Helper()
	if db, ok := o.(*sql.DB); ok {
		tx, err := db.BeginTx(tb.Context(), nil)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, tx.Rollback()) }()
		o = tx
	}
	defer keepChanges(tb, o)()
	table, _ := p.columnsIn(o, s.Table.Value)
	query := p.joinQuery(o)
	return stmttest.PlanSelected(firstStatement(src), s, args, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) }, table, 1_000_000_000, nil, event, query, query,
		func(src string, args []any) ([]string, int64, string) {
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

// selectedOutcome judges the run r of the call c of src, the insert s of the rows of a select, with the arguments args as SQLite
// binds them, and raw as the call gave them, on o, by [stmttest.SelectedPlan]. SQLite then runs the insert of the rows that the
// select gave, and must give what s4ql gives. It gives what is wrong, or "".
func (p *pair) selectedOutcome(src string, c call, s *stmt.Insert, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	before, _ := stages(c)
	first := firstStatement(src)
	if p.tx != nil && p.tx.readOnly {
		_, err := o.ExecContext(tb.Context(), first, raw...)
		if err == nil || r.failed != before || r.err != mattnText(tb, err) {
			return fmt.Sprintf("SQLite gives %v in the read-only transaction", err)
		}
		p.selectedReached("a read-only transaction")
		return ""
	}
	if r.notSupported() && p.join.Src == src && p.join.Refusal != "" {
		if r.failed != before {
			return fmt.Sprintf("a refusal comes at the step %q", before)
		}
		if why := p.join.JudgeAdvice(r.err, p.selectedReached); why != "" {
			return why
		}
		p.y.excused(excusedListedRefusal)
		return ""
	}
	if r.event == nil {
		return "the insert has no event"
	}
	// One run, prepared where it runs, as in [pair.listedWrite].
	single := c
	switch c {
	case callPrepareExecRuns, callStmtExec:
		single = callPrepareExec
	case callStmtQuery:
		single = callPrepareQuery
	}
	same := func(src string, raw []any) string {
		var want outcome
		if returns(s) {
			want = execByQuery(tb, o, single, src, [][]any{raw})
		} else {
			want = run(tb, o, single, src, [][]any{raw}, mattnText)
		}
		want.call, r.call = "", ""
		if c == callQueryRow && r.failed == "" && want.failed == "" && len(r.rows) == 1 && slices.Contains(want.rows, r.rows[0]) {
			want.rows = r.rows
		}
		if got, want := p.poolAffected(s, r), p.poolAffected(s, want); got.full() != want.full() {
			return fmt.Sprintf("SQLite gives %v", want.full())
		}
		return ""
	}
	if p.join.Src == src && p.join.Follows != "" && (r.failed == "" || r.err == "no rows") {
		p.selectedReached("advice followed: " + p.join.Follows)
	}
	plan, err := p.selectedPlan(src, s, args, r.event, o)
	if err != nil {
		if p.inserting && p.join.Follows == "" {
			return fmt.Sprintf("the model of the insert: %v", err)
		}
		p.selectedReached("not held by a model")
		return same(first, raw)
	}
	failed := r.err
	if c == callQueryRow && r.failed == "scan" && r.err == "no rows" {
		failed = ""
	}
	outcome, failure := plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: stmttest.ValuesAnswer{Err: failed, Event: r.event}})
	if failure != "" {
		return failure
	}
	plan.Kinds(outcome, func(n stmt.Name) string { table, _ := p.columnsIn(o, n.Value); return table }, p.selectedReached)
	if failed != "" && r.failed != before {
		return fmt.Sprintf("an insert fails at the step %q", before)
	}
	if outcome == nil || !outcome.Succeeds() {
		return ""
	}
	if text, bound := outcome.Flat(); text != "" {
		return same(text, bound)
	}
	return same(first, raw)
}

// selectedOne reports whether the rules give src, the insert s of the rows of a select, with the arguments args, one outcome on o
// whichever way the select is read, or none. An insert whose rows are left open has no event yet that says which one it was.
func (p *pair) selectedOne(src string, s *stmt.Insert, args []any, o runner) bool {
	p.tb.Helper()
	plan, err := p.selectedPlan(src, s, boundArgs(args), nil, o)
	if err != nil || len(plan.Outcomes) == 0 {
		return true
	}
	text, bound := plan.Outcomes[0].Flat()
	return !slices.ContainsFunc(plan.Outcomes, func(o stmttest.SelectedOutcome) bool {
		other, args := o.Flat()
		return other != text || !reflect.DeepEqual(args, bound)
	})
}

// selectedOpen judges the first row that s4ql gave of src, the insert s of the rows of a select with RETURNING, with the
// arguments args, whose rows [pair.openWrite] leaves open, on o: no row fails. It gives the text and the arguments of the
// insert that SQLite runs, and what is wrong, or "".
func (p *pair) selectedOpen(src string, s *stmt.Insert, args []any, o runner) (string, []any, string) {
	p.tb.Helper()
	fail := func(why any) (string, []any, string) {
		return "", nil, fmt.Sprintf("%q with the arguments %#v: s4ql gives a row, and %v", src, args, why)
	}
	if p.tx != nil && p.tx.readOnly {
		return fail("the transaction is read-only")
	}
	plan, err := p.selectedPlan(src, s, boundArgs(args), nil, o)
	if err != nil && (!p.inserting || p.join.Follows != "") {
		p.selectedReached("not held by a model")
		return firstStatement(src), args, ""
	}
	if err != nil {
		return fail(err)
	}
	outcome, failure := plan.Judge(stmttest.SelectedAnswer{})
	if failure != "" {
		return fail(failure)
	}
	plan.Kinds(outcome, func(n stmt.Name) string { table, _ := p.columnsIn(o, n.Value); return table }, p.selectedReached)
	text, bound := outcome.Flat()
	if text == "" {
		return fail("its select gives none")
	}
	return text, bound, ""
}

// TestPair_insertSelect runs inserts of the rows of a select through every call, and compares them with SQLite.
func TestPair_insertSelect(t *testing.T) {
	w := newWorld(t)
	setup := []string{
		"create table s (k int primary key, a int, x text) strict, without rowid",
		"create table t (k int primary key, a int not null default (3 + 4), x text default 'd') strict, without rowid",
		"insert into s values (1, 10, 'a'), (2, null, 'b'), (3, 30, null)",
	}
	for _, pinned := range []bool{true, false} {
		for _, c := range calls {
			if c == callBegin || c == callBeginReadOnly || c == callCommit || c == callRollback {
				continue
			}
			t.Run(fmt.Sprint(c, ", pinned ", pinned), func(t *testing.T) {
				y := tally{}
				p := newPair(t, w, pinned, y)
				p.inserting = true
				for _, src := range setup {
					_, failure := p.stepRuns(src, callExec, true, [][]any{nil})
					is.Equal(t, "", failure)
				}
				for _, s := range []struct {
					src  string
					args []any
				}{
					{"insert into t (k, x) select k, x from s where k < ? order by k returning *", []any{int64(3)}},
					{"insert into t (k, a) select k + 10, a from s where a > ? order by k", []any{int64(1)}},
					{"with q as (select k, a from s where a is not null) insert into t (a, k) select a, k from q where true order by k on conflict (k) do update set a = excluded.a + ? returning k, a", []any{int64(1)}},
					{"insert into t (k, x) select k + 20, x from t where k < 10 order by k", nil},
					{"insert into t (k, a) select k + 30, a from s order by k", nil},
					{"insert into t (k, a) select k + 30, 6 / (k - 2) from s order by k", nil},
					{"insert into t (k) select k, a from s order by k", nil},
					{"insert into t (k) select k from s where k > 9 returning k", nil},
				} {
					_, failure := p.stepRuns(s.src, c, true, [][]any{s.args})
					is.Equal(t, "", failure)
				}
				is.True(t, y["reached: insertselect: columns in another order"] > 0, fmt.Sprint(y))
				is.Equal(t, "", p.finish())
				is.Equal(t, "", p.compareTables())
				p.close()
			})
		}
	}
}
