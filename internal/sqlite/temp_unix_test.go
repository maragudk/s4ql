//go:build cgo && unix

package sqlite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

func TestConn_RemoveTempFiles(t *testing.T) {
	dir := t.TempDir()
	c := open(t, filepath.Join(dir, "a.db"))
	const suffix = "0123456789abcdef0123456789abcdef"
	const prefix = "a.db-s4ql-temp-"
	left := filepath.Join(dir, prefix+suffix)
	is.NotError(t, os.WriteFile(left, nil, 0600))
	for _, name := range []string{"b.db-s4ql-temp-" + suffix, prefix + "notes", prefix + suffix + ".txt", prefix + strings.Repeat("x", 32)} {
		is.NotError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600))
	}
	keep := filepath.Join(dir, prefix+strings.Repeat("a", 32))
	is.NotError(t, os.WriteFile(keep, []byte("mine"), 0600))
	link := filepath.Join(dir, prefix+strings.Repeat("b", 32))
	is.NotError(t, os.Symlink(keep, link))
	subdir := filepath.Join(dir, prefix+strings.Repeat("c", 32))
	is.NotError(t, os.Mkdir(subdir, 0700))
	is.NotError(t, c.RemoveTempFiles())
	_, err := os.Lstat(left)
	is.Error(t, os.ErrNotExist, err)
	files, err := os.ReadDir(dir)
	is.NotError(t, err)
	is.Equal(t, 8, len(files), fmt.Sprint(files))
	got, err := os.ReadFile(keep)
	is.NotError(t, err)
	is.Equal(t, "mine", string(got))
}

func TestTempVFS(t *testing.T) {
	t.Run("should keep using the open file when a sweep wins the unlink", func(t *testing.T) {
		c := open(t, filepath.Join(t.TempDir(), "cache.db"))
		path, err := faultvfs.Spill(c, true)
		is.NotError(t, err)
		is.True(t, path != "", "the second unlink did not get ENOENT")
		_, err = os.Lstat(path)
		is.Error(t, os.ErrNotExist, err)
		is.EqualSlice(t, []string{"integer:131072"}, query(t, c, "select length(data) from spill where data = zeroblob(131072)"))
	})

	t.Run("should shorten a long basename and sweep the resulting file", func(t *testing.T) {
		c := open(t, filepath.Join(t.TempDir(), strings.Repeat("x", 220)))
		path, err := faultvfs.Spill(c, false)
		is.Equal(t, 2570, code(t, err)) // SQLITE_IOERR_DELETE
		info, err := os.Lstat(path)
		is.NotError(t, err)
		is.Equal(t, int64(0), info.Size())
		is.NotError(t, c.RemoveTempFiles())
		_, err = os.Lstat(path)
		is.Error(t, os.ErrNotExist, err)
	})

	t.Run("should expose only the optional methods of the lower VFS", func(t *testing.T) {
		v, err := faultvfs.NewWithoutOptionalMethods()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, v.Close()) })
		c, err := sqlite.OpenVFS(filepath.Join(t.TempDir(), "cache.db"), v.Name())
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.Close()) })
		del, clock, clock64, last := c.TempMethods()
		is.True(t, !del && !clock && clock64 && !last)
		is.NotError(t, c.Exec("select current_timestamp"))
	})

	t.Run("should reserve space for the suffix within the lower pathname limit", func(t *testing.T) {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		is.NotError(t, err)
		// MAX_PATHNAME of the Unix VFS in the pinned SQLite.
		const limit = 512
		const maxMain = limit - len("-s4ql-temp-") - 32
		for maxMain-len(dir) > 200 {
			dir = filepath.Join(dir, strings.Repeat("x", 100))
		}
		is.NotError(t, os.MkdirAll(dir, 0700))
		path := filepath.Join(dir, strings.Repeat("a", maxMain-len(dir)-1))
		c := open(t, path)
		spill, err := faultvfs.Spill(c, true)
		is.NotError(t, err)
		is.Equal(t, limit, len(spill))

		tooLong, err := sqlite.Open(path + "x")
		if tooLong != nil {
			is.NotError(t, tooLong.Close())
		}
		is.Equal(t, 14, code(t, err)) // SQLITE_CANTOPEN
	})
}
