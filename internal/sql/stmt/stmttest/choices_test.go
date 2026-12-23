package stmttest_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestCountChoices(t *testing.T) {
	tests := []struct {
		name string
		src  string
		// fails is the text of the operator that fails, or "".
		fails string
		want  []string
	}{
		{"should count each form in the select list", "select coalesce(a, 1), ifnull(a, nullif(b, 2)), iif(a = 1, 2), if(a = 1, 2), case a when 1 then 2 end from t", "",
			[]string{"coalesce in the select list", "ifnull in the select list", "nullif in the select list", "iif in the select list", "if in the select list", "CASE of a value in the select list"}},
		{"should count the places of a select", "select coalesce(a, 1), sum(case when b = 1 then 1 end) from t where ifnull(b, 1) = 1 group by coalesce(a, 1) having nullif(count(*), 1) > 1 order by coalesce(a, 1)", "",
			[]string{"coalesce in the select list", "CASE in an aggregate", "ifnull in WHERE", "coalesce in GROUP BY", "nullif in HAVING", "coalesce in ORDER BY"}},
		{"should count the ON of a join", "select a.k from a join b on b.k = a.k and coalesce(b.g, 0) = 0", "", []string{"coalesce in ON"}},
		{"should count SET", "update t set a = coalesce(a, 1)", "", []string{"coalesce in SET"}},
		{"should count DO UPDATE", "insert into t values (1) on conflict (k) do update set a = coalesce(a, 1)", "", []string{"coalesce in DO UPDATE"}},
		{"should count a default", "create table t (k int primary key, a int default (coalesce(null, 1))) strict, without rowid", "", []string{"coalesce in DEFAULT"}},
		{"should count a - before a choice", "select -coalesce(a, 1) from t", "", []string{"coalesce in the select list", "- before a choice"}},
		{"should count a term of GROUP BY in a choice", "select iif(a = 1 and count(*) > 1, 1, 2), a = 1 from t group by a = 1", "", []string{"iif in the select list", "a term of GROUP BY in a choice"}},
		{"should count nothing without a choice", "select a + 1 from t", "", nil},
		{"should count an error in an operand that is taken", "select coalesce(a, 1 / b) from t", "1 / b", []string{"error in an operand that is taken"}},
		{"should not count an error in an operand that is always computed", "select coalesce(1 / b, a) from t", "1 / b", nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			at := -1
			if test.fails != "" {
				at = strings.Index(test.src, test.fails)
			}
			var got []string
			stmttest.CountChoices(s, at, func(kind string) { got = append(got, kind) })
			slices.Sort(got)
			slices.Sort(test.want)
			is.EqualSlice(t, test.want, got, fmt.Sprint(got))
		})
	}
}

// The text of the operator n of the only column of a select, and where SQLite computes it.
func TestComputedWhere(t *testing.T) {
	tests := []struct {
		name, src, node string
		want            string
		args            []any
		// bound are the arguments of the condition, as [fmt.Sprint] writes them.
		bound string
		once  bool
	}{
		{name: "should require nothing for an operator outside a choice", src: "a + 1", node: "a + 1"},
		{name: "should require nothing for the first argument", src: "coalesce(a + 1, 2)", node: "a + 1"},
		{name: "should require the arguments before to be NULL", src: "coalesce(a, b, a + 1)", node: "a + 1", want: ` and ("a") is null and ("b") is null`},
		{name: "should require nothing for the second argument of nullif", src: "nullif(a, a + 1)", node: "a + 1"},
		{name: "should require the condition of a value", src: "iif(a = 1, a + 1)", node: "a + 1", want: ` and (("a" = ?)) is 1`, bound: "[1]"},
		{name: "should require the conditions before an else not to be true", src: "case when a = 1 then 1 when a = 2 then 2 else a + 1 end", node: "a + 1", want: ` and (("a" = ?)) is not 1 and (("a" = ?)) is not 1`, bound: "[1 2]"},
		{name: "should require the value of a CASE to be equal", src: "case a when 1 then 1 when 2 then a + 1 end", node: "a + 1", want: ` and (("a") = (?)) is not 1 and (("a") = (?)) is 1`, bound: "[1 2]"},
		{name: "should require the conditions before AND to be true", src: "iif(a = 1 and a + 1 = 2, 1)", node: "a + 1", want: ` and (("a" = ?)) is 1`, bound: "[1]"},
		{name: "should bind the arguments of what it requires", src: "coalesce(?, a + 1)", node: "a + 1", want: " and (?) is null", args: []any{int64(7)}, bound: "[7]"},
		{name: "should tell a constant that is always computed", src: "a + (1 + 1)", node: "1 + 1", once: true},
		{name: "should tell a constant that a choice computes", src: "coalesce(a, 1 + 1)", node: "1 + 1", want: ` and ("a") is null`},
		{name: "should tell a constant inside a constant choice", src: "coalesce(null, 1 + 1)", node: "1 + 1", want: " and (?) is null", bound: "[<nil>]", once: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			src := "select " + test.src + " from t"
			s, err := stmt.Check(src)
			is.NotError(t, err)
			root := s.(*stmt.Select).Results[0].Value.Expression
			at := slices.IndexFunc(stmttest.Operators(root), func(e stmt.Expression) bool { return strings.Trim(src[e.Span.Start:e.Span.End], "()") == test.node })
			is.True(t, at >= 0)
			n := stmttest.Operators(root)[at]
			got, args := stmttest.ComputedWhere(root, n, test.args)
			is.Equal(t, test.want, got)
			is.Equal(t, cmp.Or(test.bound, "[]"), fmt.Sprint(args))
			is.Equal(t, test.once, stmttest.Once(root, n))
		})
	}
}

func TestUntakenFailures(t *testing.T) {
	tests := []struct {
		name, src string
		want      int
	}{
		{"should give a query for a division that a choice computes", "select coalesce(a, 1 / b) from t", 1},
		{"should give none for a division that is always computed", "select coalesce(1 / b, a) from t", 0},
		{"should give none for a statement with a parameter", "select coalesce(a, 1 / b), ? from t", 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got := 0
			for _, q := range stmttest.UntakenFailures(s) {
				if strings.Contains(q.SQL, `not (1 and ("a") is null)`) {
					got++
				}
			}
			is.Equal(t, test.want, min(got, 1))
		})
	}
}
