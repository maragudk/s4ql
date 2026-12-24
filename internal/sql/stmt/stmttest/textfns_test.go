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

func TestCountFunctions(t *testing.T) {
	tests := []struct {
		name string
		src  string
		// fails is the text of the call that fails, or "".
		fails string
		want  []string
	}{
		{"should count each call by its function", "select upper(trim(a)), cast(b as text), min(a, 'x') from t", "",
			[]string{"upper", "trim", "cast as TEXT", "min", "a function in the select list", "a function in the select list", "a function in the select list", "a function in the select list"}},
		{"should count the places of a select", "select sum(length(a)) from t where abs(b) = 1 group by unicode(a) having round(1.5) = 2.0 order by unicode(a)", "",
			[]string{"length", "a function in an aggregate", "abs", "a function in WHERE", "unicode", "a function in GROUP BY", "round", "a function in HAVING", "unicode", "a function in ORDER BY"}},
		{"should count a function of an aggregate", "select length(max(a)) from t", "", []string{"length", "a function in the select list", "a function of an aggregate"}},
		{"should not count min and max of rows", "select min(a), max(a) from t", "", nil},
		{"should count a default", "create table t (k int primary key, a int default (length('a'))) strict, without rowid", "", []string{"length", "a function in DEFAULT"}},
		{"should count only the call that failed", "select upper(cast(b as text)) from t", "cast(", []string{"error of cast as TEXT"}},
		{"should count nothing of an older function", "select lower(a), hex(b) from t", "", nil},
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
			stmttest.CountFunctions(s, at, func(kind string) { got = append(got, kind) })
			slices.Sort(got)
			slices.Sort(test.want)
			is.EqualSlice(t, test.want, got, fmt.Sprint(got))
		})
	}
}

func TestSequence_textFns(t *testing.T) {
	t.Run("should draw only statements that the pass takes, and refusals whose advice the next statement follows", func(t *testing.T) {
		refusals := map[string]bool{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.TextFns.Seed(k))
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
		is.Equal(t, 17, len(refusals))
	})
}
