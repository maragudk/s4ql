package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_unionOrders(t *testing.T) {
	t.Run("should write selects that the statement pass takes, in each form", func(t *testing.T) {
		forms := map[string]int{}
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.UnionOrder.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				if c.Query {
					forms[stmttest.OrderForm(s)]++
				}
			}
		}
		for form, n := range map[string]int{
			"statement of a UNION and a UNION ALL": 50, "body of a UNION and a UNION ALL": 300, "body of a UNION and a UNION ALL with a sum": 300,
			"body of a join of a UNION ALL": 50, "body of a join of a UNION ALL with a sum": 300, "groups of a repeated term": 300,
		} {
			is.True(t, forms[form] >= n, form, forms[form])
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms))
	})
}

func TestUnordered(t *testing.T) {
	t.Run("should cut the last ORDER BY", func(t *testing.T) {
		is.Equal(t, "select a from (select a from t order by a) group by a", stmttest.Unordered("select a from (select a from t order by a) group by a order by a desc, b"))
		is.Equal(t, "select a from t group by a", stmttest.Unordered("select a from t group by a"))
	})
}

func TestSortsApart(t *testing.T) {
	t.Run("should write the terms of the last ORDER BY so that no order of the groups gives them", func(t *testing.T) {
		is.Equal(t, "select a, b from t group by a, b order by +a desc, +b", stmttest.SortsApart("select a, b from t group by a, b order by a desc, b"))
		is.Equal(t, "select a from t group by a", stmttest.SortsApart("select a from t group by a"))
	})
}
