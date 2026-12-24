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
	var results []stmt.ResultColumn
	var set []stmt.Assignment
	switch s := s.(type) {
	case *stmt.Select:
		results = s.Results
	case *stmt.Update:
		set = s.Set
	case *stmt.Delete:
	default:
		return false
	}
	return slices.ContainsFunc(results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprSubquery }) ||
		slices.ContainsFunc(set, func(a stmt.Assignment) bool { return a.Value.Subquery > 0 }) ||
		slices.ContainsFunc(stmttest.Leaves(onAndWhere(s)), func(c stmt.Condition) bool { return c.Not }) ||
		stmttest.Correlated(s, func(n stmt.Name) []stmttest.TableColumn {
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
		var err error
		switch {
		case isSelect && sel.Table.Raw == "", !isSelect && p.readOnly:
			err = fmt.Errorf("no table to read")
		case isSelect && sel.Distinct:
			err = fmt.Errorf("DISTINCT")
		case isSelect:
			_, err = stmttest.PlanJoin(o.named(t, sel), args, o.joinTables(t, sel), nil, o.joinRows(t))
		default:
			_, err = orWriteOf(t, o, c.Src, args, s, nil)
		}
		if err == nil && (p.correlated || !p.typeRefused(c, s)) {
			if isSelect {
				if c.Query {
					return p.checkJoinModel(c, sel)
				}
			} else {
				return p.checkFilterWrite(c, s)
			}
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
		if c.Refusal == "" {
			return fmt.Sprintf("%q with %#v: the engine refuses it: %v", c.Src, c.Args, p.last.message)
		}
		failure = judgeAdvice(c, p.last, func(kind string) { p.count("correlated: " + kind) })
	}
	return failure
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
