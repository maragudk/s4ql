package stmttest_test

import (
	"fmt"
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
		{"should raise the reason of a document that s4ql refuses", "select j -> '$.a' from d where k = 0", "s4ql: document that is JSON5 and no JSON in -> (at offset 7)"},
		{"should raise SQLite's error of a text that is no JSON", "select j ->> '$.a' is null from d where k = 1", "1/1: malformed JSON"},
		{"should raise the type of a value that its CAST does not take", "select cast(j ->> '$.a' as int) from d where k = 2", "s4ql: a string at $.a in a CAST to INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean (at offset 7)"},
		{"should raise nothing for a value of the type of its CAST", "select cast(j ->> '$.a' as text) from d where k = 2", ""},
		{"should raise the error of JSON beside a NULL", "select k from d where null = j -> '$.a'", "s4ql: document that is JSON5 and no JSON in -> (at offset 29)"},
		{"should raise an error beside a number that is one of a kind", "select case when k = 1 then 13 else 1 end / k from t", "s4ql: division by zero in / (at offset 7)"},
		{"should raise the error of an operator in a document that is no JSON", "select ('{' || (a / k)) -> '$.a' from t", "s4ql: division by zero in / (at offset 16)"},
		{"should raise the error of a WHERE for a row whose group a HAVING leaves out", "select k from t where a / k = 1 group by k having k = 1", "s4ql: division by zero in / (at offset 22)"},
		{"should raise an error over a column whose name starts a CTE", "select with / 0, w.with from w", "s4ql: division by zero in / (at offset 7)"},
		{"should leave a statement without an operator alone", "select k from t order by k limit 1", ""},
	}
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int, s text) strict, without rowid", "insert into t values (0, 1, 'aaaaaa'), (1, 1, 'a')",
		`create table w ("with" int primary key) strict, without rowid`, "insert into w values (1)",
		"create table d (k int primary key, j text) strict, without rowid", `insert into d values (0, '{"a":1,}'), (1, '{'), (2, '{"a":"b"}')`} {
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

func TestRaisedForm_Failing(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 0), (2, 1), (3, 9)"} {
		is.NotError(t, c.Exec(src))
	}
	for _, test := range []struct {
		name, src string
		want      string
	}{
		{"should keep a row that a condition fails for", "select k from t where 6 / a > 1 order by k", "1,1,1;2,2,0;"},
		{"should leave out a row that the condition before the one that fails is not true for", "select k from t where k > 1 and 6 / a > 1 order by k", "2,2,0;"},
		{"should leave out a row that fails for a body", "select k from (select k, a from t) where 6 / a > 1 order by k", "2,2,0;"},
		{"should leave out a row that fails beside a window", "select row_number() over (order by k) from t where 6 / a > 1 order by k", "1,2,0;"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			text, _ := r.Keyed(stmttest.RaisedForm{Hard: []int{}, Failing: true})
			is.Equal(t, test.want, rowsOf(t, c, text))
		})
	}
}

