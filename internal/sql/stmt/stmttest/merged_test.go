package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestMergedRefusals(t *testing.T) {
	t1 := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}, {Name: "s", Type: "TEXT"}, {Name: "r", Type: "REAL"}, {Name: "b", Type: "BLOB"}}
	t2 := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "c", Type: "INT"}, {Name: "z", Type: "TEXT"}}
	columnsOf := func(name string) (string, []stmttest.TableColumn) {
		switch (stmt.Name{Value: name}).Fold() {
		case "t":
			return "t", t1
		case "u":
			return "u", t2
		}
		return "", nil
	}
	tests := []struct {
		name, src string
		args      []any
		want      []string
	}{
		{name: "should give nothing for a join of equal types", src: "select t.k from t join u on u.k = t.a where z = s"},
		{name: "should name the column of the joined table that a comparison reads", src: "select t.k from t join u on u.k = t.k where z = 1",
			want: []string{"s4ql: not supported: an integer literal compared with the column u.z of type TEXT"}},
		{name: "should name the columns of an ON", src: "select t.k from t join u on u.z = t.a",
			want: []string{"s4ql: not supported: the column t.a of type INT compared with the column u.z of type TEXT"}},
		{name: "should name a table by its alias", src: "select x.k from t as x join t as y on y.s = x.a",
			want: []string{"s4ql: not supported: the column x.a of type INT compared with the column y.s of type TEXT"}},
		{name: "should take an alias of a value beside the column of its name", src: "select upper(s) as a, k from t order by a, t.a"},
		{name: "should refuse the alias of a column beside the column", src: "select a as x, k from t order by x, t.a",
			want: []string{"s4ql: not supported: column named twice in ORDER BY (at offset 36)"}},
		{name: "should name the only table as it stores it", src: "select k from T as x where a = 'a'",
			want: []string{"s4ql: not supported: a string literal compared with the column t.a of type INT"}},
		{name: "should name the table around a subquery as the text writes it", src: "select k from T where exists (select 1 from U where a = 'a' and c = 'c')",
			want: []string{"s4ql: not supported: a string literal compared with the column T.a of type INT", "s4ql: not supported: a string literal compared with the column u.c of type INT"}},
		{name: "should name the table of a write around a subquery as it stores it", src: "delete from T where exists (select 1 from U where a = 'a')",
			want: []string{"s4ql: not supported: a string literal compared with the column t.a of type INT"}},
		{name: "should read a name of a correlated subquery in the select around it", src: "select k from t where exists (select 1 from u where z = a)",
			want: []string{"s4ql: not supported: the column t.a of type INT compared with the column u.z of type TEXT"}},
		{name: "should name a column of the table around a subquery where the text has it", src: "select k from t where exists (select 1 from u where 'x' < r and 'x' < c)",
			want: []string{"s4ql: not supported: the column t.r of type REAL compared with a string literal", "s4ql: not supported: a string literal compared with the column u.c of type INT"}},
		{name: "should name an expression of the table around a subquery where the text has it, in a side of an OR", src: "select k from t where exists (select 1 from u where 'x' < r + 1 or 'x' < r + c)",
			want: []string{"s4ql: not supported: an expression of type real compared with a string literal", "s4ql: not supported: a string literal compared with an expression of type real"}},
		{name: "should name the columns of a body, and refuse what stands in it", src: "select x.k from (select k, a, s, r * 1.0 as y from t where a = 'a') as x where x.y = 'b' and x.s = 1",
			want: []string{"s4ql: not supported: a string literal compared with the column t.a of type INT", "s4ql: not supported: a string literal compared with the column x.y of type REAL", "s4ql: not supported: an integer literal compared with the column x.s of type TEXT"}},
		{name: "should name a column of the table around a subquery that a function takes, with the kind of its value", src: "select k from t where exists (select 1 from u where lower(b) = z and lower(c) = z)",
			want: []string{"s4ql: not supported: the column t.b of type BLOB in a call of lower, which is a blob (at offset 58)", "s4ql: not supported: column of type INT in a call of lower (at offset 75)"}},
		{name: "should name a column of the table around a subquery in arithmetic", src: "select k from t where exists (select 1 from u where c = s + 1 and length(a) = c)",
			want: []string{"s4ql: not supported: the column t.s of type TEXT in arithmetic, which is text (at offset 56)", "s4ql: not supported: the column t.a of type INT in a call of length, which is an integer (at offset 73)"}},
		{name: "should read a name that both have in the subquery first", src: "select k from t where exists (select 1 from u where k = c)"},
		{name: "should read a name of a joined body in that body", src: "select x.k, coalesce(x.k, y.b) from (select k, s as b from t) as x join (select k, c as b from u) as y on y.k = x.k order by 2, 1"},
		{name: "should read a name of a table that is joined to a body in that table", src: "select x.k, coalesce(x.k, y.a) from (select k, s as a from t) as x join t as y on y.k = x.k order by 2, 1"},
		{name: "should name the columns of a joined CTE by its list", src: "with y (k, v) as (select k, z from u) select t.k from t join y on y.k = t.k where y.v = 'abc' order by t.k"},
		{name: "should refuse a comparison with a column of a CTE by its list", src: "with y (k, v) as (select k, z from u) select t.k from t join y on y.k = t.k where y.v = 1 order by t.k",
			want: []string{"s4ql: not supported: an integer literal compared with the column y.v of type TEXT"}},
		{name: "should refuse the types of a joined body", src: "select x.k, coalesce(x.k, y.b) from (select k, a as b from t) as x join (select k, z as b from u) as y on y.k = x.k order by 2, 1",
			want: []string{"s4ql: not supported: values of several types in ORDER BY (at offset 12)"}},
		{name: "should refuse an alias of the list in ON", src: "select t.k as n from t join u on u.k = n",
			want: []string{"s4ql: not supported: alias in ON (at offset 39)"}},
		{name: "should refuse a column of ORDER BY that stands there with its table before it", src: "select t.k from t join u on u.k = t.k order by z, u.z",
			want: []string{"s4ql: not supported: column named twice in ORDER BY (at offset 50)"}},
		{name: "should refuse a correlated subquery of SET that reads the table of the update", src: "update t set a = (select max(x.a) from t as x where x.k < t.k)",
			want: []string{"s4ql: not supported: correlated subquery in SET that reads the table of the update (at offset 17)"}},
		{name: "should name a column of the table around a subquery of IN by its type", src: "delete from t where a in (select s from u)",
			want: []string{"s4ql: not supported: subquery 1, of an expression of type text, compared with the column t.a of type INT"}},
		{name: "should name a column of the table around a subquery that a comparison reads", src: "delete from t where a = (select s from u)",
			want: []string{"s4ql: not supported: subquery 1, of the column t.s of type TEXT, compared with the column t.a of type INT"}},
		{name: "should name the subquery of SET without a comma behind it", src: "update t set a = (select z from u)",
			want: []string{"s4ql: not supported: subquery 1, of the column u.z of type TEXT for the column t.a of type INT"}},
		{name: "should refuse two aggregates of randomblob over two names of one value", src: "select min(randomblob(x)) = min(randomblob(y)) from (select k as x, k as y from t)",
			want: []string{"s4ql: not supported: duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names (at offset 28)"}},
		{name: "should take two aggregates of randomblob over two values", src: "select min(randomblob(x)) = min(randomblob(y)) from (select k as x, a as y from t)"},
		{name: "should give nothing for one that reads another table", src: "update t set a = (select max(c) from u where u.k = t.k)"},
		{name: "should give nothing for a delete by a correlated subquery", src: "delete from t where exists (select 1 from u where u.k = t.k)"},
		{name: "should give nothing for an insert", src: "insert into t (k) values (1)"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			before, err := stmt.Check(test.src)
			is.NotError(t, err)
			got := stmttest.MergedRefusals(s, test.args, false, columnsOf)
			is.Equal(t, strings.Join(test.want, "\n"), strings.Join(got, "\n"))
			is.EqualSlice(t, stmttest.MergedRefusals(before, test.args, false, columnsOf), stmttest.MergedRefusals(s, test.args, false, columnsOf), "the statement is as it was")
		})
	}
}
