package testshard

import (
	"fmt"
	"sync/atomic"
	"testing"
)

// Seeds gives f of each number from 0 to n-1, in order. It runs f in parallel subtests of t,
// seeds/<part>, each for a few of the numbers, so that a test of many seeds, of which each takes one
// core, ends as soon as the cores of the machine allow. f must not depend on the order. If f fails its
// test, or a -run or -skip of go test leaves a part out, Seeds fails t and ends it, so that t never
// takes a number that did not run for one that found nothing.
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

// Ahead gives a function that gives f of the numbers from 0 to n-1, asked for in their order, for a
// test that may stop before the last. f runs of the first 8 one after another, each when it is asked
// for, and from there on of 8 at a time, in parallel subtests of t. So up to 7 may run that are never
// asked for, and t fails if f fails its test for one of them. f must not depend on the order. The
// subtests are seeds/<number>, of which go test numbers the groups after the first: seeds#01/<number>.
// If a -run or -skip of go test leaves one out, Ahead fails t and ends it, as [Seeds] does.
func Ahead[T any](t *testing.T, n uint64, f func(t *testing.T, k uint64) T) func(k uint64) T {
	t.Helper()
	const batch = 8
	results := map[uint64]T{}
	return func(k uint64) T {
		t.Helper()
		if result, ok := results[k]; ok {
			delete(results, k)
			return result
		}
		first, last := k, min(k+1, n)
		if k >= batch {
			last = min(k+batch, n)
		}
		ahead := make([]T, last-first)
		var ran atomic.Uint64
		ok := t.Run("seeds", func(t *testing.T) {
			for k := first; k < last; k++ {
				t.Run(fmt.Sprint(k), func(t *testing.T) {
					if last > first+1 {
						t.Parallel()
					}
					ahead[k-first] = f(t, k)
					ran.Add(1)
				})
			}
		})
		if !ok {
			t.FailNow()
		}
		if ran := ran.Load(); ran != last-first {
			t.Fatalf("%v of %v seeds ran: run the test %v whole", ran, last-first, t.Name())
		}
		for i, result := range ahead {
			results[first+uint64(i)] = result
		}
		result := results[k]
		delete(results, k)
		return result
	}
}