func TestRaised_Only(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table d (k int primary key, j text) strict, without rowid", `insert into d values (0, '{"a":1,}'), (1, '{'), (2, '{"a":1,"a":2}')`} {
		is.NotError(t, c.Exec(src))
	}
	r, err := stmttest.Raise("select j -> '$.b' from d order by k", 0)
	is.NotError(t, err)
	t.Run("should take a number after a THEN of the statement for no kind of an error", func(t *testing.T) {
		r, err := stmttest.Raise("select case when k = 1 then 13 else 1 end / k from d", 0)
		is.NotError(t, err)
		const message = "s4ql: division by zero in / (at offset 7)"
		only := r.Only(message)
		err = c.Exec(only.Text(stmttest.RaisedForm{}))
		is.True(t, err != nil && only.Raises(err.Error()), fmt.Sprint(err))
	})
	for _, test := range []struct {
		name, message string
		raises        bool
	}{
		{"should raise the error of the first row", "s4ql: document that is JSON5 and no JSON in -> (at offset 7)", true},
		{"should raise the error of SQLite behind it", "1/1: malformed JSON", true},
		{"should raise the error of the last row behind both", "s4ql: document with a name twice in one object in -> (at offset 7)", true},
		{"should not raise an error that no row has", "s4ql: document with an unpaired surrogate in -> (at offset 7)", false},
		{"should not raise the error at another offset", "s4ql: document with a name twice in one object in -> (at offset 9)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			only, got := r.Only(test.message), ""
			if err := c.Exec(only.Text(stmttest.RaisedForm{Hard: []int{0}})); err != nil {
				got = err.Error()
			}
			is.Equal(t, test.raises, only.Raises(got), got)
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
		Once: func(src string) bool { return !strings.Contains(src, "t.") },
		Keys: func(string) [][]string { return [][]string{{"k"}} },
	}
	ends := form
	ends.Any = true
	tests := []struct {
		name, src string
		form      stmttest.RaisedForm
		// fails reports whether the text raises an error.
		fails bool
	}{
		{"should test a served column first", "select k from t where a / 0 = 1 and k = 99", form, false},
		{"should test the conditions in the order of the text without a served column", "select k from t where a / 0 = 1 and a = 99", form, true},
		{"should test one around two bodies first, by the column that they give", "select b from (select b from (select k as b from t where a / 0 = 1) where b > -1) where b = 99", form, false},
		{"should test one around two bodies in the order of the text, where they give another column as a served one", "select k from (select k from (select a as k from t where a / 0 = 1) where k > -1) where k = 99", form, true},
		{"should take a dot in the quotes of a name for a part of it", `select b from (select "x.k" as b from (select k, a as "x.k" from t where a / 0 = 1) where k > -1) where b = 99`, form, true},
		{"should test none around a DISTINCT in a body first", "select k from (select k, a from (select distinct 1 as k, a from t where a / 0 = 1) where a > -1) where k = 99", form, true},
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
		{"should test every row for a max without the form", "select max(k) from t where 1 / (t.k - 1) < 5 or t.k = 0", form, true},
		{"should raise nothing for a max of a key that a row gives", "select max(k) from t where 1 / (t.k - 1) < 5 or t.k = 0", ends, false},
		{"should raise nothing for a min of a key in a subquery that a row gives", "select 1 where 0 = (select min(x.k) from t as x where 1 / (x.k - 1) < 5)", ends, false},
		{"should raise for a max of a key that no row gives", "select max(k) from t where 1 / (t.k - 1) < 5 and t.k = 1", ends, true},
		{"should raise for a max that no key has", "select max(a) from t where 1 / (t.k - 1) < 5 or t.k = 0", ends, true},
		{"should raise for a max beside another aggregate", "select max(k), count(*) from t where 1 / (t.k - 1) < 5 or t.k = 0", ends, true},
		{"should raise for a select beside a max of its subquery", "select a from t where 1 / (t.k - 1) < 5 and a in (select max(k) from u group by a)", ends, true},
		{"should raise for a max of an expression", "select max(k + 0) from t where 1 / (t.k - 1) < 5 or t.k = 0", ends, true},
		{"should raise nothing for a row in no range of an or", "select k from t where 1 / (t.k - 1) < 5 and t.a >= 0 and k = 0 or k > 7", form, false},
		{"should raise for a row in a range of an or", "select k from t where 1 / (t.k - 1) < 5 and k <= 1 or k > 7", form, true},
		{"should raise nothing for a condition after an or whose ranges leave the row out", "select k from t where 1 / (t.k - 1) < 5 and (k = 0 or k > 7)", form, false},
		{"should raise nothing for a row in no range of an or around a merged body", "select x.b from (select k as b from t where 1 / (t.k - 1) < 5) as x where x.b = 0 or x.b > 7", form, false},
		{"should raise for a row in a range of an or around a merged body", "select x.b from (select k as b from t where 1 / (t.k - 1) < 5) as x where x.b <= 1 or x.b > 7", form, true},
		{"should raise for an or around a merged body with a side that no key has", "select x.b from (select k as b, a from t where 1 / (t.k - 1) < 5) as x where x.b = 0 or x.a > 7", form, true},
		{"should raise for a row in no range of an or around a body with a limit", "select x.b from (select k as b from t where 1 / (t.k - 1) < 5 limit 5) as x where x.b = 0 or x.b > 7", form, true},
		{"should raise for an or with a side that no key has", "select k from t where 1 / (t.k - 1) < 5 and k = 0 or a > 7", form, true},
		{"should raise for a row in no range of an or without the form", "select k from t where 1 / (t.k - 1) < 5 and (k = 0 or k > 7)", stmttest.RaisedForm{}, true},
		{"should test a served column that is null first", "select k from t where a / 0 = 1 and k is null", form, false},
		{"should test another column that is null in its place", "select k from t where a / 0 = 1 and a is null", form, true},
		{"should raise nothing in an exists that another row makes true", "select k from t where exists (select 1 from t u where 1 / u.k = 1)", stmttest.RaisedForm{Any: true}, false},
		{"should raise in an exists that no row makes true", "select k from t where exists (select 1 from t u where 1 / u.k = 2)", stmttest.RaisedForm{Any: true}, true},
		{"should raise at the first row of an exists without the form", "select k from t where exists (select 1 from t u where 1 / u.k = 1)", stmttest.RaisedForm{}, true},
		{"should leave out a LIKE that fails for every row", "select k from t where 'a' like 'a' escape 'ab' or 1 / t.k = 2", stmttest.RaisedForm{Quiet: func(src string) bool { return c.Exec(src) != nil }}, true},
		{"should leave out a LIKE for a row whose escape character is not one character", "select k from t where cast(k as text) like 'a' escape substr('ab', t.k + 1)", stmttest.RaisedForm{Escapes: true}, false},
		{"should stop at the limit", "select x.k from (select k from t order by k limit 5) as x where 1 / (x.k - 1) < 5 order by x.k limit 1", form, false},
		{"should read past the limit of the statement when sorted", "select x.k from (select k from t order by k limit 5) as x where 1 / (x.k - 1) < 5 order by x.k limit 1", stmttest.RaisedForm{Sorted: true}, true},
		{"should test the WHERE before the ON that finds no row by a key", "select 1 from t join u on u.a = t.a and u.a + t.a = 9 where 1 / (t.k + u.a - 1) = 1", stmttest.RaisedForm{WhereFirst: true}, true},
		{"should find the pairs by the keys of the ON before the WHERE", "select 1 from t join u on u.a = t.k where 1 / (t.k + u.a - 1) = 2", stmttest.RaisedForm{WhereFirst: true}, false},
		{"should test the ON after the WHERE", "select 1 from t join u on u.a = t.a and 1 / (t.k + u.a - 1) = 1 where t.k = 1", stmttest.RaisedForm{WhereFirst: true}, false},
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
		{"should test a condition of the ON on the first table without a row of the second", "select 1 from t join u on u.k = t.k and 1 / t.k = 1", 1, true},
		{"should leave the ON of a left join to the join", "select 1 from t left join u on u.k = t.k and 1 / t.k = 1", 0, false},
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

func TestRaised_Lookups_where(t *testing.T) {
	t.Run("should test a condition of the WHERE before and after those of the ON on the first table", func(t *testing.T) {
		r, err := stmttest.Raise("select 1 from t join u on u.k = t.k and t.a = 9 where 1 / t.k = 1", 0)
		is.NotError(t, err)
		at := slices.IndexFunc(r.Operators, func(o stmttest.RaisedOperator) bool { return o.Kind == stmt.ExprDivide })
		texts := r.Lookups(at)
		is.Equal(t, 2, len(texts))
		is.True(t, strings.Index(texts[0], "t.a = 9") < strings.Index(texts[0], "1 / t.k"), texts[0])
		is.True(t, strings.Index(texts[1], "t.a = 9") > strings.Index(texts[1], "1 / t.k"), texts[1])
	})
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

func TestRaised_Keyed(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int, s text) strict, without rowid", "insert into t values (1, 0, 'a'), (2, 2, 'b'), (3, null, 'a')"} {
		is.NotError(t, c.Exec(src))
	}
	fails := func(src string) bool { return c.Exec(src) != nil }
	for _, test := range []struct {
		name, src, want string
		columns         int
	}{
		{"should mark the rows that have an error in a result column", "select k, 6 / a from t", "1,,1;2,3,0;3,,0;", 1},
		{"should give the result column of a position in the ORDER BY", "select k, a + 1 from t order by 2, k", "3,,,3,0;1,1,1,1,0;2,3,3,2,0;", 3},
		{"should not mark a sum that is the smallest integer", "select sum(-9223372036854775807 - k) from t where k = 1", "-9223372036854775808,0;", 1},
		{"should give the terms of the ORDER BY, one of them an alias", "select k, a + 1 as n from t order by s desc, n", "2,3,b,3,0;3,,a,,0;1,1,a,1,0;", 3},
		{"should mark no row for an operator that a CASE can leave out", "select k, case when a > 0 then 6 / a end as n from t where k < 3", "1,,0;2,3,0;", 1},
		{"should mark the rows of a star with no space behind it", "select 6 / a, *from t where k < 3", ",1,0,a,1;3,2,2,b,0;", 1},
		{"should mark a row that a condition fails for", "select k from t where 6 / a is null", "1,1;3,0;", 1},
		{"should give the result column of a position, and not that of its name as an alias", "select k as a, a as k from t where k < 3 order by 1", "1,0,1,0;2,2,2,0;", 2},
		{"should read a FROM that follows a * without a space", "select *from t where k = 2", "2,2,b,0;", 1},
		{"should mark the error of an aggregate", "select sum(k * 1e308), count(*) from t", "Inf,3,1;", 1},
		{"should give the first column of a * for a name of several tables", "select * from t as x join t as y on y.k = 4 - x.k order by s, x.k", "1,0,a,3,,a,a,1,0;3,,a,1,0,a,a,3,0;2,2,b,2,2,b,b,2,0;", 3},
		{"should give the column of the first * for a name of several tables", "select y.*, x.* from t as x join t as y on y.k = x.k + 1 order by a", "3,,a,2,2,b,,0;2,2,b,1,0,a,2,0;", 2},
		{"should give a column of a * before an alias behind it", "select *, -k as a from t where k < 3 order by a", "1,0,a,-1,0,0;2,2,b,-2,2,0;", 2},
		{"should give an alias before the column of a * behind it", "select -k as a, * from t where k < 3 order by a", "-2,2,2,b,-2,0;-1,1,0,a,-1,0;", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			text, columns := r.Keyed(stmttest.RaisedForm{Hard: []int{}, Quiet: fails})
			is.Equal(t, test.columns, columns)
			is.Equal(t, test.want, rowsOf(t, c, text), text)
		})
	}

	t.Run("should give nothing for a compound and for a write", func(t *testing.T) {
		for _, src := range []string{"select 1 union select 2", "delete from t"} {
			r, err := stmttest.Raise(src, 0)
			is.NotError(t, err)
			text, _ := r.Keyed(stmttest.RaisedForm{Hard: []int{}})
			is.Equal(t, "", text)
		}
	})
}

