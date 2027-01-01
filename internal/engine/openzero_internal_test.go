package engine

import (
	"fmt"
	"testing"

	"maragu.dev/is"
)

func TestOpenTies(t *testing.T) {
	t.Run("should pass on the error of a subquery of the select list in the second row of a tie", func(t *testing.T) {
		p := newStepped(t, spoolCore(t), bugs{}, false)
		// The two rows tie, and the subquery reads u once for each before the ties give them.
		p.f.scanFailing = 2
		rows, err := p.c.Query(t.Context(), "select (select min(k * 0.0) from u where k > b.x) as z, x, count(*) over () as n from (select 1 as x union all select 1) as b order by x")
		is.NotError(t, err)
		given := 0
		var last error
		for _, err := range rows.All() {
			if last = err; err == nil {
				given++
			}
		}
		is.Equal(t, 0, given)
		is.Equal(t, "the scan fails", fmt.Sprint(last))
		is.NotError(t, rows.Close())
	})
}
