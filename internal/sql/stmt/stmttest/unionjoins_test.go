package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestUnionJoinRefusals(t *testing.T) {
	const u = "(select a, z from t union all select a, z from t)"
	two := func(first, second string) string {
		return " from " + first + " as p join " + second + " as x on x.a = p.a"
	}
	body := func(second string) string {
		return " from (select p.a, x.z, count(*) over () as n from t as p join " + second + " as x on x.a = p.a) as q"
	}
	for _, test := range []struct {
		name, src string
		// at is the text at which the refusal points, which stands last in src, or "".
		at string
	}{
		{"should refuse a computed term beside a window function over a body with a join of one", "select a + 1, count(*) over () as c" + body(u) + " group by a + 1", "a + 1"},
		{"should refuse an alias of one", "select z * 2.0 as w, count(*) over () as c" + body(u) + " group by w", "w"},
		{"should take a column", "select a, count(*) over () as c" + body(u) + " group by a", ""},
		{"should take one without a window function", "select a + 1, count(*)" + body(u) + " group by a + 1", ""},
		{"should take what is over a join without a body around it", "select p.a + 1, count(*) over () as c" + two("t", u) + " group by p.a + 1", ""},
		{"should take what is over groups of the join", "select z + 1, count(*) over () as c from (select x.z, count(*) as n" + two("t", u) + " group by x.z) as q group by z + 1", ""},
		{"should take what is over a UNION", "select z + 1, count(*) over () as c from (select x.z" + two("t", u) + " union select 1.0) as q group by z + 1", ""},
		{"should take a DISTINCT, a min, and a UNION", "select z, min(z)" + body(u) + " group by z union select distinct z, a" + body(u), ""},
		{"should refuse that of an insert of a select", "insert into t select a + 1, 1, count(*) over ()" + body(u) + " group by a + 1", "a + 1"},
		{"should take a write", "delete from t", ""},
		{"should take one over a DISTINCT without a window function", "select a + 1 from (select distinct a, z from t) as q group by a + 1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			var want []string
			if test.at != "" {
				want = []string{fmt.Sprintf("s4ql: not supported: GROUP BY over a join of a UNION ALL whose order shows (at offset %v)", strings.LastIndex(test.src, test.at))}
			}
			is.EqualSlice(t, want, stmttest.UnionJoinRefusals(s), test.src)
		})
	}

	const over = "select -a, count(*) over () as c from (select a, abs(z) as a2 from "
	for _, test := range []struct {
		name, body string
		refused    bool
	}{
		{"should take a computed term over a DISTINCT", "(select distinct a, z from t) as i", false},
		{"should refuse one over the groups of rows with an order", "(select a, max(z) as z from (select a, z from t order by a desc limit 9) as j group by a) as i", true},
		{"should take one over the groups of a table", "(select a, max(z) as z from t group by a) as i", false},
		{"should refuse one over the groups of several terms", "(select a, max(z) as z from t group by z, a) as i", true},
		{"should refuse one over a join of such groups with rows", "(select z, a from t group by z, a) as i join t on t.k = i.a", true},
		{"should take one over rows with an order", "(select a, z from t order by a desc limit 9) as i", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := over + test.body + ") as q group by -a"
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			var want []string
			if test.refused {
				want = []string{fmt.Sprintf("s4ql: not supported: GROUP BY over a GROUP BY whose order shows (at offset %v)", strings.LastIndex(src, "-a"))}
			}
			is.EqualSlice(t, want, stmttest.UnionJoinRefusals(s), src)
		})
	}
}

func TestReadsBody(t *testing.T) {
	for src, reads := range map[string]bool{
		"select k from (select k from t)":                           true,
		"with x as (select k from t) select k from x":               true,
		"insert into t select k from (select k from t)":             true,
		"with x as (select k from t) insert into t select k from x": true,
		"insert into t select k from t":                             false,
		"insert into t values (1)":                                  false,
		"select k from t":                                           false,
		"delete from t":                                             false,
	} {
		t.Run("should know whether a body is read in "+src, func(t *testing.T) {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, reads, stmttest.ReadsBody(s))
		})
	}
}
