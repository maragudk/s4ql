package core_test

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
)

var errKinds = errors.New("two types in one term")

// compareTerm orders NULL first, and then integers or texts. It fails for one of each.
func compareTerm(a, b *s4qlpb.Value) (int, error) {
	switch {
	case a.HasNull() || b.HasNull():
		rank := map[bool]int{false: 1}
		return rank[a.HasNull()] - rank[b.HasNull()], nil
	case a.WhichKind() != b.WhichKind():
		return 0, errKinds
	}
	return cmp.Or(cmp.Compare(a.GetInteger(), b.GetInteger()), strings.Compare(a.GetText(), b.GetText())), nil
}

func inDatabase(s *core.ReadSpool) bool {
	c, _, _ := s.Handles()
	return c != nil
}

// TestBufferedReadSpool gives the same random rows to spools that differ in the bytes that they hold
// in Go, and requires the same decisions, counts, refusals, and rows at every step, also with each
// planted fault of the order and the eviction, which gives other rows than without it.
func TestBufferedReadSpool(t *testing.T) {
	clean := bufferedReadSpools(t, "")
	for _, bug := range []string{"spoolReverseTies", "spoolFirstDirection", "spoolEvictBest", "spoolFirstTerm"} {
		differ := 0
		for seed, rows := range bufferedReadSpools(t, bug) {
			if rows != clean[seed] {
				differ++
			}
		}
		is.True(t, differ > 20, fmt.Sprint(bug, ": ", differ))
	}
}

// bufferedReadSpools runs [TestBufferedReadSpool] with the planted fault bug, or with none, and gives what
// each seed read.
func bufferedReadSpools(t *testing.T, bug string) []string {
	t.Helper()
	const spoolLimit = 1000
	options := core.Options{SpoolLimit: spoolLimit}
	is.True(t, bug == "" || coretest.PlantReadSpool(&options, bug), bug)
	d := newWorld(t).serve(t, "a", options)
	var read []string
	var refused, evicted, spilled, spilledHeap int
	for seed := range uint64(400) {
		r := rand.New(rand.NewPCG(seed, 1))
		dirs := make([]bool, r.IntN(4))
		for i := range dirs {
			dirs[i] = r.IntN(2) == 0
		}
		var n int64
		if r.IntN(2) == 0 {
			n = 1 + r.Int64N(6)
		}
		limits := []int64{0, 1 + r.Int64N(spoolLimit), math.MaxInt64}
		var spools []*core.ReadSpool
		var usages []*core.SpoolUsage
		for _, limit := range limits {
			u := &core.SpoolUsage{}
			s, err := d.NewBufferedReadSpool(t.Context(), dirs, u, limit, compareTerm)
			is.NotError(t, err)
			is.Equal(t, limit == 0, inDatabase(s))
			spools, usages = append(spools, s), append(usages, u)
		}
		// answers of the three spools to one call must be the same.
		same := func(what string, call func(s *core.ReadSpool) string) string {
			t.Helper()
			var first string
			for i, s := range spools {
				got := fmt.Sprint(call(s), " ", s.Rows(), " ", s.Bytes(), " ", usages[i].Rows, " ", usages[i].Bytes, " ", usages[i].Used, " ", s.KeyLimit(n))
				if i == 0 {
					first = got
				}
				is.Equal(t, first, got, fmt.Sprint(bug, " seed ", seed, ", ", what, ", limit ", limits[i]))
			}
			return first
		}
		var failed bool
		for i := range r.IntN(25) {
			key := make([]any, len(dirs))
			for j := range key {
				switch {
				case r.IntN(4) == 0:
				case j == 1:
					key[j] = strings.Repeat("a\x00", r.IntN(4))
				default:
					key[j] = r.IntN(4) - 2
				}
			}
			keep := true
			if n > 0 {
				full := spools[0].Rows() == n
				got := same("candidate", func(s *core.ReadSpool) string {
					var err error
					keep, err = s.Candidate(t.Context(), row(key...), n)
					return fmt.Sprint(keep, err)
				})
				if full && strings.HasPrefix(got, "true") {
					evicted++
				}
			}
			if !keep {
				continue
			}
			before := inDatabase(spools[1])
			pad := make([]byte, r.IntN(100))
			got := same("put", func(s *core.ReadSpool) string {
				return fmt.Sprint(s.Put(t.Context(), row(key...), row(append([]any{i, math.Copysign(0, -1), pad}, key...)...)))
			})
			if failed = !strings.HasPrefix(got, "<nil>"); failed {
				refused++
				break
			}
			is.Equal(t, before || spools[1].Bytes() > limits[1], inDatabase(spools[1]))
			if !before && inDatabase(spools[1]) {
				spilled++
				if n > 0 && int64(i) >= n {
					spilledHeap++
				}
			}
			is.True(t, !inDatabase(spools[2]))
		}
		var rows strings.Builder
		for !failed {
			got := same("next", func(s *core.ReadSpool) string {
				row, err := s.Next(t.Context())
				var b strings.Builder
				for _, v := range row {
					fmt.Fprintf(&b, "%v %v %x %q %x,", v.WhichKind(), v.GetInteger(), math.Float64bits(v.GetReal()), v.GetText(), v.GetBlob())
				}
				return fmt.Sprint(b.String(), row == nil, err)
			})
			failed = strings.HasPrefix(got, "true")
			fmt.Fprintln(&rows, got)
		}
		read = append(read, rows.String())
		for _, s := range spools {
			is.NotError(t, s.Close(t.Context()))
		}
	}
	is.True(t, bug != "" || refused > 20 && evicted > 100 && spilled > 50 && spilledHeap > 5, fmt.Sprint(refused, evicted, spilled, spilledHeap))
	is.NotError(t, d.Err())
	return read
}

