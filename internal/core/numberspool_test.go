package core_test

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
)

// TestNumberSpool gives the same random numbers, in several groups, to spools that differ in the bytes that they hold in Go, and
// requires the counts, the refusals, and the order of a [core.ReadSpool] in a database.
func TestNumberSpool(t *testing.T) {
	differences := func(t *testing.T, bug string) (differ, refused, moved, sorted int) {
		t.Helper()
		options := core.Options{SpoolLimit: 900}
		is.True(t, bug == "" || coretest.PlantReadSpool(&options, bug), bug)
		d := newWorld(t).serve(t, "a", options)
		plain := newWorld(t).serve(t, "b", core.Options{SpoolLimit: options.SpoolLimit})
		for seed := range uint64(300) {
			r := rand.New(rand.NewPCG(seed, 1))
			dirs := make([]bool, 1+r.IntN(3))
			for i := range dirs {
				dirs[i] = r.IntN(2) == 0
			}
			all := &core.SpoolUsage{}
			of := &core.SpoolUsage{}
			usage, model := all.Repeated(), of.Repeated()
			s, err := d.NewNumberSpool(dirs, usage, []int64{0, 1 + r.Int64N(600), math.MaxInt64}[seed%3])
			is.NotError(t, err)
			failed := false
			for range 1 + r.IntN(4) {
				if failed {
					break
				}
				m, err := plain.NewReadSpool(t.Context(), dirs, model)
				is.NotError(t, err)
				for range r.IntN(40) {
					key := make([]any, len(dirs))
					for i := range key {
						key[i] = []any{nil, r.IntN(3) - 1, math.Copysign(0, -1), 0.5, 1.0, 1<<53 + 1, float64(1 << 53), 1e300, math.Inf(-1),
							"a", "a\x00", "b", "", []byte("a"), []byte{}, math.MaxInt64, math.MinInt64, 0x1p63, -0x1p63, -0.5}[r.IntN(20)]
					}
					v := []any{r.IntN(2000) - 1000, r.Float64(), math.Copysign(0, -1), -1e300, math.MinInt64}[r.IntN(5)]
					err, want := s.Put(t.Context(), row(key...), row(v)[0]), m.Put(t.Context(), row(key...), row(v))
					is.Equal(t, fmt.Sprint(want), fmt.Sprint(err))
					is.Equal(t, fmt.Sprint(model.Rows, model.Bytes, model.Used), fmt.Sprint(usage.Rows, usage.Bytes, usage.Used))
					if failed = err != nil; failed {
						is.Error(t, core.ErrSpoolLimit, err)
						refused++
						break
					}
				}
				if s.Opened() && seed%3 == 1 {
					moved++
				} else if !s.Opened() {
					sorted++
				}
				var got, want []string
				for !failed {
					n, ok, err := s.Next(t.Context())
					is.NotError(t, err)
					if !ok {
						break
					}
					got = append(got, fmt.Sprintf("%v %x %v", n.Integer, math.Float64bits(n.Real), n.IsReal))
				}
				for !failed {
					row, err := m.Next(t.Context())
					is.NotError(t, err)
					if row == nil {
						break
					}
					want = append(want, fmt.Sprintf("%v %x %v", row[0].GetInteger(), math.Float64bits(row[0].GetReal()), row[0].HasReal()))
				}
				if bug == "" {
					is.Equal(t, strings.Join(want, "\n"), strings.Join(got, "\n"), fmt.Sprint("seed ", seed))
				} else if fmt.Sprint(want) != fmt.Sprint(got) {
					differ++
				}
				is.NotError(t, cmp.Or(s.Reset(t.Context()), m.Close(t.Context())))
				is.True(t, !s.Opened())
				usage.EndRun()
				model.EndRun()
				is.Equal(t, fmt.Sprint(of.Rows, of.Bytes, of.Used), fmt.Sprint(all.Rows, all.Bytes, all.Used))
			}
			is.NotError(t, s.Close(t.Context()))
		}
		return differ, refused, moved, sorted
	}

	t.Run("should give the numbers of each group in the order of their keys as a database does", func(t *testing.T) {
		_, refused, moved, sorted := differences(t, "")
		is.True(t, refused > 20 && moved > 50 && sorted > 200, fmt.Sprint(refused, " ", moved, " ", sorted))
	})
	t.Run("should find the planted bugs", func(t *testing.T) {
		for _, bug := range []string{"numbersSpillLoses", "spoolFirstDirection"} {
			differ, _, _, _ := differences(t, bug)
			is.True(t, differ > 20, fmt.Sprint(bug, ": ", differ))
		}
	})
	t.Run("should refuse a key of another width, what is no number, and a number after the first is read", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		for _, limit := range []int64{0, math.MaxInt64} {
			s, err := d.NewNumberSpool([]bool{false}, nil, limit)
			is.NotError(t, err)
			for _, bad := range []error{s.Put(t.Context(), row(1, 2), row(1)[0]), s.Put(t.Context(), row(1), row("1")[0]), s.Put(t.Context(), row(1), row(nil)[0])} {
				is.Error(t, core.ErrInvalid, bad)
			}
			is.NotError(t, s.Put(t.Context(), row(1), row(1)[0]))
			_, ok, err := s.Next(t.Context())
			is.True(t, ok && err == nil)
			for range 2 {
				_, ok, err = s.Next(t.Context())
				is.True(t, !ok && err == nil)
			}
			is.Error(t, core.ErrInvalid, s.Put(t.Context(), row(1), row(1)[0]))
			is.NotError(t, s.Close(t.Context()))
		}
	})
	t.Run("should not keep what the key and the number hold, and fail once the instance has stopped", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewNumberSpool([]bool{false}, nil, math.MaxInt64)
		is.NotError(t, err)
		first, second := row([]byte("a"), 1), row([]byte("b"), 2)
		is.NotError(t, s.Put(t.Context(), first[:1], first[1]))
		is.NotError(t, s.Put(t.Context(), second[:1], second[1]))
		first[0].GetBlob()[0] = 'c'
		first[1].SetInteger(3)
		n, ok, err := s.Next(t.Context())
		is.NotError(t, err)
		is.True(t, ok)
		is.Equal(t, int64(1), n.Integer)
		is.NotError(t, d.Close(t.Context()))
		_, _, err = s.Next(t.Context())
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrStopped, s.Put(t.Context(), first[:1], first[1]))
		is.NotError(t, s.Close(t.Context()))
		_, err = d.NewNumberSpool([]bool{false}, nil, 0)
		is.True(t, errors.Is(err, core.ErrStopped))
	})
}
