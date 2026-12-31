package engine

import (
	"fmt"
	"testing"

	"maragu.dev/is"
)

func TestLateral_holds(t *testing.T) {
	d := spoolCore(t)

	for _, op := range []string{"in", "not in"} {
		for _, loop := range []bool{false, true} {
			t.Run(fmt.Sprintf("should close the values of a correlated %v when its scan panics, with rows by a loop %v", op, loop), func(t *testing.T) {
				p := newStepped(t, d, bugs{}, loop)
				// The subquery of the first row has three rows, of which two are in the temporary database at the panic.
				p.f.scanPanics = 2

				calls := p.read("select k from t where v "+op+" (select v from c where c.g = t.k) order by k", 1, nil)

				is.Equal(t, 4, len(calls))
				is.Equal(t, "the scan panics", calls[1].panicked)
				is.Equal(t, 0, p.f.scans)
				is.Equal(t, 0, p.f.open)
				is.Equal(t, 0, p.spoolsOpen())
			})
		}
	}
}
