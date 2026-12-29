package stmttest_test

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_rowOrders(t *testing.T) {
	t.Run("should write selects of each form that the statement pass takes, most of them with an ORDER BY", func(t *testing.T) {
		forms, ordered, selects := map[string]int{}, 0, 0
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.RowOrder.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if c.Statements > 1 {
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				form := stmttest.RowOrderForm(s)
				if form == "" {
					continue
				}
				forms[form]++
				selects++
				if sel := s.(*stmt.Select); sel.Random || len(sel.OrderBy) > 0 {
					ordered++
				}
			}
		}
		for form, n := range map[string]int{
			"table": 100, "table with LIMIT": 40, "random order": 40, "random order with LIMIT": 10, "join": 300, "join with LIMIT": 100, "groups": 80, "groups with LIMIT": 20,
			"DISTINCT": 80, "DISTINCT with LIMIT": 20, "compound": 80, "compound with LIMIT": 20, "body": 300, "body with LIMIT": 100,
		} {
			is.True(t, forms[form] >= n, fmt.Sprint(form, ": ", forms[form]))
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms), fmt.Sprint(forms))
		is.True(t, ordered > selects*4/5 && ordered < selects*19/20, fmt.Sprint(ordered, " of ", selects))
	})
}
