package engine_test

import (
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// openOrder says what the order of the rows of a select has to be, as [oracle.opened] finds it.
type openOrder struct {
	sel *stmt.Select
	// refusal is that of s4ql for rows that can come in more than one order, with its offset, or "".
	refusal string
	// random is whether the select asks for a random order.
	random bool
	// limited is whether it has a LIMIT, whose refusal has another text, and nested whether it reads a body that reads a body.
	limited, nested bool
	// unknown is an error for a select that the model does not hold, all of which s4ql refuses for something else.
	unknown error
}

// opened gives what the order of the rows of the select src has to be, on the database of o. ok is false for
// another text, one that SQLite does not prepare, or that has another number of arguments than parameters.
func (o *oracle) opened(t testing.TB, src string, args []any) (openOrder, bool) {
	t.Helper()
	s, err := stmt.Check(src)
	sel, isSelect := s.(*stmt.Select)
	if err != nil || !isSelect || len(args) != s.Parameters() || o.prepare(t, src) != nil {
		return openOrder{}, false
	}
	open := openOrder{sel: sel, random: sel.Random, limited: sel.Limited(), nested: stmttest.ReadsNested(sel)}
	tables := func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) }
	if open.random {
		return open, true
	}
	open.refusal, open.unknown = stmttest.OpenRefusal(sel, tables, oracleArgs(args))
	return open, true
}

// inOrder gives src with terms at the end of its ORDER BY that leave no two of its rows tied on the database of o, as
// [stmttest.InTotalOrder] does. A select that is no compound and has neither an ORDER BY nor a LIMIT gets a random order where no terms do.
func (o *oracle) inOrder(t testing.TB, src string, args ...any) string {
	t.Helper()
	tables := func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) }
	out := stmttest.InTotalOrder(src, tables, oracleArgs(args))
	s, err := stmt.Check(out)
	if sel, ok := s.(*stmt.Select); err == nil && ok && !sel.Compound && len(sel.OrderBy) == 0 && !sel.Random && !sel.Limited() && sel.HasTable() {
		if tied, err := stmttest.Tied(sel, tables, oracleArgs(args)); err != nil || tied {
			return out + " order by random()"
		}
	}
	return out
}

// withOrder gives src with an ORDER BY of terms where src is a SELECT that has none, nor a LIMIT, at its end.
func withOrder(src, terms string) string {
	first, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(src)), " ")
	last := outermost(src)
	if first != "select" && first != "with" || strings.Contains(last, " insert into ") || strings.Contains(last, " order by ") || strings.Contains(last, " limit ") {
		return src
	}
	return src + " order by " + terms
}

// anyOrder gives src with an ORDER BY that no two rows tie in, where src is a SELECT with a FROM and has neither that nor a LIMIT: at
// random, and by the first column for a compound, which takes no random order.
func anyOrder(src string) string {
	last := outermost(src)
	switch {
	case strings.Contains(last, " union ") || strings.Contains(last, " except ") || strings.Contains(last, " intersect "):
		return withOrder(src, "1")
	case !strings.Contains(last, " from "):
		return src
	}
	return withOrder(src, "random()")
}

// outermost gives src in lower case without what its parentheses hold.
func outermost(src string) string {
	var outer strings.Builder
	depth := 0
	for _, r := range strings.ToLower(src) {
		if r == '(' {
			depth++
		}
		if depth == 0 {
			outer.WriteRune(r)
		}
		if r == ')' {
			depth--
		}
	}
	return outer.String()
}

// opens reports whether the answer a is s4ql's refusal of a select whose rows are left open.
func opens(a answer) bool {
	return a.err == "not supported" && (strings.Contains(a.message, stmttest.OpenUnordered) || strings.Contains(a.message, stmttest.OpenTied))
}

// rowFails reports whether err is "" or an error that the values of a row can give.
func rowFails(err string) bool {
	return slices.Contains([]string{"", evaluationError, tooBig, "1/1: integer overflow", malformedJSON}, err) || likeFailed(err)
}

