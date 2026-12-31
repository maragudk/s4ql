package stmttest_test

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

// arithmeticColumns are the columns of the table t of the tests of the rules of arithmetic: a key of
// INT, an INTEGER, a REAL, a TEXT, and a BLOB column.
var arithmeticColumns = []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "i", Type: "INTEGER", Nullable: true},
	{Name: "r", Type: "REAL", Nullable: true}, {Name: "s", Type: "TEXT", Nullable: true}, {Name: "b", Type: "BLOB", Nullable: true}}

// arithmeticColumnsOf the table of the name: t and u, of [arithmeticColumns], and none else.
func arithmeticColumnsOf(name string) (string, []stmttest.TableColumn) {
	if name == "t" || name == "u" {
		return name, arithmeticColumns
	}
	return "", nil
}

func TestArithmeticRefusals(t *testing.T) {
	tests := []struct {
		src      string
		args     []any
		readOnly bool
		want     []string
	}{
		{"select * from t where k + 0 = (select '1' from u group by i)", nil, false, []string{"s4ql: not supported: subquery 1, of an expression of type text, compared with an expression of type integer"}},
		{"select * from t where lower(s) = (select ? from u group by i)", []any{"one"}, false, nil},
		{"select * from t where lower(s) = (select null from u group by i)", nil, false, nil},
		{"select * from t where lower(s) = (select s as part from u group by s order by part limit 1)", nil, false, nil},
		{"select * from t where k + 0 = (select s from u group by s)", nil, false, []string{"s4ql: not supported: subquery 1, of an expression of type text, compared with an expression of type integer"}},
		{"select * from t where k = i + 1", nil, false, nil},
		{"select * from t where k = r + 1", nil, false, []string{"s4ql: not supported: an expression of type real compared with the column t.k of type INT"}},
		{"select * from t where s = k + 1", nil, false, []string{"s4ql: not supported: an expression of type integer compared with the column t.s of type TEXT"}},
		{"select * from t where k = s + 1", nil, false, []string{"s4ql: not supported: column of type TEXT in arithmetic (at offset 26)"}},
		{"select * from t where k = ? + 1", []any{"a"}, false, []string{"s4ql: not supported: argument 1 in arithmetic, which is text (at offset 26)"}},
		{"select * from t where k = ? + 1", []any{nil}, false, nil},
		{"select * from t where k = i", nil, false, nil},
		{"select * from t where k = r", nil, false, []string{"s4ql: not supported: the column t.r of type REAL compared with the column t.k of type INT"}},
		{"select * from t where k * 2 < r * 3", nil, false, []string{"s4ql: not supported: an expression of type real compared with an expression of type integer"}},
		{"update t set i = k + 1", nil, false, nil},
		{"update t set r = k + 1", nil, false, []string{"s4ql: not supported: an expression of type integer for the column t.r of type REAL"}},
		{"update t set r = k + 1", nil, true, nil},
		{"update t set r = i", nil, false, []string{"s4ql: not supported: the column t.i of type INTEGER for the column t.r of type REAL"}},
		{"update t set i = null, k = k + 1", nil, false, nil},
		{"select * from t where k = (select k from u where k + 1 = 'a')", nil, false, []string{"s4ql: not supported: a string literal compared with an expression of type integer"}},
		{"select * from t where k = (select k from u where k + 1 = 2 order by k limit ?)", []any{-1.5}, false, []string{"s4ql: not supported: argument 1, which is a real, for LIMIT, which takes an integer from 0"}},
		{"select * from t where k + 0 = 1 order by k desc limit ?", []any{"x"}, false, []string{"s4ql: not supported: argument 1, which is text, for LIMIT, which takes an integer from 0"}},
		// A LIMIT whose ORDER BY can tie, beside the refusal of its argument, which the engine gives first.
		{"select * from t where k + 0 = 1 limit ?", []any{"x"}, false, []string{"s4ql: not supported: argument 1, which is text, for LIMIT, which takes an integer from 0",
			"s4ql: not supported: LIMIT without ORDER BY (at offset 38)"}},
		{"select * from t where k = (select k from u where k + 1 = 2 order by r limit 1)", nil, false, []string{"s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset 76)"}},
		{"select * from t where k = (select k from u where x + 1 = 2)", nil, false, nil},
		{"select * from t where k = -s", nil, false, []string{"s4ql: not supported: column of type TEXT in arithmetic (at offset 27)"}},
		{"select * from t where r = s + 1", nil, false, []string{"s4ql: not supported: column of type TEXT in arithmetic (at offset 26)"}},
		{"select * from t where -b < 1", nil, false, []string{"s4ql: not supported: column of type BLOB in arithmetic (at offset 23)"}},
		{"select * from t where k + ? = (select r from u)", []any{"a"}, false, []string{"s4ql: not supported: argument 1 in arithmetic, which is text (at offset 26)"}},
		{"select * from t where strftime(i) = 'a'", nil, false, []string{"s4ql: not supported: column of type INTEGER in a call of strftime (at offset 31)"}},
		{"select * from t where strftime(?) = s", []any{int64(1)}, false, []string{"s4ql: not supported: argument 1 in a call of strftime, which is an integer (at offset 31)"}},
		{"update t set r = -s", nil, false, []string{"s4ql: not supported: column of type TEXT in arithmetic (at offset 18)"}},
		{"update t set k = ? * 2", []any{[]byte{1}}, false, []string{"s4ql: not supported: argument 1 in arithmetic, which is a blob (at offset 17)"}},
		{"select * from t where k + 1 = 5.5", nil, false, []string{"s4ql: not supported: a real literal compared with an expression of type integer"}},
		{"select * from t where 'a' = r * 2", nil, false, []string{"s4ql: not supported: a string literal compared with an expression of type real"}},
		{"select * from t where k + ? = ?", []any{nil, int64(1)}, false, nil},
		{"select * from t where k + ? = ?", []any{nil, "a"}, false, []string{"s4ql: not supported: argument 2, which is text, compared with an expression of type null"}},
		{"select * from t where k * 1 = (select r from u)", nil, false, []string{"s4ql: not supported: subquery 1, of the column u.r of type REAL, compared with an expression of type integer"}},
		{"select * from t where k * 1 = (select s from u)", nil, false, []string{"s4ql: not supported: subquery 1, of the column u.s of type TEXT, compared with an expression of type integer"}},
		{"select * from t where s = ? + 1", []any{nil}, false, []string{"s4ql: not supported: an expression of type null compared with the column t.s of type TEXT"}},
		{"update t set b = ? + 1", []any{nil}, false, []string{"s4ql: not supported: an expression of type null for the column t.b of type BLOB"}},
		{"update t set r = ? + 1", []any{nil}, false, nil},
		// Text is of the class text, also with an argument that is NULL, and refuses a number, and a
		// blob but in hex, inside it.
		{"update t set s = lower(s)", nil, false, nil},
		{"update t set s = lower(s)", nil, true, nil},
		{"update t set k = 'a' || hex(b)", nil, false, []string{"s4ql: not supported: an expression of type text for the column t.k of type INT"}},
		{"update t set b = hex(b)", nil, false, []string{"s4ql: not supported: an expression of type text for the column t.b of type BLOB"}},
		{"update t set s = ? || s", []any{nil}, false, nil},
		{"update t set i = lower(?)", []any{nil}, false, []string{"s4ql: not supported: an expression of type text for the column t.i of type INTEGER"}},
		{"select * from t where k = hex(?)", []any{"a"}, false, []string{"s4ql: not supported: an expression of type text compared with the column t.k of type INT"}},
		{"select * from t where k = lower(?)", []any{nil}, false, []string{"s4ql: not supported: an expression of type text compared with the column t.k of type INT"}},
		{"select * from t where s || 'a' < r * 2", nil, false, []string{"s4ql: not supported: an expression of type real compared with an expression of type text"}},
		{"select * from t where lower(s) = ? + 1", []any{nil}, false, []string{"s4ql: not supported: an expression of type null compared with an expression of type text"}},
		{"select * from t where lower(s) = 1", nil, false, []string{"s4ql: not supported: an integer literal compared with an expression of type text"}},
		{"select * from t where lower(s) = ?", []any{nil}, false, nil},
		{"select * from t where lower(s) = s", nil, false, nil},
		{"select * from t where lower(s) = (select k from u)", nil, false, []string{"s4ql: not supported: subquery 1, of the column u.k of type INT, compared with an expression of type text"}},
		{"select * from t where k = (select k from u where lower(s) = 1)", nil, false, []string{"s4ql: not supported: an integer literal compared with an expression of type text"}},
		{"select * from t where lower(i) = 'a'", nil, false, []string{"s4ql: not supported: column of type INTEGER in a call of lower (at offset 28)"}},
		{"select * from t where hex(b) || lower(b) = s", nil, false, []string{"s4ql: not supported: column of type BLOB in a call of lower (at offset 38)"}},
		{"select * from t where hex(b) = ?", []any{nil}, false, nil},
		{"select * from t where hex(?) = s", []any{[]byte{1}}, false, nil},
		{"select * from t where hex(?) = s", []any{int64(1)}, false, []string{"s4ql: not supported: argument 1 in a call of hex, which is an integer (at offset 26)"}},
		{"select * from t where s || ? = s", []any{[]byte{1}}, false, []string{"s4ql: not supported: argument 1 in a concatenation, which is a blob (at offset 27)"}},
		{"select * from t where r || ? = s", []any{1.5}, false, []string{"s4ql: not supported: column of type REAL in a concatenation (at offset 22)", "s4ql: not supported: argument 1 in a concatenation, which is a real (at offset 27)"}},
		// A column beside an expression is the column of the condition, on either side.
		{"select * from t where k + 1 = s", nil, false, []string{"s4ql: not supported: an expression of type integer compared with the column t.s of type TEXT"}},
		{"select * from t where k + 1 = i", nil, false, nil},
		// Missing RHS columns in SET are skipped without panicking.
		{"update t set i = missing", nil, false, nil},
		{"update t set i = missing + 1", nil, false, nil},
		{"update t set s = lower(missing)", nil, false, nil},
		{"update t set i = missing, r = k + 1", nil, false, []string{"s4ql: not supported: an expression of type integer for the column t.r of type REAL"}},
		// EXISTS and missing subquery tables do not panic or report false correlated subqueries.
		{"select * from t where exists (select * from u) and k = r + 1", nil, false, []string{"s4ql: not supported: an expression of type real compared with the column t.k of type INT"}},
		{"select * from t where exists (select * from missing) and k = r + 1", nil, false, []string{"s4ql: not supported: an expression of type real compared with the column t.k of type INT"}},
		{"select * from t where k = (select k from missing) and k = r + 1", nil, false, []string{"s4ql: not supported: an expression of type real compared with the column t.k of type INT"}},
		// randomblob is a blob, and refuses a length that is not an integer, also from arithmetic.
		{"update t set b = randomblob(k)", nil, false, nil},
		{"update t set b = randomblob(i * 2 + ?)", []any{nil}, false, nil},
		{"update t set s = randomblob(4)", nil, false, []string{"s4ql: not supported: an expression of type blob for the column t.s of type TEXT"}},
		{"update t set s = hex(randomblob(4))", nil, false, nil},
		{"select * from t where b = randomblob(r)", nil, false, []string{"s4ql: not supported: column of type REAL as the length of randomblob (at offset 37)"}},
		{"select * from t where b = randomblob(s)", nil, false, []string{"s4ql: not supported: column of type TEXT as the length of randomblob (at offset 37)"}},
		{"select * from t where b = randomblob(?)", []any{1.5}, false, []string{"s4ql: not supported: argument 1 as the length of randomblob, which is a real (at offset 37)"}},
		{"select * from t where b = randomblob(?)", []any{"16"}, false, []string{"s4ql: not supported: argument 1 as the length of randomblob, which is text (at offset 37)"}},
		{"select * from t where b = randomblob(?)", []any{nil}, false, nil},
		{"select * from t where b = randomblob(k + r)", nil, false, []string{"s4ql: not supported: real as the length of randomblob (at offset 37)"}},
		{"select * from t where k = randomblob(4)", nil, false, []string{"s4ql: not supported: an expression of type blob compared with the column t.k of type INT"}},
		{"update t set b = randomblob(missing)", nil, false, nil},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("should give %q for %q with %v", test.want, test.src, test.args), func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.True(t, stmttest.HasExpression(s))
			got := stmttest.ArithmeticRefusals("t", arithmeticColumns, s, test.args, test.readOnly, arithmeticColumnsOf, nil)
			is.Equal(t, fmt.Sprintf("%q", test.want), fmt.Sprintf("%q", got))
			for _, refusal := range got {
				is.True(t, stmttest.ArithmeticRefusal(refusal), refusal)
			}
		})
	}

	// A condition between values has no column to look up.
	t.Run("should give the refusals of a condition that tests a value without a column, and not panic", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
			want []string
		}{
			{"select * from t where 1 + 1 = 2 * 2", nil, nil},
			{"select * from t where 1 + 1 = 2.5", nil, []string{"s4ql: not supported: a real literal compared with an expression of type integer"}},
			{"select * from t where ? = 1 + 1", []any{"a"}, []string{"s4ql: not supported: an expression of type integer compared with argument 1, which is text"}},
			{"select * from t where ? = 1 and k = i + 1", []any{1.5}, []string{"s4ql: not supported: an integer literal compared with argument 1, which is a real"}},
			{"select * from t where ? is null and k = i + 1", []any{1.5}, nil},
			{"select * from t where null = 'a' and k = i + 1", nil, nil},
			{"select * from t where null in (k, s) and k = i + 1", nil, nil},
			{"select * from t where ? in (k, s) and k = i + 1", []any{nil}, nil},
			{"select * from t where 2 in (k, 1 + 1, 's', r)", nil, []string{"s4ql: not supported: a string literal compared with an integer literal", "s4ql: not supported: the column t.r of type REAL compared with an integer literal"}},
			{"select * from t where (select count(*) from u) = 1.5 and k = i + 1", nil, []string{"s4ql: not supported: a real literal compared with subquery 1, of an expression of type integer"}},
			{"select * from t where (select s from u) = (select i from u) and k = i + 1", nil, []string{"s4ql: not supported: subquery 2, of the column u.i of type INTEGER, compared with subquery 1, of the column u.s of type TEXT"}},
			{"update t set i = k + 1 where 1 = 'a'", nil, []string{"s4ql: not supported: a string literal compared with an integer literal"}},
			{"select * from t where k = (select k from u where k + 1 = 2 and 1 = 'a')", nil, []string{"s4ql: not supported: a string literal compared with an integer literal"}},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, fmt.Sprintf("%q", c.want), fmt.Sprintf("%q", stmttest.ArithmeticRefusals("t", arithmeticColumns, s, c.args, false, arithmeticColumnsOf, nil)), c.src)
		}
	})

	t.Run("should return nil without panicking when the argument count does not match the parameters", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select * from t where k = ? + 1", nil},
			{"select * from t where k = ? + 1", []any{int64(1), int64(2)}},
			{"select * from t where s = lower(?)", nil},
			{"select * from t where k + 1 = ?", nil},
			{"select * from t where k + 0 = 1 order by k limit ?", nil},
			{"select * from t where b = randomblob(?)", nil},
			{"update t set i = ? + 1", nil},
			{"update t set r = k + 1", []any{int64(1)}},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			got := stmttest.ArithmeticRefusals("t", arithmeticColumns, s, c.args, false, arithmeticColumnsOf, nil)
			is.True(t, got == nil, c.src)
		}
	})
}

