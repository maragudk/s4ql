package drivercheck_test

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// eventLog associates the event of a statement with its own call, including a query
// that stays open while another statement runs on a different connection.
type eventLog struct{}

// eventContext gives a context whose statement puts the attributes of its event into event, if src is
// a select or an insert of the rows of one, or has a RETURNING, a GROUP BY, a DISTINCT, a join, an OR, a LIKE, a subquery, which a select over a body
// has, or an ORDER BY.
func eventContext(ctx context.Context, src string, event *map[string]string) context.Context {
	if text := strings.ToLower(src); !strings.HasPrefix(text, "select ") && !strings.Contains(text, "group") && !strings.Contains(text, "join") && !strings.Contains(text, "distinct") && !strings.Contains(text, " or ") && !strings.Contains(text, " like ") && !strings.Contains(text, " order ") && !strings.Contains(text, "(select") && (!strings.Contains(text, "insert") || !strings.Contains(text, "select")) && !strings.Contains(text, "returning") {
		return ctx
	}
	*event = map[string]string{}
	return context.WithValue(ctx, eventLog{}, *event)
}

func (eventLog) Enabled(ctx context.Context, _ slog.Level) bool { return ctx.Value(eventLog{}) != nil }
func (g eventLog) WithAttrs([]slog.Attr) slog.Handler           { return g }
func (g eventLog) WithGroup(string) slog.Handler                { return g }
func (eventLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "statement" {
		r.Attrs(func(a slog.Attr) bool {
			ctx.Value(eventLog{}).(map[string]string)[a.Key] = a.Value.String()
			return true
		})
	}
	return nil
}

func (p *pair) groupedScalar(src string, s stmt.Statement, j int, q stmt.Select, args []any, o runner) (stmt.Term, *stmttest.Failure, string, bool) {
	p.tb.Helper()
	q = stmttest.ScalarGroups(src, q)
	cols, ix := p.tableOf(q.Table.Value, o)
	q = *stmttest.Named(&q, cols)
	plan, err := stmttest.PlanGroups(&q, args, cols, ix, nil, false)
	is.NotError(p.tb, err)
	result, err := plan.Groups(src, &q, args, cols, 2, p.walkQuery(o))
	is.NotError(p.tb, err)
	if result.Failure != nil {
		return stmt.Term{}, result.Failure, "final", false
	}
	switch result.Rows {
	case 0:
		return stmttest.LiteralTerm(nil), nil, "", true
	case 1:
		plan.RankedScalarKind(s, q, result, p.y.reached)
		row := result.Queries[0]
		var v any
		is.NotError(p.tb, o.QueryRowContext(p.tb.Context(), row.SQL, row.Args...).Scan(&v))
		return stmttest.LiteralTerm(v), nil, "", false
	default:
		f := stmttest.GroupCardinalityError(s, j)
		return stmt.Term{}, &f, "", false
	}
}

// grouped compares the order as a whole, including the scans
// of every row before an error. QueryRow stops at its first result.
func (p *pair) grouped(src string, c call, q *stmt.Select, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	if stmttest.HasExpression(&stmt.Select{Table: q.Table, Where: q.Where}) {
		return p.groupedAfterComputed(src, c, r, raw, o)
	}
	cols, ix := p.tableOf(q.Table.Value, o)
	q = stmttest.Named(q, cols)
	plan, err := stmttest.PlanGroups(q, args, cols, ix, nil, false)
	is.NotError(p.tb, err)
	maxRows := math.MaxInt
	if c == callQueryRow {
		maxRows = 1
	}
	result, err := plan.Groups(src, q, args, cols, maxRows, p.walkQuery(o))
	if err != nil && strings.HasSuffix(err.Error(), sumOverflow) {
		// A sum overflows in SQLite, which gives the rules no row then to look at.
		want := run(p.tb, o, c, src, [][]any{raw}, mattnText)
		if r.err != want.err || !slices.Equal(r.rows, want.rows) {
			return fmt.Sprintf("SQLite gives %v", want)
		}
		return ""
	}
	is.NotError(p.tb, err, src)
	var want outcome
	for _, row := range result.Queries {
		got := run(p.tb, o, callQuery, row.SQL, [][]any{row.Args}, mattnText)
		is.Equal(p.tb, "", got.failed, row.SQL)
		want.rows = append(want.rows, got.rows...)
		want.scans = append(want.scans, got.scans...)
	}
	is.Equal(p.tb, result.Rows, len(want.rows), src)
	_, at := stages(c)
	if f := result.Failure; f != nil {
		failure := r
		failure.before = nil
		if !gaveFailure(failure, at, *f) || at == "rows" && !slices.Equal(r.before, want.pairs()) {
			return fmt.Sprintf("want %v after %v, got %v after %v", f, want.pairs(), r.err, r.before)
		}
	} else if _, why := p.listedGiven(src, c, args, raw, r, nil, nil, want, -1, o); why != "" {
		return why
	}
	if at == "rows" {
		plan.GroupKinds(q, result, p.groupWrote(o), p.y.reached)
	}
	return ""
}