// TestBufferedReadSpool_Held looks for the rows of a key and replaces them in spools that differ in the bytes that they hold
// in Go, and requires the same answers, counts, and rows, and other ones with each planted fault.
func TestBufferedReadSpool_Held(t *testing.T) {
	differences := func(t *testing.T, bug string) (differ, held, replaced, evicted, moved int) {
		t.Helper()
		options := core.Options{SpoolLimit: 1500}
		is.True(t, bug == "" || coretest.PlantReadSpool(&options, bug), bug)
		d := newWorld(t).serve(t, "a", options)
		for seed := range uint64(400) {
			r := rand.New(rand.NewPCG(seed, 5))
			dirs := make([]bool, 1+r.IntN(3))
			for i := range dirs {
				dirs[i] = r.IntN(2) == 0
			}
			var n int64
			if r.IntN(2) == 0 {
				n = 1 + r.Int64N(6)
			}
			limits := []int64{0, 1 + r.Int64N(600), math.MaxInt64}
			var logs [3]strings.Builder
			for i, limit := range limits {
				r := rand.New(rand.NewPCG(seed, 6))
				u := &core.SpoolUsage{}
				s, err := d.NewBufferedReadSpool(t.Context(), dirs, u, limit, compareKinds)
				is.NotError(t, err)
				log := &logs[i]
				failed := false
				for at := range r.IntN(40) {
					key := make([]any, len(dirs))
					for j := range key {
						key[j] = []any{nil, 1, 1.0, 0, 0.0, math.Copysign(0, -1), 2, 1<<53 + 1, float64(1 << 53), "a", "a\x00", "", []byte("a"), []byte{}, strings.Repeat("x", 70), strings.Repeat("x", 71)}[r.IntN(16)]
					}
					again := r.IntN(8) == 0
					ok, err := s.Held(t.Context(), row(key...))
					is.NotError(t, err)
					fmt.Fprintln(log, "held", ok)
					if ok {
						held++
						err := s.Replace(t.Context(), row(key...), func(row []*s4qlpb.Value) []*s4qlpb.Value {
							fmt.Fprintln(log, "replace", texts(row))
							if at%2 == 0 {
								return nil
							}
							replaced++
							row[0].SetText(row[0].GetText() + "+")
							return row
						})
						fmt.Fprintln(log, err, s.Rows(), s.Bytes(), u.Rows, u.Bytes)
						if err != nil {
							failed = true
							break
						}
						if !again {
							continue
						}
					}
					if n > 0 {
						full := s.Rows() == n
						keep, err := s.Candidate(t.Context(), row(key...), n)
						is.NotError(t, err)
						fmt.Fprintln(log, "candidate", keep)
						if !keep {
							continue
						}
						if full {
							evicted++
						}
					}
					err = s.Put(t.Context(), row(key...), row(append([]any{fmt.Sprint(at)}, key...)...))
					fmt.Fprintln(log, err, s.Rows(), s.Bytes(), u.Rows, u.Bytes)
					if err != nil {
						failed = true
						break
					}
				}
				if i == 1 && inDatabase(s) {
					moved++
				}
				for !failed {
					row, err := s.Next(t.Context())
					is.NotError(t, err)
					if row == nil {
						break
					}
					fmt.Fprintln(log, texts(row))
				}
				is.NotError(t, s.Close(t.Context()))
			}
			for i := range limits[1:] {
				if bug == "" {
					is.Equal(t, logs[0].String(), logs[i+1].String(), fmt.Sprint("seed ", seed, ", limit ", limits[i+1]))
				} else if logs[0].String() != logs[i+1].String() {
					differ++
				}
			}
		}
		return differ, held, replaced, evicted, moved
	}
	_, held, replaced, evicted, moved := differences(t, "")
	is.True(t, held > 1000 && replaced > 500 && evicted > 500 && moved > 100, fmt.Sprint(held, " ", replaced, " ", evicted, " ", moved))
	for _, bug := range []string{"spoolHeldBits", "spoolHeldHash", "spoolSpillLoses", "spoolSpillTwice"} {
		differ, _, _, _, _ := differences(t, bug)
		is.True(t, differ > 20, fmt.Sprint(bug, ": ", differ))
	}
}

