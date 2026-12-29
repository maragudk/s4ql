package stmt_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestExpression_Window(t *testing.T) {
	t.Run("should read count(*) over () and row_number() as whole result columns", func(t *testing.T) {
		s, err := stmt.Check("select k, count(*) over () as n, row_number() over (partition by a, lower(b) || ? order by b desc, a + 1, k asc) from t where a > ? order by k limit 2")
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		is.Equal(t, 2, sel.Parameters())
		is.Equal(t, 3, len(sel.Results))
		is.True(t, !sel.HasAggregate())

		count := sel.Results[1].Value.Expression
		is.Equal(t, stmt.ExprWindow, count.Kind)
		is.Equal(t, stmt.WindowCount, count.Window.Function)
		is.Equal(t, 0, len(count.Operands))
		is.Equal(t, stmt.Span{Start: 10, End: 26}, count.Span)
		is.Equal(t, "n", sel.Results[1].Alias.Value)

		number := sel.Results[2].Value.Expression
		is.Equal(t, stmt.ExprWindow, number.Kind)
		is.Equal(t, stmt.WindowRowNumber, number.Window.Function)
		is.Equal(t, 2, number.Window.Partitions)
		is.EqualSlice(t, []bool{true, false, false}, number.Descending)
		is.Equal(t, 0, len(number.CallOrder()))
		is.Equal(t, 5, len(number.Operands))
		is.Equal(t, 2, len(number.PartitionBy()))
		is.Equal(t, 3, len(number.OrderBy()))
		is.Equal(t, "a", number.Operands[0].Column.Value)
		is.Equal(t, stmt.ExprConcat, number.Operands[1].Kind)
		is.Equal(t, "b", number.Operands[2].Column.Value)
		is.Equal(t, stmt.ExprAdd, number.Operands[3].Kind)
		is.Equal(t, "row_number() over (partition by a, lower(b) || ? order by b desc, a + 1, k asc)", sel.Results[2].Text)
		is.Equal(t, stmt.TypeInteger, stmt.TypeOf(number))
		is.True(t, number.PerRow())
		is.True(t, count.PerRow())
	})

	t.Run("should read them in every place of a select list", func(t *testing.T) {
		for _, src := range []string{
			"select count(*) over () from t",
			"select COUNT(*) OVER () from t",
			`select "row_number"() over (order by k) from t`,
			"select *, row_number() over (order by k) as rn from t order by k",
			"select row_number() over (order by k) as rn, * from t order by rn limit 1",
			"select t.*, count(*) over () from t join u on u.k=t.k",
			"select row_number() over (partition by t.a order by u.v desc, t.k, u.k) from t left join u on u.t=t.k",
			"select row_number() over (partition by a > 1 order by a is null, k) from t",
			"select a, count(*), count(*) over () from t group by a having count(*) > 1 order by a limit 2",
			"select a + 1 as g, sum(b), count(*) over () as total from t group by a + 1 order by sum(b), g",
			"select row_number() over (order by k), row_number() over (order by a, k), count(*) over (), count(*) over () from t",
		} {
			_, err := stmt.Check(src)
			is.NotError(t, err, src)
		}
	})

	t.Run("should tell two windows apart by function, terms, and directions", func(t *testing.T) {
		read := func(call string) stmt.Expression {
			s, err := stmt.Check("select " + call + " from t")
			is.NotError(t, err, call)
			return s.(*stmt.Select).Results[0].Value.Expression
		}
		all := []string{
			"count(*) over ()",
			"row_number() over (order by k)",
			"row_number() over (order by k desc)",
			"row_number() over (order by a, k)",
			"row_number() over (partition by a order by k)",
			"row_number() over (partition by a, k order by k)",
			"row_number() over (partition by a order by k, k)",
		}
		for i, a := range all {
			for j, b := range all {
				is.Equal(t, i == j, read(a).Equal(read(b)), a+" and "+b)
			}
		}
	})
}

