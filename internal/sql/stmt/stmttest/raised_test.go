package stmttest_test

import (
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestRaised_Text(t *testing.T) {
	tests := []struct {
		name, src string
		// want is the first error that the text raises, or "" for none.
		want string
	}{
		{"should raise a division by zero of a row", "select a / k from t", "s4ql: division by zero in / (at offset 7)"},
		{"should raise nothing for a row that a condition before it leaves out", "select a from t where k > 0 and a / k = 1", ""},
		{"should raise the error of a condition before the one that leaves the row out", "select a from t where a / k = 1 and k > 0", "s4ql: division by zero in / (at offset 22)"},
		{"should raise an overflow of a sum in a call of a sum", "select sum(a + 9223372036854775807) from t", "s4ql: integer overflow in + (at offset 11)"},
		{"should raise the first of nested operators", "select 1 / (a / k) from t", "s4ql: division by zero in / (at offset 12)"},
		{"should raise an error in a body", "with b as (select a / k as x from t) select x from b", "s4ql: division by zero in / (at offset 18)"},
		{"should raise an error in a subquery that names a column outside it", "select k from t where exists (select 1 from t u where u.a / t.k = 1)", "s4ql: division by zero in / (at offset 54)"},
		{"should raise an error in the order of a window", "select row_number() over (order by a / k) from t", "s4ql: division by zero in / (at offset 35)"},
		{"should raise an error in one arm of a compound", "select 1 union all select a / k from t", "s4ql: division by zero in / (at offset 26)"},
		{"should raise a text that is too long", "select s || s from t", "18/18: string or blob too big"},
		{"should raise a negation of the smallest integer", "select -(a - 9223372036854775807 - 2) from t", "s4ql: integer overflow in - (at offset 7)"},
		{"should raise a text that is not valid", "select cast(x'ff' as text) from t", "s4ql: text that is not valid UTF-8 or has the character NUL in cast (at offset 7)"},
		{"should raise a division in an update", "update t set a = a / k", "s4ql: division by zero in / (at offset 17)"},
		{"should raise a second row of a subquery that names a column outside it", "select (select u.k from t u where u.k + t.k < 2) from t", "s4ql: subquery used as a value gave more than one row (at offset 7)"},
		{"should raise nothing of a part without a column where no row computes it", "select k from t where k = 99 and s || ('aaaaaa' || 'aaaaaa') = 'x'", ""},
		{"should raise nothing of a part without a column in a select list without a row", "select s || ('aaaaaa' || 'aaaaaa') from t where k = 99", ""},
		{"should leave a statement without an operator alone", "select k from t order by k limit 1", ""},
	}
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int, s text) strict, without rowid", "insert into t values (0, 1, 'aaaaaa'), (1, 1, 'a')"} {
		is.NotError(t, c.Exec(src))
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 10)
			is.NotError(t, err)
			text := r.Text(stmttest.RaisedForm{})
			got := ""
			if err := c.Exec(text); err != nil {
				got = r.Raised(err.Error())
				is.True(t, got != "", err.Error()+" for "+text)
			}
			is.Equal(t, test.want, got, text)
		})
	}
}

func TestRaisedForm(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int) strict, without rowid", "create table u (k int primary key, a int) strict, without rowid", "insert into t values (0, 1), (1, 1)", "insert into u values (0, 1)"} {
		is.NotError(t, c.Exec(src))
	}
	form := stmttest.RaisedForm{
		Once:   func(src string) bool { return !strings.Contains(src, "t.") },
		Served: func(column string) bool { return column == "k" },
	}
	tests := []struct {
		name, src string
		form      stmttest.RaisedForm
		// fails reports whether the text raises an error.
		fails bool
	}{
		{"should test a served column first", "select k from t where a / 0 = 1 and k = 99", form, false},
		{"should test the conditions in the order of the text without a served column", "select k from t where a / 0 = 1 and a = 99", form, true},
		{"should test a condition between values first", "select k from t where a / 0 = 1 and 1 = 2", form, false},
		{"should test a subquery that runs alone first", "select k from t where a / 0 = 1 and exists (select 1 from u where a = 99)", form, false},
		{"should test a subquery that names a column outside it in its place", "select k from t where a / 0 = 1 and exists (select 1 from u where u.a = t.a and t.a = 99)", form, true},
		{"should test a served column around a merged body before the body", "select x.y from (select t.k as y, a from t where a / 0 = 1) as x where x.y = 99", form, false},
		{"should test a condition between values around a merged body before the body", "with x as (select k from t where a / 0 = 1) select k from x where 1 = 2", form, false},
		{"should test another condition around a merged body after the body", "select x.a from (select k, a from t where a / 0 = 1) as x where x.a = 99", form, true},
		{"should test the conditions of a body before those around it", "select x.k from (select k from t where t.a <= (select max(u.a) from u where u.k = t.k)) as x where 1 / (x.k - 1) < 5", stmttest.RaisedForm{}, false},
		{"should test a condition between values around a body with a limit before the body", "select x.k from (select k from t where a / 0 = 1 limit 5) as x where 1 = 2", form, false},
		{"should test a subquery around a body with a limit after the body", "select x.k from (select k from t where a / 0 = 1 limit 5) as x where exists (select 1 from u where a = 99)", form, true},
		{"should test the conditions around a body with a limit after the body", "select x.k from (select k from t where a / 0 = 1 limit 5) as x where x.k = 99", form, true},
		{"should test the conditions around a body with an aggregate after the body", "select x.k from (select max(k) as k from t where a / 0 = 1) as x where x.k = 99", form, true},
		{"should test the conditions around a body after it without the form", "select x.k from (select k from t where a / 0 = 1) as x where x.k = 99", stmttest.RaisedForm{}, true},
		{"should read no row for a column compared with a NULL of the statement", "select k from t where a / 0 = 1 and a = null", form, false},
		{"should read no row for a column compared with a NULL of a subquery", "select k from t where a / 0 = 1 and a > (select max(a) from u where a = 99)", form, false},
		{"should compute the values of max for every row", "select max(k) from t where 1 / (t.k - 1) < 5 or t.k = 0", form, true},
		{"should test a served column that is null first", "select k from t where a / 0 = 1 and k is null", form, false},
		{"should test another column that is null in its place", "select k from t where a / 0 = 1 and a is null", form, true},
		{"should raise nothing in an exists that another row makes true", "select k from t where exists (select 1 from t u where 1 / u.k = 1)", stmttest.RaisedForm{Any: true}, false},
		{"should raise in an exists that no row makes true", "select k from t where exists (select 1 from t u where 1 / u.k = 2)", stmttest.RaisedForm{Any: true}, true},
		{"should raise at the first row of an exists without the form", "select k from t where exists (select 1 from t u where 1 / u.k = 1)", stmttest.RaisedForm{}, true},
		{"should leave out a LIKE that fails for every row", "select k from t where 'a' like 'a' escape 'ab' or 1 / t.k = 2", stmttest.RaisedForm{Quiet: func(src string) bool { return c.Exec(src) != nil }}, true},
		{"should stop at the limit", "select x.k from (select k from t order by k limit 5) as x where 1 / (x.k - 1) < 5 order by x.k limit 1", form, false},
		{"should read past the limit of the statement when sorted", "select x.k from (select k from t order by k limit 5) as x where 1 / (x.k - 1) < 5 order by x.k limit 1", stmttest.RaisedForm{Sorted: true}, true},
		{"should keep the limit of a body when sorted", "select x.k from (select k from t order by k limit 1) as x where 1 / (x.k - 1) < 5 order by x.k limit 1", stmttest.RaisedForm{Sorted: true}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			text := r.Text(test.form)
			err = c.Exec(text)
			is.Equal(t, test.fails, err != nil, text)
			if err != nil {
				is.True(t, r.Raised(err.Error()) != "", err.Error()+" for "+text)
			}
		})
	}
}

