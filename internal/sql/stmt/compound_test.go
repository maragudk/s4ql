package stmt_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestCompound(t *testing.T) {
	// SQLite gives one answer to each text and to its canonical text; see [verify].
	t.Run("should mean what SQLite takes the text for", func(t *testing.T) {
		for _, src := range []string{
			"select * from t union select * from t",
			"select * from t union all select * from t",
			"select 1 union select 2",
			"select 1 union all select null union select 'a' union all select 1.5",
			"select * from t where v = 1 union select * from t",
			"select * from t union select * from t order by v",
			"select k, v from t union all select v, k from u order by 2 desc, k limit 3",
			"select k as a from t union all select v as b from u order by a, b limit ?",
			"select t.k from t join u on u.k = t.k union all select k from u order by t.k",
			"select k from t where v = ? union all select k from u where v = ? order by k limit ?",
			"select ?, k from t union select ?, k from u",
			"select count(*), v from t group by v having count(*) > 1 union all select distinct k, v from u order by 1",
			"with x as (select k from t union all select k from u) select * from x",
			"with x(a, b) as (select k, v from t union select k, v from u) select a, count(*) from x where b > 1 group by a",
			"with x as (select k from t where v = ?) select k from x union all select k from x where k = ? union select k from u",
			"with x as (select k from t), y as (select k from x union all select k from x) select k from y union all select k from y",
			"select * from (select k from t union select k from u) as x where k > 1",
			"select * from (select k from t union all select k from u order by k limit 2)",
			"select * from (select k from t where k in (select v from u) union all select 1) order by k",
			"select 1 union all select * from (select k from t order by k limit 1)",
			"with x as (select k from t union select k from u) select 1",
			"select 1 order by 1 union select 2",
			"select 1 limit 1 union all select 2",
			"select * from (select 1 order by 1 intersect select 2)",
		} {
			o, _ := verify(t, src)
			is.Equal(t, supported, o, src)
		}
	})

	// shape writes the tree: the arms in brackets, with "distinct" before those whose duplicates are dropped.
	var shape func(s *stmt.Select) string
	shape = func(s *stmt.Select) string {
		if !s.Compound {
			return s.Table.Value
		}
		text := "[" + shape(s.Body.Select)
		for _, a := range s.Body.Arms {
			text += " " + strings.ToLower(a.Operator()) + " " + shape(a.Select)
		}
		if text += "]"; s.Distinct {
			text = "distinct " + text
		}
		return text
	}
	t.Run("should drop the duplicates of every arm before the last UNION, and of none after it", func(t *testing.T) {
		for _, tc := range []struct{ src, want string }{
			{"select * from a union all select * from b union all select * from c", "[a union all b union all c]"},
			{"select * from a union select * from b union select * from c", "distinct [a union b union c]"},
			{"select * from a union select * from b union all select * from c", "[distinct [a union b] union all c]"},
			{"select * from a union all select * from b union select * from c", "distinct [a union all b union c]"},
			{"select * from a union select * from b union all select * from c union select * from d union all select * from e union all select * from f",
				"[distinct [a union b union all c union d] union all e union all f]"},
		} {
			is.Equal(t, tc.want, shape(selectOf(t, tc.src)), tc.src)
		}
	})

	t.Run("should give the order and the limit to the compound, and each operator its offset", func(t *testing.T) {
		const src = "select k from t union select v as n from u union all select k from t order by n desc, 1 limit 5"
		s := selectOf(t, src)
		is.Equal(t, 2, len(s.OrderBy))
		is.Equal(t, "n", s.OrderBy[0].Name.Value)
		is.True(t, s.OrderBy[0].Descending && s.OrderBy[1].Position == 1)
		is.True(t, s.Limited())
		is.Equal(t, strings.Index(src, "union all"), s.Body.Arms[0].Offset)
		is.Equal(t, strings.Index(src, "union"), s.Body.Select.DistinctAt)
		is.True(t, !s.Body.Select.Limited() && s.Body.Select.OrderBy == nil && s.Body.Arms[0].Select.OrderBy == nil && !s.Body.Arms[0].Select.Limited())
		is.Equal(t, stmt.Span{Start: 0, End: len(src)}, s.Span)
	})

	t.Run("should count the parameters of a CTE that two arms read once", func(t *testing.T) {
		s := selectOf(t, "with x as (select k from t where v = ?) select k from x where k = ? union all select k from x limit ?")
		is.Equal(t, 3, s.Parameters())
	})
}

