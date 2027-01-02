package stmttest

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// byResultsOf is a [Rand] with which [orders.closed] tries the result columns first, and draws nothing else.
type byResultsOf struct{ lastOf }

func (byResultsOf) IntN(n int) int {
	if n == 6 {
		return 0
	}
	return n - 1
}

func TestOrders_closed(t *testing.T) {
	table := func(stmt.Name) JoinTable {
		return JoinTable{Columns: []TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}}}
	}
	for _, test := range []struct{ name, src, want string }{
		{"should order groups by an aggregate whose argument cannot fail", "select g, count(case when k > 1 then 1 end) as n from a group by g", "select g, count(case when k > 1 then 1 end) as n from a group by g order by 1, 2"},
		{"should order groups by their terms where a division in the argument of an aggregate can fail", "select g, count(case when 6 / (k - 1) > k then 1 end) as n from a group by g", "select g, count(case when 6 / (k - 1) > k then 1 end) as n from a group by g order by g"},
		{"should order groups by their terms where a sum in the argument of an aggregate can overflow", "select g, max(9223372036854775807 + k - 9223372036854775807) as n from a group by g", "select g, max(9223372036854775807 + k - 9223372036854775807) as n from a group by g order by g"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.want, (&orders{given: table}).closed(byResultsOf{}, test.src, s.(*stmt.Select), nil, false))
		})
	}
}