// judge the answer got to the select of c, whose order is o. It gives what is wrong, and whether there is nothing else to check: s4ql
// refuses the select for its order, or it asks for a random one, whose rows are compared with SQLite's as a multiset.
//
// The rule of the engine and the model decide alike, but for a select over a body that reads another body, where the engine can refuse
// what the model tells apart: it knows less of what a body around a join keeps. There a refusal is counted.
func (open openOrder) judge(t testing.TB, o *oracle, c stmttest.Call, got answer, count func(kind string)) (failure string, done bool) {
	t.Helper()
	fail := func(format string, args ...any) (string, bool) {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...)), true
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		return failure, true
	}
	switch {
	case open.unknown != nil && got.err != "not supported":
		return fail("the engine gives %v, and the model of its order %v", got, open.unknown)
	case open.unknown != nil:
		return "", false
	case open.random:
		if got.err == "not supported" {
			// The rules of the select itself decide this.
			return "", true
		}
		want := o.run(t, c.Src, oracleArgs(c.Args)...)
		want.open, got.open = true, true
		if !c.Query {
			want.rows, want.columns = nil, ""
		}
		if open.limited && want.err == "" && got.err == "" {
			if len(want.rows) != len(got.rows) {
				return fail("the engine gives %v rows in a random order, and SQLite %v", len(got.rows), len(want.rows))
			}
			count("order: random: ok, with a LIMIT")
			return "", true
		}
		if want.err != got.err && rowFails(want.err) && rowFails(got.err) {
			// Which rows are computed before a condition leaves them out, and which of two errors comes first, depends on the plan.
			count("order: random: an error that the other does not reach")
			return "", true
		}
		if want.String() != got.String() {
			for _, a := range pathAnswers(t, o, c.Src, oracleArgs(c.Args), open.sel) {
				if a.open = true; a.String() == got.String() {
					// Of rows that a DISTINCT, a UNION, or a group takes for one, another one stands for them on that path.
					count("order: random: ok on another path of SQLite")
					return "", true
				}
			}
			return fail("the engine gives %v in a random order, and SQLite %v", got, want)
		}
		count("order: random: " + map[bool]string{true: "ok", false: "fails"}[got.err == ""])
		return "", true
	case open.refusal == "" && opens(got) && open.nested:
		count("order: open: refused over a body of bodies whose rows the model tells apart")
		return "", true
	case open.refusal == "" && opens(got):
		return fail("the engine refuses it (%q), and by the model its rows have one order", got.message)
	case open.refusal == "" || open.limited && got.err == "not supported" && strings.Contains(got.message, "LIMIT"):
		return "", false
	case open.limited && got.err == "":
		return fail("the engine gives %v, and by the model the rows under the LIMIT can tie", got)
	case open.limited:
		return "", false
	case got.err == "not supported" && !opens(got):
		// Another refusal comes first.
		return "", false
	case got.err != "not supported" && got.err != "":
		return "", false
	case got.message != "s4ql: not supported: "+open.refusal:
		return fail("the engine gives %v (%q), and the rule is %q", got, got.message, open.refusal)
	}
	kind, _, _ := strings.Cut(open.refusal, " (at")
	count("order: open: " + kind)
	return "", true
}

// sequenceTables hold rows that tie in every column that is no key, NULLs in the unique sets that take them, and zeros of both signs.
var sequenceTables = []string{
	"create table t (k int primary key, a int, b int, s text not null, r real not null, u int not null unique, n int unique) strict, without rowid",
	"create index t_a on t (a desc, b)",
	"create index t_s on t (s, u desc)",
	"insert into t values (1, 1, 2, 'x', 0.0, 9, null), (2, 1, 2, 'x', 0.0, 8, 5), (3, 1, 1, 'X', 1.0, 7, null), (4, 2, 1, 'x', 0.0, 6, 4), (5, null, 1, 'x', 0.0, 5, 3), (6, null, null, 'x', 2.0, 4, null)",
	"create table j (x int, y int, t int, c text not null, z real not null, primary key (y, x)) strict, without rowid",
	"create index j_t on j (t, c desc)",
	"create index j_x on j (x)",
	"insert into j values (1, 1, 1, 'p', 0.0), (2, 1, 1, 'p', 0.0), (1, 2, 2, 'q', 0.0), (2, 2, 2, 'p', 1.0), (1, 3, 9, 'p', 0.0), (3, 3, null, 'p', 0.0)",
}

