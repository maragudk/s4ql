package core_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

const sqliteMisuse = 21 // SQLITE_MISUSE

func TestReadSpool(t *testing.T) {
	t.Run("should match SQLite for mixed keys and keep ties in arrival order", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		oracle, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, oracle.Close()) }()
		is.NotError(t, oracle.Exec("create table t(a any,b any) strict"))
		for _, v := range []string{"null", "-1", "1.0", "1", "1.5", "'1'", "''", "x''", "x'00'"} {
			for _, b := range []string{"null", "2", "1", "1"} {
				is.NotError(t, oracle.Exec("insert into t values ("+v+","+b+")"))
			}
		}
		for _, desc := range []bool{false, true} {
			spool, err := d.NewReadSpool(t.Context(), []bool{desc, !desc}, nil)
			is.NotError(t, err)
			i := 0
			for _, v := range []any{nil, -1, 1.0, 1, 1.5, "1", "", []byte{}, []byte{0}} {
				for _, b := range []any{nil, 2, 1, 1} {
					i++
					is.NotError(t, spool.Put(t.Context(), row(v, b), row(i, math.Copysign(0, -1), v, b)))
				}
			}
			order := "a,b desc"
			if desc {
				order = "a desc,b"
			}
			s, err := oracle.Prepare("select rowid from t order by " + order + ",rowid")
			is.NotError(t, err)
			for {
				ok, err := s.Step()
				is.NotError(t, err)
				got, err := spool.Next(t.Context())
				is.NotError(t, err)
				if !ok {
					is.True(t, got == nil)
					break
				}
				is.Equal(t, s.ColumnInt64(0), got[0].GetInteger())
				is.True(t, math.Signbit(got[1].GetReal()))
			}
			is.NotError(t, s.Finalize())
			is.NotError(t, spool.Close(t.Context()))
		}
	})
	t.Run("should accept the last byte and fail only the statement on the next insert", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{SpoolLimit: 17})
		tx, err := startRead(t, d)
		is.NotError(t, err)
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		c, _, _ := s.Handles()
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		is.Equal(t, int64(17), s.Bytes())
		is.Equal(t, int64(1), s.Rows())
		keep, err := s.Candidate(t.Context(), row(0), 1)
		is.NotError(t, err)
		is.True(t, keep)
		is.True(t, errors.Is(s.Put(t.Context(), row(0), row(2)), core.ErrSpoolLimit))
		checkSpoolClosed(t, c)
		is.NotError(t, d.Err())
		_, err = tx.Tables(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.Close(t.Context()))
	})
}

func TestReadSpoolCandidates(t *testing.T) {
	for _, width := range []int{1, 32, core.MaxSpoolKeys} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			dirs := make([]bool, width)
			dirs[width-1] = true
			s, err := d.NewReadSpool(t.Context(), dirs, nil)
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, s.Close(t.Context())) })
			for i, v := range []int{1, 3, 2, 0, 4} {
				args := make([]any, width)
				args[width-1] = v
				key := row(args...)
				keep, err := s.Candidate(t.Context(), key, 2)
				is.NotError(t, err)
				is.Equal(t, i != 3, keep)
				if keep {
					is.NotError(t, s.Put(t.Context(), key, row(v)))
				}
			}
			// A full tie with the last retained key must leave its earlier row in place.
			tie := make([]any, width)
			tie[width-1] = 3
			keep, err := s.Candidate(t.Context(), row(tie...), 2)
			is.NotError(t, err)
			is.True(t, !keep)
			is.Equal(t, int64(2), s.Rows())
			c, put, evict := s.Handles()
			for i := range 2 {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.Equal(t, int64(4-i), got[0].GetInteger())
				if i == 0 {
					for _, stmt := range []*sqlite.Stmt{put, evict} {
						var e *sqlite.Error
						is.True(t, errors.As(stmt.Reset(), &e) && e.Code == sqliteMisuse, "writer still prepared during scan")
					}
				}
			}
			is.NotError(t, s.Close(t.Context()))
			checkSpoolClosed(t, c)
		})
	}
}

