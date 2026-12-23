package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_ctes(t *testing.T) {
	t.Run("should write selects over bodies that the statement pass takes, and each refusal with its advice", func(t *testing.T) {
		bodies, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.CTE.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if c.Refusal != "" && !c.Supported {
					is.True(t, err != nil && strings.Contains(err.Error(), c.Advice), c.Src)
				}
				if c.Refusal != "" {
					refused[c.Refusal]++
				}
				if c.Follows != "" {
					is.NotError(t, err, c.Src)
					followed[c.Follows]++
				}
				sel, ok := s.(*stmt.Select)
				if !ok || sel.Body == nil {
					continue
				}
				form := "a subquery"
				if sel.Body.Name.Raw != "" {
					form = "a CTE"
				}
				if sel.Body.Select.Body != nil {
					form += " over another body"
				}
				bodies[form]++
			}
		}
		for _, form := range []string{"a CTE", "a subquery"} {
			for _, more := range []string{"", " over another body"} {
				is.True(t, bodies[form+more] >= 500, form+more)
			}
		}
		is.Equal(t, 12, len(refused))
		// Nothing follows the advice to run each part of a compound alone.
		is.Equal(t, 11, len(followed))
	})
}