func TestLimitRefusal(t *testing.T) {
	tests := []struct {
		name      string
		parameter int
		args      []any
		want      string
	}{
		{name: "should return empty for parameter 0", parameter: 0, args: nil, want: ""},
		{name: "should return empty without panicking for negative parameter", parameter: -1, args: []any{"x"}, want: ""},
		{name: "should return empty without panicking when parameter exceeds args length", parameter: 2, args: []any{int64(1)}, want: ""},
		{name: "should return empty without panicking for nil args", parameter: 1, args: nil, want: ""},
		{name: "should allow non-negative integer", parameter: 1, args: []any{int64(0)}, want: ""},
		{name: "should refuse negative integer", parameter: 1, args: []any{int64(-1)}, want: "s4ql: not supported: argument 1, which is a negative integer, for LIMIT, which takes an integer from 0"},
		{name: "should refuse NULL", parameter: 1, args: []any{nil}, want: "s4ql: not supported: argument 1, which is NULL, for LIMIT, which takes an integer from 0"},
		{name: "should refuse real", parameter: 1, args: []any{1.5}, want: "s4ql: not supported: argument 1, which is a real, for LIMIT, which takes an integer from 0"},
		{name: "should refuse text", parameter: 1, args: []any{"1"}, want: "s4ql: not supported: argument 1, which is text, for LIMIT, which takes an integer from 0"},
		{name: "should refuse blob", parameter: 1, args: []any{[]byte{1}}, want: "s4ql: not supported: argument 1, which is a blob, for LIMIT, which takes an integer from 0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.LimitRefusal(test.parameter, test.args))
		})
	}
}

