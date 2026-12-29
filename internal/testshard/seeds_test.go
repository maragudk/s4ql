package testshard_test

import (
	"sync"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/testshard"
)

func TestSeeds(t *testing.T) {
	for _, n := range []uint64{0, 1, 24, 25, 26, 130} {
		t.Run("should run each number once and give the results in order", func(t *testing.T) {
			var mu sync.Mutex
			ran := map[uint64]int{}
			results := testshard.Seeds(t, n, func(t *testing.T, k uint64) uint64 {
				t.Helper()
				mu.Lock()
				defer mu.Unlock()
				ran[k]++
				return k * k
			})
			is.Equal(t, int(n), len(results))
			is.Equal(t, int(n), len(ran))
			for k, result := range results {
				is.Equal(t, uint64(k*k), result)
				is.Equal(t, 1, ran[uint64(k)])
			}
		})
	}
}

func TestAhead(t *testing.T) {
	tests := []struct {
		name          string
		n, asked, ran uint64
	}{
		{name: "should run nothing when nothing is asked for", n: 100, asked: 0, ran: 0},
		{name: "should run only the first when one is asked for", n: 100, asked: 1, ran: 1},
		{name: "should run none ahead of the first 8", n: 100, asked: 8, ran: 8},
		{name: "should run 8 at once from the ninth", n: 100, asked: 9, ran: 16},
		{name: "should run no more while the results of a group last", n: 100, asked: 16, ran: 16},
		{name: "should run the next group after them", n: 100, asked: 17, ran: 24},
		{name: "should run no number past the last", n: 11, asked: 9, ran: 11},
		{name: "should run a last group of one", n: 17, asked: 17, ran: 17},
		{name: "should run all of fewer than 8", n: 3, asked: 3, ran: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			ran := map[uint64]int{}
			ahead := testshard.Ahead(t, test.n, func(t *testing.T, k uint64) uint64 {
				t.Helper()
				mu.Lock()
				defer mu.Unlock()
				ran[k]++
				return k*k + 1
			})
			for k := range test.asked {
				is.Equal(t, k*k+1, ahead(k))
			}
			is.Equal(t, int(test.ran), len(ran))
			for k := range test.ran {
				is.Equal(t, 1, ran[k])
			}
		})
	}
}
