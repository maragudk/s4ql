//go:build cgo

package core_test

import (
	"errors"
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

func TestReadSpoolFaults(t *testing.T) {
	for _, op := range []faultvfs.Op{faultvfs.Open, faultvfs.Read, faultvfs.Write} {
		for after := 0; ; after++ {
			var failed bool
			t.Run(fmt.Sprintf("op%d/after%d", op, after), func(t *testing.T) {
				v, err := faultvfs.New()
				is.NotError(t, err)
				t.Cleanup(func() { is.NotError(t, v.Close()) })
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{VFS: v.Name()})
				v.Fail(faultvfs.Fault{Ops: op, Files: faultvfs.Temp, After: after, Times: 1})
				s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
				is.NotError(t, err)
				c, _, _ := s.Handles()
				is.NotError(t, s.SmallCache())
				for _, i := range []int{2, 1} {
					if err != nil {
						break
					}
					_, err = s.Candidate(t.Context(), row(i), 1)
					if err == nil {
						err = s.Put(t.Context(), row(i), row(i, make([]byte, 48000)))
					}
				}
				if err == nil {
					_, err = s.Next(t.Context())
				}
				failed = v.Failures() > 0
				v.Fail(faultvfs.Fault{})
				if failed {
					is.True(t, errors.Is(err, core.ErrLocal), fmt.Sprint(err))
					is.True(t, errors.Is(d.Err(), core.ErrStopped), fmt.Sprint(d.Err()))
				} else {
					is.NotError(t, err)
					is.NotError(t, s.Close(t.Context()))
				}
				checkSpoolClosed(t, c)
			})
			if !failed {
				is.True(t, after > 0)
				break
			}
		}
	}
}

// TestBufferedReadSpool_faults fails the file of a spool that moves its rows out of Go.
func TestBufferedReadSpool_faults(t *testing.T) {
	for _, op := range []faultvfs.Op{faultvfs.Open, faultvfs.Read, faultvfs.Write} {
		t.Run(fmt.Sprint("op", op), func(t *testing.T) {
			v, err := faultvfs.New()
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, v.Close()) })
			d := newWorld(t).serve(t, "a", core.Options{VFS: v.Name()})
			v.Fail(faultvfs.Fault{Ops: op, Files: faultvfs.Temp, Times: 1})
			const size = 3 << 20
			var usage core.SpoolUsage
			s, err := d.NewBufferedReadSpool(t.Context(), []bool{false}, &usage, size+size/2, compareTerm)
			is.NotError(t, err)
			is.NotError(t, s.Put(t.Context(), row(2), row(make([]byte, size))))
			is.Equal(t, 0, v.Failures())
			// A row counts once Put has taken it, as in a spool without a buffer.
			before := usage.Bytes
			if err = s.Put(t.Context(), row(1), row(make([]byte, size))); err != nil {
				is.Equal(t, before, usage.Bytes)
				is.Equal(t, int64(1), usage.Rows)
			} else {
				is.Equal(t, int64(2), usage.Rows)
			}
			for range 3 {
				if err == nil {
					_, err = s.Next(t.Context())
				}
			}
			is.Equal(t, 1, v.Failures())
			is.Error(t, core.ErrLocal, err)
			is.Error(t, core.ErrStopped, d.Err())
			is.True(t, !inDatabase(s))
		})
	}
}
