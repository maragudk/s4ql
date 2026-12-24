package stmttest_test

import (
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_ctes(t *testing.T) {
	t.Run("should write selects over bodies that the statement pass takes, and each refusal with its advice", func(t *testing.T) {
		bodies, refused, followed, advice := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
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
					advice[c.Refusal+": "+c.Advice]++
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
		is.Equal(t, 11, len(refused))
		// Three that name the column of the groups, and one for each other refusal.
		is.Equal(t, 13, len(advice))
		// The call that follows the advice comes next, but for a body beside another table, whose message the
		// checks follow as it is, and for each part of a compound alone.
		is.Equal(t, 8, len(followed))
	})
	t.Run("should name each value of a parameter in the ORDER BY of a DISTINCT with a LIMIT", func(t *testing.T) {
		var parameter func(e stmt.Expression) bool
		parameter = func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprParameter || slices.ContainsFunc(e.Operands, parameter)
		}
		twice := 0
		for k := range uint64(300) {
			q, err := stmttest.NewSequence(stmttest.CTE.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, _ := stmt.Check(c.Src)
				sel, _ := s.(*stmt.Select)
				if c.Refusal != "" || sel == nil {
					continue
				}
				for ; sel != nil; sel = sel.Body.Select {
					if sel.Distinct && sel.Limited() && sel.OrderBy != nil {
						values := 0
						for i, r := range sel.Results {
							if parameter(r.Value.Expression) {
								values++
								is.True(t, slices.ContainsFunc(sel.OrderBy, func(o stmt.OrderColumn) bool { return o.Result == i+1 }), c.Src)
							}
						}
						if values > 1 {
							twice++
						}
					}
					if sel.Body == nil {
						break
					}
				}
			}
		}
		is.True(t, twice > 0)
	})
}
