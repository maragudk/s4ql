package core_test

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

func checkSpools(t *testing.T, w *world, want int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(w.dir, "a.db-read-*"))
	is.NotError(t, err)
	is.Equal(t, want, len(matches))
	for _, name := range matches {
		cache, err := os.Stat(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		file, err := os.Stat(name)
		is.NotError(t, err)
		is.Equal(t, cache.Mode().Perm(), file.Mode().Perm())
	}
}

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
			checkSpools(t, w, 1)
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
			checkSpools(t, w, 0)
		}
	})
	t.Run("should accept the last byte and fail only the statement on the next insert", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{SpoolLimit: 17})
		tx, err := startRead(t, d)
		is.NotError(t, err)
		s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
		is.NotError(t, err)
		is.NotError(t, s.Put(t.Context(), row(1), nil))
		is.Equal(t, int64(17), s.Bytes())
		is.Equal(t, int64(1), s.Rows())
		is.True(t, errors.Is(s.Put(t.Context(), row(2), nil), core.ErrSpoolLimit))
		checkSpools(t, w, 0)
		is.NotError(t, d.Err())
		_, err = tx.Tables(t.Context())
		is.NotError(t, err)
		is.NotError(t, tx.Close(t.Context()))
	})
	t.Run("should remove only this cache's leftovers", func(t *testing.T) {
		w := newWorld(t)
		for _, name := range []string{"a.db-read-123", "b.db-read-123", "a.db-read-notes"} {
			is.NotError(t, os.WriteFile(filepath.Join(w.dir, name), nil, 0600))
		}
		w.serve(t, "a", core.Options{})
		_, err := os.Stat(filepath.Join(w.dir, "a.db-read-123"))
		is.True(t, errors.Is(err, os.ErrNotExist))
		for _, name := range []string{"b.db-read-123", "a.db-read-notes"} {
			_, err := os.Stat(filepath.Join(w.dir, name))
			is.NotError(t, err)
		}
	})
}

func TestReadSpoolFaults(t *testing.T) {
	for _, op := range []faultvfs.Op{faultvfs.Read, faultvfs.Write} {
		for after := 0; ; after++ {
			var failed bool
			t.Run(fmt.Sprintf("op%d/after%d", op, after), func(t *testing.T) {
				v, err := faultvfs.New()
				is.NotError(t, err)
				t.Cleanup(func() { is.NotError(t, v.Close()) })
				w := newWorld(t)
				d := w.serve(t, "a", core.Options{VFS: v.Name()})
				v.Fail(faultvfs.Fault{Ops: op, Files: faultvfs.MainDB, After: after, Times: 1})
				s, err := d.NewReadSpool(t.Context(), []bool{false}, nil)
				for _, i := range []int{2, 1} {
					if err != nil {
						break
					}
					_, err = s.Candidate(t.Context(), row(i), 1)
					if err == nil {
						err = s.Put(t.Context(), row(i), row(i))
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
				checkSpools(t, w, 0)
			})
			if !failed {
				is.True(t, after > 0)
				break
			}
		}
	}
}

func TestReadSpoolCandidates(t *testing.T) {
	for _, width := range []int{1, 32, core.MaxSpoolKeys} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			dirs := make([]bool, width)
			dirs[width-1] = true
			s, err := d.NewReadSpool(t.Context(), dirs, nil)
			is.NotError(t, err)
			defer func() { is.NotError(t, s.Close(t.Context())) }()
			for i, v := range []int{1, 3, 2, 0, 4} {
				args := make([]any, width)
				args[width-1] = v
				key := row(args...)
				keep, err := s.Candidate(t.Context(), key, 2)
				is.NotError(t, err)
				is.Equal(t, i != 3, keep)
				is.NotError(t, s.Put(t.Context(), key, row(v)))
			}
			for i := range 5 {
				got, err := s.Next(t.Context())
				is.NotError(t, err)
				is.Equal(t, int64(4-i), got[0].GetInteger())
			}
		})
	}
}
