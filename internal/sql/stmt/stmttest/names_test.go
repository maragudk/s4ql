package stmttest_test

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// selectOf gives the select src with the columns of its tables: a (k, g, s), then b (k, h), and then
// c (k, h, v), as many as it joins.
func selectOf(t *testing.T, src string) (*stmt.Select, [][]stmttest.TableColumn) {
	t.Helper()
	all := [][]stmttest.TableColumn{
		{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT"}, {Name: "s", Type: "TEXT"}},
		{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "h", Type: "INT"}},
		{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "h", Type: "INT"}, {Name: "v", Type: "INT"}},
	}
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	q := s.(*stmt.Select)
	return q, all[:1+len(q.Joins)]
}

func TestNamed(t *testing.T) {
	t.Run("should resolve the terms that only the tables tell, as SQLite does", func(t *testing.T) {
		tests := []struct {
			src string
			// order is the qualified column or the number of the result column of each term of ORDER BY,
			// and group the kind and the column of each term of GROUP BY.
			order, group string
		}{
			{"select * from a order by 2", "[a.g]", "[]"},
			{"select s as k, * from a order by 1, 2, 3", "[1 a.k a.g]", "[]"},
			{"select *, g + 1 as n from a order by n, 4", "[2 2]", "[]"},
			{"select *, s as g from a order by g", "[a.g]", "[]"},
			{"select s as g, *, k as k from a order by g, k", "[1 a.k]", "[]"},
			{"select * from a join b on b.k = a.k order by k, h, 4", "[a.k b.h b.k]", "[]"},
			{"select b.*, a.g from a join b on b.k = a.k order by k, 2, 3", "[b.k b.h 2]", "[]"},
			{"select * from a join b on b.k = a.k left join c on c.k = b.k order by k, v, h, 6, 4, 8, 9", "[a.k c.v b.h c.k b.k c.v out]", "[]"},
			{"select c.*, b.*, h + 1 as v, a.s as n from a join b on b.k = a.k left join c on c.k = b.k order by v, 4, h, 6, n", "[c.v b.k c.h 3 4]", "[]"},
			{"select c.v as n, b.h + 1 as v, count(*) from a join b on b.k = a.k left join c on c.k = b.k group by n, v", "[]", "[column v column v]"},
			{"select * from a order by a.k, 9", "[a.k out]", "[]"},
			{`select s as "2", *, g as "1" from a order by 1`, "[1]", "[]"},
			{"select g + 1 as n, count(*) from a group by n", "[]", "[expression]"},
			{"select s as g, count(*) from a group by g", "[]", "[column g]"},
			{"select s as n, count(*) from a group by n", "[]", "[column s]"},
		}
		for _, test := range tests {
			q, tables := selectOf(t, test.src)
			named := stmttest.Named(q, tables...)
			order, group := []string{}, []string{}
			for _, o := range named.OrderBy {
				switch {
				case o.Position != 0:
					order = append(order, "out")
				case o.Result > 0:
					order = append(order, fmt.Sprint(o.Result))
				default:
					order = append(order, o.Name.Qualifier+"."+o.Name.Value)
				}
			}
			for _, e := range named.GroupBy {
				if e.Kind == stmt.ExprColumn {
					group = append(group, "column "+e.Column.Value)
				} else {
					group = append(group, "expression")
				}
			}
			is.Equal(t, test.order, fmt.Sprint(order), test.src)
			is.Equal(t, test.group, fmt.Sprint(group), test.src)
		}
	})

	t.Run("should take the first result column of a name of ORDER BY whatever the statement pass says", func(t *testing.T) {
		q, tables := selectOf(t, "select k, h as g, g as h from a order by g, 1")
		q.OrderBy[0].Result = 0
		is.Equal(t, 2, stmttest.Named(q, tables...).OrderBy[0].Result)

		q, tables = selectOf(t, "select g as n, k as n, count(*) from a group by g, k order by n")
		q.OrderBy[0].Result, q.OrderBy[0].Group = 2, 2
		named := stmttest.Named(q, tables...).OrderBy[0]
		is.Equal(t, "1 1", fmt.Sprint(named.Result, named.Group))
	})

	t.Run("should keep a grouping term that only a statement around the select has", func(t *testing.T) {
		q, tables := selectOf(t, "select s as n, count(*) from a group by n, h")
		is.Equal(t, "h", stmttest.Named(q, tables...).GroupBy[1].Column.Value)
	})

	t.Run("should match an ORDER BY with a grouping term that is an alias", func(t *testing.T) {
		q, tables := selectOf(t, "select s as n, g, count(*) as c from a group by g, n order by n, c, 2")
		named := stmttest.Named(q, tables...)
		is.Equal(t, 2, named.OrderBy[0].Group)
		is.Equal(t, 0, named.OrderBy[1].Group)
		is.Equal(t, 1, named.OrderBy[2].Group)
	})
}