func TestEngine_rowOrder(t *testing.T) {
	const unordered, tied = "SELECT of more than one row without ORDER BY", "SELECT with an ORDER BY that can tie"
	i, o := newInstance(t, engine.Options{}), newOracle(t)
	for _, src := range sequenceTables {
		is.Equal(t, "", i.exec(src).err, src)
		is.Equal(t, "", o.run(t, src).err, src)
	}
	// runs requires that the select gives SQLite's rows in SQLite's sequence, which SQLite gives by each of its other plans too.
	runs := func(t *testing.T, src string) {
		t.Helper()
		got, want := i.query(src), o.run(t, src)
		is.Equal(t, want.String(), got.String(), src, got.message)
		open, ok := o.opened(t, src, nil)
		is.True(t, ok, src)
		is.NotError(t, open.unknown, src)
		is.Equal(t, "", open.refusal, src)
		for path, a := range pathAnswers(t, o, src, nil, open.sel) {
			is.Equal(t, strings.Join(want.rows, " "), strings.Join(a.rows, " "), path, a.err)
		}
	}

	for _, test := range []struct {
		name string
		// runs are selects whose order is total, and refused ones that lack a part of that, each with its refusal and what it is at.
		runs    []string
		refused [][3]string
	}{
		{
			name: "the primary key, a unique set without NULL, or what pins it",
			runs: []string{"select * from t order by k desc", "select * from t order by a, u", "select a from t where k = 3", "select r, a from t where u = 7", "select a, r from t where n = 5", "select a from t where a = 1 and k = 2 order by b",
				"select * from j order by x, y", "select z, c from j where y = 1 order by x desc", "select count(*), max(a) from t", "select 1, 2", "select k from t where 1 = 0 and k = 1"},
			refused: [][3]string{{"select k from t", unordered, "select"}, {"select * from t order by a, b", tied, "a, b"}, {"select k, n from t order by n", tied, "n"}, {"select x, y from j where y = 1", unordered, "select"},
				{"select x, y from j order by c desc, x", tied, "c desc, x"}, {"select a from t where k > 3", unordered, "select"}, {"select a, r from t where k in (3, 4) order by a", tied, "a"}, {"  select k from t limit 0", "LIMIT without ORDER BY", "0"}},
		},
		{
			name: "a unique set of which a condition lets no NULL pass",
			runs: []string{"select n, a, r from t where n > 3 order by n", "select n, r from t where n is not null order by n desc", "select n, r from t where n in (3, 5) and a is null order by n", "select n, r from t where n <> 4 order by n", "select n, r from t where n >= 3 and n <= 4 order by n",
				"select t.n, t.r from t join j on j.t = t.k where j.y = 1 and t.n < 9 order by t.n, j.x", "select t.n, t.r, j.x from j left join t on t.k = j.t where t.n >= 0 order by t.n, j.y, j.x", "select n, r from t where n <= b + 9 order by n", "select n, r from t where n = k + 3 order by n",
				"select n, r from t where n > 3 order by n limit 1", "select n, r from t where n not in (3) order by n", "select n, a from t where n not in (3, a) order by n", "select n, r from t where n > 3 or n < 2 order by n",
				"select n, r from t where (n > 3 and a = 1) or (b = 1 and n not in (5, 7)) or n = k order by n limit 3", "select n, r from t where n not in (3, null) order by n", "select t.n, j.x from t join j on j.t = t.k and (t.n > 1 or t.n < b) order by t.n, j.x, j.y",
				"select v.n, v.r from (select n, r from t) as v where v.n > 3 order by v.n", "select v.n, v.a from (select n, a from t where b > 0) as v where v.n is not null or v.n = 2 order by v.n limit 2", "select w.n from (select v.n, v.a from (select n, a, r from t) as v) as w where w.n > 3 order by w.n",
				"select v.n, j.x, j.y from (select n, k + 0 as m from t) as v join j on j.t = v.m where v.n < 9 order by v.n, j.x, j.y",
				"select n from (select n from (select n from (select distinct n from t))) order by n", "select w.n, w.r, exists (select 1 from j where j.x = w.n) as e from (select v.n, v.r from (select distinct n, r from t) as v) as w order by w.n, w.r limit 2",
				"select v.n, v.r from (select distinct n, r from t) as v where v.n is not null order by v.n limit 2", "select w.n, w.r, t.k from (select v.n, v.r from (select distinct n, r from t) as v) as w join t on t.k = w.n where w.n > 1 order by w.n limit 2",
				"select v.c, v.n from (select u.k as g, t.n, row_number() over (order by u.k, t.k) as c from (select 2 as k union all select 2) as u join t on t.k = u.k) as v where v.n is not null order by v.g, v.n, v.c"},
			refused: [][3]string{{"select v.c, v.n from (select u.k as g, t.n, row_number() over (order by u.k, t.k) as c from (select 2 as k union all select 2) as u join t on t.k = u.k) as v where v.n is not null order by v.g, v.n", tied, "v.g"},
				{"select n, a from t where n is null order by n", tied, "n"}, {"select n, a from t where n > 3 or a = 1 order by n", tied, "n"}, {"select n, a from t where n not in (select x from j where x > 5) order by n", tied, "n"},
				{"select n, a from t where n > 3 or (a = 1 and b = 2) order by n", tied, "n"}, {"select n, a from t where n > 3 or (n < 2 or n is null) order by n", tied, "n"}, {"select v.n, v.r from (select n, r from t) as v where v.r > 3.0 order by v.n", tied, "v.n"},
				{"select n, r from (select n, r from t where n > 3) order by n", tied, "n"}, {"select v.n, v.r from (select n, r from t) as v where v.n > 3 or v.r = 1.0 order by v.n", tied, "v.n"}, {"select n, a from t where a > 0 order by n", tied, "n"}, {"select n, a from t where coalesce(n, 1) > 0 order by n", tied, "n"}, {"select j.x, t.r from j left join t on t.n > j.y order by t.n, j.t", tied, "t.n"}},
		},
		{
			name: "rows that are the same where they tie",
			runs: []string{"select a from t order by a", "select a, b, s from t order by b desc, s, a", "select a + b as n, a from t order by a, b", "select 7 as n, 'q' as c from t order by n, k", "select a, count(*) over () as n from t order by a",
				"select a from t order by a limit 3", "select b from t where a = 1 order by b", "select r > null as x, 1 as n from t order by x, n"},
			refused: [][3]string{{"select a, r + 1 as n from t order by a", tied, "a"}, {"select a + b as n from t order by a", tied, "a"}, {"select a, k from t order by a", tied, "a"}},
		},
		{
			name: "every group, by its terms, a pin, or a key",
			runs: []string{"select a, b, count(*) from t group by a, b order by a, b", "select a, b, count(*) from t group by a, b order by b desc, a", "select a, count(*) from t group by a order by 2 desc, a", "select s, sum(k) from t where s = 'x' group by s",
				"select a, b, max(k) from t where a = 1 group by a, b order by b", "select u, b, count(*) from t group by u, b order by u", "select a + 1 as n, count(*) from t group by a + 1 order by n", "select a, a * 2 as d, count(*) from t group by a, a * 2 order by a",
				"select a, count(*) as n from t group by a having count(*) > 1 order by a", "select count(*), a from t group by a, b order by count(*), max(k), a, b",
				"select 1 from t group by a order by count(distinct b)", "select 'x', 2.0 from t group by a, b order by count(*)", "select 1 from t group by a",
				"select count(*) as n from t group by a order by n", "select count(*), max(k) from t group by a order by 1, 2", "select count(*) as n, sum(a) as m from t group by b order by m, n", "select 1, count(*) over () from t group by a"},
			refused: [][3]string{{"select a, b, count(*) from t group by a, b", unordered, "select"}, {"select a, b, count(*) from t group by a, b order by a", tied, "a"}, {"select a, count(*) from t group by a order by count(*)", tied, "count(*)"},
				{"select r, count(*) from t group by r, a order by r", tied, "r"}, {"select a, max(k) from t group by a order by 2", tied, "2"}, {"select n, b from t group by n, b order by n", tied, "n"}},
		},
		{
			name: "every column of a DISTINCT, or what tells its rows apart",
			runs: []string{"select distinct a, b from t order by a, b", "select distinct b, a from t order by 2, 1 desc", "select distinct a, a + 1 as n from t order by a", "select distinct k, a, r from t order by k", "select distinct a, b from t where b = 1 order by a",
				"select distinct a, 5 as n from t order by a", "select distinct u, s from t order by u"},
			refused: [][3]string{{"select distinct a from t", unordered, "select"}, {"select distinct a, b from t order by a", tied, "a"}, {"select distinct n, a from t order by n", tied, "n"}, {"select distinct s, a from t order by s", tied, "s"}},
		},
		{
			name: "every column of a compound",
			runs: []string{"select a, b from t union select x, y from j order by 1, 2", "select a, b from t union all select x, y from j order by b, 1 desc", "select r from t union select z from j order by r", "select r + 0.0 as n from t union all select z + 0.0 from j order by n",
				"select a, b from t union all select x, y from j order by 1, 2 limit 4", "with q as (select a from t) select a from q union all select x from j order by a",
				"select r from t union all select z from j order by r", "select r from t union all select z from j order by r limit 2"},
			refused: [][3]string{{"select a from t union select x from j", unordered, "select"}, {"select a, b from t union all select x, y from j order by 1", tied, "1"}, {"select a, b from t union select x, y from j order by 2 desc", tied, "2 desc"},
				{"with q as (select a from t) select a from q union all select x from j", unordered, "with"}},
		},
		{
			name: "a key of each table of a join, or one that the join leads to",
			runs: []string{"select t.k, j.x, j.y from t join j on j.t = t.k order by t.k, j.x, j.y", "select j.x, t.s, t.r from j join t on t.k = j.t order by j.y, j.x", "select j.x, t.r from j left join t on t.k = j.t order by j.y, j.x", "select t.r, j.z from t join j on j.y = t.k and j.x = t.a order by t.k",
				"select j.z, t.r from j join t on t.u = j.t order by j.x, j.y", "select t.r, j.z from t join j on j.y = t.k where j.x = 1 order by j.y", "select t.r, j.z from t left join j on j.y = t.k and j.x = 1 order by t.k",
				"select j.z, t.r from j join t on t.k = j.t where t.k = 1 order by j.x, j.y", "select t.s from t join j on j.t = t.k order by t.s", "select t.r, q.r from t join t as q on q.k = t.b join j on j.y = q.k and j.x = q.a order by t.k",
				"select t.r, j.z from j join t on t.k = j.t where j.y = 1 order by t.k, j.x limit 3"},
			refused: [][3]string{{"select t.k, j.x from t join j on j.t = t.k", unordered, "select"}, {"select t.k, j.x from t join j on j.t = t.k order by t.k", tied, "t.k"}, {"select t.k, j.z from t left join j on j.y = t.k where j.x > 0 order by t.k", tied, "t.k"},
				{"select j.x, t.r from j join t on t.k = j.t order by t.k", tied, "t.k"}, {"select t.r, j.z from t left join j on j.y = t.k and j.x = 1 order by j.y", tied, "j.y"}, {"select t.r, j.x, j.y from j left join t on t.k = j.t order by t.k", tied, "t.k"},
				{"select t.r, q.r from t join t as q on q.n = t.b order by q.k", tied, "q.k"}},
		},
		{
			name: "what tells the rows of a body apart",
			runs: []string{"with q as (select k, a from t) select a, k from q order by k", "select n, a from (select a, count(*) as n from t group by a) order by a", "select a, b from (select distinct a, b from t) order by b, a", "with q as (select k, a, row_number() over (partition by a order by k) as n from t) select k, n from q order by a, n",
				"select q.k, j.z from (select k, a from t) as q join j on j.y = q.k and j.x = 1 order by q.k", "select a from (select a, k from t) order by a", "select m from (select max(k) as m from t)", "select k, a from (select k, a from t order by a desc, k limit 4) order by k",
				"select x from (select a as x from t union all select x from j) order by x", "select r from (select r from t union all select z from j) order by r", "select r, 1 as n from (select r from t union all select z from j) order by r limit 2",
				"with q as (select k as c, a, s from t order by k desc limit 5) select coalesce(e, 'n') as c from (select x.m as a, x.n as b, q.c as d, q.s as e from (select distinct m, n from (select s, count(*) as n, max(b) as m from t where b > 0 group by s having min(b) > 0) as g where s in ('x', 'X') and n <> 9) as x join q on q.a = x.m) as y order by y.a desc, y.b, y.d limit 2",
				"select q.k, u.x from (select k from t) as q join (select a as x from t union all select x from j) as u on u.x = q.k order by q.k, u.x",
				// A random value that no column shows leaves two rows of a UNION ALL that pass the same.
				"select k from (select k from t union all select k from t) where length(randomblob(k)) > 2 order by k", "select k, x from (select k, a as x from t union all select k, a from t) where length(randomblob(k)) > 2 order by k, x limit 3",
				"select u.k, u.x + 1 as y from (select k, a as x from t union all select k, a from t) as u where exists (select 1 from j where j.x = u.k and j.y + 1 > length(randomblob(1))) order by u.k, u.x",
				"select u.k, u.x + 1 as y, t.s from (select k, a as x from t union all select k, a from t) as u join t on t.k = u.k and t.b + 1 > length(randomblob(1)) order by u.k, u.x",
				"select u.k, t.b from (select k from t union all select k from t) as u left join t on t.k = u.k where length(randomblob(1)) = 1 order by u.k",
				"select u.k, exists (select 1 from j where j.x = u.k) as e from (select k from t union all select k from t) as u where length(randomblob(1)) = 1 order by u.k limit 5",
				"select u.k, t.b from (select k from t union all select k from t) as u left join t on t.k = u.k where exists (select 1 from j where j.x = u.k and j.y + 1 > length(randomblob(1))) order by u.k",
				// The ON gives both rows of one of u the same match, whatever the list draws, and no row of t comes twice.
				"select u.k, d.v, length(randomblob(1)) as r from (select k from t union all select k from t) as u left join (select count(*) as c, 1 as v from t) as d on d.c > u.k order by u.k, r",
				"select x.k, d.v, u.k from t as x left join (select count(*) as c, 1 as v from t) as d on d.c > x.k and length(randomblob(1)) = 1 left join (select k from t union all select k from t) as u on u.k = x.k order by x.k, u.k"},
			refused: [][3]string{{"with q as (select k, a from t) select a, k from q", unordered, "with"}, {"with q as (select k, a from t) select a, k from q order by a", tied, "a"}, {"select k from (select k, a from t order by k limit 4)", unordered, "select"},
				{"with q as (select k, a, row_number() over (partition by a order by k) as n from t) select k, n from q order by n", tied, "n"}, {"select a, n from (select a, b, count(*) as n from t group by a, b) order by a", tied, "a"},
				{"select k, hex(randomblob(1)) as r from (select k from t union all select k from t) order by k", tied, "k"}, {"select k, hex(randomblob(1)) as r from (select k from (select k from t union all select k from t) as v where k > 0) as u order by k", tied, "k"},
				{"select u.k, t.b from (select k from t union all select k from t) as u left join t on t.k = u.k and t.b > length(randomblob(1)) order by u.k", tied, "u.k"},
				{"select u.k, d.c from (select k from t union all select k from t) as u left join (select count(*) as c from t) as d on d.c > u.k and hex(randomblob(1)) < '80' order by u.k", tied, "u.k"},
				// A row that u gives twice can have its match, whose n is NULL, and have none.
				{"select u.k, d.n, d.v from (select 1 as k union all select 1) as u left join (select n, 1 as v from (select distinct n from t) as s) as d on d.v = u.k and d.n is null and hex(randomblob(u.k)) < '80' order by u.k, d.n", tied, "u.k"},
				{"select u.k, count(*) over () as c, row_number() over (order by u.k) as n from (select k from t union all select k from t) as u where length(randomblob(1)) = 1 order by u.k", tied, "u.k"},
				{"select u.k, exists (select 1 from j where j.t = u.k and j.x > length(randomblob(1))) as e from (select k from t union all select k from t) as u order by u.k", tied, "u.k"},
				{"select distinct u.k, t.k as m from (select k from t union all select k from t) as u left join t on t.k = u.k and t.b > length(randomblob(1)) order by u.k", tied, "u.k"}},
		},
		{
			name: "the columns of a body by their names, whatever they compute",
			runs: []string{"select x, x * 2 as y from (select a + 1 as x from t) order by x", "select distinct x, x * 2 as y from (select a + 1 as x from t) order by x", "with p as (select k, lower(s) as l, b from t) select l, b from p where l = 'x' order by b",
				"select s from (select k, s, r * 1.2 as total from t) order by total, s", "select x, x * 2 as y from (select a + 1 as x from t) order by x limit 3", "select q.x, j.z from (select k + 1 as x from t) as q join j on j.y = q.x and j.x = 1 where q.x > 0 order by j.y"},
			refused: [][3]string{{"select x, y from (select a + 1 as x, r * 2 as y from t) order by x", tied, "x"}, {"select r from (select r, k + 1 as x from t) order by x", tied, "x"}},
		},
		{
			name: "the number of a row in its partition",
			runs: []string{"select k, row_number() over (order by a, k) as n from t order by n", "select a, k, r, row_number() over (partition by a order by b, k) as n from t order by a, n", "select k, count(*) over () as n from t order by k",
				"select a + 1 as p, r, row_number() over (partition by a + 1 order by k) as n from t order by p, n"},
			refused: [][3]string{{"select k, row_number() over (order by k) as n from t", unordered, "select"}, {"select k, row_number() over (partition by a order by k) as n from t order by n", tied, "n"}, {"select k, count(*) over () as n from t order by a", tied, "a"}},
		},
	} {
		t.Run("should take "+test.name+", in SQLite's sequence, and refuse what leaves two rows tied", func(t *testing.T) {
			for _, src := range test.runs {
				runs(t, src)
			}
			for _, r := range test.refused {
				at := strings.LastIndex(r[0], r[2])
				if r[1] == unordered {
					at = strings.Index(r[0], r[2])
				}
				is.True(t, at >= 0, r[0])
				got := i.query(r[0])
				is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", r[1], at), got.message, r[0], got.String())
				is.Equal(t, got.message, i.exec(r[0]).message, r[0])
				open, ok := o.opened(t, r[0], nil)
				is.True(t, ok, r[0])
				is.NotError(t, open.unknown, r[0])
				is.True(t, open.refusal != "" && (open.limited || "s4ql: not supported: "+open.refusal == got.message), r[0], open.refusal)
			}
		})
	}

	t.Run("should ask no order of a subquery, of a body, or of the select of an insert", func(t *testing.T) {
		for _, src := range []string{"select k from t where a in (select x from j) order by k", "select k from t where exists (select 1 from j where j.t = t.k) order by k", "select count(*) from (select a from t)", "select k, (select max(x) from j where j.t = t.k) as m from t order by k",
			"with q as (select a from t) select sum(a) from q", "select max(n) from (select a, count(*) as n from t group by a)"} {
			runs(t, src)
		}
		is.Equal(t, "", i.exec("create table copy (k int primary key, a int) strict, without rowid").err)
		is.Equal(t, "", i.exec("insert into copy select k, a from t").err)
	})

	t.Run("should give a body that two places read, one of them for a min, the order of its rows also where it reads another body", func(t *testing.T) {
		src := "with q as (select x, b, 1 as one from (select distinct b, r as x from t)), g as (select one, min(x) as m from q group by one) select j.x, g.m from q join j on j.x = q.b join g on g.one = j.y order by j.x, j.y, q.x"
		is.Equal(t, o.run(t, src).String(), i.query(src).String())
	})

	t.Run("should not take an ORDER BY in a body for that of the statement", func(t *testing.T) {
		got := i.query("select k from (select k from t order by k limit 3)")
		is.Equal(t, "s4ql: not supported: "+unordered+" (at offset 0)", got.message)
	})
}

