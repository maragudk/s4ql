package mattnclock_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
	"maragu.dev/s4ql/internal/sqlite/crosscheck/mattnclock"
)

// newVFS of mattn's SQLite at now, closed when the test ends, after the cleanups that were
// registered later.
func newVFS(t *testing.T, now time.Time) *clockvfs.VFS {
	t.Helper()
	v, err := mattnclock.New(now)
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, v.Close()) })
	return v
}

// open the database at path, or ":memory:", with mattn through v, on one connection, closed when the
// test ends.
func open(t *testing.T, v *clockvfs.VFS, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path+"?vfs="+v.Name())
	is.NotError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { is.NotError(t, db.Close()) })
	return db
}

// text of the first column of the one row of src.
func text(t *testing.T, db *sql.DB, src string, args ...any) string {
	t.Helper()
	var s string
	is.NotError(t, db.QueryRowContext(t.Context(), src, args...).Scan(&s))
	return s
}

func TestNew(t *testing.T) {
	t.Run("should give a connection of mattn the time that it was set to as now, to the millisecond, in UTC", func(t *testing.T) {
		v := newVFS(t, time.Date(2024, 2, 29, 23, 59, 59, 999_999_999, time.FixedZone("x", 3600)))
		db := open(t, v, ":memory:")
		is.Equal(t, "2024-02-29 22:59:59.999", text(t, db, "select strftime('%Y-%m-%d %H:%M:%f', 'now')"))

		v.Set(time.Date(1969, 12, 31, 23, 59, 59, 1_500_000, time.UTC))
		is.Equal(t, "1969-12-31T23:59:59.001Z", text(t, db, "select strftime('%Y-%m-%dT%H:%M:%fZ')"))
	})

	t.Run("should read the clock again at each row that mattn reads, since SQLite reads it at each step for a format that is no constant", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		v := newVFS(t, at)
		db := open(t, v, ":memory:")
		rows, err := db.QueryContext(t.Context(), "with recursive n(i, f) as (select 1, '%f' union all select i + 1, f from n where i < 3) select strftime(f) from n")
		is.NotError(t, err)
		var got []string
		for i := 1; rows.Next(); i++ {
			var s string
			is.NotError(t, rows.Scan(&s))
			got = append(got, s)
			v.Set(at.Add(time.Duration(i) * time.Millisecond))
		}
		is.NotError(t, rows.Err())
		is.EqualSlice(t, []string{"00.000", "00.001", "00.002"}, got)
	})

	t.Run("should register the VFS with mattn's copy of SQLite and not with the binding's", func(t *testing.T) {
		v := newVFS(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		is.True(t, sqlite.FindVFS(v.Name()) == nil)
		_, err := sqlite.OpenVFS(":memory:", v.Name())
		is.True(t, err != nil)

		b, err := clockvfs.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, b.Close()) })
		db := open(t, b, ":memory:")
		is.Equal(t, "no such vfs: "+b.Name(), fmt.Sprint(db.PingContext(t.Context())))
	})

	t.Run("should give the texts of the binding's SQLite at the same time", func(t *testing.T) {
		const format = "%Y %m %d %H %M %f %j %J %s %u %w %U %V %W %G %g %e %k %l %I %p %P %F %T %R"
		for _, at := range []time.Time{
			time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 3, 13, 14, 15, 5_000_000, time.UTC),
			time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(-4713, 11, 24, 12, 0, 0, 1_000_000, time.UTC),
			time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		} {
			db := open(t, newVFS(t, at), ":memory:")
			b, err := clockvfs.New(at)
			is.NotError(t, err)
			c, err := sqlite.OpenVFS(":memory:", b.Name())
			is.NotError(t, err)
			s, err := c.Prepare("select strftime(?)")
			is.NotError(t, err)
			is.NotError(t, s.BindText(1, format))
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			is.Equal(t, s.ColumnText(0), text(t, db, "select strftime(?)", format), at.String())
			is.NotError(t, s.Finalize())
			is.NotError(t, c.Close())
			is.NotError(t, b.Close())
		}
	})

	t.Run("should keep a database on disk working through mattn's default VFS", func(t *testing.T) {
		v := newVFS(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		db := open(t, v, filepath.Join(t.TempDir(), "db"))
		_, err := db.ExecContext(t.Context(), "create table t (v text)")
		is.NotError(t, err)
		_, err = db.ExecContext(t.Context(), "insert into t values (strftime('%Y'))")
		is.NotError(t, err)
		is.Equal(t, "2026", text(t, db, "select v from t"))
	})

	t.Run("should do nothing when closed again", func(t *testing.T) {
		v, err := mattnclock.New(time.Time{})
		is.NotError(t, err)
		is.NotError(t, v.Close())
		is.NotError(t, v.Close())
	})
}
