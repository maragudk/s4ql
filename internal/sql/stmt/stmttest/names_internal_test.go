package stmttest

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestJoinDraw_named(t *testing.T) {
	t.Run("should draw joins and selects that the statement pass takes", func(t *testing.T) {
		for k := range uint64(200) {
			r := newStream(Joins.Seed(k), "joins", "names")
			s := newJoinSequence(r)
			for range 20 {
				c := newJoinDraw(r, s).named()
				_, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
			}
		}
	})
}

func TestNamedGroups(t *testing.T) {
	t.Run("should draw selects that the statement pass takes", func(t *testing.T) {
		for k := range uint64(200) {
			for _, c := range namedGroups(newStream(Aggregates.Seed(k), areaAggregates, "groups")) {
				_, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
			}
		}
	})
}
