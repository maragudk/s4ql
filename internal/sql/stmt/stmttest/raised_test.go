package stmttest_test

import (
	"testing"

	"maragu.dev/is"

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
		{"should raise a text that is too long", "select s || s from t", "s4ql: text or blob longer than the length limit in || (at offset 7)"},
		{"should raise a negation of the smallest integer", "select -(a - 9223372036854775807 - 2) from t", "s4ql: integer overflow in - (at offset 7)"},
		{"should raise a text that is not valid", "select cast(x'ff' as text) from t", "s4ql: text that is not valid UTF-8 or has the character NUL in cast (at offset 7)"},
		{"should raise a division in an update", "update t set a = a / k", "s4ql: division by zero in / (at offset 17)"},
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
				e := r.Raised(err.Error())
				is.True(t, e != nil, err.Error()+" for "+text)
				got = e.Error()
			}
			is.Equal(t, test.want, got, text)
		})
	}
}
