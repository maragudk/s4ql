package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// tiesTable gives the tables that the tests of ties read, which are all alike: with a key, a unique column that takes NULL, and a REAL.
func tiesTable(stmt.Name) stmttest.JoinTable {
	return stmttest.JoinTable{
		Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "n", Type: "INT", Nullable: true}, {Name: "r", Type: "REAL"}},
		Indexes: []stmttest.TableIndex{{Name: "by_n", Unique: true, Columns: []stmttest.IndexKeyColumn{{Position: 2}}}},
	}
}

func selected(t *testing.T, src string) *stmt.Select {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err)
	return s.(*stmt.Select)
}

func TestOpenRefusal(t *testing.T) {
	for _, test := range []struct{ name, src, want string }{
		{"should take the key", "select g from a order by k", ""},
		{"should take one row", "select g from a where k = 1", ""},
		{"should take a key that the join leads to", "select a.r, b.r from a join b on b.k = a.g order by a.k", ""},
		{"should take a unique column of which a condition lets no NULL pass", "select g from a where n > 1 order by n", ""},
		{"should refuse a unique column that takes NULL", "select g from a order by n", stmttest.OpenTied + " (at offset 25)"},
		{"should refuse a select without an order at its own offset", "with x as (select k from a) select k from x", stmttest.OpenUnordered + " (at offset 0)"},
		{"should refuse a REAL alone, whose zeros tie", "select r from a order by r", stmttest.OpenTied + " (at offset 25)"},
		{"should refuse a key of one table of two that the join does not lead to", "select a.k, b.n from a join b on b.g = a.k order by a.k", stmttest.OpenTied + " (at offset 52)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := stmttest.OpenRefusal(selected(t, test.src), tiesTable, nil)
			is.NotError(t, err)
			is.Equal(t, test.want, got)
		})
	}

	t.Run("should not hold a table that is not there", func(t *testing.T) {
		_, err := stmttest.OpenRefusal(selected(t, "select k from a"), func(stmt.Name) stmttest.JoinTable { return stmttest.JoinTable{} }, nil)
		is.True(t, err != nil)
	})
}

func TestNumberedZeros(t *testing.T) {
	const (
		u      = "(select g, r from a union all select g, r from b)"
		body   = "s4ql: not supported: row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window (at offset "
		joined = "s4ql: not supported: row_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window (at offset "
	)
	for _, test := range []struct{ name, src, want string }{
		{"should refuse the numbers beside a REAL of a UNION ALL", "select r, row_number() over (order by g, r) as n from " + u + " order by n", body},
		{"should refuse those in a body", "select n from (select r, row_number() over (order by g, r) as n from " + u + ") order by n", body},
		{"should refuse those in an arm", "select 1.5 as r, 1 as n union all select r, row_number() over (order by g, r) from " + u + " order by 1, 2", body},
		{"should refuse those of a join", "select u.r, row_number() over (order by u.g, u.r, a.k) as n from " + u + " as u join a on a.k = u.g order by n", joined},
		{"should refuse those beside a value of a REAL", "select r * g as x, row_number() over (order by g, r) as n from " + u + " order by n", body},
		{"should refuse those beside a subquery that gives a REAL of the row", "select (select u.r from a where a.k = 1) as x, row_number() over (order by g, r) as n from " + u + " as u order by n", body},
		{"should take a subquery that gives an integer", "select (select count(*) from a where a.k = u.g) as x, row_number() over (order by g, r) as n from " + u + " as u order by n", ""},
		{"should take a subquery that reads no REAL of the row", "select (select a.r from a where a.k = u.g) as x, row_number() over (order by g, r) as n from " + u + " as u order by n", ""},
		{"should take those of a UNION", "select r, row_number() over (order by g, r) as n from (select g, r from a union select g, r from b) order by n", ""},
		{"should take those without the REAL", "select g, row_number() over (order by g, r) as n from " + u + " order by n", ""},
		{"should take those beside what is never -0.0", "select r + 0.0 as x, r > 1.5 as y, row_number() over (order by g, r) as n from " + u + " order by n", ""},
		{"should take those of the table that a UNION ALL is joined to", "select a.r, row_number() over (order by u.g, u.r, a.k) as n from " + u + " as u join a on a.k = u.g order by n", ""},
		{"should take those of a table", "select r, row_number() over (order by k) as n from a order by n", ""},
		{"should take a select without numbers", "select r, count(*) over () as n from " + u + " order by g", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var want []string
			if test.want != "" {
				want = []string{fmt.Sprintf("%v%v)", test.want, strings.Index(test.src, "row_number"))}
			}
			got, err := stmttest.NumberedZeros(selected(t, test.src), tiesTable, nil)
			is.NotError(t, err)
			is.EqualSlice(t, want, got)
		})
	}
}

