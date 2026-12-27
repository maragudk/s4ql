package main

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestParseShard(t *testing.T) {
	tests := []struct {
		in   string
		i, n int
		ok   bool
	}{
		{in: "1/1", i: 1, n: 1, ok: true},
		{in: "3/20", i: 3, n: 20, ok: true},
		{in: "20/20", i: 20, n: 20, ok: true},
		{in: "0/4"},
		{in: "5/4"},
		{in: "1/0"},
		{in: "-1/4"},
		{in: "4"},
		{in: "a/b"},
		{in: "1/4/5"},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("should parse %q, or refuse it", test.in), func(t *testing.T) {
			i, n, err := parseShard(test.in)
			if !test.ok {
				is.True(t, err != nil, "no error")
				return
			}
			is.NotError(t, err)
			is.Equal(t, test.i, i)
			is.Equal(t, test.n, n)
		})
	}
}

func TestSampleOf(t *testing.T) {
	var ms []mutant
	for i := range 5000 {
		ms = append(ms, mutant{Key: fmt.Sprintf("internal/engine/a.go f constant: %v", i)})
	}
	keys := func(ms []mutant) map[string]bool {
		k := map[string]bool{}
		for _, m := range ms {
			k[m.Key] = true
		}
		return k
	}

	t.Run("should keep about the fraction of the mutants", func(t *testing.T) {
		n := len(sampleOf(ms, 0.2, 1))
		is.True(t, n > 900 && n < 1100, fmt.Sprint(n))
	})

	t.Run("should draw the same sample for the same seed, whatever the order, and another for another seed", func(t *testing.T) {
		shuffled := slices.Clone(ms)
		rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		a, b, c := keys(sampleOf(ms, 0.2, 1)), keys(sampleOf(shuffled, 0.2, 1)), keys(sampleOf(ms, 0.2, 2))
		is.Equal(t, len(a), len(b))
		for k := range a {
			is.True(t, b[k], k)
		}
		same := 0
		for k := range a {
			if c[k] {
				same++
			}
		}
		is.True(t, same < len(a)/2, fmt.Sprint(same))
	})

	t.Run("should keep the sample of a fraction in that of a larger one", func(t *testing.T) {
		small, large := keys(sampleOf(ms, 0.1, 7)), keys(sampleOf(ms, 0.3, 7))
		for k := range small {
			is.True(t, large[k], k)
		}
	})

	t.Run("should draw as many as a number above 1 says, or all of fewer, the same whatever the order, and within every larger sample", func(t *testing.T) {
		shuffled := slices.Clone(ms)
		rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		a, b, more, share := keys(sampleOf(ms, 300, 1)), keys(sampleOf(shuffled, 300, 1)), keys(sampleOf(ms, 400, 1)), keys(sampleOf(ms, 0.2, 1))
		is.Equal(t, 300, len(a))
		is.Equal(t, 400, len(more))
		for k := range a {
			is.True(t, b[k] && more[k] && share[k], k)
		}
		is.Equal(t, 5000, len(sampleOf(ms, 5001, 1)))
	})

	t.Run("should keep every mutant with the fraction 1", func(t *testing.T) {
		is.Equal(t, len(ms), len(sampleOf(ms, 1, 3)))
	})
}

