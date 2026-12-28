package bench

import (
	"fmt"
	"math"
	"testing"

	"maragu.dev/is"
)

func close(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestMedian(t *testing.T) {
	t.Run("should give the middle value, or the mean of the two, and leave the values as they are", func(t *testing.T) {
		values := []float64{3, 1, 2}
		is.Equal(t, 2, median(values))
		is.Equal(t, 3, values[0])
		is.Equal(t, 2.5, median([]float64{4, 1, 3, 2}))
		is.Equal(t, 0, median(nil))
	})
}

func TestPercentile(t *testing.T) {
	t.Run("should give the value at the nearest rank only with ten samples above it", func(t *testing.T) {
		var values []float64
		for i := range 1000 {
			values = append(values, float64(i+1))
		}
		is.Equal(t, 500, *percentile(values, 0.5))
		is.Equal(t, 950, *percentile(values, 0.95))
		is.Equal(t, 990, *percentile(values, 0.99))
		is.True(t, percentile(values[:999], 0.99) == nil)
		is.True(t, percentile(values[:19], 0.5) == nil)
		is.Equal(t, 10, *percentile(values[:20], 0.5))
		is.True(t, percentile(nil, 0.5) == nil)
	})
}

func TestUTest(t *testing.T) {
	t.Run("should be exact without ties", func(t *testing.T) {
		// Two samples that do not overlap: 2 of the orders are as extreme, of 6 over 3, 10 over 5.
		is.True(t, close(2.0/20, uTest([]float64{1, 2, 3}, []float64{4, 5, 6})))
		is.True(t, close(2.0/252, uTest([]float64{10, 9, 8, 7, 6}, []float64{1, 2, 3, 4, 5})))
	})

	t.Run("should give the share of the orders that are as extreme, for every order of two small samples", func(t *testing.T) {
		const n, m = 4, 3
		// u of the order in which the bits of set are the places of a.
		u := func(set int) int {
			below, u := 0, 0
			for i := range n + m {
				if set>>i&1 == 1 {
					u += below
				} else {
					below++
				}
			}
			return min(u, n*m-u)
		}
		var sets []int
		for set := range 1 << (n + m) {
			ones := 0
			for i := range n + m {
				ones += set >> i & 1
			}
			if ones == n {
				sets = append(sets, set)
			}
		}
		is.Equal(t, 35, len(sets))
		for _, set := range sets {
			var a, b []float64
			for i := range n + m {
				if set>>i&1 == 1 {
					a = append(a, float64(i))
				} else {
					b = append(b, float64(i))
				}
			}
			extreme := 0
			for _, other := range sets {
				if u(other) <= u(set) {
					extreme++
				}
			}
			is.True(t, close(float64(extreme)/35, uTest(a, b)), fmt.Sprint(a, b))
		}
	})

	t.Run("should find no difference between equal samples, and one between samples with ties that are far apart", func(t *testing.T) {
		is.Equal(t, 1, uTest([]float64{1, 1, 1}, []float64{1, 1, 1}))
		is.Equal(t, 1, uTest(nil, []float64{1}))
		p := uTest([]float64{1, 1, 2, 2, 3, 3, 4, 4}, []float64{11, 11, 12, 12, 13, 13, 14, 14})
		is.True(t, p > 0 && p < 0.001, fmt.Sprint(p))
	})
}