func TestNameKinds(t *testing.T) {
	t.Run("should say what the terms are", func(t *testing.T) {
		for src, want := range map[string]string{
			"select k, g + 1 from a order by 2, 1":                                      "[ORDER BY a position of an expression ORDER BY a position]",
			"select * from a order by 2, k":                                             "[ORDER BY a position of a column of *]",
			"select *, g + 1 as n from a order by 4":                                    "[ORDER BY a position after *]",
			"select *, g + 1 as n from a order by n":                                    "[ORDER BY an alias after *]",
			"select *, s as g from a order by g":                                        "[ORDER BY a column of * before an alias]",
			"select s as g from a order by g":                                           "[ORDER BY an alias before a column]",
			"select a.k from a join b on b.k = a.k order by h":                          "[ORDER BY a bare column of one table]",
			"select a.k from a join b on b.k = a.k join c on c.k = a.k order by v, g":   "[ORDER BY a bare column of one table ORDER BY a bare column of one table]",
			"select b.*, c.* from a join b on b.k = a.k join c on c.k = a.k order by 4": "[ORDER BY a position of a column of *]",
			"select g, count(*) from a group by 1 order by 1":                           "[GROUP BY a position ORDER BY a position]",
			"select g + 1, count(*) from a group by 1":                                  "[GROUP BY a position of an expression]",
			"select g + 1 as n, count(*) from a group by n":                             "[GROUP BY an alias]",
			"select s as g, count(*) from a group by g":                                 "[GROUP BY a column before an alias]",
			"select k from a where k = 1 order by k":                                    "[]",
			"select a.g, k + 1 from a group by g, k having a.g > 1 order by a.k":        "[the select list a grouping term in another writing for one table HAVING a grouping term in another writing for one table ORDER BY a grouping term in another writing for one table]",
			"select g, max(a.g) from a group by g order by g":                           "[]",
			"select (a.g + 1) * 2 from a group by g + 1":                                "[the select list a grouping term in another writing for one table]",
			"select x.g, y.g from a x join a y on y.k = x.k group by x.g, y.g":          "[]",
			"select h, count(*) from a join b on b.k = a.k group by b.h":                "[the select list a grouping term in another writing for a join]",
		} {
			q, tables := selectOf(t, src)
			is.Equal(t, want, fmt.Sprint(stmttest.NameKinds(src, q, tables...)), src)
		}
	})
}

func TestNameErrorKind(t *testing.T) {
	t.Run("should say the error and the clause that has it", func(t *testing.T) {
		const src = "select k from a join b on b.k = a.k where g = 1 group by k order by k, 9"
		for _, test := range []struct {
			message string
			offset  int
			want    string
		}{
			{"ambiguous column name: k", 7, "error: an ambiguous name in the select list"},
			{"no such column: b.k", -1, "error: a missing name in ON"},
			{"no such column: g", 42, "error: a missing name in WHERE"},
			{"ambiguous column name: k", 57, "error: an ambiguous name in GROUP BY"},
			{"ambiguous column name: k", 68, "error: an ambiguous name in ORDER BY"},
			{"2nd ORDER BY term out of range - should be between 1 and 1", -1, "error: a position out of range in ORDER BY"},
			{"1st GROUP BY term out of range - should be between 1 and 1", -1, "error: a position out of range in GROUP BY"},
			{"aggregate functions are not allowed in the GROUP BY clause", -1, "error: an aggregate in GROUP BY"},
			{"no such table: a", -1, ""},
		} {
			is.Equal(t, test.want, stmttest.NameErrorKind(src, test.message, test.offset), test.message)
		}
	})
}