// rowsOf gives the rows of the query of the text, each with a semicolon behind it and commas between its values.
func rowsOf(t *testing.T, c *sqlite.Conn, text string) string {
	t.Helper()
	s, err := c.Prepare(text)
	is.NotError(t, err, text)
	defer func() { _ = s.Finalize() }()
	got := ""
	for {
		ok, err := s.Step()
		is.NotError(t, err, text)
		if !ok {
			return got
		}
		var row []string
		for i := range s.ColumnCount() {
			row = append(row, s.ColumnText(i))
		}
		got += strings.Join(row, ",") + ";"
	}
}

func TestRaised_Alone(t *testing.T) {
	for _, test := range []struct {
		name, src string
		want      bool
	}{
		{"should give an expression without a column", "select k from t where 1 / 2 = k", true},
		{"should give nothing for one in an OR, which waits for a row", "select k from t where k > 1 or 1 / 2 = k", false},
		{"should give an OR without a column", "select k from t where 1 = 2 or 1 / 2 = 3", true},
		{"should give a part of an expression with a column in a RETURNING", "delete from t returning k + 1 / 2", true},
		{"should give nothing for a part of an expression with a column elsewhere", "delete from t where k + 1 / 2 = 1", false},
		{"should give an OR whose columns are those of a subquery", "select k from t where exists (select 1 from t where k = 1) or 1 / 2 = 3", true},
		{"should give a concatenation in an OR, which does not wait", "select k from t where k > 1 or s = 'a' || 'b'", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 1)
			is.NotError(t, err)
			is.Equal(t, test.want, r.Alone(0) != "", r.Alone(0))
		})
	}
}