func TestReadSpool_Held(t *testing.T) {
	t.Run("should hold a key that is equal to that of a row as SQLite compares values", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewReadSpool(t.Context(), []bool{false, true}, nil)
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Close(t.Context())) }()
		held := func(key ...any) bool {
			t.Helper()
			ok, err := s.Held(t.Context(), row(key...))
			is.NotError(t, err)
			return ok
		}
		is.True(t, !held(nil, nil), "an empty spool")
		for _, key := range [][]any{{nil, 1}, {0.0, nil}, {"a", []byte("a")}, {int64(math.MaxInt64), ""}} {
			is.True(t, !held(key...), fmt.Sprint(key))
			is.NotError(t, s.Put(t.Context(), row(key...), row(1)))
			is.True(t, held(key...), fmt.Sprint(key))
		}
		is.True(t, held(nil, 1.0))
		is.True(t, held(math.Copysign(0, -1), nil))
		for _, key := range [][]any{{nil, nil}, {0, 0}, {nil, 0}, {"A", []byte("a")}, {"a", "a"}, {[]byte("a"), []byte("a")}, {float64(math.MaxInt64), ""}} {
			is.True(t, !held(key...), fmt.Sprint(key))
		}
		is.Equal(t, int64(4), s.Rows())
	})

	for _, width := range []int{0, 1, 31, 32, core.MaxSpoolKeys} {
		t.Run(fmt.Sprintf("should tell keys of %v terms apart by the last one, also after an eviction", width), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewReadSpool(t.Context(), make([]bool, width), nil)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			key := func(last int) []*s4qlpb.Value {
				args := make([]any, width)
				if width > 0 {
					args[width-1] = last
				}
				return row(args...)
			}
			is.NotError(t, s.Put(t.Context(), key(2), nil))
			ok, err := s.Held(t.Context(), key(2))
			is.NotError(t, err)
			is.True(t, ok)
			if width == 0 {
				return
			}
			ok, err = s.Held(t.Context(), key(1))
			is.NotError(t, err)
			is.True(t, !ok)
			keep, err := s.Candidate(t.Context(), key(1), 1)
			is.NotError(t, err)
			is.True(t, keep)
			ok, err = s.Held(t.Context(), key(2))
			is.NotError(t, err)
			is.True(t, !ok)
		})
	}

	t.Run("should refuse a key of another width, a spool that is read or in Go, and an instance that has stopped", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		c, _, _ := s.Handles()
		is.NotError(t, s.Put(t.Context(), row(1), row(1)))
		_, err = s.Held(t.Context(), row(1, 2))
		is.Error(t, core.ErrInvalid, err)
		_, err = s.Held(t.Context(), row(1))
		is.NotError(t, err)
		_, err = s.Next(t.Context())
		is.NotError(t, err)
		_, err = s.Held(t.Context(), row(1))
		is.Error(t, core.ErrInvalid, err)
		is.NotError(t, s.Close(t.Context()))
		checkSpoolClosed(t, c)
		b, err := d.NewBufferedReadSpool(t.Context(), []bool{false}, nil, 1000, func(a, b *s4qlpb.Value) (int, error) { return 0, nil })
		is.NotError(t, err)
		_, err = b.Held(t.Context(), row(1))
		is.Error(t, core.ErrInvalid, err)
		is.NotError(t, b.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
		_, err = s.Held(t.Context(), row(1))
		is.Error(t, core.ErrStopped, err)
	})

	t.Run("should close the spool on a fault of the database", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		c, _, _ := s.Handles()
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		is.NotError(t, c.Exec("drop table spool"))
		_, err = s.Held(t.Context(), row(1))
		is.Error(t, core.ErrLocal, err)
		checkSpoolClosed(t, c)
	})
}