func TestNumberedZeros_columns(t *testing.T) {
	t.Run("should give an error for a CTE with other columns than its select has", func(t *testing.T) {
		for _, src := range []string{
			"with x(p, q) as (select g from a) select p, row_number() over (order by p) as n from x order by n",
			"with x(p) as (select g, r from a) select p, row_number() over (order by p) as n from x order by n",
		} {
			_, err := stmttest.NumberedZeros(selected(t, src), tiesTable, nil)
			is.True(t, err != nil && err.Error() == "a body with other columns than its select has", src)
		}
	})
}

func TestTied_repeated(t *testing.T) {
	t.Run("should not take the rows that a UNION ALL gives twice for one behind a body that numbers them", func(t *testing.T) {
		const twice = "(select g, k from a union all select g, k from b)"
		for src, want := range map[string]bool{
			"select * from (select g, k, row_number() over (order by g, k) as n from " + twice + ") order by g, k":                                  true,
			"select * from (select g, k, row_number() over (order by g, k) as n from " + twice + ") order by g, k, n":                               false,
			"select * from (select g, k, row_number() over (order by g, k) as n from " + twice + ") order by n":                                     false,
			"select g, k from (select g, k, row_number() over (order by g, k) as n from " + twice + ") order by g, k":                               false,
			"select * from (select k, row_number() over (partition by k order by g) as n from " + twice + ") as x join a on a.k = x.k order by x.k": true,
			"select * from (select g, k, count(*) over () as n from " + twice + ") order by g, k":                                                   false,
			"select * from (select g, k, row_number() over (order by g, k) as n from (select g, k from a union select g, k from b)) order by g, k":  false,
		} {
			got, err := stmttest.Tied(selected(t, src), tiesTable, nil)
			is.NotError(t, err)
			is.Equal(t, want, got, src)
		}
	})
}

func TestTiedBySigns(t *testing.T) {
	t.Run("should tell rows that tie as two zeros alone from those that tie else", func(t *testing.T) {
		for src, want := range map[string]bool{
			"select k, r from a union all select k, r from b order by k, r":              true,
			"select r from (select r from a union all select r from b) order by r":       true,
			"select k, r from a union all select k, r from b order by k":                 false,
			"select k, r from a union select k, r from b order by k, r":                  false,
			"select k from a order by k":                                                 false,
			"select g, r from (select g, r from a union all select g, r from b) limit 1": false,
		} {
			got, err := stmttest.TiedBySigns(selected(t, src), tiesTable, nil)
			is.NotError(t, err)
			is.Equal(t, want, got, src)
		}
	})
}

func TestTiedLimitRefusals(t *testing.T) {
	t.Run("should give a message for each LIMIT of a join or a compound whose rows can tie, in the statement and in its bodies", func(t *testing.T) {
		const join, compound = "s4ql: not supported: LIMIT on a join without ORDER BY on all primary keys (at offset ", "s4ql: not supported: LIMIT on a compound SELECT whose rows can tie in the ORDER BY (at offset "
		for src, want := range map[string][]string{
			"select a.k, b.k from a join b on b.g = a.k order by a.k limit 3":                             {join + "62)"},
			"select a.k, b.k from a join b on b.g = a.k order by a.k, b.k limit 3":                        nil,
			"select k, r from a union all select k, r from b order by k, r limit 3":                       {compound + "68)"},
			"select count(*) from (select b.k from a join b on b.g = a.k order by a.k limit 3)":           {join + "79)"},
			"select count(*) from (select k from a union all select k from b order by 1 limit 3) limit 1": nil,
			"select g from a order by g limit 3":                                                          nil,
			"select k from a union select k from b limit 3":                                               {"s4ql: not supported: LIMIT on a compound SELECT without ORDER BY (at offset 44)"},
		} {
			s, err := stmt.Check(src)
			if err != nil {
				continue
			}
			is.EqualSlice(t, want, stmttest.TiedLimitRefusals(s.(*stmt.Select), tiesTable, nil), src)
		}
	})
}