func TestRaisedForm_likes(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key) strict, without rowid", "create table u (s text primary key) strict, without rowid", "insert into t values (0)"} {
		is.NotError(t, c.Exec(src))
	}
	for _, test := range []struct {
		name, src string
		want      string
	}{
		{"should check a LIKE of a subquery that a row reaches before the rows of the subquery", "select k from t where exists (select 1 from u where s like 'a' escape 'ab')", "ESCAPE expression must be a single character"},
		{"should not check a LIKE of a subquery that no row reaches", "select k from t where k = 1 and exists (select 1 from u where s like 'a' escape 'ab')", ""},
		{"should not check a LIKE in an OR of a subquery", "select k from t where exists (select 1 from u where s = 'a' or s like 'a' escape 'ab')", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			got := ""
			if err := c.Exec(r.Text(stmttest.RaisedForm{Likes: true})); err != nil {
				got = err.Error()
			}
			is.True(t, strings.Contains(got, test.want) && (got == "") == (test.want == ""), got)
		})
	}
}

func TestRaised_Lookups(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int) strict, without rowid", "create table u (k int primary key, a int) strict, without rowid", "insert into t values (0, 1)"} {
		is.NotError(t, c.Exec(src))
	}
	for _, test := range []struct {
		name, src string
		n         int
		fails     bool
	}{
		{"should test a condition on the first table without a row of the second", "select 1 from t join u on u.k = t.k where 1 / t.k = 1", 1, true},
		{"should test it after those of the first table before it", "select 1 from t join u on u.k = t.k where t.a = 9 and u.a = 1 and 1 / t.k = 1", 1, false},
		{"should leave a condition on the second table to the join", "select 1 from t join u on u.k = t.k where 1 / (t.k + u.a) = 1", 0, false},
		{"should test a condition with a subquery that names the first table", "select 1 from t join u on u.k = t.k where 1 / t.k = (select max(q.k) from u q where q.k = t.k)", 1, true},
		{"should give nothing for a select of one table", "select 1 from t where 1 / t.k = 1", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			at := slices.IndexFunc(r.Operators, func(o stmttest.RaisedOperator) bool { return o.Kind == stmt.ExprDivide })
			texts := r.Lookups(at)
			is.Equal(t, test.n, len(texts))
			for _, text := range texts {
				is.Equal(t, test.fails, c.Exec(text) != nil, text)
			}
		})
	}
}

func TestRaised_LikeLookups(t *testing.T) {
	t.Run("should test each LIKE with an ESCAPE on the first table without a row of the second", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		for _, src := range []string{"create table t (k int primary key, s text) strict, without rowid", "create table u (k int primary key, s text) strict, without rowid", "insert into t values (1, 'a')"} {
			is.NotError(t, c.Exec(src))
		}
		r, err := stmttest.Raise("select 1 from t join u on u.k = t.k where t.s like 'a' escape '!' and t.s like '_' escape 'ab' and u.s like 'a' escape 'ab' and t.s like 'a'", 0)
		is.NotError(t, err)
		texts := r.LikeLookups()
		is.Equal(t, 2, len(texts))
		for _, text := range texts {
			err := c.Exec(text)
			is.True(t, err != nil && strings.Contains(err.Error(), "ESCAPE expression must be a single character"), text)
		}
	})
}
