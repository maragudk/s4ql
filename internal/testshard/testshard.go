// Package testshard splits the subtests of a long test, such as the planted bugs of a simulation,
// across jobs of CI that run at the same time. Each job sets S4QL_TEST_SHARD to i/n, and runs its
// share of the subtests: those that [Shard.HoldsByCost] gives it by what each took in earlier runs, from a file that the
// test embeds and checks with [CheckCosts], or those whose index in the test's list, from 0, is i-1 modulo n:
//
//	shard := testshard.Get(t)
//	for i, bug := range plantedBugs {
//		if !shard.Holds(i) {
//			continue
//		}
//		t.Run(bug.name, ...)
//	}
//
// The shard is computed, not read from a list of the subtests of each, so that a subtest added to the
// test falls into exactly one shard by itself, and the n shards together run every subtest once, which
// the tests of this package show for many n. [Shard.HoldsByWeight] gives subtests out by a weight of
// each, with the same promise. Without
// S4QL_TEST_SHARD, a run is the one shard 1/1, which holds every subtest, so a run on a developer's
// machine runs them all. A value that is not i/n, with 1 <= i <= n, fails the test, so that a typo
// cannot run nothing, and so does a shard that holds no subtest, as one does when there are more
// shards than subtests.
package testshard

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// Shard i of n, from 1. The zero Shard is the shard 1/1.
type Shard struct {
	i, n int
	// held is set by Holds and HoldsByWeight when they hold a subtest, for the check of [Get].
	held *atomic.Bool
}

// Parse the shard from a value of S4QL_TEST_SHARD: i/n, or the empty string for the shard 1/1.
func Parse(value string) (Shard, error) {
	if value == "" {
		return Shard{i: 1, n: 1}, nil
	}
	is, ns, ok := strings.Cut(value, "/")
	i, errI := strconv.Atoi(is)
	n, errN := strconv.Atoi(ns)
	if !ok || errI != nil || errN != nil || is != fmt.Sprint(i) || ns != fmt.Sprint(n) || i < 1 || i > n {
		return Shard{}, fmt.Errorf("the shard %q is not i/n with 1 <= i <= n, such as 2/4", value)
	}
	return Shard{i: i, n: n}, nil
}

// Get the shard of S4QL_TEST_SHARD, and log it if the variable is set. A value that [Parse]
// refuses fails the test, and so does a shard of the variable that has held no subtest by the end
// of the test.
func Get(t testing.TB) Shard {
	t.Helper()
	value := os.Getenv("S4QL_TEST_SHARD")
	s, err := Parse(value)
	if err != nil {
		t.Fatalf("S4QL_TEST_SHARD: %v", err)
	}
	if value != "" {
		t.Logf("S4QL_TEST_SHARD is %v: this run holds its share of the subtests, and the other shards the others", s)
		s.held = new(atomic.Bool)
		t.Cleanup(func() {
			if !s.held.Load() {
				t.Errorf("S4QL_TEST_SHARD is %v, and the shard held no subtest: there are more shards than subtests", s)
			}
		})
	}
	return s
}

// Holds reports whether the subtest at the index of the test's list, from 0, is in the shard.
func (s Shard) Holds(index int) bool {
	if s.n == 0 {
		return true
	}
	holds := index%s.n == s.i-1
	if holds && s.held != nil {
		s.held.Store(true)
	}
	return holds
}

// HoldsByWeight reports for each of the weights, one for each subtest, whether the subtest is in the
// shard. The heaviest is given out first, and each to the shard that has the least weight so far, so
// every shard comes to the same result from the same weights, and a subtest is in exactly one.
func (s Shard) HoldsByWeight(weights []int) []bool {
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(weights[b], weights[a]) })
	i, n := s.Numbers()
	loads := make([]int, n)
	holds := make([]bool, len(weights))
	for _, k := range order {
		lightest := slices.Index(loads, slices.Min(loads))
		loads[lightest] += weights[k]
		holds[k] = lightest == i-1
		if holds[k] && s.held != nil {
			s.held.Store(true)
		}
	}
	return holds
}

// Numbers i and n of the shard, from 1.
func (s Shard) Numbers() (i, n int) {
	return max(s.i, 1), max(s.n, 1)
}

// String of the shard, as i/n.
func (s Shard) String() string {
	if s.n == 0 {
		return "1/1"
	}
	return fmt.Sprintf("%v/%v", s.i, s.n)
}
