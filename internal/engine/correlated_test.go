package engine_test

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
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
			failure := p.checkFilterWrite(c, s)
			if failure == "" && p.last.err == "" && p.correlated && c.Follows != "" {
				p.count("correlated: advice followed: " + c.Follows)
			}
			return failure
		case c.Query:
			return p.checkJoinModel(c, sel)
		}
	}
	failure := p.checkValues(c, s)
	if failure == "" && isSelect && sel.Table.Raw != "" && p.last.err != "not supported" {
		if failure = p.beyondModel(c); failure == "" && p.last.err == "" {
			p.count("correlated: select beyond the model")
		}
	}
	if failure == "" && p.last.err == "" && p.correlated && c.Follows != "" {
		p.count("correlated: advice followed: " + c.Follows)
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

func TestEngine_correlated(t *testing.T) {
	t.Run("should give SQLite's answer in each place of a select", func(t *testing.T) {
		d := newDuo(t, 0, append(slices.Clone(inSubquerySetUp), "create index u_t on u (t)")...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// EXISTS and NOT EXISTS in WHERE, beside other conditions, and where the compared column is NULL.
			{"select k from t where exists (select 1 from u where u.t = t.k)", nil},
			{"select k from t where not exists (select 1 from u where u.t = t.k)", nil},
			{"select k from t where exists (select * from u where u.a = t.a)", nil},
			{"select k from t where not exists (select * from u where u.a = t.a)", nil},
			{"select k from t where n > 1 and not exists (select u.k from u where u.t = t.n and u.k > ?) and k < ?", []any{int64(1), int64(9)}},
			{"select k from t where n = 3 or exists (select 1 from u where u.s = t.s and u.t = t.n)", nil},
			{"select k from t where not exists (select 1 from u where u.s = t.s) or a is null", nil},
			{"select k from t where exists (select t.s from u)", nil},
			{"select k from t where exists (select 1 from e where e.k = t.k)", nil},
			{"select k from t where not exists (select 1 from e where e.k = t.k)", nil},
			{"select k from t where exists (select 1 from u where u.r = t.r)", nil},
			{"select k from t where exists (select 1 from u where u.b = t.b)", nil},
			{"select k from t where exists (select 1 from u where u.s like t.s)", nil},
			// A column of the statement beside an aggregate, a GROUP BY, or in a HAVING, also of IN, and without a row.
			{"select k, (select coalesce(max(u.a), t.n) from u where u.t = t.n) from t", nil},
			{"select k, (select t.k + count(*) from u where u.t = 77) from t", nil},
			{"select k, (select t.k + max(u.a) from u where u.t = t.n group by u.s order by u.s limit 1) from t", nil},
			{"select k from t where n in (select t.n - count(*) + 1 from u where u.t = t.n)", nil},
			{"select k from t where a in (select u.a from u group by u.a having count(*) >= t.k)", nil},
			{"select k from t where n not in (select t.k from u group by u.t having max(u.k) > t.n)", nil},
			{"select k from t where exists (select 1 from u where case when u.t = t.n then 1 else 0 end = 1)", nil},
			// A scalar subquery as a value of WHERE, on both sides, and without a row.
			{"select k from t where 1 < (select count(*) from u where u.a = t.a)", nil},
			{"select k from t where (select count(*) from u where u.a = t.a) = 0", nil},
			{"select k from t where a = (select max(a) from u where u.t = t.n)", nil},
			{"select k from t where (select max(k) from u where u.t = t.n) is null", nil},
			{"select k from t where (select max(k) from u where u.t = t.n) in (2, 3)", nil},
			{"select k from t where s = (select s from u where u.a = t.a order by k desc limit 1)", nil},
			{"select k from t where (select u.k from u where u.k = t.k) = k", nil},
			{"select k from t where n < (select count(distinct a) from u where u.t <= t.n)", nil},
			// A result column.
			{"select k, (select count(*) from u where u.a = t.a) from t", nil},
			{"select k, (select u.s from u where u.t = t.n order by u.r, u.k limit 1) as first from t", nil},
			{"select k, (select u.s from u where u.t = t.n order by u.k desc limit 1) as last from t order by last, k", nil},
			{"select k, exists (select 1 from u where u.t = t.k) from t", nil},
			{"select k, (select t.s from u where u.t = t.n order by u.k limit 1) from t", nil},
			{"select (select sum(u.a + t.k) from u where u.t = t.n), (select min(r) from u where u.k < t.k) from t", nil},
			{"select k, (select u.a from u where u.t = t.n group by u.a having count(*) > 1 order by u.a limit 1) from t", nil},
			// IN and NOT IN.
			{"select k from t where a in (select a from u where u.k = t.k)", nil},
			{"select k from t where a not in (select a from u where u.k = t.k)", nil},
			{"select k from t where a in (select a as z from u where u.k = t.k order by z)", nil},
			{"select k from t where a in (select max(a) from u where u.t = t.n)", nil},
			{"select k from t where a not in (select max(a) from u where u.t = t.n)", nil},
			{"select k from t where a in (select a from u where u.k >= t.k order by u.k limit 1)", nil},
			{"select k from t where a in (select x.a from u x join u z on z.k = x.k where x.k = t.k)", nil},
			{"select k from t where n > 1 or a in (select a from u where u.k = t.k)", nil},
			{"select k from t where 10 not in (select a from u where u.k = t.k)", nil},
			{"select k from t where a + 1 not in (select a + 1 from u where u.k = t.k)", nil},
			{"select k from t where n in (select t.k from u)", nil},
			{"select k from t where n in (select k in (1, 2) from u where u.k = t.k)", nil},
			{"select k from t where a not in (select u.t from u where u.k = t.k)", nil},
			{"select x.k from t x join u y on y.k = x.k and x.a in (select a from u where u.k = x.k)", nil},
			{"select k from t where a in (select max(a) from u where u.k > t.k) order by k desc limit 1", nil},
			{"select count(*) from t where a in (select a from u where u.k = t.k)", nil},
			{"select k from t where a not in (select a from u where u.k > t.k)", nil},
			{"select k from t where a not in (select a from u where t.n = 1)", nil},
			{"select k from t where k not in (select k from u where u.k = t.k) order by k limit 1", nil},
			{"select t.k, u.k from t left join u on u.t = t.n and u.a in (select a from e where e.k = t.k) where u.k is null", nil},
			{"select t.k, u.k, w.k from t left join u on u.t = t.n and u.a in (select a from e where e.k = t.k) left join t w on w.k = u.k where w.k is null or t.k > 0", nil},
			{"select t.k, x.k, u.k from t join t x on x.k > 0 left join u on u.k = x.k and u.k in (select e.k from e where e.k = t.k) where x.k = t.k and (u.k is null or x.k > 0)", nil},
			{"select t.k, u.k, w.k from t left join u on u.k = t.k left join t w on w.k = t.k and w.k not in (select a from e where e.k = u.k or e.a = 77)", nil},
			{"select t.k, u.k, w.k from t left join u on u.k = t.k and u.k in (select k from e where e.k = t.k + 99) left join t w on w.k = u.k", nil},
			{"select k from t where k in (select u.k from u left join e on e.k = u.k left join u w on w.k = u.k and w.k > t.n)", nil},
			{"select k from t where a in (select a from u where u.k = t.k and (u.t > t.k or u.k = 1))", nil},
			{"select k from t where a * 2 in (select a * 2 from u where u.k >= t.k)", nil},
			// A join, whose rows name both tables, and the two places of a condition of a left join.
			{"select x.k, y.k from t x join u y on y.t = x.n where exists (select 1 from u where u.k = y.k and u.a = x.a)", nil},
			{"select x.k, y.k from t x join u y on y.t = x.n and not exists (select 1 from u where u.k > y.k and u.a = x.a)", nil},
			{"select x.k, y.k from t x left join u y on y.t = x.n and y.a in (select a from u where u.k < x.k)", nil},
			{"select x.k, y.k from t x left join u y on y.t = x.n where not exists (select 1 from u where u.t = y.k)", nil},
			{"select x.k, y.k, (select count(*) from u where u.a = x.a and u.k <> y.k) from t x left join u y on y.t = x.n", nil},
			{"select x.k, y.k, z.k from t x join u y on y.t = x.n join t z on z.k = y.k and z.a = (select max(a) from u where u.t = x.n)", nil},
			// Beside an aggregate and GROUP BY, and DISTINCT, in WHERE.
			{"select count(*), sum(k) from t where not exists (select 1 from u where u.t = t.k)", nil},
			{"select n, count(*) from t where exists (select 1 from u where u.a = t.a) group by n", nil},
			{"select distinct n from t where not exists (select 1 from u where u.a = t.a)", nil},
			// A body as the table around the subquery.
			{"with x as (select k, a from t where n < 3) select k, (select count(*) from u where u.a = x.a) from x where not exists (select 1 from u where u.k = x.k)", nil},
			{"select x.k from (select k as k, (select max(u.k) from u where u.a = t.a) as m from t) as x where x.m > 1", nil},
		} {
			d.draws(false, c.src, c.args...)
		}
	})

	t.Run("should give the subqueries of the select list the row's values beside a window function", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			"select k, (select count(*) from u where u.a = t.a), count(*) over () from t order by k",
			"select k, exists (select 1 from u where u.t = t.n), count(*) over () from t order by k",
			"select k, (select max(u.k) from u where u.t = t.n), row_number() over (order by k desc) from t order by k",
			"select k, (select max(u.k) from u where u.t = t.n) as m, row_number() over (partition by s order by k) from t order by m desc, k limit 3",
			"select x.k, x.c from (select k, (select count(*) from u where u.a = t.a) as c, row_number() over (partition by n order by k) as r from t) as x where x.r = 1 order by x.k",
			"select x.k, y.k, (select count(*) from u where u.a = x.a and u.t = y.t), count(*) over () from t x join u y on y.k = x.k order by x.k",
			"select k, count(*) over () from t where exists (select 1 from u where u.a = t.a) order by k",
		} {
			d.draws(true, src)
		}
	})

	t.Run("should read a column with its table and without it as one, inside the subquery and in the groups around it", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			"select n, count(*) from t where exists (select 1 from u where u.t = t.n) group by t.n order by n",
			"select t.n, count(*) from t where exists (select 1 from u where u.t = n) group by n having t.n > 0 order by t.n",
			"select t.n * 2, count(*) from t where not exists (select 1 from u where u.t = t.n and u.a > t.a) group by n * 2 order by t.n * 2",
			"select x.n, (select count(*) from u where t = x.n) from (select t.n from t group by n) as x order by n",
			"select k from t where n in (select t from u where u.t = t.n group by u.t) order by k",
			"select k from t where n in (select u.t from u where u.a > t.k group by t having max(u.k) > t.k) order by k",
			"select k, (select max(u.k) from u where u.t = n and t = t.n group by u.t order by t limit 1) from t order by k",
			"select k, (select count(*) from u where u.a = n and a = t.n) from t order by t.k",
		} {
			d.draws(true, src)
		}
		const twice = "column named twice in GROUP BY; leave out the later one"
		d.refused(twice, "n", "select n, count(*) from t where exists (select 1 from u where u.t = t.n) group by t.n, n")
		d.refused(twice, "u.t)", "select k, (select max(u.k) from u where u.t = t.n group by t, u.t) from t")
	})

	t.Run("should keep the order of the statement, which the subqueries do not change", func(t *testing.T) {
		d := newDuo(t, 0, append(slices.Clone(inSubquerySetUp), "create index u_t on u (t)")...)
		for _, src := range []string{
			"select k from t where not exists (select 1 from u where u.t = t.k) order by k desc",
			"select k from t where exists (select 1 from u where u.a = t.a) order by a, k desc limit 2",
			"select k, (select count(*) from u where u.a = t.a) as c from t order by c desc, k",
			"select k, (select max(s) from u where u.t = t.n) as c from t order by c, k desc limit 3",
			"select x.k, y.k from t x join u y on y.t = x.n where exists (select 1 from u where u.k = y.k) order by y.k, x.k desc",
		} {
			d.draws(true, src)
		}
	})

	t.Run("should change the rows that SQLite changes, whose subqueries of WHERE see the table as it was before", func(t *testing.T) {
		for _, src := range []string{
			"update t set a = (select count(*) from u where u.a = t.a)",
			"update t set a = (select max(a) from u where u.t = t.n), s = 'z' where k > 1",
			"update t set s = (select s from u where u.t = t.n order by k desc limit 1) where exists (select 1 from u where u.t = t.n)",
			"update t set a = (select t.k from u where u.k = t.k), n = n + 1",
			"update t set a = (select count(*) + t.a from u where u.t = t.n)",
			"update t set a = (select coalesce(max(u.a), t.a) from u where u.t = t.n), s = (select t.s || min(u.s) from u where u.a = t.a)",
			"update t set k = k + 10 where not exists (select 1 from t as o where o.k = t.k + 1)",
			"update t set n = 9 where a in (select a from u where u.k = t.k)",
			"update t set n = 9 where a not in (select max(a) from u where u.t = t.n)",
			"update t set a = (select max(a) from t), n = 7 where 1 < (select count(*) from t as o where o.n = t.n)",
			"delete from t where not exists (select 1 from u where u.t = t.k)",
			"delete from t where exists (select 1 from t as o where o.a = t.a and o.k < t.k)",
			"delete from t where a not in (select u.a from u where u.k = t.k)",
			"delete from t where 1 = (select count(*) from t as o where o.n = t.n)",
		} {
			for _, returning := range []string{"", " returning *", " returning k, a + 1"} {
				d := newDuo(t, 0, inSubquerySetUp...)
				d.run(src + returning).ok()
				d.same()
			}
		}
	})

	t.Run("should take a name for a column of the subquery first, and then for one of the statement, with SQLite's errors", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			"select k from t where exists (select 1 from u where k = 7)",
			"select k from t where exists (select 1 from u where n = u.k)",
			"select k from t where (select count(*) from u where a = t.a and n < 3) > 0",
			"select k from t as u where exists (select 1 from t where t.k = u.k + 1)",
			"select k from t where exists (select 1 from t where t.k = 9)",
			"select x.k from t x where exists (select 1 from t where t.k = x.n and n = x.n)",
			"select k from t where exists (select n from u where a = 10)",
			"select k from t where exists (select 1 from u where nope = t.k)",
			"select k from t where exists (select 1 from u where t.nope = u.k)",
			"select k from t where exists (select 1 from u where x.k = u.k)",
			"select t.k from t join e on e.k = t.k where exists (select 1 from u where u.k = t.k and u.t = n)",
			"select x.k from t x join t y on y.k = x.k where exists (select 1 from u where u.t = n)",
			"select k from t where exists (select 1 from nope where nope.k = t.k)",
			"update t set a = (select count(*) from u where u.a = nope)",
			"update t set nope = (select count(*) from u where u.a = t.a)",
			"delete from t where exists (select 1 from u where u.a = t.nope)",
			"update t set a = (select max(u.a) from u where max(u.a) > 1)",
			"update t set a = (select count(*) from u where u.t = t.n and count(*) > 1)",
			"update t set a = (select max(u.a) from u where max(t.a) > 1) returning nope",
			"select k from t where k in (select t.nope, count(*) from u)",
			"select k from t where k in (select t.k, count(*) from u)",
		} {
			d.draws(false, src)
		}
		d.same()
	})

	t.Run("should give SQLite's error for a name that two tables of the subquery have, also where the subquery names the statement's column of that name", func(t *testing.T) {
		setup := []string{"create table a (k int primary key, g int) strict, without rowid", "create table b (k int primary key, g int) strict, without rowid", "insert into a values (1, 1), (2, 2)", "insert into b values (1, 1), (2, 1)"}
		for _, src := range []string{
			"select k from a where k in (select g from a x join b y on x.k = y.k and x.k = a.g)",
			"select k from a where k in (select x.k from a x join b y on x.k = y.k and x.k = a.g where g = 1)",
			"select k from a where k in (select x.k from a x join b y on x.k = a.g and g = 1)",
			"select k from a where k in (select g from a x join b y on x.k = a.g and y.nosuch = 1)",
			"delete from a where k in (select g from a x join b y on x.k = y.k and x.k = a.g)",
			"update a set g = 3 where k in (select g from a x join b y on x.k = y.k and x.k = a.g)",
		} {
			t.Run(src, func(t *testing.T) { pin(t, setup, src, "1/1: ambiguous column name: g") })
		}
	})

	t.Run("should refuse an aggregate of the columns of the statement alone, in each clause of a subquery", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, src := range []string{
			"select k, (select max(t.k) from u) from t",
			"select k, (select max(u.k) from u where max(t.k) > 0) from t",
			"select k, (select max(u.k) from u having max(t.k) > 0) from t",
			"select k from t where k in (select max(t.k) from u)",
			"select k from t where k in (select count(*) from u group by u.t having max(t.k) > 0)",
			"select k from t where k in (select u.t from u group by u.t order by max(t.k), u.t limit 1)",
			"delete from t where k in (select max(t.k) from u) returning k",
			"update t set a = 1 where k in (select count(distinct t.k) from u)",
			"update t set a = (select max(t.k) from u)",
			"select k from t where k in (select count(*) from u group by max(t.k))",
			"select k from t where k in (select t.k as z from u group by max(z))",
			"delete from t where k in (select max(t.k) from u) returning nope",
			"select k, (select max(u.k) from u where max(t.k) > 0) from t where max(k) > 1",
			"select k, (select max(t.k) from u) from t where max(k) > 1",
		} {
			d.refused("aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application", "t.k", src)
		}
	})

	t.Run("should draw random bytes once for a row that an update finds, also where it sets NULL", func(t *testing.T) {
		for _, c := range []struct {
			set string
			at  int
			err string
		}{
			// The draw after those of every row is one of a second read, which would find a row.
			{"n = null", 1, ""},
			{"n = null", 0, "19/1299: NOT NULL constraint failed: t.n"},
			{"a = null", 0, ""},
		} {
			i := newInstance(t, engine.Options{})
			for _, src := range inSubquerySetUp {
				is.Equal(t, "", i.exec(src).err, src)
			}
			i.random.count()
			const where = " where exists (select 1 from u where u.k = t.k and randomblob(1) = x'%02x')"
			before, _ := i.random.drawn()
			is.Equal(t, "", i.query("select k from t"+fmt.Sprintf(where, 0)).err)
			after, _ := i.random.drawn()
			n := after - before
			is.True(t, n > 1)
			src := "update t set " + c.set + fmt.Sprintf(where, after+n+c.at)
			is.Equal(t, c.err, i.exec(src).err, src)
			drawn, _ := i.random.drawn()
			is.Equal(t, n, drawn-after, src)
		}
	})

	t.Run("should give SQLite's error for a subquery that groups by an alias of an aggregate outside it, whatever it groups by after that", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, terms := range []string{"c", "c, m", "m, c", "c, k"} {
			d.run("select count(*) as c, k as m from t where (select 1 from u group by " + terms + ") = 1 group by k").is("1/1: aggregate functions are not allowed in the GROUP BY clause")
		}
	})

	t.Run("should refuse two subqueries of SET that both fail in SQLite, which changes the columns in the order of the table", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		d.refused("second subquery of * of more than one column", "(select * from t", "update t set n = (select * from u), a = (select * from t as o)")
		d.refused("competing subquery errors", "(select max", "update t set n = (select * from u), a = (select max(u.k) from u where max(u.k) > 1)")
	})

	t.Run("should refuse a correlated subquery in a SELECT DISTINCT that orders by its alias", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		d.refused("correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with an alias for the subquery, and those clauses in the SELECT around it, as in SELECT DISTINCT * FROM (SELECT ..., (SELECT ...) AS v FROM ...) AS x", "(select count",
			"select distinct (select count(*) from u where u.k = t.k) as c from t order by c", "select distinct * from (select (select count(*) from u where u.k = t.k) as c from t) as x order by c")
		d.refused("alias in WHERE", "n = 1", "select (select k as n from u where n = 1 group by k)")
	})

	t.Run("should run the subquery for each row that reaches it, and for no other", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range inSubquerySetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, err, runs, access, index, rows string }{
			{"select k from t where exists (select 1 from u where u.k = t.k)", "", "5", "primary_key", "", "3"},
			{"select k from t where k < 3 and exists (select 1 from u where u.k = t.k)", "", "2", "primary_key", "", "2"},
			{"select k from t where n = 1 and exists (select 1 from u where u.s = t.s)", "", "2", "index", "u_s", "1"},
			{"select k from t where n = 1 or exists (select 1 from u where u.t = t.n)", "", "3", "full_scan", "", "10"},
			{"select k, (select count(*) from u where u.k = t.k) from t where n = 1", "", "2", "primary_key", "", "2"},
			{"select k, (select count(*) from u where u.k = t.k) from t order by k limit 0", "", "", "", "", ""},
			{"select k, (select u.s from u where u.t = t.n) from t where k > 5", "", "0", "skipped", "", "0"},
			{"select k from t where k = 1 and s = (select s from u where u.a = t.a)", evaluationError, "1", "full_scan", "", "2"},
			{"select k from t where k = 3 and n = (select u.t from u where u.a = t.a)", "", "1", "none", "", "0"},
			// A comparison whose other side is NULL runs none.
			{"select k from t where k = 3 and s = (select s from u where u.a = t.a)", "", "0", "skipped", "", "0"},
			{"select k from t where 1 = (select u.t from u where u.k = t.k and u.a = t.a) and k < 4", "", "3", "primary_key", "", "2"},
			{"select k from t where (select max(u.k) from u where u.k = t.k) < a", "", "4", "primary_key", "", "2"},
		} {
			got := i.query(c.src)
			is.Equal(t, c.err, got.err, c.src)
			e, _ := h.last(t)
			is.Equal(t, c.runs, e["statement.subqueries.runs"], c.src)
			is.Equal(t, c.access, e["statement.subqueries.access"], c.src)
			is.Equal(t, c.index, e["statement.subqueries.index"], c.src)
			is.Equal(t, c.rows, e["statement.subqueries.rows_read"], c.src)
		}
	})

	t.Run("should give the rows before the row whose subquery fails, and write nothing where one fails", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		d.run("insert into u values (8, 9223372036854775807, 'w', null, null, 3)").ok()
		d.run("insert into u values (9, 1, 'w', null, null, 3)").ok()
		// SQLite gives the first of two rows, NULL for a division by zero, and a real for an overflow.
		for _, c := range []struct{ src, err, rows string }{
			{"select k, (select u.k from u where u.t = t.n) from t order by k", evaluationError, ""},
			{"select k, (select u.k from u where u.t = t.n) from t where n > 1 order by k", evaluationError, "3,3 4,3"},
			{"select k, (select max(u.k / (t.k - 4)) from u where u.k = 1) from t order by k", evaluationError, "1,0 2,0 3,-1"},
			{"select k, (select sum(u.a) from u where u.t = t.n) from t order by k", "1/1: integer overflow", "1,20 2,20 3,null 4,null"},
			{"select k from t where 0 <= (select max(u.a + t.k) from u where u.t = t.n and u.s = 'w') order by k", evaluationError, ""},
		} {
			got := d.i.query(c.src)
			is.Equal(t, c.err, got.err, c.src)
			is.Equal(t, c.rows, strings.Join(got.before, " "), c.src)
		}
		// The other side of a comparison comes first, or the first of two subqueries, and the subquery does not run
		// where it is NULL. IN runs it for every row.
		for _, c := range []struct{ src, err, rows string }{
			{"select k from t where k = 3 and a = (select sum(u.a) from u where u.t = t.n + 1)", "", ""},
			{"select k from t where k = 3 and (select sum(u.a) from u where u.t = t.n + 1) < a + 1", "", ""},
			{"select k from t where null = (select sum(u.a) from u where u.t = t.n)", "", ""},
			{"select k from t where (select sum(u.a) from u where u.t = t.n) = ?", "", ""},
			{"select k from t where k = 3 and (select max(u.a) from u where u.k = t.a) = (select sum(u.a) from u where u.t = t.n + 1)", "", ""},
			{"select k from t where k = 3 and (select sum(u.a) from u where u.t = t.n + 1) = (select max(u.a) from u where u.k = t.a)", "1/1: integer overflow", ""},
			{"select k from t where k = 3 and a in (select sum(u.a) from u where u.t = t.n + 1)", "1/1: integer overflow", ""},
			{"select k from t where k = 3 and a <> (select max(u.a / (u.k - 9)) from u where u.t = t.n + 1)", "", ""},
			{"select k from t where k = 3 and n / (n - 2) = (select sum(u.a) from u where u.t = t.n + 1)", evaluationError, ""},
		} {
			var args []any
			if strings.Contains(c.src, "?") {
				args = []any{nil}
			}
			got := d.i.queryValues(c.src, values(args))
			is.Equal(t, c.err, got.err, c.src)
			is.Equal(t, c.rows, strings.Join(got.before, " "), c.src)
			if c.err != evaluationError {
				is.Equal(t, c.err, d.o.run(t, c.src, args...).err, c.src)
			}
		}
		before := d.i.state()
		for _, src := range []string{
			"update t set a = (select u.k from u where u.t = t.n)",
			"update t set a = (select sum(u.a) from u where u.t = t.n)",
			"delete from t where 0 < (select max(1 / (t.k - 5)) from u)",
		} {
			is.True(t, d.i.exec(src).err != "", src)
			is.Equal(t, before, d.i.state(), src)
		}
	})

	t.Run("should keep the spools of one run at a time in the budget of the statement, and fail with ErrSpoolLimit above it", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		i.spoolLimit = 4096
		i.restart(false, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{"create table t (k int primary key, g int, s text) strict, without rowid", "create table u (k int primary key, g int, v text) strict, without rowid"} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for k := range 64 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, %v, 'a')", k, k%8)).err)
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into u values (%v, %v, '%v%v')", k, k%8, strings.Repeat("v", 200), k)).err)
		}
		for _, buffer := range []int64{0, 1 << 20} {
			i.e.SetSortBuffer(buffer)
			// Eight values of 200 bytes for a row of t, and 512 for its 64 rows.
			for _, src := range []string{
				"select k from t where s not in (select v from u where u.g = t.g)", "select k from t where s not in (select v from u where u.g <= t.k)",
			} {
				rows, err := i.c.Query(t.Context(), src)
				is.NotError(t, err)
				n := 0
				for _, rowErr := range rows.All() {
					if err = rowErr; err == nil {
						n++
					}
				}
				if strings.Contains(src, "u.g = t.g") {
					is.NotError(t, err)
					is.Equal(t, 64, n)
				} else {
					is.Error(t, core.ErrSpoolLimit, err)
				}
			}
			_, err := i.c.Exec(t.Context(), "delete from t where s not in (select v from u where u.g <= t.k)")
			is.Error(t, core.ErrSpoolLimit, err)
			is.EqualSlice(t, []string{"64"}, i.query("select count(*) from t").rows)
		}
	})

	t.Run("should read the snapshot of the statement, with the writes of its own transaction", func(t *testing.T) {
		pinTx(t, []string{"create table p (k int primary key, n int) strict, without rowid", "create table q (k int primary key, p int) strict, without rowid", "insert into p values (1, 0)", "insert into p values (2, 0)"}, false, []txStep{
			{src: "select k from p where not exists (select 1 from q where q.p = p.k)", want: "rows 1 2"},
			{src: "insert into q values (1, 2)"},
			{src: "select k from p where not exists (select 1 from q where q.p = p.k)", want: "rows 1"},
			{src: "insert into q values (2, 2)"},
			{src: "update p set n = (select count(*) from q where q.p = p.k)", want: "rows"},
			{src: "select k, n, (select max(q.k) from q where q.p = p.k) from p", want: "rows 1,0,null 2,2,2"},
			{src: "delete from q where not exists (select 1 from p where p.k = q.p and p.n = q.k)", want: "rows"},
			{src: "select k from q", want: "rows 2"},
		}, true, "p (k INT, n INT NULL): 1,0 2,2\nq (k INT, p INT NULL): 2,2\n")
	})
}