func TestNarrow(t *testing.T) {
	for _, f := range []float64{0, -0.5, 1.5, 200.5, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(fmt.Sprintf("should refuse the sample %v", f), func(t *testing.T) {
			_, _, err := narrow(t.TempDir(), nil, nil, choice{sample: f, seed: 1})
			is.True(t, err != nil, "no error")
		})
	}

	root := t.TempDir()
	is.NotError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644))
	var ms []mutant
	eq := map[string]string{}
	for i := range 100 {
		m := mutant{File: "a.go", Key: fmt.Sprintf("a.go f constant: %v", i)}
		if i < 30 {
			m.Key = fmt.Sprintf("a.go f condition: c.bugs.b%v => false", i)
		}
		if i >= 20 && i < 45 {
			eq[m.Key] = "equivalent"
		}
		ms = append(ms, m)
	}

	t.Run("should leave out the mutants to skip and the listed ones before it draws, and count both", func(t *testing.T) {
		got, sel, err := narrow(root, ms, eq, choice{skip: regexp.MustCompile(`bugs\.`), sample: 40, seed: 1})
		is.NotError(t, err)
		is.Equal(t, 40, len(got))
		for _, m := range got {
			is.True(t, !strings.Contains(m.Key, "bugs.") && eq[m.Key] == "", m.Key)
		}
		is.Equal(t, 30, sel.skipped)
		is.Equal(t, 15, sel.listed)
		is.Equal(t, 55, sel.of)
		is.Equal(t, `bugs\.`, sel.skip)
	})

	t.Run("should keep the listed ones when they are to run", func(t *testing.T) {
		got, sel, err := narrow(root, ms, eq, choice{listed: true, sample: 1})
		is.NotError(t, err)
		is.Equal(t, 100, len(got))
		is.Equal(t, 0, sel.skipped+sel.listed)
	})
}

func TestShardOf(t *testing.T) {
	// Mutants of three packages, in files of different sizes, of which some are listed as equivalent.
	var ms []mutant
	eq := map[string]string{}
	for p, files := range map[string][]int{"internal/engine": {57, 3, 120}, "internal/sql/stmt": {41, 1}, ".": {9}} {
		for f, size := range files {
			for j := range size {
				m := mutant{Pkg: p, File: fmt.Sprintf("%v/f%v.go", p, f), Key: fmt.Sprintf("%v/f%v.go g operator: %v", p, f, j)}
				ms = append(ms, m)
				if j%7 == 3 {
					eq[m.Key] = "because"
				}
			}
		}
	}
	for _, n := range []int{1, 2, 3, 4, 7, 20, 300} {
		shards := make([][]mutant, n)
		for i := range n {
			shards[i] = shardOf(ms, eq, i+1, n, 1)
		}

		t.Run(fmt.Sprintf("should split into %v disjoint shards that together hold every mutant", n), func(t *testing.T) {
			seen := map[string]int{}
			for _, s := range shards {
				for _, m := range s {
					seen[m.Key]++
				}
			}
			is.Equal(t, len(ms), len(seen))
			for _, m := range ms {
				is.Equal(t, 1, seen[m.Key], m.Key)
			}
		})

		t.Run(fmt.Sprintf("should give each of %v shards its share of every file and of the listed equivalent mutants, within one", n), func(t *testing.T) {
			type group struct {
				file string
				eq   bool
			}
			total := map[group]int{}
			for _, m := range ms {
				_, isEq := eq[m.Key]
				total[group{m.File, isEq}]++
			}
			for _, s := range shards {
				got := map[group]int{}
				for _, m := range s {
					_, isEq := eq[m.Key]
					got[group{m.File, isEq}]++
				}
				for g, k := range total {
					is.True(t, got[g] == k/n || got[g] == (k+n-1)/n, fmt.Sprintf("%v of %v of %v", got[g], k, g))
				}
			}
		})

		t.Run(fmt.Sprintf("should give each of %v shards the same mutants, whatever the order of the selection", n), func(t *testing.T) {
			shuffled := slices.Clone(ms)
			rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
			for i := range n {
				var want, got []string
				for _, m := range shards[i] {
					want = append(want, m.Key)
				}
				for _, m := range shardOf(shuffled, eq, i+1, n, 1) {
					got = append(got, m.Key)
				}
				is.EqualSlice(t, want, got)
			}
		})
	}

	t.Run("should run a shard in the order of the draw, so that the ones before any point are spread over its files", func(t *testing.T) {
		s := shardOf(ms, eq, 2, 3, 7)
		is.True(t, slices.IsSortedFunc(s, func(a, b mutant) int { return cmp.Compare(drawOf(a.Key, 7), drawOf(b.Key, 7)) }))
	})
}
