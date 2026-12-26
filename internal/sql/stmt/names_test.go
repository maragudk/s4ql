package stmt_test

import (
	"errors"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSelect_ResolveGroups(t *testing.T) {
	// The keys of the resolved select on a table with the columns, as the canonical text writes them, or
	// what is not supported.
	resolve := func(t *testing.T, src string, columns ...string) string {
		t.Helper()
		st, err := stmt.Check(src)
		is.NotError(t, err, src)
		s := st.(*stmt.Select)
		is.True(t, s.AliasedGroups(), src)
		before := canonical(s)
		resolved, err := s.ResolveGroups(func(n stmt.Name) int {
			count := 0
			for _, c := range columns {
				if c == n.Fold() {
					count++
				}
			}
			return count
		})
		is.Equal(t, before, canonical(s), src)
		is.True(t, s.AliasedGroups(), src)
		if err != nil {
			var refused *stmt.NotSupportedError
			is.True(t, errors.As(err, &refused), src)
			is.True(t, vocabulary(t)[refused.What], refused.What)
			return stmt.Plain(err.Error())
		}
		is.True(t, !resolved.AliasedGroups(), src)
		return canonical(resolved)
	}

	t.Run("should take the expression of an alias unless a table has a column of its name", func(t *testing.T) {
		src := "select g / 2 as h, count(*) from t group by h order by h"
		is.Equal(t, `select "g" / 2 as "h", "count"(*) from "t" group by "g" / 2 order by "h"`, resolve(t, src, "g"))
		is.Equal(t, "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset 55)", resolve(t, src, "g", "h"))
		is.Equal(t, "s4ql: not supported: column outside GROUP BY (at offset 7)", resolve(t, "select g / 2 as h, count(*) from t group by h", "g", "h"))
		is.Equal(t, `select "a"."g" as "g", "count"(*) from "t" as "a" group by "g"`, resolve(t, "select a.g as g, count(*) from t as a group by g", "g"))
		is.Equal(t, `select "v" as "g", "g" as "v", "count"(*) from "t" group by "g", "v"`, resolve(t, "select v as g, g as v, count(*) from t group by g, v", "g", "v"))
	})

	t.Run("should keep a name that two tables have", func(t *testing.T) {
		src := "select a.g + 1 as g, count(*) from t as a join u as b on b.k = a.k group by g"
		is.True(t, len(resolve(t, src, "g", "g")) > 0)
		st, err := stmt.Check(src)
		is.NotError(t, err)
		s, err := st.(*stmt.Select).ResolveGroups(func(stmt.Name) int { return 2 })
		is.NotError(t, err)
		is.Equal(t, stmt.ExprColumn, s.GroupBy[0].Kind)
	})

	t.Run("should refuse what the alias stands for as the expression in its place", func(t *testing.T) {
		is.Equal(t, "s4ql: not supported: value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING (at offset 41)", resolve(t, "select 5 as n, count(*) from t group by  n"))
		is.Equal(t, "s4ql: not supported: value in GROUP BY; leave out the term, which groups nothing (at offset 43)", resolve(t, "select ? as n, count(*) from t group by g, n", "g"))
		is.Equal(t, "s4ql: not supported: randomblob in GROUP BY; group the rows in the application (at offset 52)", resolve(t, "select randomblob(4) as n, count(*) from t group by n"))
		is.Equal(t, "s4ql: not supported: column named twice in GROUP BY; leave out the later one (at offset 51)", resolve(t, "select g + 1 as n, count(*) from t group by g + 1, n", "g"))
		is.Equal(t, "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset 55)", resolve(t, "select g + 1 as n, count(*) from t group by n order by g", "g"))
		is.Equal(t, "s4ql: not supported: DISTINCT with GROUP BY; leave out DISTINCT (at offset 7)", resolve(t, "select distinct g + 1 as n, count(*) from t group by n", "g"))
	})

	t.Run("should leave a select alone whose GROUP BY names no alias", func(t *testing.T) {
		for _, src := range []string{"select g as g, count(*) from t group by g", "select g + 1 as n, count(*) from t group by 1", "select g + 1 as n, count(*) from t group by g + 1", "select g as n from t"} {
			st, err := stmt.Check(src)
			is.NotError(t, err, src)
			s := st.(*stmt.Select)
			is.True(t, !s.AliasedGroups(), src)
			resolved, err := s.ResolveGroups(nil)
			is.NotError(t, err)
			is.True(t, resolved == s, src)
		}
	})
}

func TestCheck_positions(t *testing.T) {
	t.Run("should group by the result column at the position", func(t *testing.T) {
		st, err := stmt.Check("select v, g + 1, count(*) from t group by 2, 1 order by 2 desc, 3, 1")
		is.NotError(t, err)
		s := st.(*stmt.Select)
		is.Equal(t, `select "v", "g" + 1, "count"(*) from "t" group by "g" + 1, "v" order by 2 desc, 3, 1`, canonical(s))
		groups := make([]int, 0, 3)
		for _, c := range s.OrderBy {
			groups = append(groups, c.Group)
		}
		is.True(t, slices.Equal([]int{1, 0, 2}, groups))
	})

	t.Run("should refuse other forms of a position and values in GROUP BY", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"select g, count(*) from t group by +1", "position in GROUP BY other than a decimal number; write the number alone (at offset 35)"},
			{"select g, count(*) from t group by (1)", "position in GROUP BY other than a decimal number; write the number alone (at offset 35)"},
			{"select g, count(*) from t group by 0x1", "position in GROUP BY other than a decimal number; write the number alone (at offset 35)"},
			{"select g, count(*) from t group by 1 + 0", "value in GROUP BY; read the rows of the group in a statement of their own, and compute it in the application (at offset 35)"},
			{"select g, count(*) from t group by g, ?", "value in GROUP BY; leave out the term, which groups nothing (at offset 38)"},
			{"select 5, count(*) from t group by 1", "value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING (at offset 35)"},
			{"select 5 from t group by 1", "value in GROUP BY; add count(*) to the select list, leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING (at offset 25)"},
			{"select k from t where k = (select 5 from t group by 1)", "value in GROUP BY; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 52)"},
			{"select g, count(*) from t group by g, 1", "column named twice in GROUP BY; leave out the later one (at offset 38)"},
			{"select hex(randomblob(4)), count(*) from t group by 1", "randomblob in GROUP BY; group the rows in the application (at offset 52)"},
			{"select g, 5, count(*) from t group by g order by 2", "value in ORDER BY; leave out the term, which orders nothing (at offset 49)"},
			{"select g, count(*) from t group by g order by 1, g", "column named twice in ORDER BY; leave out the later one (at offset 49)"},
			{"select g, count(*) from t group by g order by ?", "value in ORDER BY; leave out the term, which orders nothing (at offset 46)"},
			{"select g, count(*) from t group by g order by (1)", "position in ORDER BY other than a decimal number; write the number alone (at offset 46)"},
		} {
			_, err := stmt.Check(c.src)
			is.True(t, err != nil, c.src)
			is.Equal(t, "s4ql: not supported: "+c.want, stmt.Plain(err.Error()), c.src)
			var refused *stmt.NotSupportedError
			is.True(t, errors.As(err, &refused))
			is.True(t, vocabulary(t)[refused.What], refused.What)
		}
	})
}