func TestExpression_Window_refusals(t *testing.T) {
	const (
		returning = "window function in RETURNING"
		other     = "window function other than row_number and count(*) over ()"
		aggregate = "aggregate over a window"
		filter    = "FILTER beside OVER"
		named     = "named window"

		below    = "window function outside the select list"
		alone    = "window function outside the select list"
		byNumber = "window function in the ORDER BY of SELECT DISTINCT"

		counted = "count(*) over () in ORDER BY"

		one    = "window function beside an aggregate without GROUP BY"
		column = "window function and a column beside an aggregate without GROUP BY"

		groups   = "aggregate over a window with GROUP BY"
		inWindow = "aggregate in a window"
		beside   = "window function beside an aggregate without GROUP BY"
		over     = "window function over an aggregate without GROUP BY"
	)
	for _, tc := range []struct {
		sql, what string
		offset    int
	}{
		{"select rank() over (order by a) from t", other, 7},
		{"select dense_rank() over (partition by a order by b) from t", other, 7},
		{"select k, lag(a) over (order by k) from t", other, 10},
		{"select lead(a, 1, 0) over (order by k) from t", other, 7},
		{"select first_value(a) over (partition by b order by k) from t", other, 7},
		{"select last_value(a) over (order by k) from t", other, 7},
		{"select nth_value(a, 2) over (order by k) from t", other, 7},
		{"select ntile(4) over (order by k) from t", other, 7},
		{"select percent_rank() over (order by k) from t", other, 7},
		{"select cume_dist() over (order by k) from t", other, 7},
		{"select rank() from t", other, 7},
		{"select lag(a) over w from t window w as (order by k)", other, 7},
		{"select sum(a) over (order by k) from t", other, 7},
		{"select sum(a) over (order by k rows between 1 preceding and current row) from t", other, 7},
		{"select count(*) over (order by k) from t", other, 7},
		{"select count(*) over (rows unbounded preceding) from t", other, 7},
		{"select count(a) over (partition by b order by k) from t", other, 7},
		{"select group_concat(a) over (partition by b) from t", other, 7},
		{"select total(a) over () from t", aggregate, 7},
		{"select json_group_array(a) over () from t", other, 7},
		{"select jsonb_group_object(b, a) over (order by k) from t", other, 7},
		{"select sum(a) over () from t", aggregate, 7},
		{"select a, sum(count(*)) over () from t group by a", groups, 10},
		{"select a, count(*) * 1.0 / sum(count(*)) over () from t group by a", groups, 27},
		{"select a, count(*) over (partition by lower(b)) from t group by a, b", groups, 10},
		{"select a, count(*) filter (where a > 1) over () from t group by a", groups, 10},
		{"select count(*) over (partition by b) from t", aggregate, 7},
		{"select count(a) over (partition by b) from t", aggregate, 7},
		{"select max(a) over (partition by b) from t", aggregate, 7},
		{"select count(distinct a) over () from t", aggregate, 7},
		{"select count(*) filter (where a > 1) over () from t", filter, 7},
		{"select sum(a) filter (where a > 1) over (partition by b) from t", "FILTER beside a PARTITION BY", 7},
		{"select row_number() filter (where a > 1) over (order by k) from t", filter, 7},
		{"select count(*) filter (where a > 1) over (order by k) from t", other, 7},
		{"select count(*) filter (where a > 1) over (rows current row) from t", other, 7},
		{"select count(*) filter (where a > 1) over w from t window w as (order by k)", named, 7},
		{"select a, count(*) over (order by a) from t group by a", groups, 10},
		{"select row_number() over w from t window w as (order by k)", named, 7},
		{"select row_number() over (w order by k) from t window w as (partition by a)", named, 7},
		{"select count(*) over w from t window w as ()", named, 7},
		{"select k from t window w as (order by k)", "WINDOW clause", 16},
		{"select k from t group by k window w as (order by k)", "WINDOW clause", 27},
		{"select lower(b) over () from t", "OVER after a function that is no window function", 7},
		{"select row_number() from t", "row_number without OVER", 7},
		{"select row_number() over () from t", "row_number without ORDER BY in its window", 7},
		{"select row_number() over (partition by a) from t", "row_number without ORDER BY in its window", 7},
		{"select row_number() over (order by k rows unbounded preceding) from t", "window frame of row_number", 7},
		{"select row_number(*) over (order by k) from t", "* in row_number", 7},
		{"select row_number(1) over (order by k) from t", "wrong number of arguments", 18},
		{"select row_number(distinct) over (order by k) from t", "DISTINCT in a call", 18},
		{"select count() over () from t", "count without *", 13},

		{"select row_number() over (order by 1) from t", "constant as the ORDER BY of a window", 35},
		{"select row_number() over (order by 1, k) from t", "constant in a window", 35},
		{"select row_number() over (partition by ?, a order by k) from t", "constant in a window", 39},
		{"select row_number() over (order by k, 1 + 1) from t", "constant in a window", 38},
		{"select row_number() over (order by hex(randomblob(4)), k) from t", "randomblob in a window", 35},
		{"select row_number() over (order by sum(a)) from t", inWindow, 7},
		{"select row_number() over (order by k nulls first) from t", "NULLS FIRST or NULLS LAST in a window", 37},
		{"select row_number() over (order by k desc nulls last) from t", "NULLS FIRST or NULLS LAST in a window", 42},
		{"select row_number() over (order by k > 1 nulls last) from t", "NULLS FIRST or NULLS LAST in a window", 41},
		{"select row_number() over (order by k in (1, 2) desc nulls first) from t", "NULLS FIRST or NULLS LAST in a window", 52},
		{"select row_number() over (order by v like 'a' nulls last) from t", "NULLS FIRST or NULLS LAST in a window", 46},
		{"select row_number() over (order by k is null nulls last) from t", "NULLS FIRST or NULLS LAST in a window", 45},
		{"select row_number() over (order by k desc nulls first) from t", "NULLS FIRST or NULLS LAST in a window", 42},
		{"select row_number() over (order by k nulls last) from t", "NULLS FIRST or NULLS LAST in a window", 37},
		{"select row_number() over (order by b collate nocase, k) from t", "COLLATE", 35},
		{"select row_number() over (order by (select k from u), k) from t", "subquery in an expression", 35},
		{"select row_number() over (order by exists (select k from u), k) from t", "EXISTS in a sort key", 35},

		{"select row_number() over (order by k) + 1 from t", "window function in an expression", 7},
		{"select 1 + count(*) over () from t", "window function in an expression", 11},
		{"select coalesce(count(*) over (), 1) from t", "window function in an expression", 16},
		{"select row_number() over (order by k) = 1 from t", "window function in an expression", 7},
		{"select row_number() over (order by k) like '1' from t", "window function in an expression", 7},
		{"select 0 - row_number() over (order by k) as n from t order by n limit 1", "window function in an expression", 11},
		{"select a, count(*) from t group by a order by row_number() over (order by a)", "row_number with GROUP BY", 46},
		{"select a, count(*) from t group by a order by row_number() over (order by a) limit 2", "row_number with GROUP BY", 46},
		{"select (count(*) over ()) from t", "parentheses", 7},
		{"select a, row_number() over (order by a) + 1 from t group by a", "row_number with GROUP BY", 10},
		{"select a, count(*) over () + 1 from t group by a", "window function in an expression", 10},
		{"select a from t group by a having row_number() over (order by a) = 1", "row_number with GROUP BY", 34},
		{"select a from t group by a order by 0 - row_number() over (order by a)", "row_number with GROUP BY", 36},
		{"select max(a), 1 + count(*) over () from t", one, 19},
		{"select row_number() over (order by count(*)) + 1 from t", inWindow, 7},
		{"update t set a = case when count(*) over () = 1 then 1 end", alone, 27},
		{"insert into t values (1, case when row_number() over (order by k) = 1 then 1 end)", alone, 35},
		{"select 1 + count(*) over (), b, max(a) from t", column, 11},
		{"select max(a) from t having count(*) over () = 1", one, 28},
		{"select k from t where row_number() over (order by k) = 1", below, 22},
		{"select k from t where count(*) over () is null", below, 22},
		{"select k from t where 1 = row_number() over (order by k)", below, 26},
		{"select k from t where a in (count(*) over ())", below, 28},
		{"select t.k from t join u on u.k = row_number() over (order by t.k)", below, 34},
		{"select a, count(*) from t group by a having count(*) over () > 1", "window function outside the select list", 44},
		{"select a, count(*) from t group by a, count(*) over ()", below, 38},
		{"select sum(count(*) over ()) from t", below, 11},
		{"select row_number() over (order by count(*) over (), k) from t", below, 35},
		{"update t set a = row_number() over (order by k)", alone, 17},
		{"delete from t where row_number() over (order by k) = 1", alone, 20},
		{"insert into t values (1, 2, 'c') returning k, count(*) over ()", returning, 46},
		{"update t set a = 1 returning row_number() over (order by k) as n", returning, 29},
		{"delete from t returning 1 + count(*) over ()", returning, 28},
		{"insert into t values (1, row_number() over (order by k))", alone, 25},
		{"select k from t order by row_number() over (order by k)", "window function in ORDER BY", 25},
		{"select a, count(*) from t group by a order by count(*) over ()", counted, 46},
		{"select k, count(*) over () as n from t order by n, k", counted, 48},
		{"select a, count(*) over () as n from t group by a order by a, n", counted, 62},
		{"select k, count(*) over () from t order by 2, k", counted, 43},
		{"select a, count(*) over () as n from t group by a order by 2", counted, 59},
		{"select k, row_number() over (order by k) as n from t order by n, 2", "column named twice in ORDER BY", 65},
		{"select k, row_number() over (order by k) as n from t order by n + 1", "expression with the alias of a window function in ORDER BY", 62},
		{"select a, count(*) over () as n from t group by a order by n * 2", "expression with the alias of a window function in ORDER BY", 59},
		{"select k as n, row_number() over (order by k desc) as n from t order by 0 - n limit 2", "expression in ORDER BY", 72},
		{"select a, count(*) over () as n from t group by a order by a, max(b) + n", "expression with the alias of a window function in ORDER BY", 62},
		{"select k from t order by row_number() over (order by k) + 1", "expression with a window function in ORDER BY", 25},
		{"select a, count(*) over () as n from t group by a order by count(*) over () * 2", "expression with a window function in ORDER BY", 59},
		{"select a, count(*) over () from t group by 1, 2", "window function in GROUP BY", 46},

		{"select count(*), row_number() over (order by k) from t", beside, 17},
		{"select count(*) over (), a, max(b) from t", column, 28},
		{"select count(*) over (), a + 1, max(b) from t", column, 32},
		{"select count(*) over (), *, max(b) from t", column, 28},
		{"select count(*) over (), max(b) + 1 from t", beside, 25},
		{"select distinct a from t order by 0 - row_number() over (order by k)", byNumber, 34},
		{"select k from t where a in (select row_number() over (order by k) from u)", "window function in a subquery of IN", 35},
		{"select k from t where a in (select distinct count(*) over () from u)", "window function in a subquery of IN", 44},
		{"select k from t where a in (select k from u order by row_number() over (order by k) limit 1)", "window function in a subquery of IN", 53},
		{"select k from t where a = (select k from u order by 0 - row_number() over (order by k) limit 1)", "window function in a subquery", 52},
		{"select k from t where a in (select k from u where row_number() over (order by k) = 1)", alone, 50},
		{"select k from t where not exists (select k from u group by k having count(*) > 1)", "GROUP BY clause", 50},
		{"select distinct a from t order by row_number() over (partition by b order by k)", byNumber, 34},
		{"select distinct a from t group by a, b order by row_number() over (order by a, b)", byNumber, 48},
		{"select distinct a, row_number() over (partition by b order by a) from t group by a, b", "DISTINCT with row_number and GROUP BY", 7},
		{"select k from t where exists (select row_number() over (order by count(*)) from u)", "window function in the list of EXISTS", 37},
		{"select k from t where exists (select count(*) over (), max(k) from u having max(k) > 1)", "window function in the list of EXISTS", 37},
		{"select k from t where exists (select count(*) over () from u limit 1 offset 1)", "window function in the list of EXISTS", 37},
		{"select distinct a, row_number() over (partition by b order by k) as rn from t order by row_number() over (order by b, k)", "window function in the ORDER BY of SELECT DISTINCT", 7},
		{"select distinct a, count(*) over () from t order by 0 - row_number() over (order by b, k)", "window function in the ORDER BY of SELECT DISTINCT", 7},
		{"select distinct a, row_number() over (order by a) from t group by a order by a", "row_number with GROUP BY", 19},
		{"select k from t where exists (select count(*) over (), max(k) from u except select k from t)", "window function in the list of EXISTS", 37},
		{"select k from t where exists (select row_number() over (order by a) from u group by a)", "window function in the list of EXISTS", 37},
		{"select k from t where not exists (select max(k) from u except select k from t)", "aggregate in a subquery", 41},
		{"select k from t where not exists (select k from u limit 1 offset 1)", "OFFSET", 58},
		{"select k from t where not exists (select max(k) from u)", "aggregate in a subquery", 41},
		{"select count(*) over (partition by a), max(a) from t", beside, 7},
		{"select max(a), count(a) over () from t", over, 15},
		{"select max(a), count(*) filter (where a > 1) over () from t", over, 15},
		{"select max(a), rank() over (order by a) from t", beside, 15},
		{"select sum(max(a)) over () from t", over, 7},
		{"select max(a) from t order by sum(max(a)) over ()", beside, 30},
		{"select max(a) from t order by row_number() over (order by a)", beside, 30},
		{"select max(b), sum(max(a)) over () from t", over, 15},
		{"select distinct count(*) over (), max(a) from t", "DISTINCT with a window function beside an aggregate", 7},
		{"select sum(a) over (), (select max(a) from u) from t", aggregate, 7},
		{"select k, rank() over (order by a) from t order by k limit 2", "window function other than row_number and count(*) over ()", 10},
		{"select a, sum(count(*)) over () from t group by a order by a limit 1", "aggregate over a window with GROUP BY", 10},
		{"select a, row_number() over (order by a) from t group by a order by a limit 1", "row_number with GROUP BY", 10},
		{"select row_number() over (order by hex(randomblob(4)), k) from t order by k limit 1", "randomblob in a window", 35},
		{"select total(a) filter (where a > 1) over () from t", "FILTER beside OVER", 7},
		{"select distinct count(*) over () from t limit 1", "DISTINCT with a window function", 7},
		{"select distinct count(*) over () from t", "DISTINCT with a window function", 7},
		{"select count(*) over (), max(a) from t", beside, 25},
		{"select a, row_number() over (order by a) from t group by a", "row_number with GROUP BY", 10},
		{"select distinct a, count(*) over () from t", "DISTINCT with a window function", 7},
		{"select distinct a, count(*) over () from t group by a", "DISTINCT with GROUP BY", 7},
		{"select distinct lower(b), count(*) over () from t group by b", "DISTINCT with GROUP BY that the select list does not repeat", 7},
		{"select distinct row_number() over (order by k) > 1 from t", "window function in an expression", 16},
		{"select distinct a, row_number() over (order by k) from t", "DISTINCT with row_number", 7},
		{"select distinct a, row_number() over (partition by b order by k) from t", "DISTINCT with a window function", 7},
		{"select distinct a, row_number() over (partition by b order by k) from t order by a, k limit 3", "DISTINCT with a window function", 7},
		{"select count(*) over ()", "window function without FROM", 7},
		{"select 1, row_number() over (order by 1)", "window function without FROM", 10},
		{"select k from t where a = (select row_number() over (order by k) from u)", "window function in a subquery", 34},
		{"select k from t where a = (select count(*) over () from u)", "window function in a subquery", 34},
		{"select k from t where exists (select count(*) over () from u)", "window function in the list of EXISTS", 37},
	} {
		_, err := stmt.Check(tc.sql)
		var refused *stmt.NotSupportedError
		if !errors.As(err, &refused) {
			t.Errorf("%v: %v, not a refusal", tc.sql, err)
			continue
		}
		if tc.what != refused.What || tc.offset != refused.Offset {
			t.Errorf("%v:\n got %v at %v\nwant %v at %v", tc.sql, refused.What, refused.Offset, tc.what, tc.offset)
		}
		checkNotSupported(t, tc.sql, err, refused)
	}
}