func TestReadSpool_Replace(t *testing.T) {
	negative := math.Copysign(0, -1)
	for _, width := range []int{1, 31, 32, core.MaxSpoolKeys} {
		t.Run(fmt.Sprintf("should replace the row of a key of %v terms in its place", width), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewReadSpool(t.Context(), make([]bool, width), nil)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			key := func(last any) []*s4qlpb.Value {
				args := make([]any, width)
				args[width-1] = last
				return row(args...)
			}
			for _, v := range []float64{1, 0, -1} {
				is.NotError(t, s.Put(t.Context(), key(v), row(v, 1)))
			}
			bytes := s.Bytes()
			var held []*s4qlpb.Value
			is.NotError(t, s.Replace(t.Context(), key(negative), func(row []*s4qlpb.Value) []*s4qlpb.Value {
				held = row
				return nil
			}))
			is.True(t, len(held) == 2 && !math.Signbit(held[0].GetReal()) && held[1].GetInteger() == 1)
			is.NotError(t, s.Replace(t.Context(), key(negative), func([]*s4qlpb.Value) []*s4qlpb.Value { return row(negative, 2) }))
			is.Equal(t, bytes, s.Bytes())
			is.Equal(t, int64(3), s.Rows())
			for _, want := range [][2]float64{{-1, 1}, {negative, 2}, {1, 1}} {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.True(t, got[0].GetReal() == want[0] && math.Signbit(got[0].GetReal()) == math.Signbit(want[0]) && got[1].GetInteger() == int64(want[1]))
			}
		})
	}

	t.Run("should replace the first of two rows of a key alone", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Close(t.Context())) }()
		is.NotError(t, s.Put(t.Context(), row(1), row(2)))
		is.NotError(t, s.Put(t.Context(), row(1), row("a longer row")))
		is.NotError(t, s.Replace(t.Context(), row(1), func([]*s4qlpb.Value) []*s4qlpb.Value { return row(3) }))
		first, err := s.Next(t.Context())
		is.NotError(t, err)
		is.Equal(t, int64(3), first[0].GetInteger())
		second, err := s.Next(t.Context())
		is.NotError(t, err)
		is.Equal(t, "a longer row", second[0].GetText())
	})

	t.Run("should count the bytes that a row has more, refuse a key that it does not hold and a row of fewer bytes, and close on a fault of the database", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		c, _, _ := s.Handles()
		is.NotError(t, s.Put(t.Context(), row(1), row(1)))
		by := func(v any) func([]*s4qlpb.Value) []*s4qlpb.Value {
			return func([]*s4qlpb.Value) []*s4qlpb.Value { return row(v) }
		}
		is.Error(t, core.ErrInvalid, s.Replace(t.Context(), row(2), by(3)))
		bytes := s.Bytes()
		is.NotError(t, s.Replace(t.Context(), row(1), by("long")))
		is.Equal(t, bytes+4, s.Bytes())
		is.Error(t, core.ErrInvalid, s.Replace(t.Context(), row(1), by(3)))
		is.NotError(t, c.Exec("drop table spool"))
		is.Error(t, core.ErrLocal, s.Replace(t.Context(), row(1), by(4)))
		checkSpoolClosed(t, c)
	})
}

func TestReadSpoolSharedCache(t *testing.T) {
	w := newWorld(t)
	a := w.serve(t, "a", core.Options{})
	s, err := a.NewReadSpool(t.Context(), []bool{false}, nil)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Close(t.Context())) }()
	for _, i := range []int{2, 1} {
		is.NotError(t, s.Put(t.Context(), row(i), row(i, make([]byte, 1100000))))
	}
	first, err := s.Next(t.Context())
	is.NotError(t, err)
	is.Equal(t, int64(1), first[0].GetInteger())
	b := w.open(t, "a", core.Options{})
	second, err := s.Next(t.Context())
	is.NotError(t, err)
	is.Equal(t, int64(2), second[0].GetInteger())
	_, err = s.Next(t.Context())
	is.NotError(t, err)
	is.NotError(t, a.Err())
	is.NotError(t, b.Err())
}

func TestReadSpool_Last(t *testing.T) {
	for _, buffer := range []int64{0, 100, 1 << 20} {
		t.Run(fmt.Sprintf("should give the row that Candidate evicts, with a buffer of %v bytes", buffer), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewBufferedReadSpool(t.Context(), []bool{true, false}, nil, buffer, func(a, b *s4qlpb.Value) (int, error) { return cmp.Compare(a.GetInteger(), b.GetInteger()), nil })
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, s.Close(t.Context())) })
			last, err := s.Last(t.Context())
			is.NotError(t, err)
			is.Equal(t, 0, len(last))
			for i, step := range []struct {
				first, second int
				last          int64
			}{{1, 1, 0}, {2, 2, 0}, {1, 1, 2}, {3, 0, 0}, {0, 0, 0}, {2, 2, 5}, {2, 1, 1}} {
				key := row(step.first, step.second)
				keep, err := s.Candidate(t.Context(), key, 3)
				is.NotError(t, err)
				if keep {
					is.NotError(t, s.Put(t.Context(), key, row(i)))
				}
				last, err := s.Last(t.Context())
				is.NotError(t, err)
				is.Equal(t, step.last, last[0].GetInteger(), fmt.Sprint(i))
			}
			var rows []int64
			for {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				if got == nil {
					break
				}
				rows = append(rows, got[0].GetInteger())
			}
			is.EqualSlice(t, []int64{3, 6, 1}, rows)
			_, err = s.Last(t.Context())
			is.True(t, err != nil)
		})
	}
}

