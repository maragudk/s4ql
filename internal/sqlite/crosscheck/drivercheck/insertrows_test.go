package drivercheck_test

import (
	"database/sql"
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// reachRows counts what the insert s of several rows through the call of got, with the arguments of
// each run, reaches: its outcome, and whether it runs by its shape and by its call, and for the first run, before which o
// has the tables, which row fails, but for a statement that SQLite alone takes, and whether one meets a row that an earlier one wrote.
func (p *pair) reachRows(src string, s *stmt.Insert, runs [][]any, got outcome, o runner, count func(string)) {
	p.tb.Helper()
	shape := stmttest.InsertShape(s)
	for i, r := range got.runs() {
		kind := "ok"
		switch {
		case r.notSupported():
			kind = "not supported"
		case r.failed != "":
			kind = messageKind(r.err)
		}
		count("rows: insert: " + kind)
		count("rows: " + shape + ": " + map[bool]string{true: "ok", false: "fails"}[r.failed == ""])
		count("rows: through " + string(got.call) + ": " + map[bool]string{true: "ok", false: "fails"}[r.failed == ""])
		if i > 0 || i >= len(runs) || !reaches(src, runs[i]) || p.tx != nil && p.tx.readOnly || r.notSupported() || evaluated(r) {
			continue
		}
		ps, err := o.PrepareContext(p.tb.Context(), firstStatement(src))
		if err != nil {
			continue
		}
		is.NotError(p.tb, ps.Close())
		if _, columns := p.columnsIn(o, s.Table.Value); columns != nil {
			if _, ok := p.insertQuotedMissing(columns, s, o); ok {
				continue
			}
		}
		w := p.walkRows(src, s, runs[i], o, nil)
		switch {
		case w.Failed == 1:
			count("rows: fails on the first row: " + kind)
		case w.Failed > 1:
			count("rows: fails on a later row: " + kind)
		case w.Met > 0:
			count("rows: " + shape + " whose row meets an earlier one")
		}
	}
}

// walkRows is [stmttest.WalkInsert] of the insert s of several rows of the text src, with the
// arguments args, on o, through the pool in a transaction that is rolled back. stop, if not nil, gets
// each row with the runner that has the rows before it. SQLite's count of changes stays as it was.
func (p *pair) walkRows(src string, s *stmt.Insert, args []any, o runner, stop func(r stmttest.InsertRow, o runner) bool) stmttest.InsertWalk {
	tb := p.tb
	tb.Helper()
	if db, ok := o.(*sql.DB); ok {
		tx, err := db.BeginTx(tb.Context(), nil)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, tx.Rollback()) }()
		o = tx
	}
	defer keepChanges(tb, o)()
	rows, err := stmttest.InsertRows(s, src, boundArgs(args))
	is.NotError(tb, err)
	_, columns := p.columnsIn(o, s.Table.Value)
	query := p.joinQuery(o)
	w, err := stmttest.WalkInsert(rows, stmttest.KeyNames(columns), func(src string, args []any) ([]string, int64, string) {
		first, _ := stmttest.Unserved(firstStatement(src))
		given, err := query(first, args)
		if err != nil {
			return nil, 0, err.Error()
		}
		var n int64
		is.NotError(tb, o.QueryRowContext(tb.Context(), "select changes()").Scan(&n))
		return given, n, ""
	}, func(r stmttest.InsertRow) (bool, string) {
		return stop != nil && stop(r, o), ""
	})
	is.NotError(tb, err)
	return w
}

// rowsQuirk is [pair.upsertQuirk] of the upsert s of several rows: whether SQLite shows the quirk of an
// operator for the first row that shows any, on the table as the rows before it leave it, that of e if
// it is not nil, and whether e is at an operator of the statement.
func (p *pair) rowsQuirk(src string, s *stmt.Insert, columns []stmttest.TableColumn, args []any, e *expr.Error, o runner) (quirk, at bool) {
	p.tb.Helper()
	p.walkRows(src, s, args, o, func(r stmttest.InsertRow, o runner) bool {
		fails, _ := p.upsertQuirk(r.Src, r.S, columns, r.Args, nil, o)
		if e == nil {
			quirk = fails
			return fails
		}
		alone := *e
		alone.Span.Start, alone.Span.End = e.Span.Start+r.Shift, e.Span.End+r.Shift
		quirk, at = p.upsertQuirk(r.Src, r.S, columns, r.Args, &alone, o)
		return fails
	})
	return quirk, at
}

// TestPair_insertRows runs inserts of several rows through every call, and compares them with SQLite.
func TestPair_insertRows(t *testing.T) {
	w := newWorld(t)
	const table = "create table t (k int primary key, v text not null default ('m_' || lower(hex(randomblob(4)))), n int) strict, without rowid"
	for _, pinned := range []bool{true, false} {
		for _, c := range calls {
			if c == callBegin || c == callBeginReadOnly || c == callCommit || c == callRollback {
				continue
			}
			t.Run(fmt.Sprint(c, ", pinned ", pinned), func(t *testing.T) {
				p := newPair(t, w, pinned, tally{})
				for _, s := range []struct {
					src       string
					args      []any
					supported bool
				}{
					{table, nil, true},
					{"insert into t (k, n) values (1, 10), (2, ?), (3, null)", []any{int64(20)}, true},
					{"insert into t (k, n) values (4, 1), (?, 2), (4, 3)", []any{int64(5)}, true},
					{"insert into t (k, v) values (6, 'a'), (7, null)", nil, true},
					{"insert into t (k, v) values (6, 'a'), (7)", nil, true},
					{"insert into t (k, n) values (8, ?), (?, 9) returning n, k", []any{int64(8), int64(9)}, true},
					{"insert into t (k, n) values (8, 1), (10, 2), (10, 3) on conflict (k) do nothing returning *", nil, true},
					{"insert into t (k, n) values (10, 5), (11, 6), (11, 7) on conflict (k) do update set n = n + excluded.n where excluded.n > ? returning k, n", []any{int64(5)}, true},
					{"insert into t (k, n) values (12, 1), (12, 0) on conflict (k) do update set n = 1 / excluded.n", nil, true},
					{"insert into t (k, n) values (13, 1), (14, 'a')", nil, false},
				} {
					call := c
					if s.src == table {
						call = callExec
					}
					_, failure := p.stepRuns(s.src, call, s.supported, [][]any{s.args})
					is.Equal(t, "", failure)
				}
				is.Equal(t, "", p.finish())
				is.Equal(t, "", p.compareTables())
				p.close()
			})
		}
	}
}