func TestRaisedOperator_First(t *testing.T) {
	for _, test := range []struct {
		name, src string
		want      bool
	}{
		{"should hold in the WHERE of a select", "select k from t where 1 / 2 = k", true},
		{"should hold in the WHERE of an update", "update t set s = 'a' where 1 / 2 = k", true},
		{"should hold in the SET of an update", "update t set k = 1 / 2", true},
		{"should hold in the WHERE of a delete", "delete from t where 1 / 2 = k", true},
		{"should not hold in a subquery of a select", "select k from t where exists (select 1 / 2 from t limit 0)", false},
		{"should not hold in a subquery of an update", "update t set s = 'a' where exists (select 1 / 2 from t limit 0)", false},
		{"should not hold in a subquery of a delete", "delete from t where exists (select 1 from t where 1 / 2 = 3)", false},
		{"should not hold in a branch of a CASE with a column", "update t set k = case when k = 3 then 1 / 2 else k end", false},
		{"should hold in a CASE without a column, which is computed as a whole", "update t set k = case when 1 = 3 then 1 / 2 else 4 end", true},
		{"should not hold in an OR", "update t set s = 'a' where k > 1 or 1 / 2 = k", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			is.Equal(t, 1, len(r.Operators))
			is.Equal(t, test.want, r.Operators[0].First)
		})
	}
}

