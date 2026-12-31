package core_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"unsafe"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestRowTable_Reader(t *testing.T) {
	long := strings.Repeat("x", 300)
	rows := [][]any{
		{1, "a", 0}, {1.0, "a", 1}, {nil, "a", 2}, {0, "b", 3}, {math.Copysign(0, -1), "b", 4}, {"1", "a", 5}, {[]byte("1"), "a", 6},
		{long, long, 7}, {long, long + "y", 8}, {1, "b", 9}, {1 << 53, "a", 10}, {float64(1 << 53), "a", 11}, {1<<53 + 1, "a", 12}, {1, nil, 13}, {1, "a", 14},
	}
	finds := []struct {
		columns []int
		values  []any
		places  []int64
	}{
		{columns: []int{0}, values: []any{1}, places: []int64{0, 1, 9, 13, 14}},
		{columns: []int{0}, values: []any{1.0}, places: []int64{0, 1, 9, 13, 14}},
		{columns: []int{0}, values: []any{0}, places: []int64{3, 4}},
		{columns: []int{0}, values: []any{-1}},
		{columns: []int{0}, values: []any{nil}},
		{columns: []int{0}, values: []any{"1"}, places: []int64{5}},
		{columns: []int{0}, values: []any{[]byte("1")}, places: []int64{6}},
		{columns: []int{0}, values: []any{long}, places: []int64{7, 8}},
		{columns: []int{0}, values: []any{1 << 53}, places: []int64{10, 11}},
		{columns: []int{1, 0}, values: []any{"a", 1}, places: []int64{0, 1, 14}},
		{columns: []int{1, 0}, values: []any{long, long}, places: []int64{7}},
		{columns: []int{1, 0}, values: []any{nil, 1}},
		{places: []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}},
	}
	for _, limit := range []int64{math.MaxInt64, 0, 200} {
		t.Run(fmt.Sprintf("should find the rows that are equal as SQLite compares values, in the order of their arrival, with %d bytes in Go", limit), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			u := &core.SpoolUsage{}
			s, err := d.NewRowTable(u, limit)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			for _, r := range rows {
				is.NotError(t, s.Put(t.Context(), row(r...)))
			}
			is.Equal(t, limit != math.MaxInt64, s.Spilled())
			is.Equal(t, int64(len(rows)), s.Count())
			is.Equal(t, s.Bytes(), u.Bytes)
			for _, f := range finds {
				r, err := s.Reader(t.Context(), f.columns)
				is.NotError(t, err)
				var values []*s4qlpb.Value
				if f.values != nil {
					values = row(f.values...)
				}
				for range 2 {
					var places []int64
					for got, err := range r.Rows(t.Context(), values) {
						is.NotError(t, err)
						places = append(places, got[2].GetInteger())
					}
					is.EqualSlice(t, f.places, places)
				}
			}
			is.Error(t, core.ErrInvalid, s.Put(t.Context(), row(1, "a", 0)))
		})
		t.Run(fmt.Sprintf("should stop to look for the rows of a statement that is canceled, with %d bytes in Go", limit), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewRowTable(nil, limit)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			is.NotError(t, s.Put(t.Context(), row(1)))
			is.NotError(t, s.Put(t.Context(), row(2)))
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			read, err := s.Reader(t.Context(), nil)
			is.NotError(t, err)
			var ended error
			for _, err := range read.Rows(t.Context(), nil) {
				if ended = err; err != nil {
					break
				}
				_, err = s.Reader(ctx, []int{0})
				is.Error(t, context.Canceled, err)
			}
			is.Error(t, core.ErrInvalid, ended)
			_, err = s.Reader(t.Context(), []int{0})
			is.Error(t, core.ErrInvalid, err)
			is.NotError(t, d.Err())
		})
		t.Run(fmt.Sprintf("should read in loops inside each other and end one early, with %d bytes in Go", limit), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewRowTable(nil, limit)
			is.NotError(t, err)
			for i := range 20 {
				is.NotError(t, s.Put(t.Context(), row(i%4, i)))
			}
			all, err := s.Reader(t.Context(), nil)
			is.NotError(t, err)
			first, err := s.Reader(t.Context(), []int{0})
			is.NotError(t, err)
			second, err := s.Reader(t.Context(), []int{0})
			is.NotError(t, err)
			pairs := 0
			for outer, err := range all.Rows(t.Context(), nil) {
				is.NotError(t, err)
				for a, err := range first.Rows(t.Context(), outer[:1]) {
					is.NotError(t, err)
					for b, err := range second.Rows(t.Context(), outer[:1]) {
						is.NotError(t, err)
						is.Equal(t, a[0].GetInteger(), b[0].GetInteger())
						pairs++
						if pairs%3 == 0 {
							break
						}
					}
				}
			}
			is.True(t, pairs > 100)
			is.NotError(t, s.Close(t.Context()))
			is.NotError(t, s.Close(t.Context()))
		})
	}
}