func TestCorrelatedRefusals(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{name: "should skip OpExists on missing table", src: "select * from t where exists (select k from missing)", want: ""},
		{name: "should skip scalar subquery on missing table", src: "select * from t where k = (select k from missing)", want: ""},
		{name: "should ignore an inner alias in an aggregate order expression", src: "select k from t where k = (select max(k) as n from u group by i order by sum(N), i limit 1)", want: ""},
		{name: "should not report a column of the statement", src: "select * from t where k = (select k from u where x = 1)", want: ""},
		{name: "should report an alias of the statement", src: "select x as z from t where k = (select k from u where z = 1)", want: "s4ql: not supported: alias of the select list in a subquery (at offset 54)"},
		{name: "should report a column of the statement in ORDER BY", src: "select * from t where k = (select k from u order by x limit 1)", want: "s4ql: not supported: column outside a subquery in its ORDER BY (at offset 52)"},
		{name: "should report a column outside GROUP BY in a subquery of the list, also in an aggregate", src: "select i, (select count(*) from u where i = max(t.k)) from t group by i", want: "s4ql: not supported: column outside GROUP BY in a correlated subquery (at offset 48)"},
		{name: "should report a column outside GROUP BY in a subquery of HAVING", src: "select i from t group by i having i in (select k from u where i = t.k)", want: "s4ql: not supported: column outside GROUP BY in a correlated subquery (at offset 66)"},
		{name: "should report a column beside an aggregate", src: "select max(k), (select count(*) from u where i = t.k) from t", want: "s4ql: not supported: column beside an aggregate in a correlated subquery (at offset 49)"},
		{name: "should not report a column of an expression of GROUP BY", src: "select k + 1, (select count(*) from u where i = t.k) from t group by k + 1", want: ""},
		{name: "should not report a column in a subquery of WHERE", src: "select i from t where exists (select k from u where i = t.k) group by i", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			sel := s.(*stmt.Select)
			_, columns := arithmeticColumnsOf(sel.Table.Value)
			is.Equal(t, test.want, strings.Join(stmttest.CorrelatedRefusals(sel, columns, arithmeticColumnsOf), "\n"), test.src)
		})
	}
}

func TestQuirk(t *testing.T) {
	t.Run("should return 0 without panicking for non-arithmetic expressions", func(t *testing.T) {
		for _, src := range []string{
			"select k is null from t",
			"select k is not null from t",
			"select k = 1 from t",
			"select s || 'a' from t",
			"select lower(s) from t",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			e := s.(*stmt.Select).Results[0].Value.Expression
			for _, kind := range stmttest.EvaluationKinds {
				got, args := stmttest.Quirk(e, kind, nil)
				is.Equal(t, "0", got, src)
				is.True(t, args == nil, src)
			}
		}
	})

	t.Run("should return SQLite quirk predicates for arithmetic operators", func(t *testing.T) {
		s, err := stmt.Check("select -k, k + 1, k / 2 from t")
		is.NotError(t, err)
		res := s.(*stmt.Select).Results

		q, args := stmttest.Quirk(res[0].Value.Expression, expr.ErrOverflow, nil)
		is.Equal(t, `typeof("k") = 'integer' and typeof(-("k")) = 'real'`, q)
		is.Equal(t, 0, len(args))

		q, args = stmttest.Quirk(res[0].Value.Expression, expr.ErrDivisionByZero, nil)
		is.Equal(t, "0", q)
		is.True(t, args == nil)

		q, args = stmttest.Quirk(res[1].Value.Expression, expr.ErrOverflow, nil)
		is.Equal(t, `typeof("k") = 'integer' and typeof(?) = 'integer' and typeof(("k" + ?)) = 'real'`, q)
		is.EqualSlice(t, []any{int64(1), int64(1)}, args)

		q, args = stmttest.Quirk(res[2].Value.Expression, expr.ErrDivisionByZero, nil)
		is.Equal(t, `"k" is not null and ? is not null and ("k" / ?) is null`, q)
		is.EqualSlice(t, []any{int64(2), int64(2)}, args)

		q, args = stmttest.Quirk(res[2].Value.Expression, expr.ErrNotFinite, nil)
		is.Equal(t, `("k" / ?) in (9e999, -9e999)`, q)
		is.EqualSlice(t, []any{int64(2)}, args)

		for _, e := range res {
			q, args = stmttest.Quirk(e.Value.Expression, expr.ErrRandomLength, nil)
			is.Equal(t, "0", q)
			is.True(t, args == nil)
		}
	})

	t.Run("should return SQLite's one byte for a length of randomblob that is NULL or below 1, and none for another kind", func(t *testing.T) {
		s, err := stmt.Check("select randomblob(k - ?) from t")
		is.NotError(t, err)
		e := s.(*stmt.Select).Results[0].Value.Expression

		q, args := stmttest.Quirk(e, expr.ErrRandomLength, []any{int64(3)})
		is.Equal(t, `((("k" - ?)) is null or (("k" - ?)) < 1)`, q)
		is.EqualSlice(t, []any{int64(3), int64(3)}, args)

		for _, kind := range []error{expr.ErrOverflow, expr.ErrDivisionByZero, expr.ErrNotFinite} {
			q, args = stmttest.Quirk(e, kind, []any{int64(3)})
			is.Equal(t, "0", q)
			is.True(t, args == nil)
		}
	})
}

func TestJustify(t *testing.T) {
	t.Run("should ask SQLite for the quirk of the operator that failed, for a row that the conditions before it hold for", func(t *testing.T) {
		s, err := stmt.Check("select * from t where i > 0 and k / (i - 1) = 2 and r < 1")
		is.NotError(t, err)
		var asked []string
		rows := func(src string, args []any) bool {
			asked = append(asked, fmt.Sprintf("%v %#v", src, args))
			return true
		}
		is.Equal(t, "", stmttest.Justify(s, nil, expr.ErrDivisionByZero, stmt.ExprDivide, 32, nil, rows))
		is.Equal(t, 1, len(asked))
		is.Equal(t, `select 1 from "t" where "i" > ? and "k" is not null and ("i" - ?) is not null and ("k" / ("i" - ?)) is null limit 1 []interface {}{0, 1, 1}`, asked[0])
	})

	t.Run("should refuse an error that no row justifies, and one at no operator of the statement", func(t *testing.T) {
		s, err := stmt.Check("update t set i = i + 1 where k = 1")
		is.NotError(t, err)
		none := func(string, []any) bool { return false }
		is.Equal(t, "SQLite's result of its operator justifies it for no row that the rule may evaluate", stmttest.Justify(s, nil, expr.ErrOverflow, stmt.ExprAdd, 17, nil, none))
		is.Equal(t, "is at no operator of the statement", stmttest.Justify(s, nil, expr.ErrOverflow, stmt.ExprAdd, 3, nil, none))
		is.Equal(t, "is at no operator of the statement", stmttest.Justify(s, nil, expr.ErrOverflow, stmt.ExprMultiply, 17, nil, none))
	})

	t.Run("should take a negation for a - of the message, and need no row for an expression without a column", func(t *testing.T) {
		s, err := stmt.Check("select * from t where k = -?")
		is.NotError(t, err)
		var asked []string
		rows := func(src string, args []any) bool {
			asked = append(asked, src)
			return true
		}
		e, ok := stmttest.EvaluationOf("s4ql: integer overflow in - (at offset 26)")
		is.True(t, ok)
		is.Equal(t, "", stmttest.Justify(s, []any{int64(-9223372036854775808)}, e.Kind, e.Op, e.Span.Start, nil, rows))
		is.Equal(t, "select 1 where typeof(?) = 'integer' and typeof(-(?)) = 'real'", asked[0])
	})
}

