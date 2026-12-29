package stmttest

import (
	"fmt"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSpoolSequence(t *testing.T) {
	t.Run("should vary the grouping and order together across seeds", func(t *testing.T) {
		// Ignore differences in spelling, literals, and statement order.
		// Drawing only the data or shuffling fixed reads cannot suffice.
		shapes := map[string]bool{}
		for k := range uint64(32) {
			r := newStream(Aggregates.Seed(k), areaAggregates, "groups")
			for _, c := range spoolSequence(r, 12) {
				s, err := stmt.Check(c.Src)
				if !c.Supported {
					is.Error(t, stmt.ErrNotSupported, err, c.Src)
					continue
				}
				is.NotError(t, err, c.Src)
				q, ok := s.(*stmt.Select)
				if !ok || len(q.GroupBy) != 2 {
					continue
				}
				shape := fmt.Sprint(q.GroupBy[0].Kind, "/", q.GroupBy[1].Kind)
				for _, term := range q.OrderBy {
					shape += fmt.Sprintf("/%d", term.Group)
				}
				shapes[shape] = true
			}
		}
		is.True(t, len(shapes) > 32)
	})
}

func TestWithoutLimit(t *testing.T) {
	for _, tc := range []struct{ name, sql, whole, unordered string }{
		{"should leave a select without ORDER BY and LIMIT as it is", "select g from t group by g", "select g from t group by g", "select g from t group by g"},
		{"should cut a LIMIT, and the ORDER BY before it", "select g from t group by g order by g limit 1", "select g from t group by g order by g ", "select g from t group by g "},
		{"should leave the ORDER BY of a call", "select g from t group by g having sum(r order by k) > 0 order by g limit 1",
			"select g from t group by g having sum(r order by k) > 0 order by g ", "select g from t group by g having sum(r order by k) > 0 "},
		{"should leave the LIMIT of a subquery", "select g from t group by g having max(k) > (select k from t order by k limit 1)",
			"select g from t group by g having max(k) > (select k from t order by k limit 1)", "select g from t group by g having max(k) > (select k from t order by k limit 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			whole, unordered := withoutLimit(tc.sql, len("select g from t"))
			is.Equal(t, tc.whole, whole)
			is.Equal(t, tc.unordered, unordered)
		})
	}
}