func TestRaised_LongLiteral(t *testing.T) {
	for _, test := range []struct {
		name, src string
		want      bool
	}{
		{"should not report a text of the limit", "select 'abc' from t", false},
		{"should report a text over the limit", "select k from t where s = 'abcd'", true},
		{"should count two quotes as one", "select 'ab''' from t", false},
		{"should not report a blob of the limit", "select x'616263' from t", false},
		{"should report a blob over the limit", "select x'61626364' from t", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 3)
			is.NotError(t, err)
			is.Equal(t, test.want, r.LongLiteral())
		})
	}
}

func TestRaised_Demands(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range []string{"create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 0), (2, 2)"} {
		is.NotError(t, c.Exec(src))
	}
	for _, test := range []struct {
		name, src string
		n         int
		fails     bool
	}{
		{"should fail for a row for which the other conditions are true", "select k from t where 6 / a > 1 and k = 1", 1, true},
		{"should not fail for a row that another condition leaves out, before it or behind it", "select k from t where 6 / a > 1 and k = 2", 1, false},
		{"should not fail for a row that another condition fails for", "select k from t where 6 / a > 1 and 1 / (k - 1) > 0", 2, false},
		{"should fail for a result column of a row", "select 6 / a from t where k < 3", 1, true},
		{"should fail for a value of SET", "update t set a = 6 / a", 1, true},
		{"should fail for a condition of a row of a join", "select x.k from t x join t y on y.k = x.k where 6 / x.a > 1", 1, true},
		{"should fail for a condition of a row of a join in groups", "select x.k, count(*) from t x join t y on y.k = x.k where 6 / x.a > 1 group by x.k", 1, true},
		{"should not fail for a row that a join leaves out", "select x.k from t x join t y on y.k = x.k + 1 and y.k = 3 where 6 / x.a > 1", 3, false},
		{"should fail for a condition of a row that the ON leaves out after the WHERE", "select x.k from t x join t y on y.k = x.k and y.a > 9 where 6 / x.a > 1", 2, true},
		{"should fail for a condition of an ON", "select x.k from t x join t y on y.k = x.k and 6 / x.a > 1", 1, true},
		{"should give nothing for the ON of a left join", "select x.k from t x left join t y on y.k = x.k and 6 / x.a > 1", 0, false},
		{"should not fail for a condition without a column, which stands before every row", "select x.k from t x join t y on y.k = 9 where 6 / 0 > 1", 0, false},
		{"should give nothing for a select with a LIMIT", "select 6 / a from t order by k limit 1", 0, false},
		{"should fail for a column of a body that an expression beside a window function names and does not read", "select coalesce(x.k, x.b), count(*) over () from (select k, 6 / a as b from t) as x join t y on y.k = x.k", 1, true},
		{"should fail for a column of the second body of a join too", "select coalesce(y.k, x.b), count(*) over () from t y join (select k, 6 / a as b from t) as x on y.k = x.k", 1, true},
		{"should not fail for a row that the join leaves out", "select coalesce(x.k, x.b), count(*) over () from (select k, 6 / a as b from t) as x join t y on y.k = x.k + 2", 2, false},
		{"should give nothing for such a column without a window function", "select coalesce(x.k, x.b) from (select k, 6 / a as b from t) as x join t y on y.k = x.k", 0, false},
		{"should give nothing for such a column in a window alone", "select x.k, row_number() over (order by coalesce(x.k, x.b)) from (select k, 6 / a as b from t) as x join t y on y.k = x.k", 0, false},
		{"should give nothing for a column that nothing names", "select x.k, count(*) over () from (select k, 6 / a as b from t) as x join t y on y.k = x.k", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := stmttest.Raise(test.src, 0)
			is.NotError(t, err)
			texts := r.Demands(stmttest.RaisedForm{})
			is.Equal(t, test.n, len(texts))
			fails := slices.ContainsFunc(texts, func(text string) bool {
				err := c.Exec(text)
				is.True(t, err == nil || r.Raised(err.Error()) != "", fmt.Sprint(err)+" for "+text)
				return err != nil
			})
			is.Equal(t, test.fails, fails, fmt.Sprint(texts))
		})
	}
}

