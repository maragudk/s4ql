//go:build cgo && unix

package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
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
	// Appending the whole suffix to the longer cache's name would
	// exceed the file system's 255-byte limit.
	for _, cache := range []string{"a", strings.Repeat("x", 220)} {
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
	const suffix = "0123456789abcdef0123456789abcdef"
	const prefix = "a.db-s4ql-temp-"
	left := filepath.Join(w.dir, prefix+suffix)
	is.NotError(t, os.WriteFile(left, nil, 0600))
	for _, name := range []string{"b.db-s4ql-temp-" + suffix, prefix + "notes", prefix + suffix + ".txt", prefix + strings.Repeat("x", 32)} {
		is.NotError(t, os.WriteFile(filepath.Join(w.dir, name), nil, 0600))
	}
	keep := filepath.Join(w.dir, prefix+strings.Repeat("a", 32))
	is.NotError(t, os.WriteFile(keep, []byte("mine"), 0600))
	link := filepath.Join(w.dir, prefix+strings.Repeat("b", 32))
	is.NotError(t, os.Symlink(keep, link))
	subdir := filepath.Join(w.dir, prefix+strings.Repeat("c", 32))
	is.NotError(t, os.Mkdir(subdir, 0700))
	// Stand in for a live spill between creation and unlink. A second
	// instance opening this same cache must leave it alone.
	dir, err := os.Open(w.dir)
	is.NotError(t, err)
	defer func() { is.NotError(t, dir.Close()) }()
	is.NotError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_SH))
	d := w.serve(t, "a", core.Options{})
	_, err = os.Lstat(left)
	is.NotError(t, err)
	is.NotError(t, syscall.Flock(int(dir.Fd()), syscall.LOCK_UN))
	is.NotError(t, d.Close(t.Context()))
	// The process died before the unlink. The next open finds the file.
	d = w.serve(t, "a", core.Options{})
	is.NotError(t, d.Close(t.Context()))
	_, err = os.Lstat(left)
	is.Error(t, os.ErrNotExist, err)
	files, err := os.ReadDir(w.dir)
	is.NotError(t, err)
	is.Equal(t, 8, len(files), fmt.Sprint(files))
	got, err := os.ReadFile(keep)
	is.NotError(t, err)
	is.Equal(t, "mine", string(got))
}
