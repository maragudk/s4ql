package sqlite_test

import (
	"path/filepath"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
)

func TestOpenTempVFSAnchor(t *testing.T) {
	for _, path := range []string{"", ":memory:", "cache\x00.db"} {
		c, err := sqlite.OpenTempVFS(path, "")
		is.True(t, err != nil && c == nil)
	}
	c, err := sqlite.OpenTempVFS(filepath.Join(t.TempDir(), "cache.db"), "")
	is.NotError(t, err)
	is.Equal(t, "", c.Filename())
	is.NotError(t, c.Close())
}

func TestConn_Filename(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir+"/./cache.db")
	is.True(t, filepath.IsAbs(c.Filename()))
	is.Equal(t, filepath.Clean(c.Filename()), c.Filename())
	is.Equal(t, "cache.db", filepath.Base(c.Filename()))
	is.NotError(t, c.Close())
	is.Equal(t, "", c.Filename())
	is.Equal(t, "", open(t, ":memory:").Filename())
}