func TestJustifyWithin(t *testing.T) {
	t.Run("should ask for a row of the access too, for a site of the WHERE of the statement", func(t *testing.T) {
		s, err := stmt.Check("delete from t where k / (i - 1) = 2 and k > ?")
		is.NotError(t, err)
		var asked []string
		rows := func(src string, args []any) bool {
			asked = append(asked, fmt.Sprintf("%v %#v", src, args))
			return true
		}
		access := []stmt.Condition{{Column: stmt.Name{Value: "k"}, Operator: stmt.OpGreater, Value: stmt.Term{Value: stmt.Integer(3)}}}
		is.Equal(t, "", stmttest.JustifyWithin(s, []any{int64(3)}, expr.ErrDivisionByZero, stmt.ExprDivide, 20, nil, access, rows))
		is.Equal(t, 1, len(asked))
		is.Equal(t, `select 1 from "t" where "k" > ? and "k" is not null and ("i" - ?) is not null and ("k" / ("i" - ?)) is null limit 1 []interface {}{3, 1, 1}`, asked[0])
	})

	t.Run("should not ask for a row of the access for SET, which the whole WHERE guards, nor for a subquery", func(t *testing.T) {
		s, err := stmt.Check("update t set i = i + 1 where k = (select x from u where x * 2 = 4)")
		is.NotError(t, err)
		var asked []string
		rows := func(src string, args []any) bool {
			asked = append(asked, src)
			return false
		}
		access := []stmt.Condition{{Column: stmt.Name{Value: "k"}, Operator: stmt.OpGreater, Value: stmt.Term{Value: stmt.Integer(3)}}}
		is.Equal(t, "SQLite's result of its operator justifies it for no row that the rule may evaluate", stmttest.JustifyWithin(s, nil, expr.ErrOverflow, stmt.ExprAdd, 17, nil, access, rows))
		is.Equal(t, "SQLite's result of its operator justifies it for no row that the rule may evaluate", stmttest.JustifyWithin(s, nil, expr.ErrOverflow, stmt.ExprMultiply, 56, nil, access, rows))
		is.Equal(t, 2, len(asked))
		for _, src := range asked {
			is.True(t, !strings.Contains(src, `"k" > `), src)
		}
	})
}

// walkTable of the tests of [stmttest.FirstFailure]: the table u, with an INT key, two INT columns
// that take NULL, a and b, with an index on a in descending order, and one that does not, c.
var walkTable = stmttest.WriteAccess{
	Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT", Nullable: true},
		{Name: "b", Type: "INT", Nullable: true}, {Name: "c", Type: "INT"}},
	Indexes: []stmttest.TableIndex{{Name: "u_a", Columns: []stmttest.IndexKeyColumn{{Position: 1, Descending: true}}}},
}

// textTable of the tests of [stmttest.FirstFailure]: the table v, with an INT key, an INT column i,
// and a TEXT column s, both of which take NULL, read in full.
var textTable = stmttest.WriteAccess{
	Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "i", Type: "INT", Nullable: true},
		{Name: "s", Type: "TEXT", Nullable: true}},
	Access: stmttest.Access{Full: true},
}

// realTable of the tests of [stmttest.FirstFailure]: the table w, with an INT key and two REAL columns, the first of
// which does not take NULL, read in full.
var realTable = stmttest.WriteAccess{
	Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "r", Type: "REAL"}, {Name: "s", Type: "REAL", Nullable: true}},
	Access:  stmttest.Access{Full: true},
}

// walkQuery of SQLite on a database of the tables of [walkTable], [textTable], and [realTable] with the rows, for
// [stmttest.FirstFailure]: each row of a select as its values joined by a comma, also those before an
// error. A row in
// parentheses is of u, and any other is a statement of its own.
func walkQuery(t *testing.T, rows ...string) func(src string, args []any) ([]string, error) {
	t.Helper()
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	// The bytes of randomblob are a function of its length, so that two readings of one text of
	// randomblob give the same value.
	is.NotError(t, c.AddTestRandomblob())
	is.NotError(t, c.Exec("create table u (k int primary key, a int, b int, c int not null) strict, without rowid"))
	is.NotError(t, c.Exec("create index u_a on u (a desc)"))
	is.NotError(t, c.Exec("create table v (k int primary key, i int, s text) strict, without rowid"))
	is.NotError(t, c.Exec("create table w (k int primary key, r real not null, s real) strict, without rowid"))
	for _, r := range rows {
		if !strings.HasPrefix(r, "(") {
			is.NotError(t, c.Exec(r))
			continue
		}
		is.NotError(t, c.Exec("insert into u values "+r))
	}
	return func(src string, args []any) ([]string, error) {
		s, err := c.Prepare(src)
		if err != nil {
			return nil, err
		}
		defer func() { _ = s.Finalize() }()
		for i, a := range args {
			switch a := a.(type) {
			case int64:
				err = s.BindInt64(i+1, a)
			case float64:
				err = s.BindDouble(i+1, a)
			case string:
				err = s.BindText(i+1, a)
			case []byte:
				err = s.BindBlob(i+1, a)
			case nil:
				err = s.BindNull(i + 1)
			default:
				t.Fatalf("an argument of type %T", a)
			}
			if err != nil {
				return nil, err
			}
		}
		var got []string
		for {
			ok, err := s.Step()
			if err != nil {
				return got, err
			}
			if !ok {
				return got, nil
			}
			var values []string
			for i := range s.ColumnCount() {
				switch s.ColumnType(i) {
				case sqlite.TypeNull:
					values = append(values, "null")
				case sqlite.TypeInteger:
					values = append(values, fmt.Sprint(s.ColumnInt64(i)))
				case sqlite.TypeText:
					values = append(values, s.ColumnText(i))
				case sqlite.TypeFloat:
					values = append(values, fmt.Sprint(s.ColumnDouble(i)))
				default:
					values = append(values, fmt.Sprintf("x'%x'", s.ColumnBlob(i)))
				}
			}
			got = append(got, strings.Join(values, ","))
		}
	}
}

