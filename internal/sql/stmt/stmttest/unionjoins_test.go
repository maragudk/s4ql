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
	columnsOf := func(name string) (string, []stmttest.TableColumn) {
		if name != "t" {
			return "", nil
		}
		return "k", []stmttest.TableColumn{{Name: "k", Type: "INT"}, {Name: "a", Type: "INT"}, {Name: "z", Type: "REAL"}}
	}
	const (
		u     = "(select a, z from t union all select a, z from t)"
		sound = "(select a, z + 0.0 as z from t union all select a, z + 0.0 from t)"
		whole = "(select a, k as z from t union all select a, k from t)"
	)
	two := func(first, second string) string {
		return " from " + first + " as p join " + second + " as x on x.a = p.a"
	}
	body := func(second string) string {
		return " from (select p.a, x.z, count(*) over () as n from t as p join " + second + " as x on x.a = p.a) as q"
	}
	for _, test := range []struct {
		name, src string
		// refusals has each form and the text at which the refusal points, which stands once in src from its last place.
		refusals [][2]string
	}{
		{"should refuse a row_number and a LIMIT of a join of two", "select p.z, row_number() over (order by p.a) as n" + two(u, u) + " order by n limit 7", [][2]string{{"row_number", "row_number"}, {"LIMIT", "7"}}},
		{"should refuse a select that returns the rows of a join of two", "select p.z, x.z" + two(u, u) + " order by p.a, p.z, x.a, x.z", [][2]string{{"SELECT", "select p.z, x.z"}}},
		{"should refuse nothing of a join of one", "select p.k, row_number() over (order by p.a) as n" + two("t", u) + " order by n limit 7", nil},
		{"should refuse nothing where a sum with 0.0 is never -0.0", "select p.z" + two(sound, sound) + " order by p.a limit 7", nil},
		{"should refuse nothing without a real", "select p.a" + two(whole, whole) + " order by p.a limit 7", nil},
		{"should refuse nothing of a join that is distinct itself", "select distinct p.z, x.z" + two(u, u), nil},
		{"should refuse a DISTINCT over a body with a join of one", "select distinct z" + body(u), [][2]string{{"DISTINCT", "distinct"}}},
		{"should refuse a GROUP BY and an aggregate over it", "select z, min(z)" + body(u) + " group by z", [][2]string{{"GROUP BY", "z"}, {"aggregate", "min"}}},
		{"should refuse nothing of a count over it", "select count(*), count(z), count(distinct z)" + body(u), nil},
		{"should refuse nothing over it without -0.0", "select distinct z" + body(sound), nil},
		{"should refuse nothing over a body where the join is grouped", "select distinct z from (select x.z, count(*) as n" + two("t", u) + " group by x.z) as q", nil},
		{"should refuse a UNION of it", "select p.a, x.z" + two("t", u) + " union select a, z from t", [][2]string{{"UNION", "union select"}}},
		{"should refuse nothing of a DISTINCT that leaves the real out", "select distinct a" + body(u), nil},
		{"should refuse nothing of a GROUP BY that leaves the real out", "select a, count(*)" + body(u) + " group by a", nil},
		{"should refuse nothing of a sum", "select sum(z order by z), avg(z order by z), total(z order by z)" + body(u), nil},
		{"should refuse an expression that can be -0.0 over an integer", "select min(a * 0.0)" + body(whole), [][2]string{{"aggregate", "min"}}},
		{"should refuse a LIMIT of a compound with a join of one", "select x.z" + two("t", u) + " union all select 1.0 order by 1 limit 7", [][2]string{{"LIMIT", "7"}}},
		{"should refuse what is over a DISTINCT of it", "select min(z) from (select distinct a, z + 0 as z" + body(sound) + ")", nil},
		{"should refuse both a DISTINCT of it and what is over that", "select min(z) from (select distinct a, z" + body(u) + ")", [][2]string{{"DISTINCT", "distinct"}, {"aggregate", "min"}}},
		{"should refuse those of an insert of a select", "insert into t select 1, 1, min(z)" + body(u), [][2]string{{"aggregate", "min"}}},
		{"should refuse nothing of a write", "delete from t", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			var want []string
			for _, r := range test.refusals {
				want = append(want, fmt.Sprintf("s4ql: not supported: %v over a join of a UNION ALL whose order shows (at offset %v)", r[0], strings.LastIndex(test.src, r[1])))
			}
			is.EqualSlice(t, want, stmttest.UnionJoinRefusals(s, columnsOf), test.src)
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

func TestZeroKeyRefusals(t *testing.T) {
	columnsOf := func(name string) (string, []stmttest.TableColumn) {
		return "k", []stmttest.TableColumn{{Name: "k", Type: "INT"}, {Name: "z", Type: "REAL"}}
	}
	for by, refused := range map[string]bool{"z": true, "z - 0": true, "z - 0.0": true, "z - k": true, "z - 1": false, "z - 1.5": false, "z + 0.0": false, "k": false} {
		t.Run("should know whether "+by+" can be -0.0", func(t *testing.T) {
			src := "select max(k) from t group by " + by
			s, err := stmt.Check(src)
			is.NotError(t, err)
			var want []string
			if refused {
				want = []string{fmt.Sprintf("s4ql: not supported: %v (at offset %v)", stmttest.MixedZeros, strings.LastIndex(src, by))}
			}
			is.EqualSlice(t, want, stmttest.ZeroKeyRefusals(s, columnsOf), src)
		})
	}
}
