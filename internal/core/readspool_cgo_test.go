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