// texts of the values of a row, with the sign of a zero.
func texts(row []*s4qlpb.Value) string {
	var b strings.Builder
	for _, v := range row {
		fmt.Fprintf(&b, "%v %v %x %q %x,", v.WhichKind(), v.GetInteger(), math.Float64bits(v.GetReal()), v.GetText(), v.GetBlob())
	}
	return b.String()
}

// compareKinds orders NULL, the numbers, the texts, and the blobs, as SQLite does for the numbers of the tests.
func compareKinds(a, b *s4qlpb.Value) (int, error) {
	rank := func(v *s4qlpb.Value) int {
		switch {
		case v.HasNull():
			return 0
		case v.HasText():
			return 2
		case v.HasBlob():
			return 3
		}
		return 1
	}
	number := func(v *s4qlpb.Value) *big.Float {
		if v.HasReal() {
			return big.NewFloat(v.GetReal())
		}
		return new(big.Float).SetInt64(v.GetInteger())
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), number(a).Cmp(number(b)), strings.Compare(a.GetText(), b.GetText()), bytes.Compare(a.GetBlob(), b.GetBlob())), nil
}

// TestReadSpool_Bytes gives a spool values of every size, and requires the bytes that their encoding takes.
func TestBufferedReadSpool_Replace(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{})
	for _, limit := range []int64{math.MaxInt64, 0} {
		s, err := d.NewBufferedReadSpool(t.Context(), []bool{false}, nil, limit, compareTerm)
		is.NotError(t, err)
		// The key and the row are one slice.
		first := row(1)
		is.NotError(t, s.Put(t.Context(), first, first))
		is.NotError(t, s.Replace(t.Context(), row(1), func(held []*s4qlpb.Value) []*s4qlpb.Value {
			held[0] = row(2)[0]
			return nil
		}))
		held, err := s.Held(t.Context(), row(1))
		is.NotError(t, err)
		is.True(t, held)
		got, err := s.Next(t.Context())
		is.NotError(t, err)
		is.Equal(t, texts(row(1)), texts(got), "a row that is not replaced is changed")
		is.Equal(t, texts(row(1)), texts(first), "the key is changed")
		is.NotError(t, s.Close(t.Context()))
	}
}