// sumOverflow is SQLite's error for a sum of integers that overflows.
const sumOverflow = "1/1: integer overflow"

// groupedAfterComputed judges the outcome r of a grouped query whose WHERE computes a value, which the plan
// of the groups does not hold: its rows must be SQLite's in their order, with its values of their Go types,
// and the first of them for a query row. An error is not judged, but for an internal one.
func (p *pair) groupedAfterComputed(src string, c call, r outcome, raw []any, o runner) string {
	p.tb.Helper()
	if strings.Contains(r.err, "internal error") {
		return r.err
	}
	if r.failed != "" {
		return ""
	}
	want := run(p.tb, o, callQuery, src, [][]any{raw}, mattnText)
	if want.failed != "" {
		return fmt.Sprintf("SQLite gives %v", want)
	}
	got, rows := r.rows, want.rows
	if len(r.scans) == len(r.rows) {
		got, rows = r.pairs(), want.pairs()
	}
	if c == callQueryRow {
		rows = rows[:min(1, len(rows))]
	}
	if !slices.Equal(got, rows) {
		return fmt.Sprintf("the rows are %v, and SQLite's %v", got, rows)
	}
	return ""
}

func TestPair_groups(t *testing.T) {
	t.Run("should check the complete order and the prefix visible through QueryRow", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, tally{})
		defer p.close()
		for _, src := range []string{"create table t(k int primary key,g int,v int) strict, without rowid", "create index ix on t(g desc)", "insert into t values(1,1,1)", "insert into t values(2,2,0)"} {
			_, failure := p.step(src, callExec, true)
			is.Equal(t, "", failure, src)
		}
		for _, c := range []call{callExec, callQuery, callQueryRow} {
			for _, src := range []string{
				"select g from t group by g order by g",
				"select g as part, g + sum(g) as total from t group by g order by part",
				"select g,count(*) from t group by g having g not in (2,3) order by g",
				"select g,count(*) from t group by g",
				"select g,count(*) from t group by g having 1 / min(v) > 0",
				"select g,count(*) as n from t group by g order by n desc",
				"select g+1 as a,count(*) from t group by g+1 order by a desc limit 1",
				"select g+1,count(*) from t group by g+1 order by count(*)",
				"select v*0.0,v*0.0,min(k) from t group by v*0.0",
				"select count(*) from t group by 1/v",
				"select k from t where k=(select max(k) from t group by g+1 order by count(*),g+1 limit 1)",
				"select k from t where k=(select max(k) from t group by g+1 order by g+1)",
				"select k from t where k=(select max(k) from t group by g)",
				"select k from t where k=(select g from t group by g)",
				"select g,count(*) from t where k=1 group by g",
				"select g,count(*) from t where k is null group by g",
			} {
				got, failure := p.step(src, c, true)
				is.Equal(t, "", failure, src)
				if c != callQuery {
					continue
				}
				s, err := stmt.Check(src)
				is.NotError(t, err)
				if len(got.rows) > 1 {
					wrong := got
					wrong.rows, wrong.scans = slices.Clone(got.rows), slices.Clone(got.scans)
					slices.Reverse(wrong.rows)
					slices.Reverse(wrong.scans)
					is.True(t, p.listedOutcome(src, c, s, nil, nil, wrong, p.o) != "", src)
				}
				if got.failed != "" {
					got.before = []string{"wrong"}
				} else {
					got.rows = append(got.rows, "wrong")
					got.scans = append(got.scans, "wrong")
				}
				is.True(t, p.listedOutcome(src, c, s, nil, nil, got, p.o) != "", src)
			}
		}
	})
}

func (p *pair) groupWrote(o runner) bool {
	_, inTransaction := o.(inTx)
	return p.tx != nil && (inTransaction || p.pinned) && !p.tx.readOnly && p.tx.written
}