func TestRowReader_Cursor(t *testing.T) {
	for _, limit := range []int64{math.MaxInt64, 0} {
		t.Run(fmt.Sprintf("should give a row for each call beside another cursor, and free the reader when it is closed, also early, with %d bytes in Go", limit), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			s, err := d.NewRowTable(nil, limit)
			is.NotError(t, err)
			for i := range 6 {
				is.NotError(t, s.Put(t.Context(), row(i%2, i)))
			}
			all, err := s.Reader(t.Context(), nil)
			is.NotError(t, err)
			some, err := s.Reader(t.Context(), []int{0})
			is.NotError(t, err)
			next := func(c *core.RowCursor, want int64) {
				t.Helper()
				got, err := c.Next()
				is.NotError(t, err)
				if want < 0 {
					is.True(t, got == nil)
					return
				}
				is.Equal(t, want, got[1].GetInteger())
			}

			outer := all.Cursor(t.Context(), nil)
			next(outer, 0)
			inner := some.Cursor(t.Context(), row(1))
			next(inner, 1)
			next(outer, 1)
			next(inner, 3)
			inner.Close()
			inner.Close()
			next(outer, 2)

			inner = some.Cursor(t.Context(), row(0))
			for _, want := range []int64{0, 2, 4, -1} {
				next(inner, want)
			}
			inner.Close()
			// A cursor that is closed before its first row, and one for a value that no row has.
			some.Cursor(t.Context(), row(1)).Close()
			inner = some.Cursor(t.Context(), row(7))
			next(inner, -1)
			inner.Close()
			next(outer, 3)

			// One that is open while the table closes.
			inner = some.Cursor(t.Context(), row(1))
			next(inner, 1)
			is.NotError(t, s.Close(t.Context()))
			_, err = inner.Next()
			is.Error(t, core.ErrInvalid, err)
			inner.Close()
			outer.Close()
			is.NotError(t, d.Err())
		})
	}
}

func TestRowTable_Put(t *testing.T) {
	t.Run("should charge the rows and the lookups, and give the bytes back at the end", func(t *testing.T) {
		for _, limit := range []int64{math.MaxInt64, 0, 60} {
			d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 1 << 20})
			u := &core.SpoolUsage{}
			s, err := d.NewRowTable(u, limit)
			is.NotError(t, err)
			for i := range 3 {
				is.NotError(t, s.Put(t.Context(), row(i+1)))
				// The number of the row, and its payload of an integer.
				is.Equal(t, int64((i+1)*(8+4)), u.Bytes)
			}
			for range 2 {
				_, err = s.Reader(t.Context(), []int{0})
				is.NotError(t, err)
				// The number again, and a key of nine bytes.
				is.Equal(t, int64(3*(8+4)+3*(8+9)), u.Bytes)
			}
			is.Equal(t, u.Bytes, s.Bytes())
			is.Equal(t, int64(3), u.Rows)
			is.NotError(t, s.Close(t.Context()))
		}
	})
	t.Run("should make room in the budget for the next table at the end", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 40})
		u := &core.SpoolUsage{}
		for range 3 {
			s, err := d.NewRowTable(u, math.MaxInt64)
			is.NotError(t, err)
			for i := range 3 {
				is.NotError(t, s.Put(t.Context(), row(i)))
			}
			is.NotError(t, s.Close(t.Context()))
		}
	})
	t.Run("should keep a text and a blob of its own, and not the long ones that they are a part of", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{})
		s, err := d.NewRowTable(nil, math.MaxInt64)
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Close(t.Context())) }()
		text, blob := strings.Repeat("x", 1000), []byte("yy")
		values := row(text[:1], blob[:1], blob[:0], 7)
		is.NotError(t, s.Put(t.Context(), values))
		blob[0] = 'z'
		values[3].SetInteger(8)
		r, err := s.Reader(t.Context(), nil)
		is.NotError(t, err)
		count := 0
		for got, err := range r.Rows(t.Context(), nil) {
			count++
			is.NotError(t, err)
			is.Equal(t, int64(7), got[3].GetInteger())
			is.Equal(t, "x", got[0].GetText())
			is.True(t, unsafe.StringData(got[0].GetText()) != unsafe.StringData(text))
			is.Equal(t, "y", string(got[1].GetBlob()))
			is.True(t, got[2].HasBlob())
		}
		is.Equal(t, 1, count)
	})
	t.Run("should refuse a row over the limit, and leave the instance serving", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 40})
		s, err := d.NewRowTable(&core.SpoolUsage{}, math.MaxInt64)
		is.NotError(t, err)
		is.NotError(t, s.Put(t.Context(), row(1)))
		is.NotError(t, s.Put(t.Context(), row(2)))
		is.NotError(t, s.Put(t.Context(), row(3)))
		err = s.Put(t.Context(), row(4))
		is.Error(t, core.ErrSpoolLimit, err)
		is.Equal(t, "statement spool size limit exceeded (40 bytes)", err.Error())
		_, lookup := s.Reader(t.Context(), []int{0})
		is.Error(t, core.ErrSpoolLimit, lookup)
		is.NotError(t, s.Close(t.Context()))
		is.NotError(t, d.Err())
	})
}
