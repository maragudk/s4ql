package stmttest_test

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_orderedSums(t *testing.T) {
	t.Run("should write statements that the statement pass takes, with a sum in each place, with an ORDER BY in most calls", func(t *testing.T) {
		forms, ordered, calls := map[string]int{}, 0, 0
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.OrderedSums.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if c.Statements > 1 {
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				if form := stmttest.OrderedSumForm(s); form != "" {
					forms[form]++
				}
				for _, a := range stmttest.AddingCalls(c.Src, s, c.Args, func(string) (string, []stmttest.TableColumn) { return "", nil }) {
					if calls++; a.Ordered {
						ordered++
					}
				}
			}
		}
		for form, n := range map[string]int{
			"all rows": 200, "groups": 200, "HAVING": 200, "ORDER BY": 200, "beside a window function": 200, "subquery": 200, "all rows of a join": 100, "groups of a join": 50,
			"all rows of a body": 200, "groups of a body": 100, "insert, all rows": 60, "insert, groups": 120,
		} {
			is.True(t, forms[form] >= n, fmt.Sprint(form, ": ", forms[form]))
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms), fmt.Sprint(forms))
		is.True(t, ordered > calls*3/4 && ordered < calls*19/20, fmt.Sprint(ordered, " of ", calls))
	})
}