func TestReadSpoolEviction(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 40})
	usage := &core.SpoolUsage{Rows: 1, Bytes: 5}
	s, err := d.NewReadSpool(t.Context(), []bool{false, true}, usage)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Close(t.Context())) }()
	for _, tc := range []struct {
		first, second any
		keep          bool
		bytes         int64
	}{
		{[]byte{0, 1}, nil, true, 20},
		{"ø\x00", nil, true, 21},
		{"ø\x00", nil, false, 21},
		{"ø\x00", "é", true, 15},
		{1, 1.5, true, 26},
		{1.0, 1, false, 26},
		{nil, nil, true, 26},
	} {
		key := row(tc.first, tc.second)
		keep, err := s.Candidate(t.Context(), key, 1)
		is.NotError(t, err)
		is.Equal(t, tc.keep, keep)
		if keep {
			is.NotError(t, s.Put(t.Context(), key, nil))
		}
		is.Equal(t, tc.bytes, s.Bytes())
		is.Equal(t, tc.bytes+5, usage.Bytes)
		is.Equal(t, int64(2), usage.Rows)
	}
}

func TestSpoolUsage_Repeated(t *testing.T) {
	t.Run("should give the bytes of each run back to the budget of the statement, and count the run that retained the most", func(t *testing.T) {
		// A row of an integer takes 17 bytes, in Go and in SQLite.
		for _, buffer := range []int64{0, math.MaxInt64} {
			d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 68})
			usage := &core.SpoolUsage{}
			outer, err := d.NewReadSpool(t.Context(), []bool{false}, usage)
			is.NotError(t, err)
			is.NotError(t, outer.Put(t.Context(), row(0), nil))
			part := usage.Repeated()
			for run, tc := range []struct {
				rows  int
				most  int64
				limit bool
			}{{2, 2, false}, {0, 2, false}, {1, 2, false}, {3, 3, false}, {2, 3, false}, {4, 3, true}, {3, 3, false}} {
				var s *core.ReadSpool
				if buffer > 0 {
					s, err = d.NewBufferedReadSpool(t.Context(), []bool{false}, part, buffer, compareTerm)
				} else {
					s, err = d.NewReadSpool(t.Context(), []bool{false}, part)
				}
				is.NotError(t, err)
				for i := range tc.rows {
					err = s.Put(t.Context(), row(i), nil)
					if i == 3 {
						is.Error(t, core.ErrSpoolLimit, err)
						continue
					}
					is.NotError(t, err)
				}
				is.NotError(t, s.Close(t.Context()))
				part.EndRun()
				is.Equal(t, 1+tc.most, usage.Rows, fmt.Sprint("run ", run))
				is.Equal(t, 17*(1+tc.most), usage.Bytes, fmt.Sprint("run ", run))
			}
			// The spool of the statement has the rest of the budget again.
			for i := range 3 {
				is.NotError(t, outer.Put(t.Context(), row(1+i), nil))
			}
			is.Error(t, core.ErrSpoolLimit, outer.Put(t.Context(), row(4), nil))
			is.NotError(t, outer.Close(t.Context()))
			is.NotError(t, d.Err())
		}
	})
}

func TestReadSpoolCandidateErrors(t *testing.T) {
	d := newWorld(t).serve(t, "a", core.Options{})
	s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Close(t.Context())) }()
	_, err = s.Candidate(t.Context(), row(1, 2), 1)
	is.Error(t, core.ErrInvalid, err)
	_, err = s.Candidate(t.Context(), row(1), 0)
	is.Error(t, core.ErrInvalid, err)
	is.NotError(t, s.Close(t.Context()))
	_, err = s.Candidate(t.Context(), row(1), 1)
	is.Error(t, core.ErrInvalid, err)
	is.NotError(t, d.Err())
	is.NotError(t, d.Close(t.Context()))
	_, err = s.Candidate(t.Context(), row(1), 1)
	is.Error(t, core.ErrStopped, err)
}

// Both bindings refuse to close with an outstanding statement. Check the
// connection itself even when the spool reports an earlier error instead.
func checkSpoolClosed(t *testing.T, c *sqlite.Conn) {
	t.Helper()
	var e *sqlite.Error
	err := c.Exec("select 1")
	is.True(t, errors.As(err, &e) && e.Code == sqliteMisuse, "expected SQLITE_MISUSE on a closed connection")
}

