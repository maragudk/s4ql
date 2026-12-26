package stmt_test

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// rewriteOf the refusal of src.
func rewriteOf(t *testing.T, src string) stmt.Rewrite {
	t.Helper()
	_, err := stmt.Check(src)
	refused, ok := errors.AsType[*stmt.NotSupportedError](err)
	is.True(t, ok, src)
	return refused.Rewrite
}

func TestCheck_rewrite(t *testing.T) {
	for _, test := range []struct {
		name, src string
		want      stmt.Rewrite
	}{
		{"should write every refused form of the statement at once", "SELECT k FROM t WHERE k BETWEEN 1 AND 2 AND NOT s IS 'x'",
			stmt.Rewrite{SQL: "SELECT k FROM t WHERE k >= 1 AND k <= 2 AND (s <> 'x' OR s IS NULL)"}},
		{"should say which arguments a condition with a plus around one takes", "select k from t where not +?",
			stmt.Rewrite{SQL: "select k from t where ? = 0", If: "where an argument that stands alone as a condition is an integer, a real, or NULL"}},
		{"should name the arguments of the statement by their numbers", "select k from t where k = ?2 and n = ?1",
			stmt.Rewrite{SQL: "select k from t where k = ? and n = ?", Arguments: "2, 1"}},
		{"should name the arguments of the statement by their names", "select k from t where k = :id or n = :id",
			stmt.Rewrite{SQL: "select k from t where k = ? or n = ?", Arguments: ":id, :id"}},
		{"should say what the statement is refused for in turn", "select k from t where k between 1 and 2 and s in ((select 'x'), 'y')",
			stmt.Rewrite{SQL: "select k from t where k >= 1 and k <= 2 and s in ((select 'x'), 'y')", Then: "subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...)"}},
		{"should say what must hold for the statement", "select k from t where done is true",
			stmt.Rewrite{SQL: "select k from t where done <> 0", If: "if no table of it has a column named true or false"}},
		{"should give no statement where no rule changes the text", "select k from t where s glob 'x'", stmt.Rewrite{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, rewriteOf(t, test.src))
		})
	}

	t.Run("should keep the space around the commas of a select list", func(t *testing.T) {
		is.Equal(t, "select k , s\n, n from t where k = ?", rewriteOf(t, "select k , s\n, n from t where k = :id").SQL)
	})

	t.Run("should give no statement where a term of ORDER BY would name an alias in place of a column", func(t *testing.T) {
		for _, src := range []string{
			"select k, n * -1 as n from t order by +n, k limit 2",
			"select k from t where not k in (select u.k as n from u order by u.n limit 1)",
		} {
			is.Equal(t, stmt.Rewrite{}, rewriteOf(t, src))
		}
		is.Equal(t, "select k, n from (select k, n as n from t) as sorted order by n, k limit 2", rewriteOf(t, "select k, n as n from t order by +n, k limit 2").SQL)
	})

	t.Run("should give no statement for an EXISTS that skips rows", func(t *testing.T) {
		is.Equal(t, stmt.Rewrite{}, rewriteOf(t, "select k from t where not exists (select 1 from u limit 1 offset 1)"))
		is.Equal(t, stmt.Rewrite{}, rewriteOf(t, "select k from t where exists (select 1 from u where u.k = t.k limit 1 offset 1)"))
	})

	t.Run("should give a statement that parses, for drawn statements and for the example of every refusal", func(t *testing.T) {
		check := func(src string) {
			_, err := stmt.Check(src)
			if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
				is.NotError(t, stmt.RespellError(src, refused), src)
			}
		}
		for _, r := range stmt.Refusals {
			check(r.Example)
		}
		r := rand.New(rand.NewPCG(1, 0x4ef05a1))
		for range 5000 {
			check(stmttest.DrawRefused(r).Src)
		}
	})

	for _, test := range []struct{ name, src, want string }{
		{"should keep two signs apart, which start a comment without a space", "delete from t where k > 0-+-1 and k=2", "delete from t where k > 0- -1 and k=2"},
		{"should keep the ORDER BY and the LIMIT of a compound select whose last arm gives one row", "select +1 as n union all select 2 order by n desc limit 1", "select 1 as n union all select 2 order by n desc limit 1"},
		{"should order a compound select by the names of its columns", "select +a.k as k from a join b using (k) union all select b.k from a join b using (k) order by k",
			"select a.k as k from a join b on a.k = b.k union all select b.k from a join b on a.k = b.k order by k"},
		{"should keep every condition where it cannot write a join after one that it can", "select +a.k as n from a, b join c using (x) where a.k = b.k", "select a.k as n from a, b join c using (x) where a.k = b.k"},
		{"should read a number with a + in ORDER BY as a position", "select k from t order by +1 desc, g", "select k from t order by 1 desc, g"},
		{"should give the name with its comment to a value that a subquery computes", "select k + 1 /* USD */ from t order by lower(s), k",
			`select "k + 1 /* USD */" from (select k + 1 as "k + 1 /* USD */", lower(s) as key1, k as key2 from t) as sorted order by key1, key2`},
		{"should give no statement that loses a limit of no row", "select k from t order by k limit -0 offset 1", ""},
		{"should order by the alias before the column of the same name", "select k, n, n * -1 as n from t order by n, k limit 1 offset 1",
			"select k, value1 as n, value2 as n from (select k, n as value1, n * -1 as value2, row_number() over (order by n * -1, k) as place from t) as page where place > 1 order by value2, k limit 1"},
		{"should keep a condition over a subquery without a table around it", "select ? where not exists (select 1 from t where t.k = 1)", `select ? from (select 1 as x) as one where not exists (select 1 from t where k = 1)`},
		{"should read a value named true by another name in a subquery", "select true, k from t order by lower(s), k", `select value1 as "true", k from (select 1 as value1, k, lower(s) as key1 from t) as sorted order by key1, k`},
		{"should give no statement for a text as a condition", "select n from t group by n having min(lower(s) || 'x')", ""},
		{"should read a TRUE with a collation as a test of truth", "select k from t where n is true collate nocase", "select k from t where n <> 0"},
		{"should read a TRUE in parentheses as a test of truth", "select k from t where n is ((true) collate nocase)", "select k from t where n <> 0"},
		{"should give no statement for a position with a collation", "select k, s from t order by 2 collate nocase, k limit 3", ""},
		{"should give no statement for a name with a collation that would become an alias", "select k, n is 1 as s from t order by +s collate nocase, k", ""},
		{"should give no statement for an unqualified name of a subquery that USING merges around it", "select t.k from t join u using (s) where t.k is 1 and exists (select 1 from c where c.z = s)", ""},
		{"should give no statement for an unqualified name of an IN that USING merges around it", "select t.k from t join u using (s) where t.k in (select i from c where c.z = s)", ""},
		{"should give no statement for a select without FROM that reads a column named x", "select k from t where k in (select x where 1)", ""},
		{"should give no statement for an alias named true", "select k, 0 as \"true\" from t where k is not distinct from true", ""},
		{"should give no statement for a cast to a text as a condition", "select k from t where not cast(n as text)", ""},
		{"should give no statement for a term of a compound select that USING merges in an arm", "select k, v from t join u using (k) union all select 3, 0 as k order by k", ""},
		{"should keep a NOT EXISTS beside another refused form", "delete from t where not exists (select u.k from u where u.k = t.k) and k is 1", "delete from t where not exists (select k from u where k = t.k) and k = 1"},
		{"should give no statement for NOT EXISTS of an aggregate, which no EXISTS takes", "select k from t where k is 1 and not exists (select count(*) from u)", ""},
		{"should give a sort key a name that no column has outside either", "select n as key1, s as key1 from t order by k limit 5 offset 1", "select value1 as key1, value2 as key1 from (select n as value1, s as value2, k as key2, row_number() over (order by k) as place from t) as page where place > 1 order by key2 limit 5"},
		{"should give no statement for a limit of a negative zero that is a real", "select k from t order by k limit -0.0 offset 1", ""},
		{"should read a TRUE with two collations as a test of truth", "select k from t where n is true collate binary collate nocase", "select k from t where n <> 0"},
		{"should give no statement for an alias of a text as a condition", "select '0' as flag where flag", ""},
		{"should give no statement for a term of a compound select that a value of an arm would become", "select +n as other, k from t union all select 3, 0 as n order by n limit 1", ""},
		{"should compare with 1 for a plus around TRUE", "select k from t where k is +(true collate binary)", "select k from t where k = 1 or k is null and typeof(1) = 'null'"},
		{"should give no statement for a condition with randomblob that would be computed twice", "select [iif](randomblob(1) < x'80' and (n = 1 or n = 2), 1, 0) as x from t", ""},
		{"should give no statement for a cast to another name of a text as a condition", "select k from t where not cast(n as varchar)", ""},
		{"should give no statement for a cast to a blob as a condition", "select k from t where not cast(n as blob)", ""},
		{"should give no statement for a name with a quote in it that would become an alias", "select k, n as \"a\"\"b\" from t order by +\"a\"\"b\" collate binary, k", ""},
		{"should give a column with a collation its own name in a subquery", "with x as (select n collate binary from t) select n from x", "with x as (select n from t) select n from x"},
		{"should give a column with a collation its text as a name in the outermost select", "select n collate binary from t", `select n as "n collate binary" from t`},
		{"should test a value with a collation for NULL without it", "select k from t where s collate nocase is null", "select k from t where s is null"},
		{"should compare IS of a text with a collation", "select k from t where s is 'A' collate nocase", "select k from t where lower(s) = lower('A')"},
		{"should keep the collation of the left side of an IS", "select k from t where 'A' collate nocase is s collate rtrim", "select k from t where lower('A') = lower(s)"},
		{"should keep the collation of the left side of an IS NOT", "select k from t where 'A' collate nocase is not s collate rtrim", "select k from t where lower('A') <> lower(s) or s is null"},
		{"should give no statement for a comparison with a collation deep in one of its sides", "select k from t where s = case when s collate nocase = 'yes' then 'ok' else 'no' end", ""},
		{"should give no statement for a sort key with a collation in it", "select k from t order by case when s collate nocase = 'yes' then 'A' else s end, k", ""},
		{"should give no statement for a group with a collation in it", "select count(*) from t group by case when s collate nocase = 'yes' then 'A' else s end", ""},
		{"should give no statement for the least value of an expression with a collation in it", "select min(case when s collate nocase = 'yes' then 'A' else s end) from t", ""},
		{"should give no statement for DISTINCT of an expression with a collation in it", "select distinct case when s collate nocase = 'yes' then 'A' else s end from t", ""},
		{"should give no statement for IN of a subquery with a collation in its value", "select k from t where case when s collate nocase = 'yes' then 'A' else s end in (select s from t)", ""},
		{"should give no statement for IN of a table with a collation in its value", "select k from t where case when s collate nocase = 'yes' then 'A' else s end in u", ""},
		{"should give no statement for an arm of a UNION with a collation in a value", "select case when s collate nocase = 'yes' then 'A' else s end as x from t union select 'A'", ""},
		{"should give no statement for a subquery in FROM with a collation in a value", "select x from (select case when s collate nocase = 'yes' then 'A' else s end as x from t) as q where x = 'A'", ""},
		{"should give no statement for a common table expression with a collation in a value", "with q as (select case when s collate nocase = 'yes' then 'A' else s end as x from t) select x, count(*) as n from q group by x", ""},
		{"should respell a collation in a condition as a value of a subquery", "select x from (select s collate nocase = 'yes' as x from t) as q", "select x from (select lower(s) = lower('yes') as x from t) as q"},
		{"should give no statement for a number after a sign with a collation", "select k from t where k - 6 > -5 collate nocase", ""},
		{"should give no statement for arithmetic with a collation", "select k from t where k collate nocase < n - 6", ""},
		{"should number the rows outside of a select with a subquery as a value", "select k, (select count(*) from u where u.k = t.k) as c from t order by c desc, k limit 3 offset 1", "select k, c from (select k, c, row_number() over (order by c desc, k) as place from (select k, (select count(*) from u where k = t.k) as c from t) as sorted) as page where place > 1 order by c desc, k limit 3"},
		{"should give no statement for a sort by the alias of a value with a collation in it", "select k, case when s collate nocase = 'yes' then 'A' else s end as v from t order by v, k", ""},
		{"should give no statement for a sort by the position of a value with a collation in it", "select case when s collate nocase = 'yes' then 'A' else s end, k from t order by 1, k", ""},
		{"should give no statement for a sort by an expression of the alias of a value with a collation in it", "select k, case when s collate nocase = 'yes' then 'A' else s end as v from t order by v || 'x', k", ""},
		{"should give no statement for a group by the alias of a value with a collation in it", "select case when s collate nocase = 'yes' then 'A' else s end as v, count(*) as n from t group by v", ""},
		{"should give no statement for a group by the position of a value with a collation in it", "select case when s collate nocase = 'yes' then 'A' else s end as v, count(*) as n from t group by 1", ""},
		{"should give no statement for a condition of the alias of a value with a collation in it", "select case when s collate nocase = 'yes' then 'A' else s end as v from t where v = 'a'", ""},
		{"should respell a collation in a value beside the sort key", "select k, case when s collate nocase = 'yes' then 'A' else s end as v from t order by k", "select k, case when lower(s) = lower('yes') then 'A' else s end as v from t order by k"},
		{"should give no statement for a blob of a cast with a collation", "select k from t where cast(s as blob) collate nocase = 'A'", ""},
		{"should sort by an EXISTS as a whole result column", "select k from t order by exists (select 1 from u where k = t.k) desc, k", "select k from (select k, exists (select 1 from u where k = t.k) as key1 from t) as sorted order by key1 desc, k"},
		{"should sort by an EXISTS as a whole result column under an OFFSET", "select k from t order by exists (select 1 from u where k = t.k), k limit 2 offset 1", "select k from (select k, key1, row_number() over (order by key1, k) as place from (select k, exists (select 1 from u where k = t.k) as key1 from t) as sorted) as page where place > 1 order by key1, k limit 2"},
		{"should quote a column with the name of a clock around a subquery", "select t.current_date, k from t order by k limit 2 offset 1", "select \"current_date\", k from (select t.\"current_date\", k, row_number() over (order by k) as place from t) as page where place > 1 order by k limit 2"},
		{"should quote an alias with the name of a clock around a subquery", "select s as current_time, k from t order by k limit 2 offset 1", "select \"current_time\", k from (select s as \"current_time\", k, row_number() over (order by k) as place from t) as page where place > 1 order by k limit 2"},
		{"should give no statement for a sort by a position behind a star of a value with a collation in it", "select *, case when s collate nocase = 'yes' then 'A' else s end as v from t order by 5, k", ""},
		{"should give no statement for a join by the alias of a value with a collation in it", "select t.k, case when s collate nocase = 'yes' then 'A' else s end as v from t join u on v = u.b and t.k is 1", ""},
		{"should give no statement for a condition of the alias of a value with a collation", "select k, s collate binary as v from t where v = 'a' collate nocase", ""},
		{"should give an EXISTS without an alias as a whole result column in a page", "select k, exists (select 1 from u where k = t.k) from t order by k limit 3 offset 1", "select k, \"exists (select 1 from u where k = t.k)\" from (select k, \"exists (select 1 from u where k = t.k)\", row_number() over (order by k) as place from (select k, exists (select 1 from u where k = t.k) as \"exists (select 1 from u where k = t.k)\" from t) as sorted) as page where place > 1 order by k limit 3"},
		{"should respell a collation in a number that a sort key reads", "select sum(case when s collate nocase = 'yes' then 1 else 0 end) as n, g from t group by g order by n desc, g", "select sum(case when lower(s) = lower('yes') then 1 else 0 end) as n, g from t group by g order by n desc, g"},
		{"should respell a collation in a choice of numbers that a sort key reads", "select case when s collate nocase = 'yes' then 1 else 0 end as n, k from t order by n desc, k", "select case when lower(s) = lower('yes') then 1 else 0 end as n, k from t order by n desc, k"},
		{"should quote a column of a subquery with the name cast", "select k from t where k is 1 and not exists (select 1 from u where u.cast = t.k)", "select k from t where k = 1 and not exists (select 1 from u where \"cast\" = t.k)"},
		{"should give no statement for the length of a text with a collation", "select k from t order by octet_length(s) collate nocase, k", ""},
		{"should give no statement for a sort by a comparison of the alias of a value with a collation", "select k, s collate binary as v from t order by v = 'a' collate nocase desc, k", ""},
		{"should give no statement for a group by a comparison of the alias of a value with a collation", "select s collate binary as v, count(*) as n from t group by v = 'a' collate nocase", ""},
		{"should respell a value with a collation under the name of its column", "select k, s collate binary as s from t where s = ? and k is 1 order by k", "select k, s as s from t where s = ? and k = 1 order by k"},
		{"should give no statement for a part of a JSON with a collation in it", "select k from t where k is not 9 and case when s collate nocase = 'yes' then s else b end ->> '$.a' = 'X'", ""},
		{"should quote a column with the name cast around a subquery", "select t.cast, k from t order by k limit 2 offset 1", "select \"cast\", k from (select t.\"cast\", k, row_number() over (order by k) as place from t) as page where place > 1 order by k limit 2"},
		{"should respell a collation in a sum with a value for none", "select coalesce(sum(case when s collate nocase = 'yes' then 1 else 0 end), 0) as n, g from t group by g order by n desc, g", "select coalesce(sum(case when lower(s) = lower('yes') then 1 else 0 end), 0) as n, g from t group by g order by n desc, g"},
		{"should respell a collation in a choice of a number or NULL", "select case when s collate nocase = 'yes' then 1 else null end as n, k from t order by n desc, k", "select case when lower(s) = lower('yes') then 1 else null end as n, k from t order by n desc, k"},
		{"should give no statement for a number with a collation in it in an arm of a UNION", "select case when s collate nocase = 'yes' then 1 else 0 end as n from t union select s from t", ""},
		{"should give no statement for the greatest of a number with a collation in it and texts", "select max(case when s collate nocase = 'yes' then 1 else 0 end, 'Z', 'a') as n from t", ""},
		{"should give no statement for a comparison of clocks with a collation in it", "select k from t where case when s collate rtrim = 'a' then current_date else current_time end = current_date || ' '", ""},
		{"should give no statement for an alias that hides a column with the name cast", "select k from t where not k in (select u.k as \"cast\" from u order by u.cast limit 1)", ""},
		{"should give no statement for a sort by a choice by the alias of a value with a collation", "select k, s collate binary as v from t order by case when v = 'a' collate nocase then 1 else 0 end, k", ""},
		{"should give no statement for the greatest of values with a collation", "select max(s collate binary, b, 'a' collate rtrim) as x from t where k is 1", ""},
		{"should give no statement for a -> as a condition", "select k from t where s -> '$.a' and k is 1", ""},
		{"should give no statement for a NOT of a ->>", "select k from t where not s ->> '$.a'", ""},
		{"should keep the test of a ->> for NULL", "select k from t where not (s ->> '$.a' is null) and k is 1", "select k from t where (s ->> '$.a' is not null) and k = 1"},
		{"should test a ->> for NULL without its CAST", "select k from t where cast(s ->> '$.a' as int) isnull", "select k from t where s ->> '$.a' is null"},
		{"should respell IS NOT of a ->", "select k from t where s -> '$.a' is not 'true'", "select k from t where s -> '$.a' <> 'true' or s -> '$.a' is null"},
		{"should give no statement for the alias of a number with a collation", "select k, n + 1 as v from t where v collate nocase is '1'", ""},
		{"should give no statement for a ->> with a collation, which can give a number", "select k from t where s ->> '$.a' collate nocase is '1'", ""},
		{"should give no statement for a NOT of a json_extract", "select k from t where not json_extract(s, '$.a')", ""},
		{"should give no statement for a json_type as a condition", "select k from t where k is 1 and json_type(s)", ""},
		{"should give no statement for a subquery of a ->> as a condition", "select k from t where k is 1 and (select s ->> '$.a')", ""},
		{"should give no statement for a json_extract with a collation", "select k from t where json_extract(s, '$.a') collate nocase is '1'", ""},
		{"should give no statement for a ->> in a call with a collation", "select k from t where coalesce(s ->> '$.a', '') collate nocase is '1'", ""},
		{"should respell a CAST of a ->> with a collation", "select k from t where cast(s ->> '$.a' as text) collate nocase is 'x'", "select k from t where lower(cast(s ->> '$.a' as text)) = lower('x')"},
		{"should compare a real as a condition with a real", "select k from t where not cast(n as real) or [k] = 1 and round(n)", "select k from t where cast(n as real) = 0.0 or k = 1 and round(n) <> 0.0"},
		{"should give no statement for a condition by the alias of a value with a collation that a query around it has too", "select k from t where k between 1 and 2 and exists (select t.s collate binary as s from u where s = 'a' collate nocase)", ""},
		{"should write the path from the root", "select s -> 'a b' as v from t where s ->> 0 is null", "select s -> '$.\"a b\"' as v from t where s ->> '$[0]' is null"},
		{"should keep the name of a column with another path", "select s -> 'a' from t", "select s -> '$.a' as \"s -> 'a'\" from t"},
		{"should leave out the collation that a BINARY around it replaces", "select k, s collate nocase collate binary as v from t order by v, k", "select k, s as v from t order by v, k"},
		{"should give no statement for a FILTER of an aggregate that counts NULL", "select json_group_array(k) filter (where k = 1) as ids from t", ""},
		{"should give no statement for a jsonb_extract as a condition", "select k from t where not jsonb_extract(s, '$.a')", ""},
		{"should give no statement for a jsonb_extract with a collation", "select k from t where jsonb_extract(s, '$.a') collate nocase is '1'", ""},
		{"should give no statement for a hint around a text as a condition", "select k from t where not likely(s ->> '$.a')", ""},
		{"should give no statement for a compound subquery with a text as a condition", "select k from t where not (select 1 union all select 'x')", ""},
		{"should give no statement for a subquery of VALUES with a text as a condition", "select k from t where not (values ('x'))", ""},
		{"should give no statement for a CASE with BINARY and another collation", "select [k], case s collate rtrim collate binary when 'a' collate nocase then 1 else 0 end as v from t", ""},
		{"should compare a computed real as a condition with a real", "select k from t where not -round(n) or [k] = 1 and n * 1.5 or abs(cast(n as real)) and k = 2", "select k from t where -round(n) = 0.0 or k = 1 and n * 1.5 <> 0.0 or abs(cast(n as real)) <> 0.0 and k = 2"},
		{"should compare the alias of a real as a condition with a real", "select k, round(n) as r from t where not r", "select k, round(n) as r from t where r = 0.0"},
		{"should quote a column of a subquery with the name of a clock", "select k from t where k is 1 and not exists (select 1 from u where u.current_timestamp = t.s)", "select k from t where k = 1 and not exists (select 1 from u where \"current_timestamp\" = t.s)"},
		{"should quote a column of a subquery with the name true", "select k from t where k is 1 and not exists (select 1 from u where u.true = t.k)", "select k from t where k = 1 and not exists (select 1 from u where \"true\" = t.k)"},
		{"should keep an alias of a subquery, which the subquery can read", "select k from t where k is 1 and not exists (select u.k as n from u where n = t.n)", "select k from t where k = 1 and not exists (select k as n from u where n = t.n)"},
		{"should respell a collation in a value that nothing compares", "select case when s collate nocase = 'yes' then 1 else 0 end as x from t", "select case when lower(s) = lower('yes') then 1 else 0 end as x from t"},
		{"should give no statement for a compound select that orders by an alias that the text of a value before it has too", "select +n, k as \"+n\" from t union all select 2, 3 order by \"+n\"", ""},
		{"should give no statement for an ORDER BY of an alias that the text of a value before it has too", "select +n, -k as \"+n\" from t order by \"+n\"", ""},
		{"should order by an alias that the text of a value after it has too", "select -k as \"+n\", +n from t order by \"+n\"", "select -k as \"+n\", n as \"+n\" from t order by \"+n\""},
		{"should give no statement for a blob with a collation", "select k from t where x'41' collate nocase is s collate binary", ""},
		{"should give no statement for a function that gives a blob as a condition", "select k from t where not zeroblob(4)", ""},
		{"should give a column with a collation its own name in a subquery that a LIMIT cuts", "with x as (select n collate binary, k from t order by k limit 1 offset 1) select n from x", "with x as (select n, k from (select n, k, row_number() over (order by k) as place from t) as page where place > 1 order by k limit 1) select n from x"},
		{"should give no statement for a compound select that orders by the text of a value of an arm", "select +n, k from t union all select 1, 2 as \"+n\" order by \"+n\"", ""},
		{"should give no statement for a plus around an alias of a text as a condition", "select '0' as flag where +flag", ""},
		{"should give no statement for a blob as a condition", "select k from t where not x'30'", ""},
		{"should give a compound select in the order of a bare column", "select k from t union all select k from u where n is 1 order by k", "select k from t union all select k from u where n = 1 order by k"},
		{"should give no statement for a comparison with a collation in an operand of one of its sides", "select k from t where s collate binary || '' = 'a' collate nocase", ""},
		{"should read a NULL in parentheses as a test for NULL", "select k from t where n is (null)", "select k from t where n is null"},
		{"should give no statement for an IS of rows", "select k from t where (k, n) is (1, 2)", ""},
		{"should give no statement where TRUE in ORDER BY would be a position", "select g from t order by true, k", ""},
		{"should give no statement where TRUE in GROUP BY would be a position", "select count(*) from t group by true", ""},
		{"should give no statement where the name of a subquery for one row could hide an alias", "select 0 as x where x = 1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, rewriteOf(t, test.src).SQL)
		})
	}

	t.Run("should give up on conditions nested so deeply that the statement would grow without end", func(t *testing.T) {
		for _, around := range [][2]string{{"(", ") is h"}, {"(", ") between 1 and 2"}, {"(", ") = true"}, {"(", ") is not true"}, {"(", ") in (1)"},
			{"(", ") collate nocase = 'x'"}, {"not exists (select 1 from t where ", ")"},
			{"0 < case when k = 1 or k = 2 then ", " end"}, {"case when g between 1 and 2 then ", " end is h"}} {
			src := "select k from t where " + strings.Repeat(around[0], 60) + "g" + strings.Repeat(around[1], 60) + " order by k nulls first"
			is.Equal(t, "", rewriteOf(t, src).SQL)
		}
		is.Equal(t, "", rewriteOf(t, "select "+strings.Repeat("(k = 1 or k = 2) and (", 60)+"g = 1"+strings.Repeat(")", 60)+" as x from t").SQL)
	})

	t.Run("should give no statement of more than 20,000 bytes", func(t *testing.T) {
		long := strings.Repeat(" ", 20_000)
		is.Equal(t, stmt.Rewrite{}, rewriteOf(t, "select k from t"+long+"where k between 1 and 2"))
	})
}

