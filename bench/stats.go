package bench

import (
	"math"
	"slices"
)

// median of the values, which it does not change, and 0 for none.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	s := sortedCopy(values)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// percentile q, between 0 and 1, of the sorted values by the nearest rank, or nil if there are too few
// for one: fewer than ten above it.
func percentile(sorted []float64, q float64) *float64 {
	n := len(sorted)
	rank := int(math.Ceil(q * float64(n)))
	if n-rank < 10 {
		return nil
	}
	return new(sorted[max(rank, 1)-1])
}

// uTest gives the two-sided p-value of the Mann-Whitney U test: the probability of a difference in
// rank at least as large as that of a and b, if both come from one distribution. It assumes nothing
// about the shape of the distribution. Without ties, and for up to 50 values each, it is exact, and
// otherwise it uses the normal approximation with the corrections for ties and for continuity.
// It is 1 if either is empty.
func uTest(a, b []float64) float64 {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return 1
	}
	type value struct {
		v    float64
		ofA  bool
		rank float64
	}
	var all []value
	for _, v := range a {
		all = append(all, value{v: v, ofA: true})
	}
	for _, v := range b {
		all = append(all, value{v: v})
	}
	slices.SortFunc(all, func(x, y value) int {
		switch {
		case x.v < y.v:
			return -1
		case x.v > y.v:
			return 1
		}
		return 0
	})
	// Values that tie share the mean of their ranks.
	ties := 0.0
	for i := 0; i < len(all); {
		j := i
		for j < len(all) && all[j].v == all[i].v {
			j++
		}
		for k := i; k < j; k++ {
			all[k].rank = float64(i+1+j) / 2
		}
		t := float64(j - i)
		ties += t*t*t - t
		i = j
	}
	u := -float64(n*(n+1)) / 2
	for _, v := range all {
		if v.ofA {
			u += v.rank
		}
	}
	u = min(u, float64(n*m)-u)
	if ties == 0 && n <= 50 && m <= 50 {
		return min(1, 2*uAtMost(n, m, int(u)))
	}
	total := float64(n + m)
	variance := float64(n*m) / 12 * (total + 1 - ties/(total*(total-1)))
	if variance <= 0 {
		return 1
	}
	z := max(0, float64(n*m)/2-u-0.5) / math.Sqrt(variance)
	return math.Erfc(z / math.Sqrt2)
}

// uAtMost is the probability that U of n and m values without ties is at most u, if every order of
// them is as likely.
func uAtMost(n, m, u int) float64 {
	// ways[j][k] is the number of orders of i values of the one and j of the other with U = k, for i
	// from 0 to n. The last value of an order is one of the first kind, with all j below it, or one of
	// the second.
	ways := make([][]float64, m+1)
	for j := range ways {
		ways[j] = make([]float64, n*m+1)
		ways[j][0] = 1
	}
	for range n {
		next := make([][]float64, m+1)
		for j := range next {
			next[j] = make([]float64, n*m+1)
			for k := range next[j] {
				if k >= j {
					next[j][k] = ways[j][k-j]
				}
				if j > 0 {
					next[j][k] += next[j-1][k]
				}
			}
		}
		ways = next
	}
	below, all := 0.0, 0.0
	for k, w := range ways[m] {
		all += w
		if k <= u {
			below += w
		}
	}
	return below / all
}

func sortedCopy(values []float64) []float64 {
	return slices.Sorted(slices.Values(values))
}
