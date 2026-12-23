package drivercheck_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// joined reports whether s is a select from two tables, or one with an OR, which [pair.joinOutcome]
// judges.
func joined(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && (sel.Join.On != nil || stmttest.HasOr(sel))
}

// judgeAdvice of the outcome got of the generated join that runs, as [stmttest.Call.JudgeAdvice] says.
func (p *pair) judgeAdvice(got outcome) string {
	refused := ""
	if got.notSupported() {
		refused = got.err
	} else if p.join.Supported {
		// An index may serve the join by now.
		return ""
	}
	return p.join.JudgeAdvice(refused, p.joinReached(p.join.Src))
}

// joinReached counts what the text src reached, of an OR where it has one or stands for one.
func (p *pair) joinReached(src string) func(string) {
	what := "joins: "
	if s, _ := stmt.Check(src); s != nil && stmttest.HasOr(s) || p.ors {
		what = "or: "
	}
	return func(kind string) { p.y.reached(what + kind) }
}

// joinOutcome judges the run r of the call c of src, the join s, with the arguments args as SQLite binds
// them, and raw as the call gave them, on o, by [stmttest.JoinModel], with its columns as SQLite has
// them. A QueryRow reads up to the first row. It gives what is wrong, or "".
func (p *pair) joinOutcome(src string, c call, s *stmt.Select, args, raw []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	side := func(n stmt.Name) stmttest.JoinTable {
		if n.Raw == "" {
			return stmttest.JoinTable{}
		}
		columns, indexes := p.tableOf(n.Value, o)
		return stmttest.JoinTable{Columns: columns, Indexes: indexes}
	}
	m, err := stmttest.PlanJoin(s, args, side(s.Table), side(s.Join.Table), nil, p.joinQuery(o))
	if err != nil {
		return fmt.Sprintf("the model of joins does not hold it: %v", err)
	}
	got := stmttest.JoinOutcome{Event: r.event, First: c == callQueryRow}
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
		if m.Failed != "" {
			want = before
		}
	}
	if r.failed != want {
		return fmt.Sprintf("a join that fails so fails at the step %q", want)
	}
	failure, err := m.Judge(got, p.joinReached(src))
	switch {
	case err != nil:
		return fmt.Sprintf("the model of joins fails: %v", err)
	case failure != "":
		return failure
	case r.notSupported():
		p.y.excused(excusedListedRefusal)
		return ""
	case r.failed == "" && p.join.Follows != "":
		p.joinReached(src)("advice followed: " + p.join.Follows)
	}
	return p.listedColumns(src, c, args, raw, r, o)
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
			default:
				values = append(values, value)
			}
			rest = rest[len(quoted):]
		}
		texts = append(texts, strings.Join(values, ","))
	}
	return texts
}

func TestPair_joins(t *testing.T) {
	t.Run("should take an error of a join that runs again in another direction", func(t *testing.T) {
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
		// Backward, the row that divides by zero is the first for a while. Each direction is a draw, so the
		// query runs until it gives a row and then fails when it runs again, which leaves no rows open.
		reached := 0
		for range 1000 {
			got := step("select a.k, b.k, 6 / b.h from a join b on b.k = a.k order by b.k, a.k limit 1", callQueryOpen)
			if got.failed == "" && len(got.rows) == 1 && p.tx.sRows == nil {
				reached++
			}
			step("select k from a", callQuery)
			if reached > 0 {
				break
			}
		}
		is.True(t, reached > 0, "no query failed when it ran again")
		step("", callCommit)
	})
}
