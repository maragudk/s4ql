package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_unions(t *testing.T) {
	t.Run("should write compounds that the statement pass takes, and each refusal with its form", func(t *testing.T) {
		compounds, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.Union.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
					if !c.Supported {
						is.True(t, err != nil && stmttest.RefusedForm(err.Error()) == c.Form, c.Src)
					}
				}
				if c.Supported {
					is.NotError(t, err, c.Src)
				}
				if c.Follows != "" {
					followed[c.Follows]++
				}
				sel, ok := s.(*stmt.Select)
				if !ok || !stmttest.Compounds(sel) {
					continue
				}
				switch {
				case sel.Compound:
					compounds["a statement"]++
				case sel.Body.Name.Raw != "":
					compounds["a CTE"]++
				default:
					compounds["a subquery"]++
				}
			}
		}
		for _, form := range []string{"a statement", "a CTE", "a subquery"} {
			is.True(t, compounds[form] >= 500, form)
		}
		is.Equal(t, 13, len(refused))
		is.Equal(t, 13, len(followed))
	})
}

func TestArms(t *testing.T) {
	for _, test := range []struct{ name, src, tables string }{
		{"should give a select without a compound itself", "select k from a", "a"},
		{"should give the arms of a UNION inside a UNION ALL in the order of the text", "select k from a union select k from b union all select k from c", "a b c"},
		{"should give the arms of a compound that an arm reads", "select k from a union all select * from (select k from b union select k from c) union all select k from d", "a b c d"},
		{"should give those of a compound in a body", "with x as (select k from a union select k from b) select k from x where k > 1", "a b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var tables []string
			for _, arm := range stmttest.Arms(s.(*stmt.Select)) {
				tables = append(tables, arm.Table.Value)
			}
			is.Equal(t, test.tables, strings.Join(tables, " "))
		})
	}
}
