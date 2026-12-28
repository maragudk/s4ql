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
			"statement of a UNION and a UNION ALL": 100, "body of a UNION and a UNION ALL": 300, "body of a UNION and a UNION ALL with a sum": 300,
			"body of a join of a UNION ALL": 50, "body of a join of a UNION ALL with a sum": 300, "groups of a repeated term": 300,
		} {
			is.True(t, forms[form] >= n, form)
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms))
	})
}

func TestSumsJoined(t *testing.T) {
	const union = "(select k, a from t union all select k, a from t) as x"
	for _, tc := range []struct {
		src  string
		sums bool
	}{
		{"select sum(a) from (select x.a from t join " + union + " on x.k = t.k)", true},
		{"select a from (select x.a from t join " + union + " on x.k = t.k) group by a order by sum(a)", true},
		{"select sum(a) from (select distinct a, k from (select x.a, x.k from t join " + union + " on x.k = t.k))", true},
		{"select sum(a) from (select distinct x.a from t join " + union + " on x.k = t.k)", true},
		{"insert into t select 1, sum(a) from (select x.a from t join " + union + " on x.k = t.k)", true},
		{"insert into t values (1, 2)", false},
		{"select sum(a) from (select x.a from t join " + union + " on x.k = t.k union select 0)", false},
		{"select sum(a) from (select x.a from t join " + union + " on x.k = t.k union all select 0)", true},
		{"select sum(x.a) from t join " + union + " on x.k = t.k", false},
		{"select avg(a) from (select x.a from t join " + union + " on x.k = t.k)", false},
		{"select sum(a) from " + union, false},
		{"select sum(a) from (select x.a from t join (select k, a from t union select k, a from t) as x on x.k = t.k)", false},
	} {
		t.Run("should say whether a sum reads the rows of a join of a UNION ALL out of a body in "+tc.src, func(t *testing.T) {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err)
			is.Equal(t, tc.sums, stmttest.SumsJoined(s, func(name string) (string, []stmttest.TableColumn) {
				return name, []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT", Nullable: true}}
			}))
		})
	}
}

func TestSplitSums(t *testing.T) {
	t.Run("should write each sum as that of its values above 0 and that of those below", func(t *testing.T) {
		is.Equal(t, "select (coalesce(sum(max(a, 0)), 0) + coalesce(sum(min(a, 0)), 0)), (coalesce(sum(max(abs(b) / 2, 0)), 0) + coalesce(sum(min(abs(b) / 2, 0)), 0)) as total from t",
			stmttest.SplitSums("select sum(a), sum(abs(b) / 2) as total from t"))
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