func TestReadSpool_Bytes(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{})
	s, err := d.NewBufferedReadSpool(t.Context(), nil, nil, math.MaxInt64, compareTerm)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Close(t.Context())) }()
	rows := [][]*s4qlpb.Value{nil, {}, row(nil, 0, "", []byte{}), {expr.OpenZero(), expr.OpenZero()}, row(0.0, math.Copysign(0, -1), math.Inf(1)), {nil}, {{}}}
	for shift := range 64 {
		n := int64(1) << shift
		rows = append(rows, row(n, n-1, -n, -n-1, float64(n)))
	}
	for _, n := range []int{1, 125, 126, 127, 128, 129, 16381, 16382, 16383, 16384, 16385} {
		rows = append(rows, row(strings.Repeat("x", n), make([]byte, n)), row(strings.Repeat("x", n)), row(make([]byte, n)))
	}
	for _, values := range rows {
		before := s.Bytes()
		is.NotError(t, s.Put(t.Context(), nil, values))
		is.Equal(t, before+8+int64(proto.Size(s4qlpb.Row_builder{Values: values}.Build())), s.Bytes(), texts(values))
	}
}

func TestBufferedReadSpool_limit(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{})
	// A row of one integer key and no values takes 17 bytes.
	for _, tc := range []struct {
		limit int64
		moved []bool
	}{{33, []bool{false, true}}, {34, []bool{false, false}}, {35, []bool{false, false}}, {16, []bool{true, true}}, {17, []bool{false, true}}} {
		s, err := d.NewBufferedReadSpool(t.Context(), []bool{false}, nil, tc.limit, compareTerm)
		is.NotError(t, err)
		for i, moved := range tc.moved {
			is.NotError(t, s.Put(t.Context(), row(-i), nil))
			is.Equal(t, moved, inDatabase(s), fmt.Sprint(tc.limit))
		}
		for range tc.moved {
			got, err := s.Next(t.Context())
			is.NotError(t, err)
			is.True(t, got != nil && len(got) == 0)
		}
		got, err := s.Next(t.Context())
		is.NotError(t, err)
		is.True(t, got == nil)
	}
}

func TestBufferedReadSpool_errors(t *testing.T) {
	const big = 1 << 20
	d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 100})
	open := func() *core.ReadSpool {
		s, err := d.NewBufferedReadSpool(t.Context(), []bool{false}, nil, big, compareTerm)
		is.NotError(t, err)
		return s
	}
	t.Run("should fail on a term of two types, and not order it", func(t *testing.T) {
		s := open()
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		is.NotError(t, s.Put(t.Context(), row("a"), nil))
		_, err := s.Next(t.Context())
		is.Error(t, errKinds, err)
		s = open()
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		_, err = s.Candidate(t.Context(), row("a"), 1)
		is.Error(t, errKinds, err)
		s = open()
		for _, v := range []any{1, 3} {
			is.NotError(t, s.Put(t.Context(), row(v), nil))
		}
		keep, err := s.Candidate(t.Context(), row(2), 2)
		is.NotError(t, err)
		is.True(t, keep)
		is.Error(t, errKinds, s.Put(t.Context(), row("a"), nil))
	})
	t.Run("should take no row after the first Next or after the end", func(t *testing.T) {
		s := open()
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		_, err := s.Next(t.Context())
		is.NotError(t, err)
		is.Error(t, core.ErrInvalid, s.Put(t.Context(), row(1), nil))
		_, err = s.Candidate(t.Context(), row(1), 1)
		is.Error(t, core.ErrInvalid, err)
		is.NotError(t, s.Close(t.Context()))
		is.Error(t, core.ErrInvalid, s.Put(t.Context(), row(1), nil))
		got, err := s.Next(t.Context())
		is.NotError(t, err)
		is.True(t, got == nil)
	})
	t.Run("should limit a key to the bytes that the statement has left, and refuse one as long", func(t *testing.T) {
		s := open()
		is.Equal(t, int64(100), s.KeyLimit(0))
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		is.Equal(t, int64(83), s.KeyLimit(0))
		is.Equal(t, int64(83), s.KeyLimit(2))
		is.Equal(t, int64(100), s.KeyLimit(1))
		keep, err := s.Candidate(t.Context(), row(0), 1)
		is.NotError(t, err)
		is.True(t, keep)
		is.Error(t, core.ErrSpoolLimit, s.Put(t.Context(), row(strings.Repeat("a", 100)), nil))
		wide, err := newWorld(t).serve(t, "b", core.Options{SpoolLimit: 1 << 40}).NewReadSpool(t.Context(), nil, nil)
		is.NotError(t, err)
		is.Equal(t, int64(1_000_000_000), wide.KeyLimit(0))
		is.NotError(t, wide.Close(t.Context()))
	})
	is.NotError(t, d.Err())
}
