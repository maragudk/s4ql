package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_forward(t *testing.T) {
	t.Run("should write selects and writes that the statement pass takes, with each form that reads forward over each body", func(t *testing.T) {
		forms := map[string]int{}
		reals := map[string]bool{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.Forward.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				for _, r := range []string{"-1e100", "1e16", "1e15", "1e308"} {
					if strings.HasPrefix(c.Src, "insert ") && strings.Contains(c.Src, " "+r+",") {
						reals[r] = true
					}
				}
				if c.Statements > 0 {
					forms["the setup in one text"]++
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				is.True(t, c.Supported, c.Src)
				sel, ok := s.(*stmt.Select)
				if !ok {
					forms["a write"]++
					continue
				}
				what := "a plain select"
				switch {
				case sel.GroupBy != nil:
					what = "groups"
				case sel.HasAggregate():
					what = "an aggregate"
				case sel.Compound:
					what = "a compound"
				case sel.Distinct:
					what = "a DISTINCT"
				case stmttest.HasWindow(sel):
					what = "a row_number()"
				case sel.Limited():
					what = "a LIMIT"
				}
				of := " of a table"
				switch {
				case sel.Compound:
					of = ""
				case sel.Body != nil && sel.Body.Select.Compound:
					of = " over a compound"
				case sel.Body != nil && sel.Body.Select.Body != nil:
					of = " over a body in a body"
				case sel.Body != nil:
					of = " over a body"
				case len(sel.Joins) > 1:
					of = " of a join of three tables"
				case sel.Joins != nil:
					of = " of a join"
				case len(sel.Subqueries) > 0:
					of = " with a subquery"
				}
				forms[what+of]++
			}
		}
		for _, form := range []string{
			"an aggregate over a compound", "an aggregate over a body in a body", "an aggregate over a body", "an aggregate of a table", "an aggregate of a join", "an aggregate of a join of three tables",
			"groups over a compound", "groups over a body", "groups of a table", "groups of a join", "a compound", "a DISTINCT over a body", "a DISTINCT over a compound", "a row_number() over a compound",
			"a LIMIT over a body", "a LIMIT over a compound", "a LIMIT of a join", "a plain select with a subquery", "a LIMIT with a subquery", "a write", "the setup in one text",
		} {
			is.True(t, forms[form] >= 20, form)
		}
		is.Equal(t, 4, len(reals))
	})
}
