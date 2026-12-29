package testshard

import (
	"fmt"
	"sync/atomic"
	"testing"
)

// Seeds gives f of each number from 0 to n-1, in order. It runs f in parallel subtests of t,
// seeds/<part>, each for a few of the numbers, so that a test of many seeds, of which each takes one
// core, ends as soon as the cores of the machine allow. f must not depend on the order. If f fails its
// test, or a -run or -skip of go test leaves a part out, Seeds fails t and ends it, so that t never takes a number that did
// not run for one that found nothing.
func Seeds[T any](t *testing.T, n uint64, f func(t *testing.T, k uint64) T) []T {
	t.Helper()
	const seedsPerPart = 25
	results := make([]T, n)
	var ran atomic.Uint64
	ok := t.Run("seeds", func(t *testing.T) {
		for first := uint64(0); first < n; first += seedsPerPart {
			t.Run(fmt.Sprint(first/seedsPerPart), func(t *testing.T) {
				t.Parallel()
				for k := first; k < min(first+seedsPerPart, n); k++ {
					results[k] = f(t, k)
					ran.Add(1)
				}
			})
		}
	})
	if !ok {
		t.FailNow()
	}
	if ran := ran.Load(); ran != n {
		t.Fatalf("%v of %v seeds ran: run the test %v whole", ran, n, t.Name())
	}
	return results
}