func TestRewrite_String(t *testing.T) {
	for _, test := range []struct {
		name    string
		rewrite stmt.Rewrite
		want    string
	}{
		{"should give nothing without a statement", stmt.Rewrite{If: "if x"}, ""},
		{"should give the statement on a line of its own", stmt.Rewrite{SQL: "select 1"}, "write this statement, which gives the same rows:\nselect 1\n"},
		{"should give what goes with the statement before it", stmt.Rewrite{SQL: "select 1", Arguments: "2, 1", If: "if x", Then: "y"},
			"write this statement, which gives the same rows if x, with the arguments in the order 2, 1; it is refused in turn for y:\nselect 1\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, test.rewrite.String())
		})
	}
}

func TestPlantRewrite(t *testing.T) {
	const between = "select k from t where k between 1 and 2"
	for _, test := range []struct {
		name, src, want string
		bug             stmt.RewriteBug
	}{
		{"should leave out the upper end of BETWEEN", between, "select k from t where k >= 1 and k < 2", stmt.RewriteBetweenOpen},
		{"should keep the statement that the bug does not touch", between, "select k from t where k >= 1 and k <= 2", stmt.RewriteRightInner},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := stmt.Check(test.src)
			refused, ok := errors.AsType[*stmt.NotSupportedError](stmt.PlantRewrite(test.src, err, test.bug))
			is.True(t, ok)
			is.Equal(t, test.want, refused.Rewrite.SQL)
		})
	}

	t.Run("should leave another error as it is", func(t *testing.T) {
		_, err := stmt.Check("select from")
		is.Equal(t, err, stmt.PlantRewrite("select from", err, stmt.RewriteBetweenOpen))
	})
}
