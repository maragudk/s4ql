package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestExtremeCallRefusals(t *testing.T) {
	const (
		y      = "(select z.k, z.h as a, z.h as b, z.k as c from parts as z join goods as w on w.k = z.k) as y on y.k = x.k"
		left   = ", count(*) over () from (select k, g, 6 / h as bad from goods) as x left join " + y + " group by c"
		inner  = ", count(*) over () from (select k, g, 6 / h as bad from goods) as x join " + y + " group by c"
		plain  = " from (select k, g, 6 / h as bad from goods) as x left join " + y + " group by c"
		column = ", count(*) over () from (select k, g from goods) as x left join " + y + " group by x.g"
	)
	for _, test := range []struct {
		name, src string
		// at is the text of the call that the refusal points at, which stands last in src, or "" for none.
		at string
	}{
		{"should refuse a call of another value between the two", "select coalesce(x.g, x.bad) as c, min(y.a), max(x.k), min(y.b)" + left, "min(y.b)"},
		{"should refuse nothing without a call between them", "select coalesce(x.g, x.bad) as c, min(y.a), min(y.b)" + left, ""},
		{"should refuse nothing for a call before or after the two", "select coalesce(x.g, x.bad) as c, max(x.k), min(y.a), min(y.b), min(x.k)" + left, ""},
		{"should refuse nothing for one name", "select coalesce(x.g, x.bad) as c, min(y.a), max(x.k), min(y.a)" + left, ""},
		{"should refuse nothing for two values", "select coalesce(x.g, x.bad) as c, min(y.a), max(x.k), min(y.c)" + left, ""},
		{"should refuse nothing over an inner join", "select coalesce(x.g, x.bad) as c, min(y.a), max(x.k), min(y.b)" + inner, ""},
		{"should refuse nothing without a window", "select coalesce(x.g, x.bad) as c, min(y.a), max(x.k), min(y.b)" + plain, ""},
		{"should refuse nothing where the groups are by a column", "select x.g, min(y.a), max(x.k), min(y.b)" + column, ""},
		{"should refuse nothing of a write", "delete from goods", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			var want []string
			if test.at != "" {
				want = []string{fmt.Sprintf("s4ql: not supported: %v (at offset %v)", stmttest.ExtremeCalls, strings.LastIndex(test.src, test.at))}
			}
			is.EqualSlice(t, want, stmttest.ExtremeCallRefusals(s), test.src)
		})
	}
}
