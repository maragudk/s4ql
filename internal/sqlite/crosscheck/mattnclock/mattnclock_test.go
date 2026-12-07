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

// openAt path with mattn through a new VFS at now, on one connection, closing the database before
// the VFS when the test ends, and skipping VFS close if closing the database fails.
func openAt(t *testing.T, path string, now time.Time) (*clockvfs.VFS, *sql.DB) {
	t.Helper()
	v, err := mattnclock.New(now)
	is.NotError(t, err)
	db, err := sql.Open("sqlite3", path+"?vfs="+v.Name())
	if err != nil {
		t.Error(err)
		if closeErr := v.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.FailNow()
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
			return
		}
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	})
	return v, db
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
		v, db := openAt(t, ":memory:", time.Date(2024, 2, 29, 23, 59, 59, 999_999_999, time.FixedZone("x", 3600)))
		is.Equal(t, "2024-02-29 22:59:59.999", text(t, db, "select strftime('%Y-%m-%d %H:%M:%f', 'now')"))

		v.Set(time.Date(1969, 12, 31, 23, 59, 59, 1_500_000, time.UTC))
		is.Equal(t, "1969-12-31T23:59:59.001Z", text(t, db, "select strftime('%Y-%m-%dT%H:%M:%fZ')"))
	})

	t.Run("should read the clock again at each row that mattn reads, since SQLite reads it at each step for a format that is no constant", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		v, db := openAt(t, ":memory:", at)
		rows, err := db.QueryContext(t.Context(), "with recursive n(i, f) as (select 1, '%f' union all select i + 1, f from n where i < 3) select strftime(f) from n")
		is.NotError(t, err)
		defer func() { is.NotError(t, rows.Close()) }()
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
		v, err := mattnclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, v.Close()) })
		is.True(t, sqlite.FindVFS(v.Name()) == nil)
		_, err = sqlite.OpenVFS(":memory:", v.Name())
		is.True(t, err != nil)

		b, err := clockvfs.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, b.Close()) })
		db, err := sql.Open("sqlite3", ":memory:?vfs="+b.Name())
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, db.Close()) })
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
			func() {
				v, err := mattnclock.New(at)
				is.NotError(t, err)
				db, err := sql.Open("sqlite3", ":memory:?vfs="+v.Name())
				if err != nil {
					t.Error(err)
					if closeErr := v.Close(); closeErr != nil {
						t.Error(closeErr)
					}
					t.FailNow()
				}
				db.SetMaxOpenConns(1)
				defer func() {
					if err := db.Close(); err != nil {
						t.Error(err)
						return
					}
					if err := v.Close(); err != nil {
						t.Error(err)
					}
				}()

				b, err := clockvfs.New(at)
				is.NotError(t, err)
				c, err := sqlite.OpenVFS(":memory:", b.Name())
				if err != nil {
					t.Error(err)
					if closeErr := b.Close(); closeErr != nil {
						t.Error(closeErr)
					}
					t.FailNow()
				}
				defer func() {
					if err := c.Close(); err != nil {
						t.Error(err)
						return
					}
					if err := b.Close(); err != nil {
						t.Error(err)
					}
				}()
				s, err := c.Prepare("select strftime(?)")
				is.NotError(t, err)
				defer func() { is.NotError(t, s.Finalize()) }()
				is.NotError(t, s.BindText(1, format))
				ok, err := s.Step()
				is.NotError(t, err)
				is.True(t, ok)
				is.Equal(t, s.ColumnText(0), text(t, db, "select strftime(?)", format), at.String())
			}()
		}
	})

	t.Run("should keep a database on disk working through mattn's default VFS", func(t *testing.T) {
		_, db := openAt(t, filepath.Join(t.TempDir(), "db"), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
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
