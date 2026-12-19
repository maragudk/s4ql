package drivercheck_test

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func (p *pair) groupedScalar(s stmt.Statement, j int, q stmt.Select, args []any, o runner) (stmt.Term, *stmttest.Failure, string, bool) {
	p.tb.Helper()
	if !q.Limited() {
		q.OrderBy = nil
	}
	cols, ix := p.tableOf(q.Table.Value, o)
	plan, err := stmttest.PlanGroups(&q, args, cols, ix, nil, false)
	is.NotError(p.tb, err)
	result, err := plan.Groups(&q, args, cols, false, 2, p.walkQuery(o))
	is.NotError(p.tb, err)
	if result.Failure != nil {
		return stmt.Term{}, result.Failure, "final", false
	}
	switch len(result.Rows) {
	case 0:
		return stmttest.LiteralTerm(nil), nil, "", true
	case 1:
		row := result.Rows[0]
		var v any
		is.NotError(p.tb, o.QueryRowContext(p.tb.Context(), row.SQL, row.Args...).Scan(&v))
		return stmttest.LiteralTerm(v), nil, "", false
	default:
		f := stmttest.GroupCardinalityError(s, j)
		return stmt.Term{}, &f, "", false
	}
}

// grouped compares each possible order as a whole, including the scans
// of every row before an error. QueryRow stops at its first result.
func (p *pair) grouped(src string, c call, q *stmt.Select, args, raw []any, r outcome, o runner) string {
	p.tb.Helper()
	cols, ix := p.tableOf(q.Table.Value, o)
	plan, err := stmttest.PlanGroups(q, args, cols, ix, nil, false)
	is.NotError(p.tb, err)
	maxRows := math.MaxInt
	if c == callQueryRow {
		maxRows = 1
	}
	var reasons []string
	for _, back := range []bool{false, true} {
		if back && len(plan.By) == plan.Explicit {
			break
		}
		result, err := plan.Groups(q, args, cols, back, maxRows, p.walkQuery(o))
		is.NotError(p.tb, err, src)
		var want outcome
		for _, row := range result.Rows {
			got := run(p.tb, o, callQuery, row.SQL, [][]any{row.Args}, mattnText)
			is.Equal(p.tb, "", got.failed, row.SQL)
			is.Equal(p.tb, 1, len(got.rows), row.SQL)
			want.rows = append(want.rows, got.rows...)
			want.scans = append(want.scans, got.scans...)
		}
		if f := result.Failure; f != nil {
			_, at := stages(c)
			failure := r
			failure.before = nil
			if !gaveFailure(failure, at, *f) || at == "rows" && !slices.Equal(r.before, want.pairs()) {
				reasons = append(reasons, fmt.Sprintf("backward %v: want %v after %v, got %v after %v", back, f, want.pairs(), r.err, r.before))
				continue
			}
		} else if _, why := p.listedGiven(src, c, args, raw, r, nil, nil, want, -1, o); why != "" {
			reasons = append(reasons, why)
			continue
		}
		if _, at := stages(c); at == "rows" {
			plan.GroupKinds(q, result, back, p.groupWrote(o), p.y.reached)
		}
		return ""
	}
	return fmt.Sprintf("no matching group order: %v", reasons)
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
			for _, src := range []string{"select g,count(*) from t group by g", "select g,count(*) from t group by g having 1 / min(v) > 0", "select k from t where k=(select max(k) from t group by g)"} {
				got, failure := p.step(src, c, true)
				is.Equal(t, "", failure, src)
				if c != callQuery {
					continue
				}
				s, err := stmt.Check(src)
				is.NotError(t, err)
				if got.failed != "" {
					got.before = []string{"wrong"}
				} else {
					got.rows[0] = "wrong"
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