func TestFirstFailure(t *testing.T) {
	full := walkTable
	full.Access = stmttest.Access{Full: true}
	twoPass := full
	twoPass.TwoPass = true
	positiveA := walkTable
	positiveA.Access = stmttest.Access{Index: "u_a", Lower: int64(0), LowerOpen: true}
	positiveA.Range = []stmt.Condition{{Column: stmt.Name{Value: "a"}, Operator: stmt.OpGreater, Value: stmt.Term{Value: stmt.Integer(0)}}}
	key3 := walkTable
	key3.Access = stmttest.Access{Get: true, Pins: []any{int64(3)}}
	key3.Range = []stmt.Condition{{Column: stmt.Name{Value: "k"}, Operator: stmt.OpEqual, Value: stmt.Term{Value: stmt.Integer(3)}}}

	// at is the failure of the kind at the operator op whose node starts where the text of src first
	// has node, as of the row of the key, in the WHERE if inWhere, after changed changed rows.
	at := func(src, node string, kind error, op stmt.ExpressionKind, key string, inWhere bool, changed int) stmttest.Failure {
		return stmttest.Failure{Kind: kind, Op: op, Offset: strings.Index(src, node), Row: key, InWhere: inWhere, Changed: changed}
	}
	tests := []struct {
		name   string
		src    string
		args   []any
		access *stmttest.WriteAccess
		rows   []string
		// limit is the length limit, or 0 for none.
		limit int
		// want of the failure, with the text of its operator and its occurrence, or nil for none.
		want func(src string) *stmttest.Failure
		// longRecord is what the walk must report of a record that may be too long.
		longRecord bool
	}{
		{
			name:   "should read the rows of a delete forward in the order of the key and give the first that fails",
			src:    "delete from u where 10 / b > 0",
			access: &full,
			rows:   []string{"(1, 1, 5, 0)", "(2, 1, 0, 0)", "(3, 1, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "10 / b", expr.ErrDivisionByZero, stmt.ExprDivide, "2", true, 0)
				return &f
			},
		},
		{
			name:   "should stop the conditions of a row at the first that is not true, in the order of the text",
			src:    "delete from u where b > 0 and 10 / (b - 1) > 0 and 10 / (b - b) > 0",
			access: &full,
			rows:   []string{"(1, 1, 0, 0)", "(2, 1, 1, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "10 / (b - 1)", expr.ErrDivisionByZero, stmt.ExprDivide, "2", true, 0)
				return &f
			},
		},
		{
			name:   "should compute the left operand before the right one, and the operands before their operator",
			src:    "delete from u where (a + 1) + (10 / b) > 0",
			access: &key3,
			rows:   []string{"(1, 0, 0, 0)", "(3, 9223372036854775807, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "a + 1", expr.ErrOverflow, stmt.ExprAdd, "3", true, 0)
				return &f
			},
		},
		{
			name:   "should read only the rows of the access, in the order of its index, and change them in one pass",
			src:    "update u set b = 10 / b where a > 0",
			access: &positiveA,
			rows:   []string{"(1, 10, 0, 0)", "(2, 20, 0, 0)", "(3, 0, 0, 0)", "(4, null, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "10 / b", expr.ErrDivisionByZero, stmt.ExprDivide, "2", false, 0)
				return &f
			},
		},
		{
			name:   "should change the rows of an update that sets a column of its index in the order of the primary key",
			src:    "update u set a = 10 / b where a > 0",
			access: &positiveA,
			rows:   []string{"(1, 10, 0, 0)", "(2, 20, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "10 / b", expr.ErrDivisionByZero, stmt.ExprDivide, "1", false, 0)
				return &f
			},
		},
		{
			name:   "should give the change of a row in one pass before the WHERE of a later row",
			src:    "update u set b = 10 / b where 100 / a > 0",
			access: &full,
			rows:   []string{"(1, 10, 1, 0)", "(2, 10, 0, 0)", "(3, 0, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "10 / b", expr.ErrDivisionByZero, stmt.ExprDivide, "2", false, 1)
				return &f
			},
		},
		{
			name:   "should evaluate the WHERE of every row first for an update with RETURNING",
			src:    "update u set b = 10 / b where 100 / a > 0 returning *",
			access: &full,
			rows:   []string{"(1, 10, 1, 0)", "(2, 10, 0, 0)", "(3, 0, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "100 / a", expr.ErrDivisionByZero, stmt.ExprDivide, "3", true, 0)
				return &f
			},
		},
		{
			name:   "should evaluate the WHERE of every row first for an update read in two passes",
			src:    "update u set b = 10 / b where 100 / a > 0",
			access: &twoPass,
			rows:   []string{"(1, 10, 1, 0)", "(2, 10, 0, 0)", "(3, 0, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "100 / a", expr.ErrDivisionByZero, stmt.ExprDivide, "3", true, 0)
				return &f
			},
		},
		{
			name:   "should compute the values of SET in the order of the text",
			src:    "update u set b = a + 1, c = 10 / b",
			access: &full,
			rows:   []string{"(1, 9223372036854775807, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "a + 1", expr.ErrOverflow, stmt.ExprAdd, "1", false, 0)
				return &f
			},
		},
		{
			name:   "should check NOT NULL of a column that a value with a column sets, after the values of SET",
			src:    "update u set c = a + 1, b = 10 / b",
			access: &full,
			rows:   []string{"(1, 1, 1, 0)", "(2, null, 1, 0)"},
			want: func(string) *stmttest.Failure {
				return &stmttest.Failure{NotNull: "c", Row: "2", Changed: 1}
			},
		},
		{
			name:   "should check a REAL column for a negative zero on each row, after NOT NULL and in the order of the table",
			src:    "update w set s = s * -1, r = r * s",
			access: &realTable,
			rows:   []string{"insert into w values (1, 1.0, 1.0)", "insert into w values (2, 0.0, 0.0)", "insert into w values (3, 0.0, -1.0)"},
			want: func(string) *stmttest.Failure {
				return &stmttest.Failure{NegativeZero: "s", Row: "2", Changed: 1}
			},
		},
		{
			name:   "should give NOT NULL before the negative zero of an earlier column of the text",
			src:    "update w set s = r * -1, r = r + s",
			access: &realTable,
			rows:   []string{"insert into w values (1, 0.0, null)"},
			want: func(string) *stmttest.Failure {
				return &stmttest.Failure{NotNull: "r", Row: "1"}
			},
		},
		{
			name:   "should fail an argument that is a negative zero on the first row that the WHERE holds for, and a positive zero on none",
			src:    "update w set r = ?, s = 0.0 where k > 1",
			args:   []any{math.Copysign(0, -1)},
			access: &realTable,
			rows:   []string{"insert into w values (1, 1.0, 1.0)", "insert into w values (2, 1.0, 1.0)"},
			want: func(string) *stmttest.Failure {
				return &stmttest.Failure{NegativeZero: "r", Row: "2"}
			},
		},
		{
			name:   "should fail NULL for a column that does not take it on the first row that the WHERE holds for, where no value has a column",
			src:    "update u set c = null where 100 / a > 0",
			access: &full,
			rows:   []string{"(1, 0, 0, 0)", "(2, 1, 0, 0)"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "100 / a", expr.ErrDivisionByZero, stmt.ExprDivide, "1", true, 0)
				return &f
			},
		},
		{
			name:   "should compute the WHERE of every row before NULL fails for a column that does not take it, where an element of IN calls randomblob",
			src:    "update v set k = null where s in (hex(randomblob(1)), s) and i + 1 > 0",
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, 'a')", "insert into v values (2, 9223372036854775807, 'b')"},
			want: func(src string) *stmttest.Failure {
				f := at(src, "i + 1", expr.ErrOverflow, stmt.ExprAdd, "2", true, 0)
				return &f
			},
		},
		{
			name:   "should compute an expression without a column before any row, those of SET first",
			src:    "update u set b = 1 + ? where a = 2 * ?",
			args:   []any{int64(9223372036854775807), int64(9223372036854775807)},
			access: nil,
			want: func(src string) *stmttest.Failure {
				f := at(src, "1 + ?", expr.ErrOverflow, stmt.ExprAdd, "", false, 0)
				f.Constant = true
				return &f
			},
		},
		{
			name:   "should give no failure where no operator shows a quirk on a row that it reads",
			src:    "update u set b = 10 / b where a > 0",
			access: &positiveA,
			rows:   []string{"(1, 10, 1, 0)", "(2, 0, 0, 0)"},
			want:   func(string) *stmttest.Failure { return nil },
		},
		{
			name:   "should judge a text with a column that is too long in its place, after an evaluation error of an earlier row",
			src:    "update v set s = s || s where i + 1 > 0",
			access: &textTable,
			rows:   []string{"insert into v values (1, 9223372036854775807, 'x')", "insert into v values (2, 0, '" + strings.Repeat("y", 600) + "')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "i + 1", expr.ErrOverflow, stmt.ExprAdd, "1", true, 0)
				return &f
			},
		},
		{
			name:   "should fail a concatenation with a column whose result is longer than the limit in bytes, not in characters",
			src:    "update v set s = s || s where i + 1 > 0",
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, '" + strings.Repeat("é", 300) + "')", "insert into v values (2, 9223372036854775807, 'x')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "s || s", expr.ErrTooLong, stmt.ExprConcat, "1", false, 0)
				return &f
			},
		},
		{
			name:   "should fail hex of a text whose digits and one byte are longer than the limit, and not one byte shorter",
			src:    "delete from v where hex(s) = 'a'",
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, '" + strings.Repeat("y", 499) + "')", "insert into v values (2, 0, '" + strings.Repeat("y", 500) + "')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "hex(s)", expr.ErrTooLong, stmt.ExprCall, "2", true, 0)
				f.Function = stmt.FuncHex
				return &f
			},
		},
		{
			name:   "should fail lower of a text that is as long as the limit, in its WHERE, and not of one a byte shorter",
			src:    "delete from v where lower(s) = 'a'",
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, '" + strings.Repeat("y", 999) + "')", "insert into v values (2, 0, '" + strings.Repeat("y", 1000) + "')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "lower(s)", expr.ErrTooLong, stmt.ExprCall, "2", true, 0)
				f.Function = stmt.FuncLower
				return &f
			},
		},
		{
			name:   "should fail a concatenation without a column that is too long before any row, also on an empty table",
			src:    "delete from v where s = ? || ?",
			args:   []any{strings.Repeat("y", 600), strings.Repeat("y", 600)},
			access: &textTable,
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "? || ?", expr.ErrTooLong, stmt.ExprConcat, "", false, 0)
				f.Constant = true
				return &f
			},
		},
		{
			name:   "should fail a constant text of SET before an arithmetic constant of the WHERE, in one sequence",
			src:    "update v set s = lower(? || ?) where i = 1 / ?",
			args:   []any{strings.Repeat("y", 600), strings.Repeat("y", 600), int64(0)},
			access: &textTable,
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "? || ?", expr.ErrTooLong, stmt.ExprConcat, "", false, 0)
				f.Constant = true
				return &f
			},
		},
		{
			name:   "should fail an arithmetic constant of SET before a constant text of the WHERE",
			src:    "update v set i = 1 / ? where s = hex(?)",
			args:   []any{int64(0), strings.Repeat("y", 600)},
			access: &textTable,
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "1 / ?", expr.ErrDivisionByZero, stmt.ExprDivide, "", false, 0)
				f.Constant = true
				return &f
			},
		},
		{
			name:   "should fail hex without a column of the WHERE before the overflow of a row",
			src:    "delete from v where i + 1 > 0 and s = hex(?)",
			args:   []any{strings.Repeat("y", 500)},
			access: &textTable,
			rows:   []string{"insert into v values (1, 9223372036854775807, 'x')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "hex(?)", expr.ErrTooLong, stmt.ExprCall, "", false, 0)
				f.Function, f.Constant = stmt.FuncHex, true
				return &f
			},
		},
		{
			name:   "should fail an argument that is too long before any constant",
			src:    "update v set i = 1 / ? where s = ?",
			args:   []any{int64(0), strings.Repeat("y", 1001)},
			access: &textTable,
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprParameter, Offset: strings.LastIndex(src, "?"), Constant: true, Leaf: true}
			},
		},
		{
			name:   "should fail a literal that is too long inside an expression before any constant",
			src:    "update v set i = 1 / ? where s = lower('" + strings.Repeat("y", 1001) + "')",
			args:   []any{int64(0)},
			access: &textTable,
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprValue, Offset: strings.Index(src, "'"), Constant: true, Leaf: true}
			},
		},
		{
			name:   "should fail a concatenation without a column inside one with a column on the row, before the one with the column",
			src:    "update v set s = s || (? || ?)",
			args:   []any{strings.Repeat("y", 600), strings.Repeat("y", 600)},
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, 'x')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "? || ?", expr.ErrTooLong, stmt.ExprConcat, "1", false, 0)
				return &f
			},
		},
		{
			name:   "should not fail a concatenation without a column inside one with a column on an empty table",
			src:    "update v set s = s || (? || ?)",
			args:   []any{strings.Repeat("y", 600), strings.Repeat("y", 600)},
			access: &textTable,
			limit:  1000,
			want:   func(string) *stmttest.Failure { return nil },
		},
		{
			name:       "should report a record that may be too long of a row that the update changes before its first failure",
			src:        "update v set i = i + 1",
			access:     &textTable,
			rows:       []string{"insert into v values (1, 0, '" + strings.Repeat("y", 990) + "')", "insert into v values (2, 9223372036854775807, 'x')"},
			limit:      1000,
			longRecord: true,
			want: func(src string) *stmttest.Failure {
				f := at(src, "i + 1", expr.ErrOverflow, stmt.ExprAdd, "2", false, 1)
				return &f
			},
		},
		{
			name:   "should not report a record that may be too long of a row after the first failure",
			src:    "update v set i = i + 1",
			access: &textTable,
			rows:   []string{"insert into v values (1, 9223372036854775807, 'x')", "insert into v values (2, 0, '" + strings.Repeat("y", 990) + "')"},
			limit:  1000,
			want: func(src string) *stmttest.Failure {
				f := at(src, "i + 1", expr.ErrOverflow, stmt.ExprAdd, "1", false, 0)
				return &f
			},
		},
		{
			name:   "should not report a record whose values and their most overhead are within the limit",
			src:    "update v set i = i + 1",
			access: &textTable,
			rows:   []string{"insert into v values (1, 0, '" + strings.Repeat("y", 1000-9-17-17-9) + "')"},
			limit:  1000,
			want:   func(string) *stmttest.Failure { return nil },
		},
		{
			name:       "should not report ErrTooLong for a large integer literal under a small length limit",
			src:        "update u set a = 9223372036854775807 where k = 1",
			access:     &full,
			rows:       []string{"(1, 0, 0, 0)"},
			limit:      10,
			longRecord: true,
			want:       func(string) *stmttest.Failure { return nil },
		},
		{
			name:       "should not report ErrTooLong for a large integer literal inside an expression under a small length limit",
			src:        "update u set a = a + 9223372036854775807 where k = 1",
			access:     &full,
			rows:       []string{"(1, 0, 0, 0)"},
			limit:      10,
			longRecord: true,
			want:       func(string) *stmttest.Failure { return nil },
		},
		{
			name:       "should not report ErrTooLong for a large integer argument under a small length limit",
			src:        "update u set a = ? where k = 1",
			args:       []any{int64(math.MaxInt64)},
			access:     &full,
			rows:       []string{"(1, 0, 0, 0)"},
			limit:      10,
			longRecord: true,
			want:       func(string) *stmttest.Failure { return nil },
		},
		{
			name:       "should not report ErrTooLong for a large integer argument inside an expression under a small length limit",
			src:        "update u set a = a + ? where k = 1",
			args:       []any{int64(math.MaxInt64)},
			access:     &full,
			rows:       []string{"(1, 0, 0, 0)"},
			limit:      10,
			longRecord: true,
			want:       func(string) *stmttest.Failure { return nil },
		},
		{
			name:   "should not report ErrTooLong for a real argument under a small length limit",
			src:    "delete from u where a = ?",
			args:   []any{-math.MaxFloat64},
			access: &full,
			limit:  10,
			want:   func(string) *stmttest.Failure { return nil },
		},
		{
			name:   "should report ErrTooLong for a text argument longer than a small length limit",
			src:    "update v set s = ? where k = 1",
			args:   []any{"0123456789a"},
			access: &textTable,
			limit:  10,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprParameter, Offset: strings.Index(src, "?"), Constant: true, Leaf: true}
			},
		},
		{
			name:   "should report ErrTooLong for an argument of an element of IN longer than a small length limit, before a constant that overflows",
			src:    "delete from v where s in ('a', ?) and i = 9223372036854775807 + 1",
			args:   []any{"0123456789a"},
			access: &textTable,
			limit:  10,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprParameter, Offset: strings.Index(src, "?"), Constant: true, Leaf: true}
			},
		},
		{
			name:   "should report ErrTooLong for a blob argument longer than a small length limit",
			src:    "delete from v where s = ?",
			args:   []any{[]byte("0123456789a")},
			access: &textTable,
			limit:  10,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprParameter, Offset: strings.Index(src, "?"), Constant: true, Leaf: true}
			},
		},
		{
			name:   "should report ErrTooLong for a per-row IN element whose 1-column record exceeds the limit",
			src:    "delete from v where s in (s || ?)",
			args:   []any{"12345678"},
			rows:   []string{"insert into v values (1, 0, 'a')"},
			access: &textTable,
			limit:  10,
			want: func(src string) *stmttest.Failure {
				return &stmttest.Failure{Kind: expr.ErrTooLong, Op: stmt.ExprIn, Offset: strings.Index(src, "s || ?"), Row: "1", InWhere: true}
			},
		},
		{
			name:   "should allow a per-row IN element whose 1-column record fits the limit",
			src:    "delete from v where s in (s || ?)",
			args:   []any{"1234567"},
			rows:   []string{"insert into v values (1, 0, 'a')"},
			access: &textTable,
			limit:  10,
			want: func(string) *stmttest.Failure {
				return nil
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got, err := stmttest.FirstFailure(test.access, s, test.args, test.limit, walkQuery(t, test.rows...))
			is.NotError(t, err)
			want := test.want(test.src)
			is.Equal(t, fmt.Sprint(want), fmt.Sprint(got.First))
			is.Equal(t, test.longRecord, got.LongRecord, "a record too long")
		})
	}

	t.Run("should give ErrNoAccess without an access where no expression without a column fails", func(t *testing.T) {
		s, err := stmt.Check("delete from u where a = 10 / b")
		is.NotError(t, err)
		_, err = stmttest.FirstFailure(nil, s, nil, 0, walkQuery(t))
		is.Error(t, stmttest.ErrNoAccess, err)
	})
}

