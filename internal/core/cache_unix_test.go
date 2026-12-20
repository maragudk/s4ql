//go:build cgo && unix

package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

func TestDB_tempDirectory(t *testing.T) {
	// Leave the two instances and their readers open together. A process-wide
	// setting of either directory would send the other instance's sort there.
	type instance struct {
		db     *core.DB
		vfs    *faultvfs.VFS
		reader *core.Reader
		path   string
	}
	var instances []instance
	for _, cache := range []string{"a", "b"} {
		w := newWorld(t)
		dir, err := filepath.EvalSymlinks(w.dir)
		is.NotError(t, err)
		vfs, err := faultvfs.NewInDirectory(dir)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		o := core.Options{VFS: vfs.Name()}
		o.CheckpointAfter(1)
		d := w.serve(t, cache, o)
		instances = append(instances, instance{d, vfs, newReader(t, d), filepath.Join(dir, cache+".db")})
	}
	const rows = 96
	body := make([]byte, 32768)
	for _, inst := range instances {
		d, vfs := inst.db, inst.vfs
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), typedTable("big", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_BLOB)))
			for k := range rows {
				is.NotError(t, tx.Upsert(t.Context(), "big", row(k, -k, body)))
			}
		})
		// Check that the checkpoint moved every frame to the database.
		log, moved := walOf(t, inst.path)
		is.True(t, log > 0)
		is.Equal(t, log, moved)
		r, err := inst.reader.Read(t.Context())
		is.NotError(t, err)
		before, _, _ := vfs.TempOpens()
		n := 0
		for row, err := range r.ScanIndex(t.Context(), "big", core.IndexScan{Order: orderOf(1)}) {
			if err != nil {
				t.Fatalf("sort: %v, instance: %v", err, d.Err())
			}
			is.Equal(t, int64(rows-1-n), row[0].GetInteger())
			n++
		}
		is.Equal(t, rows, n)
		is.NotError(t, r.Close(t.Context()))
		after, journals, _ := vfs.TempOpens()
		is.True(t, after > before, "the sort did not spill")
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.Savepoint(t.Context()))
			for k := range rows {
				is.NotError(t, tx.Upsert(t.Context(), "big", row(k, k, body)))
			}
			is.NotError(t, tx.Release(t.Context()))
		})
		_, now, temps := vfs.TempOpens()
		is.True(t, now > journals, "no statement journal")
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), typedTable("keys", s4qlpb.Type_TYPE_TEXT)))
			is.NotError(t, tx.Keys(t.Context(), "keys", func(k *core.KeySet) error {
				for i := range 4000 {
					is.NotError(t, k.Add(t.Context(), row(fmt.Sprintf("%0900d", i))))
				}
				return nil
			}))
		})
		_, _, spilled := vfs.TempOpens()
		is.True(t, spilled > temps, "no temporary table spilled")
		is.NotError(t, d.Err())
		is.Equal(t, 0, vfs.Failures())
	}
}

func TestOpen_tempFiles(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(w.dir, "a.db")
	d := w.serve(t, "a", core.Options{Identity: "one"})
	is.NotError(t, d.Close(t.Context()))

	// Leave an actual spill behind between creation and unlink.
	c, err := sqlite.Open(path)
	is.NotError(t, err)
	left, err := faultvfs.Spill(c, false)
	is.NotError(t, c.Close())
	is.True(t, err != nil)
	is.True(t, left != "")

	// A rejected cache must be left alone, including its temporary files.
	_, err = core.Open(t.Context(), w.host, w.client(), path, "db", core.Options{Identity: "two"})
	is.Error(t, core.ErrCacheDatabase, err)
	_, err = os.Lstat(left)
	is.NotError(t, err)

	d = w.open(t, "a", core.Options{Identity: "one"})
	_, err = os.Lstat(left)
	is.Error(t, os.ErrNotExist, err)
	is.NotError(t, d.Close(t.Context()))
}

func TestReadSpoolRelativePath(t *testing.T) {
	w := newWorld(t)
	dir, err := filepath.EvalSymlinks(w.dir)
	is.NotError(t, err)
	v, err := faultvfs.NewInDirectory(dir)
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, v.Close()) })
	t.Chdir(dir)
	w.dir = "."
	d := w.serve(t, "a", core.Options{VFS: v.Name()})
	t.Chdir(t.TempDir())
	s, err := d.NewReadSpool(t.Context(), nil, nil)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Close(t.Context())) }()
	is.NotError(t, s.SmallCache())
	is.NotError(t, s.Put(t.Context(), nil, row(make([]byte, 131072))))
	_, _, opened := v.TempOpens()
	is.Equal(t, 1, opened)
	is.Equal(t, 0, v.Failures())
}
