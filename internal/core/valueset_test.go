package core_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
)

func TestValueSet_Add(t *testing.T) {
	// Each value is the same as the one before it only if again is set.
	values := []struct {
		v     any
		again bool
	}{
		{v: 1}, {v: 1.0, again: true}, {v: 1.5}, {v: 0}, {v: math.Copysign(0, -1), again: true}, {v: 0.0, again: true},
		{v: "1"}, {v: []byte("1")}, {v: "a"}, {v: "A"}, {v: "a "}, {v: "a\x00"}, {v: "a\x00b"}, {v: ""}, {v: []byte{}}, {v: []byte{0}},
		{v: 1 << 53}, {v: float64(1 << 53), again: true}, {v: 1<<53 + 1}, {v: math.MaxInt64}, {v: 0x1p63}, {v: math.MinInt64}, {v: -0x1p63, again: true},
		{v: math.Inf(1)}, {v: math.Inf(1), again: true}, {v: math.Inf(-1)}, {v: 5e-324},
		{v: strings.Repeat("x", 300)}, {v: strings.Repeat("x", 300) + "y"}, {v: strings.Repeat("x", 300), again: true}, {v: 1, again: true}, {v: "a", again: true},
	}
	for _, limit := range []int64{math.MaxInt64, 0, 60, 200} {
		t.Run(fmt.Sprintf("should take each value once as SQLite compares values, with %d bytes in Go", limit), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			u := &core.SpoolUsage{}
			s, err := d.NewValueSet(u, limit)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			for i, v := range values {
				for term := range 2 {
					has, err := s.Has(t.Context(), term, row(v.v)[0])
					is.NotError(t, err)
					is.Equal(t, v.again, has, fmt.Sprint(i, " ", v.v))
					added, err := s.Add(t.Context(), term, row(v.v)[0])
					is.NotError(t, err)
					is.Equal(t, !v.again, added, fmt.Sprint(i, " ", v.v))
				}
			}
			is.Equal(t, limit != math.MaxInt64, s.Opened())
			// Reset takes every value of every term, and none comes back.
			is.NotError(t, s.Reset(t.Context()))
			is.True(t, !s.Opened())
			for i, v := range values {
				added, err := s.Add(t.Context(), 0, row(v.v)[0])
				is.NotError(t, err)
				is.Equal(t, !v.again, added, fmt.Sprint(i, " ", v.v))
			}
		})
	}
}

func TestValueSet_limit(t *testing.T) {
	t.Run("should charge the values that it holds, and count the most that it held", func(t *testing.T) {
		for _, limit := range []int64{math.MaxInt64, 0, 30} {
			// An integer of a term takes 26 bytes.
			d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 78})
			u := &core.SpoolUsage{}
			s, err := d.NewValueSet(u, limit)
			is.NotError(t, err)
			for group, n := range []int{2, 3, 1} {
				for i := range n {
					for range 3 {
						_, err := s.Add(t.Context(), 0, row(i)[0])
						is.NotError(t, err)
					}
				}
				is.Equal(t, int64(min(group+2, 3)), u.Rows)
				is.Equal(t, 26*u.Rows, u.Bytes)
				is.NotError(t, s.Reset(t.Context()))
			}
			for i := range 3 {
				_, err := s.Add(t.Context(), i, row(i)[0])
				is.NotError(t, err)
			}
			_, err = s.Add(t.Context(), 1, row(1)[0])
			is.NotError(t, err)
			_, err = s.Add(t.Context(), 1, row(2)[0])
			is.Error(t, core.ErrSpoolLimit, err)
			is.Equal(t, "statement spool size limit exceeded (78 bytes)", err.Error())
			is.True(t, !s.Opened())
			is.NotError(t, s.Close(t.Context()))
			is.NotError(t, d.Err())
		}
	})
	t.Run("should share the budget of the statement with its spools, and give it back at the end", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 60})
		u := &core.SpoolUsage{}
		spool, err := d.NewReadSpool(t.Context(), []bool{false}, u)
		is.NotError(t, err)
		is.NotError(t, spool.Put(t.Context(), row(1), nil))
		s, err := d.NewValueSet(u, math.MaxInt64)
		is.NotError(t, err)
		_, err = s.Add(t.Context(), 0, row(1)[0])
		is.NotError(t, err)
		_, err = s.Add(t.Context(), 0, row(2)[0])
		is.Error(t, core.ErrSpoolLimit, err)
		is.NotError(t, s.Close(t.Context()))
		is.NotError(t, spool.Put(t.Context(), row(2), nil))
		is.NotError(t, spool.Put(t.Context(), row(3), nil))
		is.NotError(t, spool.Close(t.Context()))
	})
}

// TestValueSet_random gives the same values to sets that differ in the bytes that they hold in Go, and
// requires the answers of a map in Go and equal counts.
func TestValueSet_random(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 600})
	var moved, refused int
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 3))
		limits := []int64{math.MaxInt64, 0, r.Int64N(600)}
		var sets []*core.ValueSet
		var usages []*core.SpoolUsage
		for _, limit := range limits {
			u := &core.SpoolUsage{}
			s, err := d.NewValueSet(u, limit)
			is.NotError(t, err)
			sets, usages = append(sets, s), append(usages, u)
		}
		seen := map[string]bool{}
	adds:
		for range 150 {
			if r.IntN(40) == 0 {
				clear(seen)
				for _, s := range sets {
					is.NotError(t, s.Reset(t.Context()))
				}
			}
			term := r.IntN(2)
			var v any = r.IntN(12)
			if term == 1 {
				v = strings.Repeat("b\x00", r.IntN(12))
			}
			key := fmt.Sprintf("%d %q", term, fmt.Sprint(v))
			for i, s := range sets {
				added, err := s.Add(t.Context(), term, row(v)[0])
				if err != nil {
					is.Error(t, core.ErrSpoolLimit, err)
					is.Equal(t, 0, i)
					refused++
					for _, s := range sets[1:] {
						_, err := s.Add(t.Context(), term, row(v)[0])
						is.Error(t, core.ErrSpoolLimit, err)
					}
					break adds
				}
				is.Equal(t, !seen[key], added, key)
				is.Equal(t, usages[0].Rows, usages[i].Rows)
				is.Equal(t, usages[0].Bytes, usages[i].Bytes)
			}
			seen[key] = true
			if sets[2].Opened() {
				moved++
			}
		}
		for _, s := range sets {
			is.NotError(t, s.Close(t.Context()))
		}
	}
	is.True(t, moved > 1000 && refused > 0, fmt.Sprint(moved, " ", refused))
	is.NotError(t, d.Err())
}