func TestConstantFailure(t *testing.T) {
	long := strings.Repeat("y", 600)
	tests := []struct {
		name string
		src  string
		args []any
		// want of the failure, with the text of its operator, or "" for none.
		want     string
		kind     error
		op       stmt.ExpressionKind
		function stmt.Function
	}{
		{name: "should fail a text without a column of a select that is too long", src: "select k from v where s = lower(? || ?)", args: []any{long, long}, want: "? || ?", kind: expr.ErrTooLong, op: stmt.ExprConcat},
		{name: "should fail the first constant of a select in the order of the text, text and arithmetic in one sequence", src: "select k from v where i = 1 / ? and s = ? || ?", args: []any{int64(0), long, long}, want: "1 / ?", kind: expr.ErrDivisionByZero, op: stmt.ExprDivide},
		{name: "should fail a constant of SET of an update before one of its WHERE", src: "update v set s = hex(?) where i = 1 / ?", args: []any{long, int64(0)}, want: "hex(?)", kind: expr.ErrTooLong, op: stmt.ExprCall, function: stmt.FuncHex},
		{name: "should fail hex of a blob argument without a column that is too long", src: "select k from v where s = hex(?)", args: []any{bytes.Repeat([]byte{0xab}, 500)}, want: "hex(?)", kind: expr.ErrTooLong, op: stmt.ExprCall, function: stmt.FuncHex},
		{name: "should fail a real arithmetic constant that is not finite", src: "select k from v where i = ? * 10.0", args: []any{1e308}, want: "? * 10.0", kind: expr.ErrNotFinite, op: stmt.ExprMultiply},
		{name: "should fail a 1-element IN list whose constant text exceeds the 1-column record limit", src: "select k from v where s in (?)", args: []any{strings.Repeat("a", 998)}, want: "?", kind: expr.ErrTooLong, op: stmt.ExprIn},
		{name: "should allow a 1-element IN list whose constant text fits the 1-column record limit", src: "select k from v where s in (?)", args: []any{strings.Repeat("a", 997)}},
		{name: "should fail a 2-element NOT IN list whose constant expression exceeds the 1-column record limit", src: "select k from v where s not in ('b', lower(?))", args: []any{strings.Repeat("A", 998)}, want: "lower(?)", kind: expr.ErrTooLong, op: stmt.ExprIn},
		{name: "should leave out the constants of a subquery", src: "select k from v where i = (select k from v where s = ? || ?)", args: []any{long, long}},
		{name: "should leave out a part without a column of an expression with a column", src: "select k from v where s || (? || ?) = 'a'", args: []any{long, long}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got, err := stmttest.ConstantFailure(s, test.args, 1000, walkQuery(t))
			is.NotError(t, err)
			if test.want == "" {
				is.Nil(t, got)
				return
			}
			is.NotNil(t, got)
			is.True(t, got.Constant)
			is.Equal(t, test.kind, got.Kind)
			is.Equal(t, test.op, got.Op)
			is.Equal(t, test.function, got.Function)
			is.Equal(t, strings.Index(test.src, test.want), got.Offset)
		})
	}

	t.Run("should give the constants of a subquery, with the arguments of its statement", func(t *testing.T) {
		src := "select k from v where i = (select k from v where i = 2 / ? and s = ? || ?)"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		got, err := stmttest.ConstantFailure(&sel.Subqueries[0], []any{int64(1), long, long}, 1000, walkQuery(t))
		is.NotError(t, err)
		is.NotNil(t, got)
		is.True(t, got.Constant)
		is.Equal(t, expr.ErrTooLong, got.Kind)
		is.Equal(t, stmt.ExprConcat, got.Op)
		is.Equal(t, stmt.Function(0), got.Function)
		is.Equal(t, strings.Index(src, "? || ?"), got.Offset)
	})
}

