package stmt_test

import (
	"errors"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestBody_beside(t *testing.T) {
	const (
		beside = "CTE or subquery in FROM beside another table; "
		same   = beside + "write this statement, which gives the same rows, with each column named as its table spells it"
		index  = "; each JOIN needs a primary key or an index of its table that begins with a column that its ON compares by =, outside OR, with a value or a column of an earlier table"
		limit  = "; LIMIT needs the primary key, or the columns of a unique index that are all NOT NULL, of each table in ORDER BY"
		apart  = beside + "no rewrite as one statement is known to give these rows; in one transaction, run its SELECT and a SELECT for each other table as statements of their own, and do the joins and the rest of this statement, such as WHERE, GROUP BY, ORDER BY, and LIMIT, on their rows in the application; the rows of a table after JOIN or LEFT JOIN whose ON is k = v, or k = v and further conditions joined to it by AND, with a column k of that table and a value v of an earlier one, can be read with k IN (?, ?) for those values"
	)
	refusal := func(t *testing.T, sql, at string) string {
		t.Helper()
		_, err := stmt.Check(sql)
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), sql)
		is.Equal(t, strings.LastIndex(sql, at), refused.Offset, sql)
		checkNotSupported(t, sql, err, refused)
		return refused.What
	}

	for _, tc := range []struct{ name, sql, at, what, rewrite string }{
		{"should write the table and columns of a CTE", "with x as (select k, v from t where v > 1) select * from x join u on u.k = x.k", "x join", same + index,
			"select x.k, x.v, u.* from t as x join u on u.k = x.k where x.v > 1"},
		{"should put the conditions of a body after LEFT JOIN behind its ON", "select u.k from u left join (select k, v from t where v > 1) as x on u.k = x.k where x.k is null", "(select", same + index,
			"select u.k from u left join t as x on u.k = x.k and x.v > 1 where x.k is null"},
		{"should put the conditions of a body before those of WHERE", "with x as (select k, v from t where v > 1 or v < 0) select u.k from u join x on u.k = x.k where u.k > 2 or u.k = 5", "x on", same + index,
			"select u.k from u join t as x on u.k = x.k where (x.v > 1 or x.v < 0) and (u.k > 2 or u.k = 5)"},
		{"should write keywords as the statement does", "WITH x AS (SELECT k FROM t WHERE k > 1) SELECT x.k FROM u JOIN x ON u.k = x.k", "x ON", same + index,
			"SELECT x.k FROM u JOIN t AS x ON u.k = x.k WHERE x.k > 1"},
		{"should give the order of the arguments", "with x as (select k from t where k > ?) select ? as a, x.k from u join x on u.k = x.k", "x on", same + ", with the arguments in the order 2, 1" + index,
			"select ? as a, x.k from u join t as x on u.k = x.k where x.k > ?"},
		{"should give an argument twice for a CTE that two joins read", "with x as (select k from t where k > ?) select x.k from x join x as y on y.k = x.k", "x join", same + ", with the arguments in the order 1, 1" + index,
			"select x.k from t as x join t as y on y.k = x.k where x.k > ? and y.k > ?"},
		{"should say what LIMIT needs", "select x.k from u join (select k from t) as x on u.k = x.k order by x.k limit 2", "(select", same + index + limit,
			"select x.k from u join t as x on u.k = x.k order by x.k limit 2"},
		{"should keep each name where every body shows all its columns", "select a from (select * from t) as x join u on u.k = x.k order by b", "(select", same + index,
			"select a from t as x join u on u.k = x.k order by b"},
		{"should keep terms of ORDER BY that name different columns", "select x.k, u.v as w, u.k + 1 from (select k from t) as x join u on u.k = x.k order by 3, w, 1, u.k", "(select", same + index,
			"select x.k, u.v as w, u.k + 1 from t as x join u on u.k = x.k order by 3, w, 1, u.k"},
		{"should write the name of the body before the name of a column alone", "select k, j from (select k from t) as x join (select j from u) as y on j = k order by j", "(select k", same + index,
			"select x.k, y.j from t as x join u as y on y.j = x.k order by y.j"},
		{"should put spaces between tokens that the rewrite brings together", `with x as(select"k"from t where"k">1)select"x"."k"from u join x on"x"."k"=u.k`, "x on", same + index,
			`select"x"."k"from u join t as x on"x"."k"=u.k where x."k">1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			is.Equal(t, tc.what+":\n"+tc.rewrite+"\n", refusal(t, tc.sql, tc.at))
			_, err := stmt.Check(tc.rewrite)
			is.NotError(t, err)
		})
	}

	t.Run("should name no rewrite for any other form", func(t *testing.T) {
		for _, tc := range []struct{ sql, at string }{
			// The body.
			{"select x.v from u left join (select k, coalesce(v, 1) as v from t) as x on u.k = x.k", "(select"},
			{"select x.w from u join (select k, v as w from t) as x on u.k = x.k", "(select"},
			{"select x.k from u join (select *, k from t) as x on u.k = x.k", "(select"},
			{"select x.k from u join (select k, k from t) as x on u.k = x.k", "(select"},
			{"with x(a) as (select k from t) select x.a from u join x on u.k = x.a", "x on"},
			{"select k from u join (select k from t) on u.k = 1", "(select"},
			{"with x as (select k from t where k + 1 > 2) select x.k from u join x on u.k = x.k", "x on"},
			{"with x as (select k from t where v like 'a%') select x.k from u join x on u.k = x.k", "x on"},
			{"with x as (select k from t where k in (select k from u)) select x.k from u join x on u.k = x.k", "x on"},
			{"with x as (select v, count(*) as n from t group by v) select * from u join x on u.k = x.v", "x on"},
			{"with x as (select distinct v from t) select u.k from u join x on u.k = x.v", "x on"},
			{"with x as (select k from t order by k limit 2) select u.k from x join u on u.k = x.k", "x join"},
			{"with x as (select count(*) as n from t) select u.k from u join x on u.k = x.n", "x on"},
			{"with x as (select 1 as n) select u.k from u join x on u.k = x.n", "x on"},
			{"with x as (select t.k, u.v from t join u on u.k = t.k) select x.k from x join v on v.k = x.k", "x join"},
			{"with y as (select k from t), x as (select k from y) select x.k from x join u on u.k = x.k", "x join"},
			{"select x.k from u join (select bad.* from t) as x on u.k = x.k", "(select"},
			// A window function in a body sees the rows of the body, and not those of the join.
			{"with x as (select k, count(*) over () as n from t) select * from x join u on u.k = x.k", "x join"},
			{"with x as (select k, row_number() over (order by k) as n from t) select * from u left join x on u.k = x.k", "x on"},
			{"with y as (select k, count(*) over () as n from t), x as (select k from y where n > 1) select * from x join u on u.k = x.k", "x join"},
			{"select * from (select k from (select k, count(*) over () as n from t)) as x join u on u.k = x.k", "(select k from ("},
			{"with x as (select k from t where v > 1), y as (select k, count(*) over () as n from t) select x.k, y.n from x join y on y.k = x.k", "x join"},
			{"select x.k, count(*) over () as n from (select k from t) as x join u on u.k = x.k", "(select"},
			{"select x.k, row_number() over (order by x.k) as n from (select k from t) as x join u on u.k = x.k order by n", "(select"},
			// SQLite names such a column of a body by its place in the list.
			{"select x.column2 from u join (select k, \"true\", column2 from t) as x on u.k = x.k", "(select"},
			{"select x.column2 from u join (select * from t) as x on u.k = x.k", "(select"},
			// The joins.
			{"select x.k from (select k from t) as x right join u on u.k = x.k", "(select"},
			{"select x.k from (select k from t) as x, u", "(select"},
			{"select x.k from (select k from t) as x join u using (k)", "(select"},
			{"select x.k from (select k from t) as x join u on u.k > x.k", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k or u.k = 1", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k and u.k + 1 > 2", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k + 1", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = v.k join v on v.k = x.k", "(select"},
			// What stands around the body.
			{"with x as (select k from t), y as (select k from t) select x.k from x join u on u.k = x.k", "x join"},
			{"select x.k from (select k from t) as x join u on u.k = x.k where x.k = (select max(k) from u)", "(select k"},
			{"select x.v from (select k from t) as x join u on u.k = x.k", "(select"},
			{"select a from (select k from t) as x join u on u.k = x.k join v on v.k = x.k", "(select"},
			{"select a + 1 from (select k from t) as x join u on u.k = x.k", "(select"},
			{"select *, u.v as k from (select k from t) as x join u on u.k = x.k order by k", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k where x.k + 1 > 2", "(select"},
			{"select x.k from u left join (select k, v from t where v <> 'xx') as x on u.k = x.k where x.v like '%' escape x.v and x.k > 0", "(select"},
			{"select u.v as w from (select * from t) as x join u on u.k = x.k where w = 1", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k order by x.k + 1", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k limit 1", "(select"},
			{"select distinct x.k from (select k from t) as x join u on u.k = x.k order by x.k", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k group by x.k order by x.k limit 1", "(select"},
			{"select x.\"column2:1\" from (select * from t) as x join u on u.k = x.k", "(select"},
			{"select *, u.v as column2 from (select * from t) as x join u on u.k = x.k order by column2", "(select"},
			{"select x.*, u.v as \"true\" from (select * from t) as x join u on u.k = x.k order by \"true\"", "(select"},
			// A term twice, in another writing.
			{"select u.*, x.k as v from (select k from t) as x join u on u.k = x.k order by v, u.v", "(select"},
			{"select u.*, x.k from (select k from t) as x join u on u.k = x.k order by k, u.k", "(select"},
			{"select count(*) from (select k from t) as x join u on u.k2 = x.k group by k + 1, x.k + 1", "(select"},
			{"select k + 1 as a, x.k + 1 as b from (select k from t) as x join u on u.k2 = x.k group by x.k + 1 order by a, b", "(select"},
			// Both tables can have the column.
			{"select k from (select id, k from t) as x join u on u.k2 = x.id", "(select"},
			// The name of the result column would change.
			{"select k + 1 from (select k from t) as x join (select j from u) as y on y.j = x.k", "(select k"},
			// The name k is the column that is grouped, and the alias of another one.
			{"select u.v as k, count(*) from (select k from t) as x join u on u.k2 = x.k group by k", "(select"},
			{"select x.k from (select k from t) as x join u on u.k2 = x.k order by k, x.k", "(select"},
			{"select x.k from (select k from t) as x join u on u.k = x.k order by x.k, 1", "(select"},
			{"select x.k as a from (select k from t) as x join u on u.k = x.k order by a, x.k", "(select"},
			{"select x.*, x.k from (select k from t) as x join u on u.k = x.k order by x.k, 2", "(select"},
			{"select * from (select * from t) as x join u on u.k = x.k order by j, x.j", "(select"},
			{"select count(*) from (select k from t) as x join u on u.k2 = x.k group by k, x.k", "(select"},
			{"select x.k, count(*) from (select k from t) as x join u on u.k = x.k group by 1, x.k", "(select"},
			// The rewrite would be refused.
			{"select x.k from (select k from t) as x join u on u.k = x.k where x.k = ?01", "(select"},
		} {
			is.Equal(t, apart, refusal(t, tc.sql, tc.at), tc.sql)
		}
	})
}

func TestPlantBodyAdvice(t *testing.T) {
	plant := func(sql string) string {
		_, err := stmt.Check(sql)
		return stmt.PlantBodyAdvice(sql, err).Error()
	}

	t.Run("should write a value of the list of a body in place of its name", func(t *testing.T) {
		got := plant("select x.v from u left join (select k, coalesce(v, 1) as v from t) as x on u.k = x.k")
		is.True(t, strings.Contains(got, ":\nselect coalesce(x.v, 1) as v from u left join t as x on u.k = x.k\n"), got)
	})

	t.Run("should leave any other error as it is", func(t *testing.T) {
		for _, sql := range []string{
			"select x.v from u left join (select k, v from t) as x on u.k = x.k",
			"select x.k from u left join (select distinct k from t) as x on u.k = x.k",
			"select x.n from u join (select k, count(*) over () as n from t) as x on u.k = x.k",
			"select x.n from u join (select k, row_number() over (order by k) as n from t) as x on u.k = x.k",
			"vacuum",
		} {
			_, err := stmt.Check(sql)
			is.Equal(t, err.Error(), plant(sql))
		}
		is.True(t, stmt.PlantBodyAdvice("select 1", nil) == nil)
	})
}