func TestReadSpoolClose(t *testing.T) {
	for _, end := range []string{"drain", "cancel before scan", "cancel during scan"} {
		t.Run(end, func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
			is.NotError(t, err)
			c, _, _ := s.Handles()
			is.NotError(t, s.Put(t.Context(), row(1), row(1)))
			_, err = s.Candidate(t.Context(), row(2), 1)
			is.NotError(t, err)
			if end != "cancel before scan" {
				_, err = s.Next(t.Context())
				is.NotError(t, err)
			}
			if end == "drain" {
				_, err = s.Next(t.Context())
				is.NotError(t, err)
			} else {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				is.NotError(t, s.Close(ctx))
			}
			checkSpoolClosed(t, c)
			is.NotError(t, s.Close(t.Context()))
		})
	}
}

func TestReadSpoolCloseOnError(t *testing.T) {
	for _, test := range []struct{ step, fault string }{
		{"prepare eviction", "drop table spool"},
		{"step eviction", "create trigger fail before delete on spool begin select raise(abort,'fail'); end"},
		{"insert", "drop table spool"},
		{"commit", "rollback"},
		{"prepare scan", "drop table spool"},
		{"decode", "update spool set body=x'ff'"},
	} {
		t.Run(test.step, func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
			is.NotError(t, err)
			c, _, _ := s.Handles()
			is.NotError(t, s.Put(t.Context(), row(1), row(1)))
			if test.step != "prepare eviction" {
				_, err = s.Candidate(t.Context(), row(2), 1)
				is.NotError(t, err)
			}
			is.NotError(t, c.Exec(test.fault))
			switch test.step {
			case "prepare eviction", "step eviction":
				_, err = s.Candidate(t.Context(), row(0), 1)
			case "insert":
				err = s.Put(t.Context(), row(2), nil)
			default:
				_, err = s.Next(t.Context())
			}
			is.Error(t, core.ErrLocal, err)
			checkSpoolClosed(t, c)
			is.NotError(t, s.Close(t.Context()))
		})
	}
}