func TestExpressionFailure(t *testing.T) {
	expression := func(t *testing.T, src string) stmt.Expression {
		t.Helper()
		s, err := stmt.Check("select " + src)
		is.NotError(t, err, src)
		return s.(*stmt.Select).Results[0].Value.Expression
	}

	t.Run("should give the first failure of an expression without a column, also one with randomblob, which ConstantFailure leaves to its rows", func(t *testing.T) {
		for _, c := range []struct {
			src   string
			args  []any
			limit int
			kind  error
			op    stmt.ExpressionKind
			at    string
		}{
			{src: "randomblob(9223372036854775807 + 1)", kind: expr.ErrOverflow, op: stmt.ExprAdd, at: "9223372036854775807 + 1"},
			{src: "hex(randomblob(?)) || hex(randomblob(2 - 2))", args: []any{int64(0)}, kind: expr.ErrRandomLength, op: stmt.ExprCall, at: "randomblob(?)"},
			{src: "hex(randomblob(2)) || hex(randomblob(2 - 2))", kind: expr.ErrRandomLength, op: stmt.ExprCall, at: "randomblob(2 - 2)"},
			{src: "hex(randomblob(?))", args: []any{int64(500)}, limit: 1000, kind: expr.ErrTooLong, op: stmt.ExprCall, at: "hex("},
			{src: "x'01' in (?, randomblob(2 - 2))", args: []any{bytes.Repeat([]byte{'a'}, 998)}, limit: 1000, kind: expr.ErrTooLong, op: stmt.ExprIn, at: "x'01' in"},
			{src: "x'01' in (?, randomblob(2 - 2))", args: []any{bytes.Repeat([]byte{'a'}, 997)}, limit: 1000, kind: expr.ErrRandomLength, op: stmt.ExprCall, at: "randomblob(2 - 2)"},
			{src: "1 / (2 - 2)", kind: expr.ErrDivisionByZero, op: stmt.ExprDivide, at: "1 / (2 - 2)"},
			{src: "'m_' || lower(hex(randomblob(16)))"},
			{src: "hex(randomblob(?))", args: []any{int64(500)}},
		} {
			e := expression(t, c.src)
			got, err := stmttest.ExpressionFailure(e, c.args, c.limit, walkQuery(t))
			is.NotError(t, err, c.src)
			if c.kind == nil {
				is.True(t, got == nil, fmt.Sprint(c.src, ": ", got))
				continue
			}
			is.NotNil(t, got, c.src)
			is.Equal(t, c.kind, got.Kind, c.src)
			is.Equal(t, c.op, got.Op, c.src)
			is.Equal(t, strings.Index("select "+c.src, c.at), got.Offset, c.src)
		}
	})

	t.Run("should refuse an expression with a column", func(t *testing.T) {
		s, err := stmt.Check("update t set b = randomblob(k)")
		is.NotError(t, err)
		_, err = stmttest.ExpressionFailure(s.(*stmt.Update).Set[0].Value.Expression, nil, 0, walkQuery(t))
		is.True(t, err != nil)
	})
}