func TestEngine_correlatedRefusals(t *testing.T) {
	t.Run("should say what to write, which gives SQLite's rows of the refused statement", func(t *testing.T) {
		const (
			from    = "; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE "
			joined  = "join in a subquery that names a table outside it; write 1 IN (SELECT 1 FROM ...) in place of EXISTS, and 1 NOT IN (SELECT 1 FROM ...) in place of NOT EXISTS, with the rest of the subquery, each alias of its list that is no column of its tables written out, each column with its table before it, and without any ORDER BY and LIMIT above zero"
			compute = "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x"
		)
		for _, c := range []struct{ src, what, at, rewrite string }{
			{"select k from t where exists (select 1 from u join t as o on o.a = u.a where u.t = t.n)", joined, "join", "select k from t where 1 in (select 1 from u join t as o on o.a = u.a where u.t = t.n)"},
			{"select k from t where not exists (select 1 from u join t as o on o.a = u.a where u.t = t.a)", joined, "join",
				"select k from t where 1 not in (select 1 from u join t as o on o.a = u.a where u.t = t.a)"},
			{"select k from t where k > 4 and not exists (select 1 from u join t as o on o.k = u.k where u.t = t.a order by u.k limit 1)", joined, "join",
				"select k from t where k > 4 and 1 not in (select 1 from u join t as o on o.k = u.k where u.t = t.a)"},
			{"select k from t where exists (select u.k as n from u left join e on e.k = u.k where n = t.k)", joined, "left join",
				"select k from t where 1 in (select 1 from u left join e on e.k = u.k where u.k = t.k)"},
			{"select k from t where exists (select 1 from u left join t as o on o.k = u.k and o.k = t.n)", joined, "left join",
				"select k from t where 1 in (select 1 from u left join t as o on o.k = u.k and o.k = t.n)"},
			{"select k from t where exists (select 1 from u join t as o on o.k = u.k where u.t = t.n or u.a = 10)", joined, "join",
				"select k from t where 1 in (select 1 from u join t as o on o.k = u.k where u.t = t.n or u.a = 10)"},
			{"select k, (select count(*) from u where u.a = t.a) + 1 from t", compute, "(select count", "select k, v + 1 from (select k, (select count(*) from u where u.a = t.a) as v from t) as x"},
			{"select k from t where (select count(*) from u where u.a = t.a) + 1 > 2", compute, "(select count", "select k from (select k, (select count(*) from u where u.a = t.a) as v from t) as x where v + 1 > 2"},
			{"select n, count(*) from t group by n having n in (select u.t from u where u.k = t.n)", "correlated subquery in HAVING" + from + "x.v IN (SELECT ...)", "n in (select",
				"select * from (select n, count(*) from t group by n) as x where x.n in (select u.t from u where u.k = x.n)"},
			{"select n, count(*) from t group by n having exists (select 1 from u where u.t = t.n)", "EXISTS in HAVING" + from + "EXISTS (...)", "exists",
				"select * from (select n, count(*) from t group by n) as x where exists (select 1 from u where u.t = x.n)"},
			{"select n, count(*) from t group by n having not exists (select 1 from u where u.t = t.n)", "NOT EXISTS in HAVING" + from + "NOT EXISTS (...)", "not exists",
				"select * from (select n, count(*) from t group by n) as x where not exists (select 1 from u where u.t = x.n)"},
			{"select n, count(*) from t group by n having (select max(u.k) from u where u.t = t.n) > 2", "subquery in HAVING" + from + "x.v = (SELECT ...)", "(select max",
				"select * from (select n, count(*) from t group by n) as x where (select max(u.k) from u where u.t = x.n) > 2"},
			{"select n, count(*) as c, (select max(u.k) from u where u.t = t.n) from t group by n", "correlated subquery in the select list beside an aggregate or a GROUP BY; write the SELECT without it, DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with those in the SELECT around it, as in SELECT x.g, x.n, (SELECT ... = x.g) FROM (SELECT g, count(*) AS n ... GROUP BY g) AS x", "(select max",
				"select x.n, x.c, (select max(u.k) from u where u.t = x.n) from (select n, count(*) as c from t group by n) as x"},
			{"select distinct n, (select max(u.k) from u where u.t = t.n) from t", "correlated subquery in the select list of a SELECT DISTINCT; write the SELECT without DISTINCT, ORDER BY, and LIMIT as a subquery in FROM, with an alias for the subquery, and those clauses in the SELECT around it, as in SELECT DISTINCT * FROM (SELECT ..., (SELECT ...) AS v FROM ...) AS x", "(select max",
				"select distinct * from (select n, (select max(u.k) from u where u.t = t.n) as v from t) as x"},
			{"select k from t where s like (select u.s from u where u.k = t.k)", "subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE", "(select u.s", "select k from (select k, s, (select u.s from u where u.k = t.k) as p from t) as x where x.s like x.p"},
			{"select k from t where s not like (select u.s from u where u.k = t.k)", "subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE", "(select u.s", "select k from (select k, s, (select u.s from u where u.k = t.k) as p from t) as x where x.s not like x.p"},
			{"select k from t where n in (3, (select u.t from u where u.k = t.k))", "subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...)", "(select u.t", "select k from t where n = (select u.t from u where u.k = t.k) or n in (3)"},
			{"select k from t where n not in (3, (select u.t from u where u.k = t.k))", "subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...)", "(select u.t", "select k from t where n <> (select u.t from u where u.k = t.k) and n not in (3)"},
			{"select k as z from t where exists (select 1 from u where u.t = z)", "alias of the select list in a subquery; write the column or the expression that it names in its place", "z)", "select k as z from t where exists (select 1 from u where u.t = t.k)"},
			{"select k, (select u.k from u where u.t = t.n order by t.s, u.k limit 1) from t", "column outside a subquery in its ORDER BY; leave it out, as it orders nothing", "t.s, ", "select k, (select u.k from u where u.t = t.n order by u.k limit 1) from t"},
			{"select k, (select max(u.k) from u where u.t = t.n group by t.a) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.a)", "select k, (select max(u.k) from u where u.t = t.n group by u.k = u.k) from t"},
			{"select k, (select t.s from u where u.t = t.n group by t.s) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.s)", "select k, (select t.s from u where u.t = t.n group by u.k = u.k) from t"},
			{"select k, (select t.s from u where u.t = t.n group by t.s having count(*) > 1) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.s having", "select k, (select t.s from u where u.t = t.n group by u.k = u.k having count(*) > 1) from t"},
			{"select k, (select t.s from u where u.t = t.n group by t.s having count(*) < 2) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.s having", "select k, (select t.s from u where u.t = t.n group by u.k = u.k having count(*) < 2) from t"},
			{"select k, (select t.s from u where u.t = t.n group by t.s having t.s > 'a') from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.s having", "select k, (select t.s from u where u.t = t.n group by u.k = u.k having t.s > 'a') from t"},
			{"select k, (select count(*) from u where u.t = t.n group by t.a having count(*) < 2) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.a having", "select k, (select count(*) from u where u.t = t.n group by u.k = u.k having count(*) < 2) from t"},
			{"select k, (select max(u.k) from u where u.t = t.n group by t.a having count(*) > 5 or max(u.k) < 3 order by t.a limit 1) from t", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.a having", "select k, (select max(u.k) from u where u.t = t.n group by u.k = u.k having count(*) > 5 or max(u.k) < 3) from t"},
			{"select k from t where n not in (select t.n from u where u.t = t.n group by t.n having count(*) > 1)", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.n having", "select k from t where n not in (select t.n from u where u.t = t.n group by u.k = u.k having count(*) > 1)"},
			{"select k from t where 4 in (select count(*) from u left join t as o on o.k = u.k group by t.n)", "column outside a subquery in its GROUP BY; leave it out there and in its ORDER BY, or, in place of a GROUP BY of nothing else, write GROUP BY c = c with a column c of the primary key of the first table of the subquery, without any ORDER BY and LIMIT above zero", "t.n)", "select k from t where 4 in (select count(*) from u left join t as o on o.k = u.k group by u.k = u.k)"},
			{"select k, s like (select u.s from u where u.k = t.k) from t", "subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE", "(select u.s", "select k, s like p from (select k, s, (select u.s from u where u.k = t.k) as p from t) as x"},
			{"select k, (select u.t as z from u group by u.t having z > 1 order by u.t limit 1) from t", "column outside GROUP BY; where no column of its tables has the name, write the expression that the alias names in its place", "z > 1", "select k, (select u.t from u group by u.t having u.t > 1 order by u.t limit 1) from t"},
			{"select k, (select n + 1 as n from u where u.t = t.n group by u.t) from t", "column outside GROUP BY; write a column that is outside the subquery with its table before it, as in t.c", "n + 1", "select k, (select t.n + 1 as n from u where u.t = t.n group by u.t) from t"},
			{"select k, (select u.t as z from u where t.k > 0 group by z having z > 1 order by z limit 1) from t", "alias in an expression of GROUP BY; write the expression that it names in its place", "z having", "select k, (select u.t from u where t.k > 0 group by u.t having u.t > 1 order by u.t limit 1) from t"},
			{"select k, (select coalesce(max(u.a), n) from u where u.t = t.n) from t", "column beside an aggregate; write a column that is outside the subquery with its table before it, as in t.c", "n)", "select k, (select coalesce(max(u.a), t.n) from u where u.t = t.n) from t"},
			{"select k, (select distinct t.s from u where u.t = t.n) from t", "DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1, or LIMIT 0 where it has that", "distinct", "select k, (select t.s from u where u.t = t.n order by u.k limit 1) from t"},
			{"select n, count(*) over () from t group by n having exists (select 1 from u where u.k = t.n and u.k > 2)", "EXISTS in HAVING" + from + "EXISTS (...)", "exists",
				"select x.n, count(*) over () from (select n from t group by n) as x where exists (select 1 from u where u.k = x.n and u.k > 2)"},
			{"select k from t where 2 in (select n + 1 as n from u where n = 2)", "column outside a subquery that has the name of an alias in it, which it stands for; write the expression of the alias in its place, with the table before each column outside the subquery", "n = 2",
				"select k from t where 2 in (select t.n + 1 as n from u where t.n + 1 = 2)"},
			{"select k, (select distinct t.s from u limit 0) from t", "DISTINCT of a column outside a subquery; leave DISTINCT out, and write ORDER BY with the primary key of the table of the subquery and LIMIT 1, or LIMIT 0 where it has that", "distinct", "select k, (select t.s from u order by u.k limit 0) from t"},
		} {
			d := newDuo(t, 0, inSubquerySetUp...)
			want := d.o.runAsWritten(t, c.src)
			is.Equal(t, "", want.err, c.src)
			got := d.i.query(c.src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", c.what, strings.Index(c.src, c.at)), got.message, c.src)
			rewritten := d.i.query(c.rewrite)
			is.Equal(t, "", rewritten.err, c.rewrite, rewritten.message)
			slices.Sort(want.rows)
			slices.Sort(rewritten.rows)
			is.EqualSlice(t, want.rows, rewritten.rows, c.rewrite)
		}
	})

	t.Run("should say to run a subquery with another in it for each row, which gives SQLite's rows of the refused statement", func(t *testing.T) {
		for _, c := range []struct {
			// outer is the subquery with another in it, and the statement has it in condition, which holds for the rows that it gives.
			condition, outer string
			holds            func(k string, rows []string) bool
		}{
			{"exists (%v)", "select 1 from u where u.t = t.n and exists (select 1 from t as o where o.a = u.a)", func(_ string, rows []string) bool { return len(rows) > 0 }},
			{"not exists (%v)", "select 1 from u where u.t = t.n and not exists (select 1 from t as o where o.a = u.a)", func(_ string, rows []string) bool { return len(rows) == 0 }},
			{"not exists (%v)", "select 1 from u where u.t = t.n and not exists (select 1 from t as o where o.a = u.a and o.k = t.k)", func(_ string, rows []string) bool { return len(rows) == 0 }},
			{"exists (%v)", "select 1 from u where u.t = t.n and (u.a = 10 or exists (select 1 from t as o where o.a = t.a and o.k > t.k))", func(_ string, rows []string) bool { return len(rows) > 0 }},
			{"k = (%v)", "select count(*) from u where u.t = t.n and u.k >= (select min(o.k) from t as o where o.a = u.a)", func(k string, rows []string) bool { return len(rows) == 1 && rows[0] == k }},
		} {
			d := newDuo(t, 0, inSubquerySetUp...)
			src := "select k from t where " + fmt.Sprintf(c.condition, c.outer)
			want := d.o.runAsWritten(t, src+" order by k")
			is.Equal(t, "", want.err, src)
			is.True(t, strings.HasPrefix(d.i.query(src).message, "s4ql: not supported: subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments (at offset "), src)
			var rows []string
			outside := regexp.MustCompile(`\bt\.[kna]\b`)
			read := d.i.query("select k, n, a from t order by k")
			is.Equal(t, "", read.err)
			for _, row := range read.rows {
				columns := strings.Split(row, ",")
				var args []any
				one := outside.ReplaceAllStringFunc(c.outer, func(name string) string {
					v, err := strconv.ParseInt(columns[strings.Index("kna", name[2:])], 10, 64)
					args = append(args, map[bool]any{true: v, false: nil}[err == nil])
					return "?"
				})
				got := d.i.queryValues(one, values(args))
				is.Equal(t, "", got.err, one, got.message)
				if c.holds(columns[0], got.rows) {
					rows = append(rows, columns[0])
				}
			}
			is.EqualSlice(t, want.rows, rows, src)
		}
	})

	t.Run("should say to order by an alias, and to test the value of EXISTS in the application, which give SQLite's rows", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, c := range []struct{ src, what, rewrite string }{
			{"select k from t order by (select count(*) from u where u.t = t.n) desc, k", "subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias (at offset ",
				"select k, (select count(*) from u where u.t = t.n) as v from t order by v desc, k"},
			{"select k, not exists (select 1 from u where u.t = t.n) from t order by k", "NOT operator; select EXISTS (...), which is 0 where NOT EXISTS is 1 (at offset ",
				"select k, exists (select 1 from u where u.t = t.n) from t order by k"},
		} {
			want := d.o.runAsWritten(t, c.src)
			is.Equal(t, "", want.err, c.src)
			is.True(t, strings.HasPrefix(d.i.query(c.src).message, "s4ql: not supported: "+c.what), c.src)
			got := d.i.query(c.rewrite)
			is.Equal(t, "", got.err, c.rewrite)
			for i, row := range got.rows {
				k, v, _ := strings.Cut(row, ",")
				if strings.Contains(c.rewrite, "exists") {
					got.rows[i] = k + map[string]string{"0": ",1", "1": ",0"}[v]
				} else {
					got.rows[i] = k
				}
			}
			is.EqualSlice(t, want.rows, got.rows, c.src)
		}
	})

	t.Run("should say to run a subquery in DO UPDATE before an INSERT of each row, which gives SQLite's rows of the refused statement", func(t *testing.T) {
		const before = " in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, "
		for _, c := range []struct {
			// update is what follows DO UPDATE SET, sub the subquery in it, or its rows as EXISTS or IN reads them, and
			// with what the advice writes in place of update.
			what, at, update, sub, with string
		}{
			{"subquery" + before + "and write a ? for its value, NULL if it gives no row", "(select", "a = (select max(u.k) from u where u.t = n and u.k < excluded.a)", "select max(u.k) from u where u.t = ? and u.k < ?", "a = ?"},
			{"subquery" + before + "and write a ? for its value, NULL if it gives no row", "(select", "a = (select count(*) from t as o where n > 0 and o.a >= excluded.a)", "select count(*) from t as o where ? > 0 and o.a >= ?", "a = ?"},
			{"subquery" + before + "and write a ? for its value, NULL if it gives no row", "(select", "a = 0 where n < (select max(u.k) from u where u.t = n and u.k < excluded.a)", "select max(u.k) from u where u.t = ? and u.k < ?", "a = 0 where n < ?"},
			{"subquery in an expression" + before + "and write a ? for its value, NULL if it gives no row", "(select", "a = coalesce((select max(u.k) from u where u.t = n and u.k > excluded.a), 0)", "select max(u.k) from u where u.t = ? and u.k > ?", "a = coalesce(?, 0)"},
			{"EXISTS" + before + "and write a ? for its value, 1 if it gives a row, and 0 if not", "exists", "a = exists (select 1 from u where u.t = n and u.k < excluded.a)", "select exists (select 1 from u where u.t = ? and u.k < ?)", "a = ?"},
			{"EXISTS" + before + "and write ? = 1, with 1 for the parameter if it gives a row, and 0 if not", "exists", "a = 0 where exists (select 1 from u where u.t = n and u.k > excluded.a)", "select exists (select 1 from u where u.t = ? and u.k > ?)", "a = 0 where ? = 1"},
			{"NOT EXISTS" + before + "and write ? = 0, with 1 for the parameter if it gives a row, and 0 if not", "not exists", "a = 0 where not exists (select 1 from u where u.t = n and u.k > excluded.a)", "select exists (select 1 from u where u.t = ? and u.k > ?)", "a = 0 where ? = 0"},
			{"IN of a subquery" + before + "and write its values in the list", "k in", "a = 0 where k in (select u.k from u where u.t = n and u.k < excluded.a)", "select u.k from u where u.t = ? and u.k < ?", "a = 0 where k in (%v)"},
		} {
			d := newDuo(t, 0, inSubquerySetUp...)
			src := "insert into t (k, n, a) values (1, 1, 2), (2, 1, 1), (3, 2, 7), (9, 9, 9) on conflict (k) do update set " + c.update
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", c.what, strings.Index(src, c.at)), d.i.exec(src).message, src)
			is.Equal(t, "", d.o.runAsWritten(t, src).err, src)
			for _, row := range [][]any{{int64(1), int64(1), int64(2)}, {int64(2), int64(1), int64(1)}, {int64(3), int64(2), int64(7)}, {int64(9), int64(9), int64(9)}} {
				write, args := c.with, row
				if met := d.i.queryValues("select n from t where k = ?", values(row[:1])).rows; len(met) == 1 {
					n, err := strconv.ParseInt(met[0], 10, 64)
					is.NotError(t, err)
					got := d.i.queryValues(c.sub, values([]any{n, row[2]}))
					is.Equal(t, "", got.err, c.sub, got.message)
					if strings.Contains(c.with, "%v") {
						write = fmt.Sprintf(c.with, strings.Join(got.rows, ", "))
					} else {
						v, err := strconv.ParseInt(got.rows[0], 10, 64)
						args = append(slices.Clone(row), map[bool]any{true: v, false: nil}[err == nil])
					}
				} else {
					write = "a = 0"
				}
				if strings.HasSuffix(write, "in ()") {
					write = "a = 0 where 1 = 0"
				}
				one := "insert into t (k, n, a) values (?, ?, ?) on conflict (k) do update set " + write
				wrote := d.i.execValues(one, values(args))
				is.Equal(t, "", wrote.err, one, wrote.message)
			}
			d.same()
		}
	})

	t.Run("should say to run a subquery in RETURNING and VALUES on its own, which gives SQLite's rows of the refused statement", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		src := "update t set a = 7 where k = 2 returning k, (select count(*) from u where u.t = t.n and u.k < a)"
		is.Equal(t, fmt.Sprintf("s4ql: not supported: subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset %v)", strings.Index(src, "(select")), d.i.exec(src).message)
		is.EqualSlice(t, []string{"2,2"}, d.o.runAsWritten(t, src).rows)
		is.EqualSlice(t, []string{"2,1,7"}, d.i.query("update t set a = 7 where k = 2 returning k, n, a").rows)
		is.EqualSlice(t, []string{"2"}, d.i.query("select count(*) from u where u.t = ? and u.k < ?", 1, 7).rows)
		d.same()
		// SQLite runs a subquery that reads the changed table after the change of each row.
		src = "update t set a = 0 where k < 4 returning (select count(*) from t as o where o.a = t.a)"
		is.Equal(t, "not supported", d.i.exec(src).err)
		want := d.o.runAsWritten(t, src)
		is.EqualSlice(t, []string{"1", "2", "3"}, want.rows)
		var rows []string
		for k := range 3 {
			is.EqualSlice(t, []string{"0"}, d.i.query("update t set a = 0 where k = ? returning a", int64(k+1)).rows)
			rows = append(rows, d.i.query("select count(*) from t as o where o.a = ?", 0).rows...)
		}
		is.EqualSlice(t, want.rows, rows)
		d.same()
		for _, c := range []struct{ value, what, read string }{
			{"(select max(k) from u)", "subquery; run its SELECT as a statement of its own, in the same transaction, and pass the value as a ?", "select max(k) from u"},
			{"exists (select 1 from u where t = 9)", "EXISTS; run it as the result column of a SELECT of its own, in the same transaction, and pass the value as a ?", "select exists (select 1 from u where t = 9)"},
		} {
			src := "insert into t (n, k, a) values (1, " + strconv.Itoa(10+len(c.what)) + ", " + c.value + ")"
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", c.what, strings.Index(src, c.value)), d.i.exec(src).message)
			is.Equal(t, "", d.o.runAsWritten(t, src).err)
			v, err := strconv.ParseInt(d.i.query(c.read).rows[0], 10, 64)
			is.NotError(t, err)
			is.Equal(t, "", d.i.exec(strings.Replace(src, c.value, "?", 1), v).err)
			d.same()
		}
	})

	t.Run("should say that an aggregate of the columns of the statement alone has no rewrite as one statement, also two levels deep", func(t *testing.T) {
		const (
			none   = "aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application"
			before = "; before that, write each column in an aggregate with its table, since an aggregate of columns outside its subquery alone has no such rewrite"
		)
		d := newDuo(t, 0, inSubquerySetUp...)
		for _, c := range []struct {
			src     string
			unnamed bool
		}{
			{"select (select max(t.a) from u) from t", false},
			{"select (select count(*) from u where u.k >= (select min(t.k) from e)) from t", false},
			{"select (select max(t.k) from u where exists (select 1 from e where e.k = u.k)) from t", false},
			{"select (select count(*) from u where u.k >= (select min(n) from e)) from t", true},
			{"select k from t where exists (select 1 from u where u.t in (select max(u.a) from e where e.k = t.k))", false},
		} {
			got := d.i.query(c.src)
			is.Equal(t, "not supported", got.err, c.src)
			is.Equal(t, !c.unnamed, strings.HasPrefix(got.message, "s4ql: not supported: "+none+" (at offset "), c.src, got.message)
			is.Equal(t, c.unnamed, strings.Contains(got.message, before+" (at offset "), c.src, got.message)
		}
		is.EqualSlice(t, []string{"4"}, d.o.runAsWritten(t, "select (select count(*) from u where u.k >= (select min(t.k) from u as o)) from t").rows)
		is.EqualSlice(t, []string{"1"}, d.i.query("select min(t.k) from t").rows)
	})

	t.Run("should refuse a subquery of SET that reads the table that the update changes, whose rows SQLite takes from it as changed so far, and the rewrite gives them as they were", func(t *testing.T) {
		d := newDuo(t, 0, inSubquerySetUp...)
		const own = "correlated subquery in SET that reads the table of the update, where SQLite sees the rows that the update has changed so far, which no rewrite gives; to compute from the rows as they were before it, select the primary keys and the values first, and write SET c = CASE k WHEN ? THEN ? ... END WHERE k IN (?, ...)"
		d.refused(own, "(select", "update t set a = (select max(o.a) from t as o where o.k < t.k)",
			"select k, (select max(o.a) from t as o where o.k < t.k) from t",
			"update t set a = case k when 1 then null when 2 then 10 when 3 then 20 when 4 then 20 when 5 then 20 end where k in (1, 2, 3, 4, 5)")
		d.refused("subquery in an expression; compute the value in the list of the subquery, as in (SELECT coalesce(max(c), 0) + 1 FROM ...), where max(c) is the c of its only row, or, if it has GROUP BY, HAVING, or LIMIT, select the primary keys and its value first, in the same transaction, compute in the application, and write the rows by their keys", "(select",
			"update t set n = coalesce((select max(u.k) from u where u.t = t.n), 0)", "update t set n = (select coalesce(max(u.k), 0) from u where u.t = t.n)")
		// A group of no rows has no list to compute the value in.
		src := "update t set n = coalesce((select max(u.k) from u where u.t = t.n group by u.t), 9)"
		is.Equal(t, "not supported", d.i.exec(src).err)
		is.Equal(t, "", d.o.runAsWritten(t, src).err)
		for _, row := range d.i.query("select k, (select max(u.k) from u where u.t = t.n group by u.t) from t").rows {
			k, v, _ := strings.Cut(row, ",")
			if v == "null" {
				v = "9"
			}
			is.Equal(t, "", d.i.exec("update t set n = "+v+" where k = "+k).err)
		}
		d.same()
	})
}
