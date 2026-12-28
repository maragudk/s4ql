package stmt_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSelect_Distinct(t *testing.T) {
	t.Run("should read every select list and clause of a plain select", func(t *testing.T) {
		for _, src := range []string{
			"select distinct a from t",
			"select distinct * from t",
			"select distinct a, 1, ?, a, b+1 as c, 'x' as d, exists (select * from u) from t",
			"select distinct t.*, u.k from t join u on u.k=t.k where t.a>1 order by t.k, u.k desc limit 3",
			"select distinct 1",
			"select distinct a from t order by a limit ?",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			is.True(t, s.(*stmt.Select).Distinct, src)
			is.Equal(t, 7, s.(*stmt.Select).DistinctAt, src)
		}
	})

	t.Run("should read a subquery with DISTINCT", func(t *testing.T) {
		for _, src := range []string{
			"select * from t where a=(select distinct b from u)",
			"select * from t where a=(select distinct b from u order by b desc limit 1)",
			"select * from t where a=(select distinct * from u)",
			"select * from t where exists (select distinct b, randomblob(4) from u order by k limit 1)",
			"delete from t where a=(select distinct b from u)",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			var subs []stmt.Select
			switch s := s.(type) {
			case *stmt.Select:
				is.True(t, !s.Distinct, src)
				subs = s.Subqueries
			case *stmt.Delete:
				subs = s.Subqueries
			}
			is.Equal(t, 1, len(subs), src)
			is.True(t, subs[0].Distinct, src)
		}
	})

	t.Run("should read ALL as a plain select", func(t *testing.T) {
		s, err := stmt.Check("select all a, b+1 from t")
		is.NotError(t, err)
		is.True(t, !s.(*stmt.Select).Distinct)
		is.Equal(t, 2, len(s.(*stmt.Select).Results))
	})

	t.Run("should match an expression of ORDER BY with the last such result", func(t *testing.T) {
		s, err := stmt.Check("select distinct a+1, b, a+1 from t order by a+1 desc, b")
		is.NotError(t, err)
		by := s.(*stmt.Select).OrderBy
		is.Equal(t, 3, by[0].Result)
		is.True(t, by[0].Descending)
		is.Equal(t, "b", by[1].Name.Value)
	})
}

func TestSelect_Distinct_refusals(t *testing.T) {
	for _, tc := range []struct {
		sql, what string
		offset    int
	}{
		{"select distinct count(*) from t", "DISTINCT with an aggregate", 7},
		{"select distinct max(a) + abs(a) from t", "DISTINCT with an aggregate", 7},
		{"select distinct max(a), 1 from t having max(a) > 1", "DISTINCT with an aggregate", 7},
		{"select * from t where a=(select distinct max(a) from u)", "DISTINCT with an aggregate", 32},
		{"select distinct a, count(*) from t group by a", "DISTINCT with GROUP BY", 7},
		{"select distinct a from t group by a having a > 1", "DISTINCT with GROUP BY", 7},
		{"select distinct a+1, sum(b) from t group by a+1", "DISTINCT with GROUP BY", 7},
		{"select distinct a from t group by a, b", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select distinct count(*) from t group by a", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select distinct a from t group by a, b having count(*) > 1", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select * from t where a=(select distinct randomblob(1) from u limit 1)", "DISTINCT with randomblob", 32},
		{"select * from t where a=(select distinct a from u group by a, b)", "DISTINCT with GROUP BY that the select list does not repeat", 32},
		{"select * from t where a=(select distinct 7 from u group by a)", "DISTINCT with GROUP BY that the select list does not repeat", 32},
		{"select * from t where a=(select distinct a+1 from u group by a+1, b)", "DISTINCT with GROUP BY that the select list does not repeat", 32},
		{"select distinct count(*) from t group by a order by a limit 2", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select distinct a, randomblob(4) from t", "DISTINCT with randomblob", 7},
		{"select distinct hex(randomblob(4))", "DISTINCT with randomblob", 7},
		{"select distinct a from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 34},
		{"select distinct a from t order by a+1 limit 1", "ORDER BY outside the list of SELECT DISTINCT", 34},
		{"select * from t where a=(select distinct a from u order by a+1)", "ORDER BY outside the list of SELECT DISTINCT", 59},
		{"select * from t where a=(select distinct a from u order by a+1 limit 1)", "ORDER BY outside the list of SELECT DISTINCT", 59},
		{"select * from t where a=(select distinct a from u order by a is null limit 1)", "ORDER BY outside the list of SELECT DISTINCT", 59},
		{"select * from t where a=(select distinct * from u order by a+1 limit 1)", "ORDER BY outside the list of SELECT DISTINCT", 59},
		{"select distinct a from t group by a, b order by count(*)", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select * from t where a=(select distinct a from u order by b, a+1 limit 1)", "ORDER BY outside the list of SELECT DISTINCT", 62},
		{"select distinct a as x from t order by x+1", "ORDER BY outside the list of SELECT DISTINCT", 39},
		{"select distinct a as x from t order by x+1 limit 1", "ORDER BY outside the list of SELECT DISTINCT", 39},
		{"select distinct 7, ? from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 37},
		{"select distinct * from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 34},
		{"select distinct b, t.* from t order by a+1 limit 1", "ORDER BY outside the list of SELECT DISTINCT", 39},
		{"select distinct a, 7 from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 37},
		{"select distinct a, a+? from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 39},
		{"select distinct a, b as a from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 42},
		{"select distinct a, a as b from t order by a+1", "ORDER BY outside the list of SELECT DISTINCT", 42},
		{"select distinct randomblob(4) from t limit 1", "DISTINCT with randomblob", 7},
		{"select distinct a from t order by count(*)", "ORDER BY an aggregate with DISTINCT", 34},
		{"select distinct a from t order by a, 1", "column named twice in ORDER BY", 37},
		{"select distinct a from t order by +1", "position in ORDER BY other than a decimal number", 34},
		{"select distinct a from t order by ?", "value in ORDER BY", 34},
		{"select distinct a from t order by (a)", "parentheses in ORDER BY", 34},
		{"select distinct a+1 from t order by (a+1)", "expression in ORDER BY", 36},
		{"select distinct *, a+1 from t order by a+1", "ORDER BY an expression after * in the list of SELECT DISTINCT", 39},
		{"select distinct count(distinct a) from t", "DISTINCT with an aggregate", 7},
		{"select sum(distinct a) from t", "DISTINCT in sum or avg", 11},
		{"select avg(distinct a) from t", "DISTINCT in sum or avg", 11},
		{"select total(distinct a) from t", "DISTINCT in total", 13},
		{"select group_concat(distinct a) from t", "DISTINCT in group_concat or string_agg", 7},
		{"select string_agg(distinct a, ',') from t", "DISTINCT in group_concat or string_agg", 7},
		{"select min(distinct a) from t", "DISTINCT in a call", 11},
		{"select max(distinct a) from t", "DISTINCT in a call", 11},
		{"select count(all a) from t", "ALL in a call", 13},
		{"select lower(distinct a) from t", "DISTINCT in a call", 13},
		{"select hex(all a) from t", "ALL in a call", 11},
	} {
		_, err := stmt.Check(tc.sql)
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), tc.sql)
		is.Equal(t, tc.what, refused.What, tc.sql)
		is.Equal(t, tc.offset, refused.Offset, tc.sql)
		checkNotSupported(t, tc.sql, err, refused)
	}
}