func TestUpsertPartsFailure(t *testing.T) {
	long := strings.Repeat("y", 600)
	tests := []struct {
		name string
		src  string
		args []any
		// want of the failure, with the text of its operator, or "" for none.
		want     string
		kind     error
		op       stmt.ExpressionKind
		function stmt.Function
	}{
		{name: "should fail a part without a column of SET", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = ? || ? || excluded.s", args: []any{long, long}, want: "? || ?", kind: expr.ErrTooLong, op: stmt.ExprConcat},
		{name: "should fail a part of SET before a constant after it", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = s || (? || ?), i = 2 / ?", args: []any{long, long, int64(0)}, want: "? || ?", kind: expr.ErrTooLong, op: stmt.ExprConcat},
		{name: "should fail a part of SET before a constant of the WHERE", src: "insert into v values (1, 0, 'x') on conflict (k) do update set i = (2 / ?) + excluded.i where s = lower(? || ?)", args: []any{int64(0), long, long}, want: "2 / ?", kind: expr.ErrDivisionByZero, op: stmt.ExprDivide},
		{name: "should fail a part with a call of the WHERE", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = 'q' where lower(? || ?) || s = 'x'", args: []any{long, long}, want: "? || ?", kind: expr.ErrTooLong, op: stmt.ExprConcat},
		{name: "should fail a part of the WHERE whose value comes first in the text", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = 'q' where 'x' = s || (? || ?) and s = hex(?)", args: []any{long, long, long}, want: "? || ?", kind: expr.ErrTooLong, op: stmt.ExprConcat},
		{name: "should fail hex of a blob argument in a part of SET", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = excluded.s || hex(?)", args: []any{bytes.Repeat([]byte{0xcd}, 500)}, want: "hex(?)", kind: expr.ErrTooLong, op: stmt.ExprCall, function: stmt.FuncHex},
		{name: "should fail a real arithmetic part that is not finite", src: "insert into v values (1, 0, 'x') on conflict (k) do update set i = excluded.i + (? * 10.0)", args: []any{1e308}, want: "? * 10.0", kind: expr.ErrNotFinite, op: stmt.ExprMultiply},
		{name: "should fail a constant IN element in DO UPDATE WHERE whose record exceeds the limit", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = 'q' where s in (?, 'b')", args: []any{strings.Repeat("a", 998)}, want: "?", kind: expr.ErrTooLong, op: stmt.ExprIn},
		{name: "should fail a part of SET before a constant IN element in DO UPDATE WHERE", src: "insert into v values (1, 0, 'x') on conflict (k) do update set i = (2 / ?) + excluded.i where s in (?, 'b')", args: []any{int64(0), strings.Repeat("a", 998)}, want: "2 / ?", kind: expr.ErrDivisionByZero, op: stmt.ExprDivide},
		{name: "should give nothing without a part without a column", src: "insert into v values (1, 0, 'x') on conflict (k) do update set s = s || excluded.s"},
		{name: "should give nothing for DO NOTHING", src: "insert into v values (1, 0, 'x') on conflict (k) do nothing"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got, err := stmttest.UpsertPartsFailure(s.(*stmt.Insert), test.args, 1000, walkQuery(t))
			is.NotError(t, err)
			if test.want == "" {
				is.Nil(t, got)
				return
			}
			is.NotNil(t, got)
			is.True(t, got.Constant)
			is.Equal(t, test.kind, got.Kind)
			is.Equal(t, test.op, got.Op)
			is.Equal(t, test.function, got.Function)
			is.Equal(t, strings.Index(test.src, test.want), got.Offset)
		})
	}
}

func TestEvaluationOf(t *testing.T) {
	t.Run("should read the kind, the operator, and the offset of the message of an evaluation error, and nothing of another", func(t *testing.T) {
		for _, c := range []struct {
			message  string
			kind     error
			op       stmt.ExpressionKind
			function stmt.Function
			offset   int
		}{
			{"s4ql: integer overflow in + (at offset 17)", expr.ErrOverflow, stmt.ExprAdd, 0, 17},
			{"s4ql: division by zero in / (at offset 3)", expr.ErrDivisionByZero, stmt.ExprDivide, 0, 3},
			{"s4ql: real result that is not finite in * (at offset 0)", expr.ErrNotFinite, stmt.ExprMultiply, 0, 0},
			{"s4ql: integer overflow in - (at offset 9)", expr.ErrOverflow, stmt.ExprSubtract, 0, 9},
			{"s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 21)", expr.ErrRandomLength, stmt.ExprCall, stmt.FuncRandomblob, 21},
		} {
			e, ok := stmttest.EvaluationOf(c.message)
			is.True(t, ok, c.message)
			is.Equal(t, c.kind, e.Kind)
			is.Equal(t, c.op, e.Op)
			is.Equal(t, c.function, e.Function)
			is.Equal(t, c.offset, e.Span.Start)
			is.Equal(t, c.message, (&expr.Error{Kind: c.kind, Op: c.op, Function: c.function, Span: stmt.Span{Start: c.offset}}).Error())
		}
		_, ok := stmttest.EvaluationOf("s4ql: not supported: column of type TEXT in arithmetic (at offset 3)")
		is.True(t, !ok)
	})

	t.Run("should read the offset of the message of a subquery that gave more than one row, at no operator", func(t *testing.T) {
		e, ok := stmttest.EvaluationOf("s4ql: subquery used as a value gave more than one row (at offset 84)")
		is.True(t, ok)
		is.Equal(t, stmttest.ErrSubqueryRows, e.Kind)
		is.Equal(t, stmt.ExpressionKind(0), e.Op)
		is.Equal(t, 84, e.Span.Start)

		_, ok = stmttest.EvaluationOf("s4ql: subquery used as a value gave more than one row in + (at offset 84)")
		is.True(t, !ok)
	})
}

func TestMissingColumn_arithmetic(t *testing.T) {
	t.Run("should look the names of a comparison with arithmetic up in the order of the text", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"select * from t where k = x + y", "x"},
			{"select * from t where x + 1 = y", "x"},
			{"select * from t where 1 + y < x * 2", "y"},
			{"select * from t where k = i + y and z = 1", "y"},
			{"select * from t where z is null and k + y = 1", "z"},
			// A missing column inside a call does not end the walk: a later one replaces it.
			{"select * from t where lower(x) = y", "y"},
			{"select * from t where hex(x) || y = 1", "y"},
			{"select * from t where lower(x) = 1", "x"},
			{"select * from t where k = i", ""},
			// IN walks its side and then each element as one walk, in the order of the text.
			{"select * from t where k in (lower(x), lower(y))", "y"},
			{"select * from t where lower(z) in (lower(x), lower(y))", "y"},
			{"select * from t where k in (lower(x), y)", "y"},
			{"select * from t where k in (lower(x), 1)", "x"},
			{"select * from t where k in (x, y)", "x"},
			{"select * from t where x not in (lower(y))", "x"},
			{"select * from t where k in (i, lower(x)) and y = 1", "x"},
			{"select * from t where k in (i, ?) and x is null and y = 1", "x"},
			{"select * from t where k in (i, k + 1)", ""},
			// A condition between values names no column.
			{"select * from t where 1 = 1", ""},
			{"select * from t where ? is null", ""},
			{"select * from t where ? is null and x = 1", "x"},
			{"select * from t where 1 + 1 = ? and x = 1", "x"},
			{"select * from t where 1 = 0 and x = 1", "x"},
			{"select * from t where x is null and 1 = 1", "x"},
			{"select * from t where 1 in (2, x)", "x"},
			{"select * from t where y is null and ? is null and x = 1", "y"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			name, status := stmttest.MissingColumn(arithmeticColumns, s.(*stmt.Select))
			is.Equal(t, c.want != "", status == stmttest.NameMissing, c.src)
			is.Equal(t, c.want, name.Value, c.src)
		}
	})
}

func TestArithmeticRefusals_aggregate(t *testing.T) {
	t.Run("should not panic when WHERE contains an aggregate expression", func(t *testing.T) {
		cols := []stmttest.TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "a", Type: "INT"},
		}
		for _, src := range []string{
			"select count(*) as " + strings.Repeat("a", 1001) + " from t where count(*) > 1",
			"select count(*) from t where count(*) + 1 = 2",
			"select k from t where a = count(*) and k = COUNT(*)",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			refusals := stmttest.ArithmeticRefusals("t", cols, s, nil, false, func(string) (string, []stmttest.TableColumn) { return "", nil }, nil)
			is.Equal(t, 0, len(refusals), src)
		}
	})
}