func TestReturningSpool(t *testing.T) {
	// Rows of 12, 1014, 8, 12, and 15 bytes, each with eight for its number.
	rows := [][]*s4qlpb.Value{row(1), row(make([]byte, 1000)), row(), row(2), row("abc")}
	sizes := []int64{12, 1014, 8, 12, 15}

	t.Run("should give the same rows, order, and usage wherever the rows are, and open a database only past the memory", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		// One byte under, at, and one over the size of each number of rows, none and all among them.
		memories, total := []int64{0, math.MaxInt64}, int64(0)
		for _, n := range sizes {
			total += n
			memories = append(memories, total-1, total, total+1)
		}
		for _, memory := range memories {
			usage := &core.SpoolUsage{}
			s, err := d.NewReturningSpool(usage, memory)
			is.NotError(t, err)
			var used int64
			for i, r := range rows {
				is.NotError(t, s.Put(t.Context(), nil, r))
				used += sizes[i]
				is.Equal(t, used > memory, s.Opened(), fmt.Sprint(memory, " ", i))
				is.Equal(t, used, s.Bytes())
				is.Equal(t, used, usage.Bytes)
				is.Equal(t, int64(i+1), usage.Rows)
			}
			is.NotError(t, s.SealReturning(t.Context()))
			is.Error(t, core.ErrInvalid, s.Put(t.Context(), nil, row(1)))
			for i := range rows {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.True(t, got != nil)
				is.Equal(t, fmt.Sprint(rows[i]), fmt.Sprint(got))
			}
			for range 2 {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.True(t, got == nil)
			}
			is.True(t, !s.Opened())
			is.Equal(t, total, usage.Bytes)
		}
	})

	t.Run("should give the rows in reverse, wherever they are, with the planted fault that reverses rows that tie", func(t *testing.T) {
		options := core.Options{}
		is.True(t, coretest.PlantReadSpool(&options, "spoolReverseTies"))
		d := newWorld(t).serve(t, "a", options)
		for _, memory := range []int64{0, 12, math.MaxInt64} {
			s, err := d.NewReturningSpool(&core.SpoolUsage{}, memory)
			is.NotError(t, err)
			for _, r := range rows {
				is.NotError(t, s.Put(t.Context(), nil, r))
			}
			is.NotError(t, s.SealReturning(t.Context()))
			for i := range rows {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.Equal(t, fmt.Sprint(rows[len(rows)-1-i]), fmt.Sprint(got))
			}
			is.NotError(t, s.Close(t.Context()))
		}
	})

	t.Run("should refuse the same row under a limit wherever the rows are, also one below the memory", func(t *testing.T) {
		for limit := int64(1); limit <= 1064; limit += 7 {
			d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: limit})
			for _, memory := range []int64{0, 12, 1026, math.MaxInt64} {
				usage := &core.SpoolUsage{}
				s, err := d.NewReturningSpool(usage, memory)
				is.NotError(t, err)
				fits, used := int64(0), int64(0)
				for i, r := range rows {
					err = s.Put(t.Context(), nil, r)
					if used+sizes[i] > limit {
						is.Error(t, core.ErrSpoolLimit, err)
						is.Equal(t, fmt.Sprintf("%v (%v bytes)", core.ErrSpoolLimit, limit), err.Error())
						break
					}
					is.NotError(t, err)
					fits++
					used += sizes[i]
				}
				is.Equal(t, fits, usage.Rows)
				is.Equal(t, used, usage.Bytes)
				is.NotError(t, s.Close(t.Context()))
				is.True(t, !s.Opened())
			}
			is.NotError(t, d.Close(t.Context()))
		}
	})

	t.Run("should give nothing and take nothing after a close, wherever the rows are", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		for _, memory := range []int64{0, math.MaxInt64} {
			for _, sealed := range []bool{false, true} {
				s, err := d.NewReturningSpool(nil, memory)
				is.NotError(t, err)
				is.NotError(t, s.Put(t.Context(), nil, row(1)))
				is.NotError(t, s.Put(t.Context(), nil, row(2)))
				if sealed {
					is.NotError(t, s.SealReturning(t.Context()))
					_, err := s.Next(t.Context())
					is.NotError(t, err)
				}
				is.NotError(t, s.Close(t.Context()))
				is.True(t, !s.Opened())
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.True(t, got == nil)
				is.Error(t, core.ErrInvalid, s.Put(t.Context(), nil, row(3)))
				is.Error(t, core.ErrInvalid, s.SealReturning(t.Context()))
			}
		}
	})

	t.Run("should give a row as it was put, wherever the rows are, and nothing before the seal", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		for _, memory := range []int64{0, 12, math.MaxInt64} {
			s, err := d.NewReturningSpool(nil, memory)
			is.NotError(t, err)
			b := []byte("glitter")
			r := row(b)
			is.NotError(t, s.Put(t.Context(), nil, r))
			_, err = s.Next(t.Context())
			is.Error(t, core.ErrInvalid, err)
			clear(b)
			clear(r)
			is.NotError(t, s.Put(t.Context(), nil, row(2)))
			is.NotError(t, s.SealReturning(t.Context()))
			got, err := s.Next(t.Context())
			is.NotError(t, err)
			is.Equal(t, fmt.Sprint(row([]byte("glitter"))), fmt.Sprint(got))
			is.NotError(t, s.Close(t.Context()))
		}
	})

	t.Run("should refuse to seal a spool that holds a sort", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		for _, descending := range [][]bool{nil, {false}} {
			for _, limit := range []int64{0, math.MaxInt64} {
				s, err := d.NewBufferedReadSpool(t.Context(), descending, nil, limit, compareTerm)
				is.NotError(t, err)
				is.Error(t, core.ErrInvalid, s.SealReturning(t.Context()))
				is.NotError(t, s.Close(t.Context()))
			}
		}
	})

	t.Run("should refuse a new spool and a row on an instance that has stopped, and still give the rows of a sealed one", func(t *testing.T) {
		for _, memory := range []int64{0, math.MaxInt64} {
			d := newWorld(t).serve(t, "a", core.Options{})
			sealed, err := d.NewReturningSpool(nil, memory)
			is.NotError(t, err)
			is.NotError(t, sealed.Put(t.Context(), nil, row(1)))
			is.NotError(t, sealed.SealReturning(t.Context()))
			open, err := d.NewReturningSpool(nil, memory)
			is.NotError(t, err)
			is.NotError(t, open.Put(t.Context(), nil, row(1)))
			is.NotError(t, d.Close(t.Context()))
			is.Error(t, core.ErrStopped, open.Put(t.Context(), nil, row(2)))
			is.NotError(t, open.Close(t.Context()))
			_, err = d.NewReturningSpool(nil, memory)
			is.Error(t, core.ErrStopped, err)
			got, err := sealed.Next(t.Context())
			is.NotError(t, err)
			is.Equal(t, fmt.Sprint(row(1)), fmt.Sprint(got))
			is.NotError(t, sealed.Close(t.Context()))
		}
	})
}
