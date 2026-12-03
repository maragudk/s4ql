package clockvfs_test

import (
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
)

// newVFS at now that is closed when the test ends, after the cleanups that were registered later.
func newVFS(t *testing.T, now time.Time) *clockvfs.VFS {
	t.Helper()
	v, err := clockvfs.New(now)
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, v.Close()) })
	return v
}

// open a database in memory through v, closed when the test ends.
func open(t *testing.T, v *clockvfs.VFS) *sqlite.Conn {
	t.Helper()
	c, err := sqlite.OpenVFS(":memory:", v.Name())
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// texts of the rows of src, a select of one column of text, with the arguments args.
func texts(t *testing.T, c *sqlite.Conn, src string, args ...float64) []string {
	t.Helper()
	s, err := c.Prepare(src)
	is.NotError(t, err)
	defer func() { is.NotError(t, s.Finalize()) }()
	for i, a := range args {
		is.NotError(t, s.BindDouble(i+1, a))
	}
	var got []string
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok {
			return got
		}
		got = append(got, s.ColumnText(0))
	}
}

func TestVFS(t *testing.T) {
	t.Run("should give the time that it was set to as now, to the millisecond, in UTC", func(t *testing.T) {
		at := time.Date(2024, 2, 29, 23, 59, 59, 999_999_999, time.FixedZone("x", 3600))
		v := newVFS(t, at)
		c := open(t, v)
		is.EqualSlice(t, []string{"2024-02-29 22:59:59.999"}, texts(t, c, "select strftime('%Y-%m-%d %H:%M:%f', 'now')"))
		is.EqualSlice(t, []string{"2024-02-29 22:59:59.999"}, texts(t, c, "select strftime('%Y-%m-%d %H:%M:%f')"))

		v.Set(time.Date(1969, 12, 31, 23, 59, 59, 1_500_000, time.UTC))
		is.EqualSlice(t, []string{"1969-12-31T23:59:59.001Z"}, texts(t, c, "select strftime('%Y-%m-%dT%H:%M:%fZ')"))
	})

	t.Run("should give the same as SQLite gives for the instant as a Julian day number", func(t *testing.T) {
		for _, at := range []time.Time{
			time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 12, 3, 13, 14, 15, 5_000_000, time.UTC),
			time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(0, 1, 1, 0, 0, 0, 1_000_000, time.UTC),
			time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		} {
			c := open(t, newVFS(t, at))
			format := "%Y %m %d %H %M %f %j %J %s %u %w %U %V %W %G %g"
			s, err := c.Prepare("select strftime(?1, 'now'), strftime(?1, ?2), julianday('now') = ?2")
			is.NotError(t, err)
			is.NotError(t, s.BindText(1, format))
			is.NotError(t, s.BindDouble(2, float64(clockvfs.JulianMillis(at))/86400000.0))
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			is.Equal(t, s.ColumnText(1), s.ColumnText(0), at.String())
			is.Equal(t, int64(1), s.ColumnInt64(2), at.String())
			is.NotError(t, s.Finalize())
		}
	})

	t.Run("should give each step of a statement the time of the clock at that step, for a format from a column", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		v := newVFS(t, at)
		c := open(t, v)
		is.NotError(t, c.Exec("create table t (k integer primary key, f text)"))
		is.NotError(t, c.Exec("insert into t values (1, '%f'), (2, '%f'), (3, '%f')"))
		s, err := c.Prepare("select strftime(f) from t order by k")
		is.NotError(t, err)
		defer func() { is.NotError(t, s.Finalize()) }()
		var got []string
		for i := range 3 {
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			got = append(got, s.ColumnText(0))
			v.Set(at.Add(time.Duration(i+1) * time.Millisecond))
		}
		// SQLite reads its clock at the first call of a date and time function in each step, not once in
		// a run of the statement.
		is.EqualSlice(t, []string{"00.000", "00.001", "00.002"}, got)
		is.NotError(t, s.Reset())
		ok, err := s.Step()
		is.NotError(t, err)
		is.True(t, ok)
		is.Equal(t, "00.003", s.ColumnText(0))
	})

	t.Run("should read the time as the default VFS reads the system's clock", func(t *testing.T) {
		real, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { _ = real.Close() })
		v := newVFS(t, time.Time{})
		c := open(t, v)
		const now = "select strftime('%Y-%m-%d %H:%M:%f')"

		before := time.Now()
		got := texts(t, real, now)[0]
		after := time.Now()

		v.Set(before)
		low := texts(t, c, now)[0]
		v.Set(after)
		high := texts(t, c, now)[0]
		is.True(t, low <= got && got <= high, low, got, high)
	})

	t.Run("should keep the clocks of two VFS apart", func(t *testing.T) {
		a := open(t, newVFS(t, time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)))
		b := open(t, newVFS(t, time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)))
		is.EqualSlice(t, []string{"2001"}, texts(t, a, "select strftime('%Y')"))
		is.EqualSlice(t, []string{"2002"}, texts(t, b, "select strftime('%Y')"))
	})

	t.Run("should keep a database on disk working through the default VFS", func(t *testing.T) {
		v := newVFS(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		c, err := sqlite.OpenVFS(t.TempDir()+"/db", v.Name())
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		is.NotError(t, c.Exec("create table t (v text)"))
		is.NotError(t, c.Exec("insert into t values (strftime('%Y'))"))
		is.EqualSlice(t, []string{"2026"}, texts(t, c, "select v from t"))
	})

	t.Run("should do nothing when closed again, and panic when set after its close", func(t *testing.T) {
		v, err := clockvfs.New(time.Time{})
		is.NotError(t, err)
		is.NotError(t, v.Close())
		is.NotError(t, v.Close())
		defer func() { is.True(t, recover() != nil) }()
		v.Set(time.Time{})
	})
}
