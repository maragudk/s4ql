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
		is.EqualSlice(t, []bool{true, false, false}, number.Window.Descending)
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
		returning = "window function in RETURNING; leave it out, and count or number the rows that come back in the application"
		other     = "window function other than row_number and count(*) over (); select the rows with the terms of the window in ORDER BY, and compute the value in the application"
		aggregate = "aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY"
		filter    = "FILTER beside OVER; write the condition in the WHERE of a statement of its own"
		named     = "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER"
		inFrom    = "in a subquery in FROM, with the primary key or the terms of GROUP BY, each value that the rest reads, and an alias for each column that is no name, and "
		apart     = "put the SELECT, without DISTINCT, ORDER BY, and LIMIT, " + inFrom
		around    = ", with those clauses, in a SELECT around it, whose ORDER BY ends with that key if it has a LIMIT"
		outside   = "window function outside the select list; " + apart + "write what reads it" + around
		below     = "window function outside the select list; select it, with an alias, beside the primary key and what the rest of the SELECT reads, in a subquery in FROM, and write the SELECT, with the alias in its place, around it"
		alone     = "window function outside the select list; select it as a column in a statement of its own, and write what it gives as arguments"
		byNumber  = "window function in the ORDER BY of SELECT DISTINCT; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, in a subquery in FROM, with an alias for each value of the list and each value that the ORDER BY reads, and row_number() OVER (PARTITION BY the list ORDER BY t) AS first, where t is the terms of the first window that has some, those of its PARTITION BY before the others, and then the primary key, and in a SELECT around it write WHERE first = 1, and the ORDER BY with an alias for each expression, then t, and any LIMIT; with GROUP BY, read all this from the groups in a subquery in FROM, where its terms stand for the primary key"
		decide    = "read the rows of the subquery, without DISTINCT, in a statement of its own first, in the same transaction, and decide in the application whether it gives one; "
		gives     = ", with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN"
		distinct  = "DISTINCT with a window function; " + apart + "write DISTINCT and those clauses in a SELECT around it, whose ORDER BY has its whole list if it has a LIMIT"
		counted   = "count(*) over () in ORDER BY; leave it out, since every row has the same count, and with a LIMIT order by columns that tell the rows apart, such as a primary key"
		grouped   = "row_number with GROUP BY; put the SELECT, without the window function, ORDER BY, and LIMIT, " + inFrom + "number its rows, by an ORDER BY of the window that ends with those terms, with those clauses, in a SELECT around it, whose ORDER BY ends with those terms too if it has a LIMIT"
		numbered  = "row_number with GROUP BY; put the SELECT, without what reads the window function, ORDER BY, and LIMIT, " + inFrom + "number its rows, by an ORDER BY of the window that ends with those terms, in a SELECT around it, which is in a subquery in FROM too, and write what reads the number, with those clauses, in a SELECT around that, whose ORDER BY has an alias for each expression, and ends with those terms if it has a LIMIT"
		one       = "window function beside an aggregate without GROUP BY; write 1 in place of it, since there is one row, and apply a LIMIT in the application"
		column    = "window function and a column beside an aggregate without GROUP BY; leave out the window function, since there is one row, select the aggregate, and for min or max the columns of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and apply a LIMIT in the application"
		sorted    = "put the SELECT, without ORDER BY and LIMIT, " + inFrom + "in a SELECT around it select the expression with an alias, order by the alias and then by that key, and write any LIMIT"
		aliased   = "expression with the alias of a window function in ORDER BY; " + sorted + ", or give the function another alias if the name is that of a column"
		operand   = "window function in an expression; " + apart + "compute the expression" + around
		groups    = "aggregate over a window with GROUP BY; compute the value in the application, from the groups that come back"
		inWindow  = "aggregate in a window; write 1 in place of the window function, and select the aggregate as a column of its own, since there is one row, and apply a LIMIT in the application"
		beside    = "window function beside an aggregate without GROUP BY; leave it out, since there is one row, or, where a UNION or a SELECT around it needs the column, write its value for that row, such as 1 for count(*) over (), and apply a LIMIT in the application"
		over      = "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application"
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
		{"select total(a) over () from t", other, 7},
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
		{"select sum(a) filter (where a > 1) over (partition by b) from t", "FILTER beside a PARTITION BY; write the condition in the WHERE of a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY, and take a partition that it does not give as one without values", 7},
		{"select row_number() filter (where a > 1) over (order by k) from t", filter, 7},
		{"select count(*) filter (where a > 1) over (order by k) from t", other, 7},
		{"select count(*) filter (where a > 1) over (rows current row) from t", other, 7},
		{"select count(*) filter (where a > 1) over w from t window w as (order by k)", named, 7},
		{"select a, count(*) over (order by a) from t group by a", groups, 10},
		{"select row_number() over w from t window w as (order by k)", named, 7},
		{"select row_number() over (w order by k) from t window w as (partition by a)", named, 7},
		{"select count(*) over w from t window w as ()", named, 7},
		{"select k from t window w as (order by k)", "WINDOW clause; leave it out, and write the window in the parentheses of OVER", 16},
		{"select k from t group by k window w as (order by k)", "WINDOW clause; leave it out, and write the window in the parentheses of OVER", 27},
		{"select lower(b) over () from t", "OVER after a function that is no window function; leave out OVER", 7},
		{"select row_number() from t", "row_number without OVER; write row_number() over (order by ...), with the columns of the primary key as the last terms", 7},
		{"select row_number() over () from t", "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key", 7},
		{"select row_number() over (partition by a) from t", "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key", 7},
		{"select row_number() over (order by k rows unbounded preceding) from t", "window frame of row_number; leave it out, since it decides nothing", 7},
		{"select row_number(*) over (order by k) from t", "* in row_number; write row_number()", 7},
		{"select row_number(1) over (order by k) from t", "wrong number of arguments", 18},
		{"select row_number(distinct) over (order by k) from t", "DISTINCT in a call; leave out DISTINCT", 18},
		{"select count() over () from t", "count without *; write count(*) over ()", 13},

		{"select row_number() over (order by 1) from t", "constant as the ORDER BY of a window; write the columns of the primary key in its place", 35},
		{"select row_number() over (order by 1, k) from t", "constant in a window; leave it out, since it orders and separates no rows", 35},
		{"select row_number() over (partition by ?, a order by k) from t", "constant in a window; leave it out, since it orders and separates no rows", 39},
		{"select row_number() over (order by k, 1 + 1) from t", "constant in a window; leave it out, since it orders and separates no rows", 38},
		{"select row_number() over (order by hex(randomblob(4)), k) from t", "randomblob in a window; select the value as a column, and number the rows in the application", 35},
		{"select row_number() over (order by sum(a)) from t", inWindow, 7},
		{"select row_number() over (order by k nulls first) from t", "NULLS FIRST or NULLS LAST in a window; leave it out, since NULL sorts first in ascending order and last in descending order without it", 37},
		{"select row_number() over (order by k desc nulls last) from t", "NULLS FIRST or NULLS LAST in a window; leave it out, since NULL sorts first in ascending order and last in descending order without it", 42},
		{"select row_number() over (order by k > 1 nulls last) from t", "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", 41},
		{"select row_number() over (order by k in (1, 2) desc nulls first) from t", "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", 52},
		{"select row_number() over (order by v like 'a' nulls last) from t", "NULLS FIRST or NULLS LAST in a window; put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text", 46},
		{"select row_number() over (order by k is null nulls last) from t", "NULLS FIRST or NULLS LAST in a window; leave it out, since IS NULL and IS NOT NULL never give NULL", 45},
		{"select row_number() over (order by k desc nulls first) from t", "NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST", 42},
		{"select row_number() over (order by k nulls last) from t", "NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST", 37},
		{"select row_number() over (order by b collate nocase, k) from t", "COLLATE", 35},
		{"select row_number() over (order by (select k from u), k) from t", "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x", 35},
		{"select row_number() over (order by exists (select k from u), k) from t", "EXISTS in a sort key", 35},

		{"select row_number() over (order by k) + 1 from t", operand, 7},
		{"select 1 + count(*) over () from t", operand, 11},
		{"select coalesce(count(*) over (), 1) from t", operand, 16},
		{"select row_number() over (order by k) = 1 from t", operand, 7},
		{"select row_number() over (order by k) like '1' from t", operand, 7},
		{"select 0 - row_number() over (order by k) as n from t order by n limit 1", operand, 11},
		{"select a, count(*) from t group by a order by row_number() over (order by a)", grouped, 46},
		{"select a, count(*) from t group by a order by row_number() over (order by a) limit 2", grouped, 46},
		{"select (count(*) over ()) from t", "parentheses; leave them out, which gives the same value", 7},
		{"select a, row_number() over (order by a) + 1 from t group by a", numbered, 10},
		{"select a, count(*) over () + 1 from t group by a", operand, 10},
		{"select a from t group by a having row_number() over (order by a) = 1", numbered, 34},
		{"select a from t group by a order by 0 - row_number() over (order by a)", numbered, 36},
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
		{"select a, count(*) from t group by a having count(*) over () > 1", outside, 44},
		{"select a, count(*) from t group by a, count(*) over ()", below, 38},
		{"select sum(count(*) over ()) from t", below, 11},
		{"select row_number() over (order by count(*) over (), k) from t", below, 35},
		{"update t set a = row_number() over (order by k)", alone, 17},
		{"delete from t where row_number() over (order by k) = 1", alone, 20},
		{"insert into t values (1, 2, 'c') returning k, count(*) over ()", returning, 46},
		{"update t set a = 1 returning row_number() over (order by k) as n", returning, 29},
		{"delete from t returning 1 + count(*) over ()", returning, 28},
		{"insert into t values (1, row_number() over (order by k))", alone, 25},
		{"select k from t order by row_number() over (order by k)", "window function in ORDER BY; select it with an alias, and order by the alias", 25},
		{"select a, count(*) from t group by a order by count(*) over ()", counted, 46},
		{"select k, count(*) over () as n from t order by n, k", counted, 48},
		{"select a, count(*) over () as n from t group by a order by a, n", counted, 62},
		{"select k, count(*) over () from t order by 2, k", counted, 43},
		{"select a, count(*) over () as n from t group by a order by 2", counted, 59},
		{"select k, row_number() over (order by k) as n from t order by n, 2", "column named twice in ORDER BY; leave out the later one", 65},
		{"select k, row_number() over (order by k) as n from t order by n + 1", aliased, 62},
		{"select a, count(*) over () as n from t group by a order by n * 2", aliased, 59},
		{"select k as n, row_number() over (order by k desc) as n from t order by 0 - n limit 2", "expression in ORDER BY; add it, with the expression in place of each alias that is no column, to the select list with an alias that is no column, and order by the alias", 72},
		{"select a, count(*) over () as n from t group by a order by a, max(b) + n", aliased, 62},
		{"select k from t order by row_number() over (order by k) + 1", "expression with a window function in ORDER BY; " + sorted, 25},
		{"select a, count(*) over () as n from t group by a order by count(*) over () * 2", "expression with a window function in ORDER BY; " + sorted, 59},
		{"select a, count(*) over () from t group by 1, 2", "window function in GROUP BY; leave out the term, since a window function sees the groups", 46},

		{"select count(*), row_number() over (order by k) from t", beside, 17},
		{"select count(*) over (), a, max(b) from t", column, 28},
		{"select count(*) over (), a + 1, max(b) from t", column, 32},
		{"select count(*) over (), *, max(b) from t", column, 28},
		{"select count(*) over (), max(b) + 1 from t", beside, 25},
		{"select distinct a from t order by 0 - row_number() over (order by k)", byNumber, 34},
		{"select k from t where a in (select row_number() over (order by k) from u)", "window function in a subquery of IN; first run the subquery as a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 35},
		{"select k from t where a in (select distinct count(*) over () from u)", "window function in a subquery of IN; first run the subquery as a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 44},
		{"select k from t where a in (select k from u order by row_number() over (order by k) limit 1)", "window function in a subquery of IN; first run the subquery as a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, where a SELECT around a subquery in FROM reads the window function, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 53},
		{"select k from t where a = (select k from u order by 0 - row_number() over (order by k) limit 1)", "window function in a subquery; read the value in a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, where a SELECT around a subquery in FROM reads the window function, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 52},
		{"select k from t where a in (select k from u where row_number() over (order by k) = 1)", alone, 50},
		{"select k from t where not exists (select k from u group by k having count(*) > 1)", "NOT operator; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NULL, unless the argument of an aggregate has only columns of the statement around the subquery", 22},
		{"select distinct a from t order by row_number() over (partition by b order by k)", byNumber, 34},
		{"select distinct a from t group by a, b order by row_number() over (order by a, b)", byNumber, 48},
		{"select distinct a, row_number() over (partition by b order by a) from t group by a, b", "DISTINCT with row_number and GROUP BY; put the groups in a subquery in FROM, number them in a SELECT around it, which is in a subquery in FROM too, and write DISTINCT, ORDER BY, and LIMIT in a SELECT around that, whose ORDER BY has its whole list if it has a LIMIT", 7},
		{"select k from t where exists (select row_number() over (order by count(*)) from u)", "window function in the list of EXISTS; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery", 37},
		{"select k from t where exists (select count(*) over (), max(k) from u having max(k) > 1)", "window function in the list of EXISTS; " + decide + "write ? = 1" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", 37},
		{"select k from t where exists (select count(*) over () from u limit 1 offset 1)", "window function in the list of EXISTS; " + decide + "write ? = 1" + gives, 37},
		{"select distinct a, row_number() over (partition by b order by k) as rn from t order by row_number() over (order by b, k)", byNumber + "; compute a window function of the list in a subquery inside it, whose window is then the first", 7},
		{"select distinct a, count(*) over () from t order by 0 - row_number() over (order by b, k)", byNumber + "; compute a window function of the list in a subquery inside it, whose window is then the first", 7},
		{"select distinct a, row_number() over (order by a) from t group by a order by a", grouped, 19},
		{"select k from t where exists (select count(*) over (), max(k) from u except select k from t)", "window function in the list of EXISTS; " + decide + "write ? = 1" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", 37},
		{"select k from t where exists (select row_number() over (order by a) from u group by a)", "window function in the list of EXISTS; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it, or, where the subquery has a column of the statement around it, read its rows for each row of that first, and write the primary keys of the rows for which it gives one in the list of an IN", 37},
		{"select k from t where not exists (select max(k) from u except select k from t)", "NOT operator; " + decide + "write ? = 0" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", 22},
		{"select k from t where not exists (select k from u limit 1 offset 1)", "NOT operator; " + decide + "write ? = 0" + gives, 22},
		{"select k from t where not exists (select max(k) from u)", "NOT operator; write 1 = 0 in its place, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery", 22},
		{"select count(*) over (partition by a), max(a) from t", beside, 7},
		{"select max(a), count(a) over () from t", over, 15},
		{"select max(a), count(*) filter (where a > 1) over () from t", over, 15},
		{"select max(a), rank() over (order by a) from t", beside, 15},
		{"select sum(max(a)) over () from t", over, 7},
		{"select max(a) from t order by sum(max(a)) over ()", beside, 30},
		{"select max(a) from t order by row_number() over (order by a)", beside, 30},
		{"select max(b), sum(max(a)) over () from t", over, 15},
		{"select distinct count(*) over (), max(a) from t", "DISTINCT with a window function beside an aggregate; leave out both, since there is one row, or, where a UNION or a SELECT around it needs the column, write the value of the window function for that row, such as 1 for count(*) over (), and apply a LIMIT in the application", 7},
		{"select sum(a) over (), (select max(a) from u) from t", aggregate, 7},
		{"select k, rank() over (order by a) from t order by k limit 2", "window function other than row_number and count(*) over (); leave out LIMIT, select the rows with the terms of the window in ORDER BY, and compute the value and limit the rows in the application", 10},
		{"select a, sum(count(*)) over () from t group by a order by a limit 1", "aggregate over a window with GROUP BY; leave out LIMIT, and compute the value and limit the groups in the application", 10},
		{"select a, row_number() over (order by a) from t group by a order by a limit 1", grouped, 10},
		{"select row_number() over (order by hex(randomblob(4)), k) from t order by k limit 1", "randomblob in a window; leave out LIMIT, select the value as a column, and number and limit the rows in the application", 35},
		{"select total(a) filter (where a > 1) over () from t", other, 7},
		{"select distinct count(*) over () from t limit 1", distinct, 7},
		{"select distinct count(*) over () from t", distinct, 7},
		{"select count(*) over (), max(a) from t", beside, 25},
		{"select a, row_number() over (order by a) from t group by a", grouped, 10},
		{"select distinct a, count(*) over () from t", distinct, 7},
		{"select distinct a, count(*) over () from t group by a", "DISTINCT with GROUP BY; leave out DISTINCT", 7},
		{"select distinct lower(b), count(*) over () from t group by b", "DISTINCT with GROUP BY that the select list does not repeat; leave out DISTINCT, and drop the duplicates in the application", 7},
		{"select distinct row_number() over (order by k) > 1 from t", "window function in an expression; " + apart + "compute the expression, with those clauses, in a SELECT around it, whose ORDER BY has its whole list if it has a LIMIT", 16},
		{"select distinct a, row_number() over (order by k) from t", "DISTINCT with row_number; leave out DISTINCT, since no two rows have the same number", 7},
		{"select distinct a, row_number() over (partition by b order by k) from t", distinct, 7},
		{"select distinct a, row_number() over (partition by b order by k) from t order by a, k limit 3", distinct, 7},
		{"select count(*) over ()", "window function without FROM; write 1 in place of it", 7},
		{"select 1, row_number() over (order by 1)", "window function without FROM; write 1 in place of it", 10},
		{"select k from t where a = (select row_number() over (order by k) from u)", "window function in a subquery; read the value in a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 34},
		{"select k from t where a = (select count(*) over () from u)", "window function in a subquery; read the value in a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", 34},
		{"select k from t where exists (select count(*) over () from u)", "window function in the list of EXISTS; write 1 in place of it, since the list is not computed, and leave out any LIMIT", 37},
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