func TestRaisedForm_chain(t *testing.T) {
	t.Run("should write a long chain of operators and one of OR as a text that is not much longer", func(t *testing.T) {
		for _, src := range []string{
			"select k from t where k" + strings.Repeat(" + 1", 60) + " > 0",
			"select k from t where s" + strings.Repeat(" || 'a'", 60) + " > 'a'",
			"select k from t where k = 0" + strings.Repeat(" or 6 / k = 1", 60),
		} {
			r, err := stmttest.Raise(src, 1000)
			is.NotError(t, err)
			for _, f := range []stmttest.RaisedForm{{}, {Hard: []int{}}, {Hard: []int{5}}} {
				is.True(t, len(r.Text(f)) < 1<<20, src)
			}
		}
	})
}

func TestSortedWhole(t *testing.T) {
	for _, test := range []struct{ name, src, expected string }{
		{"should write a plus before each column of the ORDER BY", `select g, h from t order by g desc, t."h", h * 2`, `select g, h from t order by +g desc, +t."h", h * 2`},
		{"should write the column for its number", "select g as n, h + 1 from t order by 2, 1 asc", "select g as n, h + 1 from t order by 2, +g asc"},
		{"should write the column of an alias, and leave an alias of an expression", "select g as h, -g as g from t order by h desc, g", "select g as h, -g as g from t order by +g desc, g"},
		{"should leave the number of a column of a *", "select *, g from t order by 2, 1", "select *, g from t order by 2, 1"},
		{"should leave the ORDER BY of a body and of a subquery", "select g, (select h from t order by h limit 1) from (select g from t order by g limit 1) order by g", "select g, (select h from t order by h limit 1) from (select g from t order by g limit 1) order by +g"},
		{"should leave a compound, whose ORDER BY names its columns alone", "select g from t union select h from t order by g", "select g from t union select h from t order by g"},
		{"should leave a select without ORDER BY", "select g from t", "select g from t"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.expected, stmttest.SortedWhole(test.src))
		})
	}
}

