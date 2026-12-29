package testshard

import (
	"fmt"
	"testing"
)

// seedsPerPart is the number of seeds that [Seeds] runs one after another.
const seedsPerPart = 25

// Seeds gives f of each number from 0 to n-1, in order. It runs f in parallel subtests of t,
// seeds/<part>, each for a few of the numbers, so that a test of many seeds, of which each takes one
// core, ends as soon as the cores of the machine allow. f must not depend on the order. If f fails its
// test, Seeds ends t.
func Seeds[T any](t *testing.T, n uint64, f func(t *testing.T, k uint64) T) []T {
	t.Helper()
	results := make([]T, n)
	ok := t.Run("seeds", func(t *testing.T) {
		for first := uint64(0); first < n; first += seedsPerPart {
			t.Run(fmt.Sprint(first/seedsPerPart), func(t *testing.T) {
				t.Parallel()
				for k := first; k < min(first+seedsPerPart, n); k++ {
					results[k] = f(t, k)
				}
			})
		}
	})
	if !ok {
		t.FailNow()
	}
	return results
}