func TestEngine_numberedZeros(t *testing.T) {
	const (
		// Both have two rows with one b and a zero, and signed has them with zeros of both signs.
		stored = "(select b, r as z from p where b = 1 union all select b, r from p where b = 2)"
		signed = "(select b, r * (3.0 - 2.0 * k) as z from p union all select b, 7.0 from p where b > 5)"
		sound  = "(select b, r + 0.0 as z from p union all select b, abs(r * -1.0) from p where b > 1)"
	)
	d := newDuo(t, 0, "create table p (k int primary key, b int not null, r real not null) strict, without rowid",
		"create table kept (n int primary key, z real not null) strict, without rowid",
		"insert into p values (1, 1, 0.0), (2, 1, 0.0), (3, 2, 5.0)")
	indexes := func(t *testing.T, check func(t *testing.T)) {
		t.Helper()
		check(t)
		d.run("create index p_br on p (b, k desc)").ok()
		check(t)
		d.run("drop index p_br").ok()
	}
	shown := func(u string) []string {
		return []string{
			"select z, row_number() over (order by b, z) as n from " + u + " as u order by n",
			"select b, row_number() over (partition by b order by z desc) as n, z * 2 as y from " + u + " as u order by b, n",
			"with u as " + u + " select z, row_number() over (order by b, z) as n from u order by z, n",
			"select z, n from (select z, row_number() over (order by b, z) as n from " + u + " as u) as v order by n",
			"select v.z, p.k from (select z, row_number() over (order by b, z) as n from " + u + " as u) as v join p on p.k = v.n order by p.k",
			"select b, row_number() over (order by b, z) as n, (select u.z from p where p.k = 1) as y from " + u + " as u order by n",
			"select b, row_number() over (order by b, z) as n, case when b > 0 then z else 1.0 end as y from " + u + " as u order by n",
			"select b, z from (select b, z, row_number() over (order by b, z) as n from " + u + " as u order by n limit 2) as v order by b, z",
			"select row_number() over (order by b, z) as n, cast(u.z as real) as y from " + u + " as u order by n",
			"select row_number() over (order by u.b, u.z, p.k) as n, cast(u.z as real) as y from " + u + " as u join p on p.k = u.b order by n",
			"insert into kept select row_number() over (order by b, z), cast(z as real) from " + u + " as u where b > 1",
			"select z, row_number() over (order by b, z) as n from (select b, z from " + u + " as u where b < 3) as v order by n",
			"select u.z, row_number() over (order by p.k, u.b, u.z) as n from p left join " + u + " as u on u.b = p.b order by n",
			"select x.z, row_number() over (order by x.b, x.z, y.b, y.z) as n from " + u + " as x join " + sound + " as y on y.b = x.b order by n",
		}
	}

	t.Run("should fail for the number of a row that a UNION ALL gives with either zero, where the zero shows, whatever the index", func(t *testing.T) {
		indexes(t, func(t *testing.T) {
			for _, src := range shown(signed) {
				if strings.HasPrefix(src, "insert") {
					// The rows of b = 2 have no zero.
					d.run(src).ok()
					d.run("delete from kept").ok()
					continue
				}
				is.Equal(t, openZero, d.run(src).got.err, src)
			}
		})
	})

	t.Run("should number the rows with the zeros of a column", func(t *testing.T) {
		indexes(t, func(t *testing.T) {
			for _, src := range shown(stored) {
				d.run(src).ok()
				if strings.HasPrefix(src, "insert") {
					d.run("delete from kept").ok()
				}
			}
		})
	})

	t.Run("should number them where no column shows which of the two it is, whatever the index", func(t *testing.T) {
		indexes(t, func(t *testing.T) {
			for _, src := range []string{
				"select b, row_number() over (order by b, z) as n from " + signed + " as u order by n",
				"select b, row_number() over (order by b, z) as n, z + 0.0 as y, z > 0.0 as x, abs(z) as w, cast(z as text) as v from " + signed + " as u order by n",
				"select b, n from (select b, row_number() over (order by b, z desc) as n from " + signed + " as u) as v order by n desc",
				"select sum(n) from (select z, row_number() over (order by b, z) as n from " + signed + " as u) as v",
				"with v as (select b, z, row_number() over (order by b, z) as n from " + signed + " as u) select z from v where n = 3",
				"select b, row_number() over (order by b, z) as n, (select max(r) from p) as y, (select p.r from p where p.k = u.b) as x from " + signed + " as u order by n",
				"select b, row_number() over (order by b, z) as n, exists (select 1 from p where p.r = u.z) as y, exists (select r from p where p.r > u.z) as x from " + signed + " as u order by n",
				"select z, row_number() over (order by b, z) as n from " + sound + " as u order by n",
				"select row_number() over (order by b, z) as n, z + cast(z as integer) as y, cast(b as real) as x from " + signed + " as u order by n",
				"select z, row_number() over (order by b, z) as n from (select b, z from " + signed + " as u where z > 0.0 union select 9, 1.5) as v order by n",
				"select u.b, p.r, row_number() over (order by u.b, u.z, p.k) as n from " + signed + " as u join p on p.k = u.b order by n",
				"select r, row_number() over (order by b, k) as n from p order by n",
			} {
				d.run(src).ok()
			}
		})
	})

	t.Run("should judge a value with an argument by the data", func(t *testing.T) {
		for _, test := range []struct {
			of   string
			arg  any
			open bool
		}{{"z * ?", nil, false}, {"z + ?", nil, false}, {"z * ?", 2.0, true}, {"z + ?", 0.0, false}, {"z + ?", int64(0), false}, {"z + ?", math.Copysign(0, -1), true}, {"?", math.Copysign(0, -1), false}} {
			src := "select row_number() over (order by b, z) as n, " + test.of + " as y from " + signed + " as u order by n"
			got := d.run(src, test.arg).got
			is.Equal(t, map[bool]string{true: openZero}[test.open], got.err, src, fmt.Sprint(test.arg))
		}
	})
}

