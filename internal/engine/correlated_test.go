package engine_test

import (
	"fmt"
	"slices"
	"testing"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// lateral reports whether s, on the tables of o, has a form that [pair.checkLateral] judges: a correlated
// subquery, a scalar subquery in the select list or in SET, or NOT EXISTS.
func lateral(t testing.TB, o *oracle, s stmt.Statement) bool {
	t.Helper()
	return stmttest.Lateral(s, func(n stmt.Name) []stmttest.TableColumn {
		_, columns := o.columns(t, n.Value)
		return columns
	})
}

// checkLateral runs the call c of the statement s, which [lateral] reports, on both instances of the pair and
// compares each with SQLite: by [stmttest.JoinModel] or [stmttest.OrWrite] where that holds s, and else by
// its rows, and their order where ORDER BY is total, its error, and its changes. In a sequence of
// [stmttest.CorrelatedSubqueries] no statement is refused that the profile does not draw for its refusal.
func (p *pair) checkLateral(c stmttest.Call, s stmt.Statement) string {
	t, o := p.t, p.o
	t.Helper()
	args := oracleArgs(c.Args)
	sel, isSelect := s.(*stmt.Select)
	if len(args) == s.Parameters() && !slices.ContainsFunc(unnamed(c.Args), func(a any) bool { return refusal(a) != "" }) && o.prepare(t, c.Src) == nil {
		held := false
		if isSelect {
			held = holdsLateral(t, o, c, sel)
		} else if !p.readOnly {
			_, err := orWriteOf(t, o, c.Src, args, s, nil)
			held = err == nil
		}
		switch {
		case !held, !p.correlated && p.typeRefused(c, s):
		case !isSelect:
			return p.checkFilterWrite(c, s)
		case c.Query:
			return p.checkJoinModel(c, sel)
		}
	}
	failure := p.checkValues(c, s)
	if failure == "" && isSelect && sel.Table.Raw != "" && p.last.err != "not supported" {
		total := o.prepare(t, c.Src) == nil && !sel.Distinct && stmttest.TotalJoinOrder(sel, o.joinTables(t, sel))
		if failure = p.unmodelled(c, p.last, total); failure == "" && p.last.err == "" {
			p.count("correlated: select beyond the model")
		}
	}
	if failure == "" && p.last.err == "not supported" && p.correlated {
		failure = judgeLateralAdvice(c, p.last, func(kind string) { p.count("correlated: " + kind) })
	}
	return failure
}

// holdsLateral reports whether [stmttest.JoinModel] holds the select s of the call c on the tables of o.
// It holds one that SQLite does not prepare, which has SQLite's error.
func holdsLateral(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select) bool {
	t.Helper()
	args := oracleArgs(c.Args)
	if s.Table.Raw == "" || s.Distinct || s.Body != nil || len(args) != s.Parameters() {
		return false
	}
	if o.prepare(t, c.Src) != nil {
		return true
	}
	_, err := stmttest.PlanJoin(o.named(t, s), args, o.joinTables(t, s), nil, o.joinRows(t))
	return err == nil
}

// judgeLateralAdvice is [judgeAdvice] for a statement of [stmttest.CorrelatedSubqueries], which draws each
// refusal with its advice.
func judgeLateralAdvice(c stmttest.Call, got answer, count func(string)) string {
	if got.err == "not supported" && c.Refusal == "" {
		return fmt.Sprintf("%q with %#v: the engine refuses it: %v", c.Src, c.Args, got.message)
	}
	return judgeAdvice(c, got, count)
}

// typeRefused reports whether the instance refuses the statement s of the call c for its types, which no model
// knows. Only a select is asked, which changes nothing.
func (p *pair) typeRefused(c stmttest.Call, s stmt.Statement) bool {
	if _, ok := s.(*stmt.Select); !ok || !c.Query {
		return true
	}
	a := p.i.queryValues(c.Src, values(c.Args))
	return a.err == "not supported"
}
