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