func TestEngine_randomOrder(t *testing.T) {
	i, o := newInstance(t, engine.Options{}), newOracle(t)
	for _, src := range sequenceTables {
		is.Equal(t, "", i.exec(src).err, src)
		is.Equal(t, "", o.run(t, src).err, src)
	}

	t.Run("should give SQLite's rows in an order of their own each time", func(t *testing.T) {
		for _, src := range []string{"select k, a, r from t ORDER by RANDOM ( )", "select t.k, j.x from t join j on j.t = t.k order by random()", "select a, count(*) from t group by a order by random()", "select distinct s, a from t order by random()",
			"with q as (select a from t union all select x from j) select a from q order by random()", "select k, row_number() over (order by k) as n from t order by random()", "select r, k from t where a = 1 order by random()"} {
			want := o.run(t, src)
			orders := map[string]bool{}
			for range 60 {
				got := i.query(src)
				orders[strings.Join(got.rows, " ")] = true
				is.Equal(t, want.columns, got.columns, src)
				is.Equal(t, sortedText(want.rows), sortedText(got.rows), src, got.message)
			}
			is.True(t, len(orders) > 4, src, len(orders))
		}
	})

	t.Run("should give each row a place among the first under a LIMIT", func(t *testing.T) {
		first := map[string]int{}
		for range 300 {
			got := i.query("select k from t order by random() limit 2")
			is.Equal(t, 2, len(got.rows), got.message)
			is.True(t, got.rows[0] != got.rows[1])
			for _, row := range got.rows {
				first[row]++
			}
		}
		is.Equal(t, 6, len(first))
		for row, n := range first {
			is.True(t, n > 50, row, n)
		}
		is.Equal(t, 0, len(i.query("select k from t order by random() limit 0").rows))
		is.Equal(t, 6, len(i.query("select k from t order by random() limit 9").rows))
	})

	t.Run("should compute every row before the LIMIT", func(t *testing.T) {
		is.Equal(t, "s4ql: division by zero in / (at offset 7)", i.query("select 6 / (k - 6) as n from t order by random() limit 1").message)
	})

	t.Run("should log the bodies and a sort", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		is.Equal(t, "", i.exec(sequenceTables[0]).err)
		for src, bodies := range map[string]string{"select k from t order by random()": "", "select a from (select a, k from t) order by random() limit 2": "merged",
			"select a from (select distinct a from t) order by random()": "streamed"} {
			is.Equal(t, "", i.query(src).err, src)
			ev, _ := h.last(t)
			is.Equal(t, bodies, ev["statement.bodies"], src)
			is.Equal(t, "sorted", ev["statement.order"], src)
		}
	})

	t.Run("should refuse a random order beside another term and everywhere but in the statement", func(t *testing.T) {
		for src, want := range map[string]string{
			"select k from t order by random(), k":                                              "expression in ORDER BY (at offset 25)",
			"select k from t order by k, random()":                                              "expression in ORDER BY (at offset 28)",
			"select k from t order by random() desc":                                            "expression in ORDER BY (at offset 25)",
			"select k from t order by random(1)":                                                "expression in ORDER BY (at offset 25)",
			"select k from t order by -random()":                                                "expression in ORDER BY (at offset 25)",
			"select 1 order by random()":                                                        "ORDER BY without FROM (at offset 9)",
			"select a from t union select x from j order by random()":                           "expression in ORDER BY (at offset 47)",
			"select k from (select k from t order by random() limit 2) order by k":              "expression in ORDER BY (at offset 40)",
			"select k from t where k in (select t from j order by random() limit 1) order by k": "expression in ORDER BY (at offset 53)",
			"select k, (select x from j order by random() limit 1) from t order by k":           "expression in ORDER BY (at offset 36)",
			"insert into t select x, 1, 1, 'a', 0.0, 77, 1 from j order by random()":            "expression in ORDER BY (at offset 62)",
			"select row_number() over (order by random()) from t":                               "random other than randomblob (at offset 35)",
			"select sum(r order by random()) from t":                                            "random other than randomblob (at offset 22)",
			"select k, random() from t order by k":                                              "random other than randomblob (at offset 10)",
			"select k from t where random() > 0 order by k":                                     "random other than randomblob (at offset 22)",
			"select count(*) from t group by random() order by 1":                               "random other than randomblob (at offset 32)",
		} {
			is.Equal(t, "s4ql: not supported: "+want, i.exec(src).message, src)
		}
	})
}

func sortedText(rows []string) string { return strings.Join(slices.Sorted(slices.Values(rows)), " ") }