func TestCompound_refusals(t *testing.T) {
	const (
		correlated = ", or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
		rows       = "values"
		set        = "%v; write SELECT a FROM (SELECT a, 1 AS select_no FROM ... UNION SELECT a, 2 FROM ...) GROUP BY a HAVING %v, with the name of each result column in place of a, or, for one column of one type without NULL, SELECT DISTINCT a FROM ... WHERE a %v (SELECT a FROM ...); where several SELECTs stand before the %[1]v, the first of the two is all of them, in a subquery in FROM"
		values     = "VALUES in a compound SELECT; write SELECT with the values of one row, without FROM, once for each row, with the same operator before each"
		order      = "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY"
		term       = "expression in ORDER BY; write the position that it has in the first SELECT with it in its list, as in ORDER BY 2, or, where no SELECT has it, read the compound in a subquery in FROM, and give it an alias in the list of the SELECT around that to order by"
		random     = "randomblob in a compound SELECT; call it in a SELECT that reads the rows, as in SELECT a, randomblob(16) FROM (SELECT a FROM ... UNION ALL SELECT a FROM ...), with UNION ALL also for UNION, if every SELECT calls it for the same result column, and otherwise run each SELECT in a statement of its own and put the rows together in the application"
		value      = "compound SELECT as a value; run it in a statement of its own first, and give its value as an argument, NULL without a row" + correlated
		exists     = "compound SELECT in EXISTS; "
	)
	intersect, except := fmt.Sprintf(set, "INTERSECT", "count(*) = 2", "IN"), fmt.Sprintf(set, "EXCEPT", "max(select_no) = 1", "NOT IN")
	for _, tc := range []struct{ sql, at, what string }{
		{"select k from t intersect select k from u", "intersect", intersect},
		{"select k from t except select k from u", "except", except},
		{"select k from t union select k from u except select k from u", "except", except},
		{"select k from t except select k from u union select k from u", "except", except},
		{"with x as (select k from t intersect select k from u) select * from x", "intersect", intersect},
		{"select k from t union all values (1)", rows, values},
		{"select * from (select k from t union values (1), (2))", rows, values},
		{"with x as (select k from t union all select k from u order by k) select * from x", "order", order},
		{"select * from (select k from t union select k from u order by k)", "order", order},
		{"select k from t union select k from u order by k + 1", "k + 1", term},
		{"select k from t union select k from u order by -k", "-k", term},
		{"select 'b' union all select 'a' order by 'b' limit 1", "'b'", term},
		{"select hex(randomblob(4)) from t union all select k from u", "randomblob", random},
		{"select k from t union all select hex(randomblob(4)) from u", "randomblob", random},
		{"select k from t where v = (select k from t union select k from u)", "union", value},
		{"select k from t where v = (select k from t intersect select k from u)", "intersect", value},
		{"update t set v = 1 where v = (select k from t union all select k from u)", "union", value},
		{"select k from t where exists (select k from t union select k from u)", "union", exists + "write one EXISTS for each SELECT, joined by OR in parentheses" + correlated},
		{"select exists (select k from t union all select k from u)", "union", exists + "write one EXISTS for each SELECT, each a result column of its own, and join them by OR in the application" + correlated},
		{"select k from t where exists (select k from t union select k from u limit 0)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select exists (select 1 union all select k from t)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select 1)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select t.k from t join u on u.k = t.k)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select k from u where u.k = 1)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select u.k from u where v = 1)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select k as n from u)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select 1 from u as x)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union all select u.* from u)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from u union select count(*) from t)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union select k from t group by k)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union select k from (select k from t))", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"with x as (select k from u) select k from t where exists (select k from t union select k from x)", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t union select k from u where k in (select k from t))", "union", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
		{"select k from t where exists (select k from t except select k from u)", "except", exists + "run it in a statement of its own first, and decide in the application by whether it gives a row" + correlated},
	} {
		_, err := stmt.Check(tc.sql)
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), tc.sql)
		is.Equal(t, tc.what, refused.What, tc.sql)
		is.Equal(t, strings.LastIndex(tc.sql, tc.at), refused.Offset, tc.sql)
		checkNotSupported(t, tc.sql, err, refused)
	}

	t.Run("should not give the error of a compound where SQLite fails before it", func(t *testing.T) {
		const compound = " select 1 limit 1 union select 2"
		for src, supports := range map[string]bool{
			"with a(x collate nocase) as (select 1)" + compound:                                                                                                                                                false,
			"with a(x asc) as (select 1)" + compound:                                                                                                                                                           false,
			"with a as (select 1 from b natural outer join c)" + compound:                                                                                                                                      false,
			"with a as (select 1 from b inner left join c)" + compound:                                                                                                                                         false,
			"with a as (select 1 from b on 1)" + compound:                                                                                                                                                      false,
			"with a as (select 1 from (b on 1))" + compound:                                                                                                                                                    false,
			"with a as (select sum(x) over (rows between current row and 1 preceding) from b)" + compound:                                                                                                      false,
			"select (1, 2) in ((1), (2)) limit 1 union select 2":                                                                                                                                               false,
			"select ((1, 2)) in ((1), (2)) limit 1 union select 2":                                                                                                                                             false,
			"with a as (select sum(distinct x) over () from b)" + compound:                                                                                                                                     false,
			"insert into t select sum(distinct x) over () from b limit 1 union select 2":                                                                                                                       false,
			"with a as (select sum(distinct x) over () from b), c as (select 1), c as (select 2) insert into t select 1":                                                                                       false,
			"with a as (select sum(x order by x) over () from b)" + compound:                                                                                                                                   false,
			"with a as (select 1 from b window w as (order by x), v as (w order by x))" + compound:                                                                                                             false,
			"with a as (select sum(x) over (w order by x) from b window w as (order by x))" + compound:                                                                                                         false,
			"select * from (values (1), (2, 3)) limit 1 union select 2":                                                                                                                                        false,
			"insert into t values (1), (2, 3) on conflict (a) do update set c = (select 1 limit 1 union select 2)":                                                                                             false,
			"insert into t select 1 from b where true on conflict (a) do update set (a, b) = (1, 2, 3), c = (select 1 limit 1 union select 2)":                                                                 false,
			"with a as (select max(1" + strings.Repeat(", 1", 1200) + "))" + compound:                                                                                                                          false,
			"with a as (select 1 from b" + strings.Repeat(", b", 200) + ")" + compound:                                                                                                                         false,
			"with a as (select 1" + strings.Repeat(" + 1", 1100) + ")" + compound:                                                                                                                              false,
			"with a as (select 1 not in (1" + strings.Repeat(" not in (1", 600) + strings.Repeat(")", 602) + compound:                                                                                          false,
			"select ?" + strings.Repeat(", ?", 32769) + " limit 1 union select 2":                                                                                                                              false,
			"with a as (select count(distinct x), count(*) over (partition by x order by y) from b where x like 'a' and (y between 1 and 2) or c in (1, 2))" + compound:                                        true,
			"select k from t where k in (1" + strings.Repeat(", 1", 450) + ") limit 1 union all select 1":                                                                                                      false,
			"select k from t where k in (1" + strings.Repeat(", 1", 450) + ") order by k union all select 1":                                                                                                   false,
			"select k from t where k in (1" + strings.Repeat(", 1", 450) + ")" + strings.Repeat(" union all select 1", 500):                                                                                    false,
			"insert into t select k from t where k in (1" + strings.Repeat(", 1", 450) + ")" + strings.Repeat(" union all select 1", 500):                                                                      false,
			"insert into t select 1" + strings.Repeat(" union all select 1", 500):                                                                                                                              true,
			"select * from (values (0x10000000000000000), (1)) limit 1 union select 2":                                                                                                                         false,
			"insert into t values (1 = 2 collate nosuch), (2) on conflict (a) do update set c = (select 1 limit 1 union select 2)":                                                                             false,
			"insert into t select * from (values (0x10000000000000000), (1)) where 1 in (with a as (select 1), a as (select 2) select 1)":                                                                      false,
			"select 1 not in (1" + strings.Repeat(" not in (1", 369) + strings.Repeat(")", 370) + " limit 1 union select 2":                                                                                    false,
			"select 1 from (b" + strings.Repeat(", b", 199) + "), c limit 1 union select 2":                                                                                                                    false,
			"select ?1 limit 1 union select 2":                                                                                                                                                                 true,
			"insert into t select :b limit 1 union select :a":                                                                                                                                                  true,
			"select k from t" + strings.Repeat(" union all select k from t", 500):                                                                                                                              true,
			"select k from t" + strings.Repeat(" union all select k from t", 150) + " limit 1 union select 2":                                                                                                  true,
			"with a as (select 1), a as (select 2) select 1 limit 1 union select 2":                                                                                                                            true,
			"with a as (select 1), a as (select 2) select k from t" + strings.Repeat(" union all select k from t", 500):                                                                                        true,
			"with x as (select 1 limit 1" + strings.Repeat(" union all select 1", 499) + " union all values (2)), x as (select 2) select 1 order by 1 union select 2":                                          true,
			"insert into t select 1" + strings.Repeat(" on conflict(k) do update set k=1", 195) + " returning " + strings.Repeat("1 in (", 150) + "select 1 limit 1 union select 2" + strings.Repeat(")", 150): false,
			"with a as (select 1 from b natural left outer join c)" + compound:                                                                                                                                 true,
			"select 1 limit 1 union select 2 from b inner left join c":                                                                                                                                         false,
			"select 1 where 1 in (select 1 limit 1 union select 2) union select 2 from b inner left join c":                                                                                                    true,
			"with a(x) as (select 1 from b left join c on 1)" + compound:                                                                                                                                       true,
			"with a(x asc) as (select 1), a as (select 2) insert into t select 1":                                                                                                                              false,
			"with a as (select 1 from b on 1) insert into t select 1 limit 1 union select 2":                                                                                                                   false,
			"with a as (select 1), a as (select 2), c(x asc) as (select 3) insert into t select 1":                                                                                                             true,
		} {
			_, err := stmt.Check(src)
			if supports {
				is.NotError(t, err, src)
			} else {
				is.True(t, errors.Is(err, stmt.ErrNotSupported), src)
			}
			verify(t, src)
		}
	})

	t.Run("should take what it says to write for a LIMIT or an ORDER BY before an operator and for more than 500 selects", func(t *testing.T) {
		arms := "(select 1" + strings.Repeat(" union select 1", 299) + ")"
		for _, src := range []string{
			"select * from (select k from t order by k limit 1) union all select 1",
			"select k from t union all select 1",
			"select * from " + arms + " union select * from " + arms,
		} {
			_, err := stmt.Check(src)
			is.NotError(t, err, src)
			verify(t, src)
		}
	})

	t.Run("should refuse more than 1,000 selects, where an arm reads a CTE again", func(t *testing.T) {
		src := "with x0 as (select 1)"
		for i := range 10 {
			src += fmt.Sprintf(", x%v as (select * from x%v union all select * from x%[2]v)", i+1, i)
		}
		_, err := stmt.Check(src + " select * from x7")
		is.NotError(t, err)
		_, err = stmt.Check(src + " select * from x10")
		is.Equal(t, "s4ql: not supported: more than 1000 SELECTs, each CTE counted once for every SELECT that reads it (at offset 0)", err.Error())
	})
}
