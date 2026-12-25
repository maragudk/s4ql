package stmttest_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestCountJSON(t *testing.T) {
	tests := []struct {
		name string
		src  string
		// fails is the text of the operator that fails, or "".
		fails string
		want  []string
	}{
		{"should count each form", "select d -> '$', cast(d ->> '$' as int), cast(d ->> '$' as real), cast(d ->> '$' as text), d ->> '$' is null from t", "",
			[]string{"->", "->> in a cast as INTEGER", "->> in a cast as REAL", "->> in a cast as TEXT", "->> tested for NULL", "an operator in the select list", "an operator in the select list", "an operator in the select list", "an operator in the select list", "an operator in the select list"}},
		{"should count the places of a select", "select max(d -> '$') from t where d ->> '$.a' is null and d -> '$' = '1' group by d -> '$.g' having max(d) -> '$' = '1' order by d -> '$.g'", "",
			[]string{"->", "->", "->", "->", "->", "->> tested for NULL", "an operator in an aggregate", "an operator in WHERE", "an operator in WHERE", "an operator in GROUP BY", "an operator in HAVING", "an operator in ORDER BY"}},
		{"should count the places of a write", "insert into t (k, d) values (1, ? -> '$') on conflict (k) do update set d = excluded.d -> '$' where d is not null", "",
			[]string{"->", "->", "an operator in VALUES", "an operator in DO UPDATE"}},
		{"should count a document within a string", "select cast(d ->> '$.a' as text) -> '$' from t", "",
			[]string{"->", "->> in a cast as TEXT", "a document within a string of another", "an operator in the select list", "an operator in the select list"}},
		{"should count only the CAST that failed", "select d -> '$', cast(d ->> '$' as int) from t", "cast(", []string{"error of ->> in a cast as INTEGER"}},
		{"should count only the document that failed", "select cast(d ->> '$' as int) from t", "d ->>", []string{"error of the document of ->>"}},
		{"should count nothing else", "select upper(s), s || 'x' from t where s is null", "", nil},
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
			stmttest.CountJSON(s, at, func(kind string) { got = append(got, kind) })
			slices.Sort(got)
			slices.Sort(test.want)
			is.EqualSlice(t, test.want, got, fmt.Sprint(got))
		})
	}
}

func TestSequence_json(t *testing.T) {
	t.Run("should draw only statements that the pass takes, and refusals whose advice the next statement follows", func(t *testing.T) {
		refusals := map[string]bool{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.JSON.Seed(k))
			is.NotError(t, err)
			follows := ""
			for range 200 {
				c := q.Next()
				is.Equal(t, follows, c.Follows, c.Src)
				follows = c.Refusal
				if c.Statements > 0 {
					continue
				}
				_, err := stmt.Check(c.Src)
				is.Equal(t, c.Supported, err == nil, fmt.Sprint(c.Src, ": ", err))
				if c.Refusal != "" {
					refusals[c.Refusal] = true
				}
				if c.Refusal != "" && err != nil {
					is.True(t, strings.Contains(err.Error(), c.Advice), fmt.Sprint(c.Src, ": ", err))
				}
			}
		}
		is.Equal(t, 27, len(refusals))
	})
}
