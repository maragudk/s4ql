package mattnrandom_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/crosscheck/mattnrandom"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
)

// open a database in memory with mattn, on one connection, closed when the test ends.
func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	is.NotError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { is.NotError(t, db.Close()) })
	return db
}

func TestRegister(t *testing.T) {
	is.NotError(t, mattnrandom.Register())
	is.NotError(t, mattnrandom.Register())

	t.Run("should give each connection of mattn the bytes of fixedrandom.Fill, the same at each call", func(t *testing.T) {
		db := open(t)
		for _, n := range []int{1, 7, 8, 9, 16, 1000} {
			want := make([]byte, n)
			fixedrandom.Fill(want)
			for range 2 {
				var got []byte
				is.NotError(t, db.QueryRowContext(t.Context(), "select randomblob(?)", n).Scan(&got))
				is.EqualSlice(t, want, got, fmt.Sprint(n))
			}
		}
	})

	t.Run("should give the length of SQLite's own randomblob, and its error above the length limit, for each kind of argument", func(t *testing.T) {
		db := open(t)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, conn.Close()) })
		is.NotError(t, conn.Raw(func(dc any) error {
			dc.(*sqlite3.SQLiteConn).SetLimit(sqlite3.SQLITE_LIMIT_LENGTH, 1000)
			return nil
		}))
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.Close()) })
		is.NotError(t, c.SetLengthLimit(1000))
		for _, arg := range []string{"null", "0", "-1", "-9223372036854775808", "1", "'16'", "'abc'", "2.7", "x'3136'", "999", "1000", "1001", "9223372036854775807", "1e300"} {
			src := "select length(randomblob(" + arg + "))"
			s, err := c.Prepare(src)
			is.NotError(t, err)
			want := "string or blob too big"
			if _, err := s.Step(); err == nil {
				want = fmt.Sprint(s.ColumnInt64(0))
				is.NotError(t, s.Finalize())
			} else {
				is.True(t, strings.Contains(err.Error(), want), err.Error())
				// Finalize gives the error of the step again.
				_ = s.Finalize()
			}

			var n int64
			got := "string or blob too big"
			if err := conn.QueryRowContext(t.Context(), src).Scan(&n); err == nil {
				got = fmt.Sprint(n)
			} else {
				is.Equal(t, got, err.Error())
			}
			is.Equal(t, want, got, src)
		}
	})

	t.Run("should be computed by a DEFAULT of a table, on the connection that creates it and on another, since mattn trusts the schema", func(t *testing.T) {
		db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "db"))
		is.NotError(t, err)
		db.SetMaxOpenConns(2)
		t.Cleanup(func() { is.NotError(t, db.Close()) })
		var trusted int
		is.NotError(t, db.QueryRowContext(t.Context(), "pragma trusted_schema").Scan(&trusted))
		is.Equal(t, 1, trusted)
		_, err = db.ExecContext(t.Context(), "create table t (k int primary key, b blob default (randomblob(4))) strict, without rowid")
		is.NotError(t, err)
		// Two connections at once, so that the second reads the schema that the first wrote.
		first, err := db.Conn(t.Context())
		is.NotError(t, err)
		second, err := db.Conn(t.Context())
		is.NotError(t, err)
		_, err = first.ExecContext(t.Context(), "insert into t (k) values (1)")
		is.NotError(t, err)
		_, err = second.ExecContext(t.Context(), "insert into t (k) values (2)")
		is.NotError(t, err)
		is.NotError(t, first.Close())
		is.NotError(t, second.Close())
		want := make([]byte, 4)
		fixedrandom.Fill(want)
		rows, err := db.QueryContext(t.Context(), "select b from t order by k")
		is.NotError(t, err)
		n := 0
		for rows.Next() {
			var b []byte
			is.NotError(t, rows.Scan(&b))
			is.EqualSlice(t, want, b)
			n++
		}
		is.NotError(t, rows.Err())
		is.Equal(t, 2, n)
	})

	t.Run("should leave the binding's SQLite its own randomblob", func(t *testing.T) {
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.Close()) })
		s, err := c.Prepare("select randomblob(16)")
		is.NotError(t, err)
		_, err = s.Step()
		is.NotError(t, err)
		fixed := make([]byte, 16)
		fixedrandom.Fill(fixed)
		is.True(t, string(s.ColumnBlob(0)) != string(fixed))
		is.NotError(t, s.Finalize())
	})
}