func TestStrays(t *testing.T) {
	all := [][]string{{"1", "5", "0"}, {"2", "5", "0"}, {"3", "null", "1"}, {"4", "6", "0"}, {"4", "7", "0"}}
	for _, test := range []struct {
		name string
		rows [][]string
		want bool
	}{
		{"should take the rows before the first that fails", [][]string{{"1"}, {"2"}}, false},
		{"should take rows that tie in another order", [][]string{{"2"}, {"1"}}, false},
		{"should take the first of the rows", [][]string{{"2"}}, false},
		{"should name a row behind one that is left out", [][]string{{"2"}, {"4"}}, true},
		{"should name a row behind one that fails", [][]string{{"1"}, {"2"}, {"4"}}, true},
		{"should name a row behind one that sorts after it", [][]string{{"4"}, {"1"}}, true},
		{"should name a row that comes too often", [][]string{{"4"}, {"4"}, {"4"}}, true},
		{"should name a row that fails", [][]string{{"3"}}, true},
		{"should name a row that is not there", [][]string{{"9"}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.Strays(test.rows, all, 2) != "")
		})
	}
}

func TestRaised_Text_parameters(t *testing.T) {
	for src, want := range map[string]string{
		"select k + ?, a + ? from t":                   "select k + ?1, a + ?2 from t",
		"select k + $a, a + :b from t order by k + $a": "select k + ?1, a + ?2 from t order by k + ?1",
		"select k + ?3, a + ?1, a + ? from t":          "select k + ?3, a + ?1, a + ?4 from t",
	} {
		t.Run("should number the parameters as SQLite does: "+src, func(t *testing.T) {
			r, err := stmttest.Raise(src, 0)
			is.NotError(t, err)
			is.Equal(t, want, r.Text(stmttest.RaisedForm{Hard: []int{}, Quiet: func(string) bool { return false }}))
		})
	}
}

func TestRaised_Bodies(t *testing.T) {
	t.Run("should give each select that holds the operator, and none beside it", func(t *testing.T) {
		r, err := stmttest.Raise("select x.a, y.b from (select k, a / k as a from t) as x join (select k, b from u) as y on y.k = x.k", 0)
		is.NotError(t, err)
		is.Equal(t, 1, len(r.Operators))
		bodies := r.Bodies(0)
		is.Equal(t, 2, len(bodies))
		is.True(t, strings.Contains(bodies[1], "from t") && !strings.Contains(bodies[1], "join"), bodies[1])
	})
}

func TestRaised_Windowed(t *testing.T) {
	t.Run("should leave out the result columns that are in no window function", func(t *testing.T) {
		r, err := stmttest.Raise("select 1 / k, row_number() over (order by 2 / k, k) from t where 3 / k > 0 limit 1", 0)
		is.NotError(t, err)
		is.Equal(t, 3, len(r.Operators))
		text := r.Text(stmttest.RaisedForm{Hard: r.Windowed(), Sorted: true})
		is.Equal(t, 2, len(r.Windowed()))
		is.True(t, !strings.Contains(text, "limit"), text)
	})

	t.Run("should have those of an aggregate and of a result column that the ORDER BY names", func(t *testing.T) {
		for src, want := range map[string]int{
			"select k, max(abs(k)), count(*) over () from t group by k order by k limit 1":              1,
			"select k, abs(k) as x, count(*) over () from t order by x desc limit 1":                    1,
			"select k, abs(k), count(*) over () from t order by 2 limit 1":                              1,
			"select k, abs(k) as x, 1 / k as y, count(*) over () from t order by k, \"X\" desc limit 1": 1,
			"select k, abs(k) as x, count(*) over () from t order by k limit 1":                         0,
		} {
			r, err := stmttest.Raise(src, 0)
			is.NotError(t, err)
			is.Equal(t, want, len(r.Windowed()), src)
		}
	})
}

func TestRaised_Subqueries(t *testing.T) {
	t.Run("should give a body alone with the common table expressions before it", func(t *testing.T) {
		r, err := stmttest.Raise("with a as (select 1 as x), b as (select x from a) select s from (select sum(x) as s from b group by x) as q where s > 1", 0)
		is.NotError(t, err)
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.Close()) })
		texts := r.Subqueries(0)
		is.Equal(t, 1, len(texts))
		is.True(t, strings.HasPrefix(texts[0], "with a as ("), texts[0])
		s, _, err := c.PrepareFirst(texts[0])
		is.NotError(t, err, texts[0])
		is.NotError(t, s.Finalize())
	})
}
