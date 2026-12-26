package core

import (
	"path/filepath"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
)

func TestOpenConn(t *testing.T) {
	pragmaInt := func(t *testing.T, c *sqlite.Conn, sql string) int64 {
		t.Helper()
		s, err := c.Prepare(sql)
		is.NotError(t, err)
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok)
		v := s.ColumnInt64(0)
		is.NotError(t, s.Finalize())
		return v
	}

	t.Run("should apply setup pragmas without keeping them at rest", func(t *testing.T) {
		cn, err := openConn(sqlite.OpenVFS, filepath.Join(t.TempDir(), "cache.db"), Options{
			BusyTimeout: 1234 * time.Millisecond,
			LengthLimit: 1000,
		})
		is.NotError(t, err)
		t.Cleanup(func() {
			cn.forget()
			_ = cn.c.Close()
		})

		is.Equal(t, 0, len(cn.stmts))
		is.Equal(t, int64(1234), pragmaInt(t, cn.c, "pragma busy_timeout"))
		is.Equal(t, int64(0), pragmaInt(t, cn.c, "pragma wal_autocheckpoint"))
	})

	t.Run("should leave no unfinalized statements so the underlying connection closes without forget", func(t *testing.T) {
		cn, err := openConn(sqlite.OpenVFS, filepath.Join(t.TempDir(), "cache.db"), Options{
			BusyTimeout: time.Second,
			LengthLimit: 1000,
		})
		is.NotError(t, err)
		t.Cleanup(func() {
			cn.forget()
			_ = cn.c.Close()
		})

		is.NotError(t, cn.c.Close())
	})
}

func TestConn_setUp(t *testing.T) {
	for _, test := range []struct {
		name    string
		syncOff bool
		pragma  string
	}{
		{name: "should not keep pragma synchronous = full at rest when reopening a cache", syncOff: false, pragma: "pragma synchronous = full"},
		{name: "should not keep pragma synchronous = off at rest when reopening a cache", syncOff: true, pragma: "pragma synchronous = off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cache.db")
			opts := Options{BusyTimeout: time.Second, LengthLimit: 1000}

			first, err := openConn(sqlite.OpenVFS, path, opts)
			is.NotError(t, err)
			is.NotError(t, first.setUp(test.syncOff, "db-id"))
			is.NotError(t, first.close(false))

			second, err := openConn(sqlite.OpenVFS, path, opts)
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, second.close(false)) })

			is.NotError(t, second.setUp(test.syncOff, "db-id"))
			_, kept := second.stmts[test.pragma]
			is.True(t, !kept)
		})
	}
}

func TestConn_makeOnce(t *testing.T) {
	t.Run("should go on with a cache that another connection has made since, and writes to", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "cache.db")
		opts := Options{BusyTimeout: time.Millisecond, LengthLimit: 1000}
		first, err := openConn(sqlite.OpenVFS, path, opts)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, first.close(false)) })
		second, err := openConn(sqlite.OpenVFS, path, opts)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, second.close(false)) })
		is.NotError(t, first.setUp(true, "db-id"))
		is.NotError(t, first.c.Exec("begin immediate"))
		is.NotError(t, second.makeOnce("db-id"))
		is.NotError(t, first.c.Exec("rollback"))
	})

	t.Run("should be busy while another connection writes to a file that holds no cache yet", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "cache.db")
		opts := Options{BusyTimeout: time.Millisecond, LengthLimit: 1000}
		first, err := openConn(sqlite.OpenVFS, path, opts)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, first.close(false)) })
		second, err := openConn(sqlite.OpenVFS, path, opts)
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, second.close(false)) })
		is.NotError(t, first.c.Exec("pragma journal_mode = wal"))
		is.NotError(t, first.c.Exec("begin immediate"))
		is.Equal(t, kindBusy, classify(second.makeOnce("db-id")))
		is.NotError(t, first.c.Exec("rollback"))
	})
}
