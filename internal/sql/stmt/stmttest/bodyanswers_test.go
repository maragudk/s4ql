package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_bodyAnswers(t *testing.T) {
	t.Run("should write selects over bodies that the statement pass takes, in each form", func(t *testing.T) {
		forms := map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.BodyAnswers.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if !c.Query {
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				sel := s.(*stmt.Select)
				is.True(t, sel.Body != nil && c.Carries != c.Draws, c.Src)
				if c.Draws {
					// Whether SQLite computes two aggregates at once depends on the values of the body. Such a call has a refusal.
					is.Equal(t, stmttest.SharesDraw(sel) >= 0, c.Refusal != "" && !c.Supported, c.Src)
					forms[fmt.Sprint("draws, refused: ", c.Refusal != "")]++
					continue
				}
				form := "rows"
				if sel.GroupBy != nil {
					form = "groups"
				}
				forms[fmt.Sprint(form, ", with a window function: ", stmttest.HasWindow(sel))]++
				if sel.Body.Select.Joins != nil {
					forms["a join in the body"]++
				}
			}
		}
		for _, form := range []string{"draws, refused: true", "draws, refused: false", "rows, with a window function: true", "rows, with a window function: false", "groups, with a window function: true", "groups, with a window function: false", "a join in the body"} {
			is.True(t, forms[form] >= 100, form)
		}
	})
}

func TestSharesDraw(t *testing.T) {
	const two = "select min(randomblob(a)) = min(randomblob(b)) from "
	for _, tc := range []struct {
		src    string
		shares bool
	}{
		{two + "(select k as a, k as b from t)", true},
		{"with x(a, b) as (select k + 1, k + 1 from t where k > 1) " + two + "x", true},
		{two + "(select a, a as b from (select k as a from t))", true},
		{two + "(select 4 as a, 4 as b from t)", true},
		{two + "(select a, b from (select distinct k as a, k as b from t))", false},
		{two + "(select k as a, k + 1 as b from t)", false},
		{two + "(select k + 1 as a, 1 + k as b from t)", false},
		{two + "(select k as a, k as b from t order by k limit 3)", false},
		{two + "(select max(k) as a, max(k) as b from t)", false},
		{two + "(select k as a, k as b from t group by k)", false},
		{two + "(select k as a, k as b, count(*) over () as n from t)", false},
		{two + "(select k as a, k as b from t union all select k, k from t)", false},
		{two + "(select 4 as a, 4 as b)", false},
		{two + "(select 4 as a, 5 as b from t)", false},
		{two + "(select cast(k as int) as a, cast(k as integer) as b from t)", false},
		{"select min(randomblob(c + 1)) = min(randomblob(b)) from (select k as c, k + 1 as b from t)", false},
		{"select min(randomblob(4)) = min(randomblob(b)) from (select 4 as b from t)", false},
		{"select min(randomblob(a)) = max(randomblob(b)) from (select k as a, k as b from t)", false},
		{"select min(a), min(b) from (select k as a, k as b from t)", false},
		{"select min(randomblob(a)) = min(randomblob(b)) from t", false},
	} {
		s, err := stmt.Check(tc.src)
		is.NotError(t, err, tc.src)
		want := -1
		if tc.shares {
			want = strings.Index(tc.src, "min(randomblob(b))")
		}
		is.Equal(t, want, stmttest.SharesDraw(s.(*stmt.Select)), tc.src)
	}
}

func TestCountAnswer(t *testing.T) {
	const body = " from (select k, g, abs(v) as a, 6 / v as b from t) as x"
	for _, tc := range []struct{ src, err, want string }{
		{"select k, coalesce(k, a), count(*) over ()" + body, "1/1: integer overflow", "computed columns: one inside an expression of each row: 1/1: integer overflow"},
		{"select k, b, count(*) over ()" + body, "", "computed columns: one alone in the list of each row: no error"},
		{"select k, count(*) over ()" + body + " order by a, k", "", "computed columns: one in the ORDER BY of each row: no error"},
		{"select k, row_number() over (order by a, k)" + body, "", "computed columns: no computed column of each row: no error"},
		{"select k, row_number() over (order by a, k), count(*) over ()" + body, "1/1: integer overflow", "computed columns: one in a window around another of each row: 1/1: integer overflow"},
		{"select k, a" + body, "", "computed columns: one alone in the list of each row without a window function: no error"},
		{"select coalesce(g, b), min(k), count(*) over ()" + body + " group by 1", "s4ql: division by zero in / (at offset 9)", "computed columns: one inside an expression of each group: s4ql: division by zero"},
	} {
		s, err := stmt.Check(tc.src)
		is.NotError(t, err, tc.src)
		var got []string
		stmttest.CountAnswer(s.(*stmt.Select), tc.err, func(kind string) { got = append(got, kind) })
		is.EqualSlice(t, []string{tc.want}, got, tc.src)
	}
}
