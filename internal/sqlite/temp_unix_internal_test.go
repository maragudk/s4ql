//go:build cgo && unix

package sqlite

import (
	"os"
	"path/filepath"
	"testing"

	"maragu.dev/is"
)

func TestRemoveTempFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spill")
	is.NotError(t, os.WriteFile(path, nil, 0600))

	t.Run("should report a failure to remove an empty file", func(t *testing.T) {
		is.Error(t, os.ErrPermission, removeTempFile(path, func(string) error {
			return os.ErrPermission
		}))
	})

	t.Run("should succeed when another sweep removes the file after lstat", func(t *testing.T) {
		is.NotError(t, removeTempFile(path, func(path string) error {
			is.NotError(t, os.Remove(path))
			return os.Remove(path)
		}))
	})
}
