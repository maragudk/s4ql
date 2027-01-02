package s4ql_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3store"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/store/simstore"
)

const (
	t1      = "create table t1 (v1 int primary key) strict, without rowid"
	insert1 = "insert into t1 (v1) values (1)"
	select1 = "select * from t1 order by v1"
)

// readers is the number of queries that a test holds open at once, each on a connection of its
// own, and the bound of the pool of a test that fills its pool.
const readers = 4

// world is a store in memory and a host with real goroutines, on which the tests open instances
// through database/sql.
type world struct {
	host  *sim.Free
	store *simstore.Store
	dir   string
}

// newWorld, with a directory for the caches. When the test ends, after the cleanups that close the
// instances, it fails the test for each cache that a connection still holds: an instance that is not
// closed, or the rows of a query that still hold a read. SQLite deletes the write-ahead log when the
// last connection to a cache closes, but the log of an instance that stopped for a local failure
// can stay after its close. So for each cache with a log, the check opens a
// connection of its own, reads the cache, and closes the connection, which deletes the log if no
// other connection holds the cache. A test that has failed already is not checked.
func newWorld(t *testing.T) *world {
	t.Helper()
	h := sim.NewFree(sim.Buggify{})
	w := &world{host: h, store: simstore.New(h, simstore.Options{}), dir: t.TempDir()}
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		is.NotError(t, filepath.WalkDir(w.dir, func(path string, _ fs.DirEntry, err error) error {
			cache, ok := strings.CutSuffix(path, "-wal")
			if err != nil || !ok {
				return err
			}
			c, err := sqlite.OpenExistingVFS(cache, "")
			if err != nil {
				return err
			}
			if err := errors.Join(c.Exec("select count(*) from sqlite_schema"), c.Close()); err != nil {
				return err
			}
			switch _, err := os.Stat(path); {
			case err == nil:
				t.Errorf("a connection to the cache %v is still open", cache)
			case !errors.Is(err, fs.ErrNotExist):
				return err
			}
			return nil
		}))
	})
	return w
}

// options of the storage core for the tests. A slow machine must not make the cache busy or the
// lease run out, so the waits for both are far longer than any test takes, and an instance that
// has the lease keeps it until it closes. A spare looks often for a lease that was released, so that
// no test waits long for it. SQLite does not sync the cache to disk, which a test that neither fails
// a sync nor crashes the operating system cannot tell from syncs; [syncedCoreOptions] syncs.
func coreOptions() core.Options {
	return coretest.SyncOff(syncedCoreOptions())
}

// syncedCoreOptions are [coreOptions] with the syncs of the cache that [s4ql.Open] has: the storage
// core's default.
func syncedCoreOptions() core.Options {
	return core.Options{BusyTimeout: time.Minute, Lease: time.Hour, Watch: 10 * time.Millisecond}
}

// client of the world's store, with a name of its own.
func (w *world) client() store.Store {
	return w.store.Client(fmt.Sprint("client-", w.host.Uint64()), nil)
}

// open an instance of the database "db" with the cache directory of the given name, which is closed
// when the test ends.
func (w *world) open(t *testing.T, cache string) *sql.DB {
	t.Helper()
	return w.openOn(t, cache, w.client(), coreOptions())
}

// openOn is [world.open] of an instance that reaches the store through s, with the options co of
// the storage core.
func (w *world) openOn(t *testing.T, cache string, s store.Store, co core.Options) *sql.DB {
	t.Helper()
	db, err := s4ql.OpenStore(t.Context(), w.host, s, w.options(cache), co)
	is.NotError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// options of an instance of the database "db" with the cache directory of the given name.
func (w *world) options(cache string) s4ql.Options {
	return s4ql.Options{Prefix: "db", CacheDir: filepath.Join(w.dir, cache), CloseTimeout: time.Minute}
}

// serve opens an instance and waits until it serves.
func (w *world) serve(t *testing.T, cache string) *sql.DB {
	t.Helper()
	db := w.open(t, cache)
	is.NotError(t, db.PingContext(t.Context()))
	return db
}

// failed requires that err is an error, and one that database/sql does not take for a broken
// connection, and gives it. No error of the driver may be or wrap [driver.ErrBadConn], whatever
// its kind, because database/sql runs a statement again after it. So every test passes each error
// that it expects through this function.
func failed(t *testing.T, err error) error {
	t.Helper()
	is.True(t, err != nil, "no error")
	is.True(t, !errors.Is(err, driver.ErrBadConn), fmt.Sprint("the error is driver.ErrBadConn: ", err))
	return err
}

// exec the statements on db, each of which must succeed.
func exec(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, s := range statements {
		_, err := db.ExecContext(t.Context(), s)
		is.NotError(t, err, s)
	}
}

// querier is where a query runs: a [sql.DB], a [sql.Conn], or a [sql.Tx].
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// values of the one column of the rows of the query src on db, which must succeed, in ascending
// order, as [query] gives them.
func values(t *testing.T, db querier, src string) []int64 {
	t.Helper()
	vs, err := query(t.Context(), db, src)
	is.NotError(t, err)
	return vs
}

// query db for the values of the one column of the rows of src, in the order of the rows. It fails no test, so that a goroutine that is not the test's can call it.
func query(ctx context.Context, db querier, src string) ([]int64, error) {
	rows, err := db.QueryContext(ctx, src)
	if err != nil {
		return nil, err
	}
	vs := []int64{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		vs = append(vs, v)
	}
	return vs, errors.Join(rows.Err(), rows.Close())
}

// readersFree requires that no connection of the pool of db is held, and that none is left with a
// read: it takes every connection that the pool has, all at once, and runs a query on each. For
// that it bounds the pool to the connections that it has, so that taking them waits for those that
// database/sql is still closing the rows of, and would wait for good for one that is held. A
// connection whose read was left open fails the query.
func readersFree(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	stats := db.Stats()
	// Two at the least, so that the bound does not lower the number of idle connections that the
	// pool keeps.
	n := max(2, stats.OpenConnections)
	db.SetMaxOpenConns(n)
	defer db.SetMaxOpenConns(stats.MaxOpenConnections)
	for range n {
		conn, err := db.Conn(ctx)
		is.NotError(t, err, "a connection is held")
		defer func() { is.NotError(t, conn.Close()) }()
		rows, err := conn.QueryContext(ctx, select1)
		is.NotError(t, err, "a read is held")
		// So that the close of the connection does not wait for the rows if the next check fails.
		defer func() { _ = rows.Close() }()
		is.True(t, rows.Next() || rows.Err() == nil)
		is.NotError(t, rows.Close())
	}
}

// oracle is SQLite, through the binding, on a database in memory, which runs the statements that a
// test runs on s4ql, so that the test can ask it what a query must give.
type oracle struct {
	c *sqlite.Conn
}

// newOracle after the statements, each of which must succeed.
func newOracle(t *testing.T, statements ...string) *oracle {
	t.Helper()
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, c.Close()) })
	o := &oracle{c: c}
	o.exec(t, statements...)
	return o
}

// exec the statements, each of which must succeed.
func (o *oracle) exec(t *testing.T, statements ...string) {
	t.Helper()
	for _, s := range statements {
		is.NotError(t, o.c.Exec(s), s)
	}
}

// rows of the query src, with args bound to its parameters by position, each an int64, a float64, a
// string, a []byte, or nil: each row as [rowText] gives it, in the order in which SQLite gives them,
// or SQLite's error, with its codes and its message as the driver gives them.
func (o *oracle) rows(t *testing.T, src string, args ...any) ([]string, *s4ql.Error) {
	t.Helper()
	s, err := o.c.Prepare(src)
	if err != nil {
		return nil, oracleError(t, err)
	}
	defer func() { _ = s.Finalize() }()
	for i, a := range args {
		var err error
		switch a := a.(type) {
		case int64:
			err = s.BindInt64(i+1, a)
		case float64:
			err = s.BindDouble(i+1, a)
		case string:
			err = s.BindText(i+1, a)
		case []byte:
			err = s.BindBlob(i+1, a)
		case nil:
			err = s.BindNull(i + 1)
		default:
			t.Fatalf("%q: an argument of type %T for SQLite", src, a)
		}
		if err != nil {
			return nil, oracleError(t, err)
		}
	}
	rows := []string{}
	for {
		ok, err := s.Step()
		if err != nil {
			return nil, oracleError(t, err)
		}
		if !ok {
			return rows, nil
		}
		values := make([]any, s.ColumnCount())
		for i := range values {
			switch typ := s.ColumnType(i); typ {
			case sqlite.TypeInteger:
				values[i] = s.ColumnInt64(i)
			case sqlite.TypeFloat:
				values[i] = s.ColumnDouble(i)
			case sqlite.TypeText:
				values[i] = s.ColumnText(i)
			case sqlite.TypeBlob:
				values[i] = s.ColumnBlob(i)
			case sqlite.TypeNull:
			default:
				t.Fatalf("%q: SQLite gives a value of type %v", src, typ)
			}
		}
		rows = append(rows, rowText(values))
	}
}

// oracleError of an error of the binding, which must be SQLite's, as the driver gives it.
func oracleError(t *testing.T, err error) *s4ql.Error {
	t.Helper()
	se, ok := errors.AsType[*sqlite.Error](err)
	is.True(t, ok, fmt.Sprint("not SQLite's error: ", err))
	return &s4ql.Error{Code: int(se.Code.Primary()), ExtendedCode: int(se.Code), Message: se.Message}
}

// rowText of the values of a row, each as database/sql gives it to an any, or as [oracle.rows] reads
// it: the text of each value, its Go type and its Go syntax, as [rowKeys] has them, in the order of
// the columns. Two rows have one text only if they have the same values.
func rowText(values []any) string {
	texts := make([]string, len(values))
	for i, v := range values {
		texts[i] = fmt.Sprintf("%T %#v", v, v)
	}
	return strings.Join(texts, ", ")
}

// rowsInOrder of the query src with args on db: each row as [rowText] gives it, in the order in
// which the rows came, or the error of the query or of its rows.
func rowsInOrder(t *testing.T, db querier, src string, args ...any) ([]string, error) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), src, args...)
	if err != nil {
		return nil, err
	}
	columns, err := rows.Columns()
	is.NotError(t, err)
	got := []string{}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		is.NotError(t, rows.Scan(dest...))
		got = append(got, rowText(values))
	}
	err = rows.Err()
	is.NotError(t, rows.Close())
	return got, err
}

func TestOpen(t *testing.T) {
	t.Run("should open without waiting for the lease, refuse statements until the instance serves, and serve after a ping", func(t *testing.T) {
		w := newWorld(t)
		// The store cannot be reached, so the instance cannot take the lease.
		s := &faulty{Store: w.client()}
		s.down(true)
		db := w.openOn(t, "a", s, coreOptions())

		_, err := db.ExecContext(t.Context(), t1)
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		is.True(t, strings.HasPrefix(err.Error(), "s4ql: "), err.Error())
		_, err = db.QueryContext(t.Context(), select1)
		is.Error(t, s4ql.ErrNotServing, failed(t, err))

		// A ping waits for the instance to serve, and ends with its context. database/sql answers a
		// context that has ended by itself, also one that ends before database/sql has called the
		// driver, so the driver is asked directly, with a context that has not ended.
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		is.NotError(t, conn.Raw(func(driverConn any) error {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			is.Error(t, context.DeadlineExceeded, failed(t, driverConn.(driver.Pinger).Ping(ctx)))
			return nil
		}))

		s.down(false)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1)
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
	})

	t.Run("should create the cache directory, and keep the cache for the next instance", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "deep/down/a")
		exec(t, db, t1, insert1)
		is.NotError(t, db.Close())
		_, err := os.Stat(filepath.Join(w.dir, "deep", "down", "a", "cache.db"))
		is.NotError(t, err)

		// The next instance on the cache directory finds the cache.
		is.EqualSlice(t, []int64{1}, values(t, w.serve(t, "deep/down/a"), select1))
	})

	t.Run("should give the same answers from an empty cache, after a restart", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1, "insert into t1 (v1) values (-2)", "create table t2 (k int primary key) strict, without rowid", "drop table t2")
		is.NotError(t, db.Close())

		db = w.serve(t, "b")
		is.EqualSlice(t, []int64{-2, 1}, values(t, db, select1))
		_, err := db.QueryContext(t.Context(), "select * from t2 order by v2")
		is.Equal(t, "no such table: t2", failed(t, err).Error())
	})

	t.Run("should download each commit object of the log once for an empty cache, and twice where the spool of its catch-up may not hold it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1, "insert into t1 (v1) values (-2)")
		is.NotError(t, db.Close())
		for _, test := range []struct {
			limit     int64
			downloads int
		}{{0, 3}, {1, 6}} {
			o := w.options(fmt.Sprint("limit-", test.limit))
			o.CatchUpSpoolLimit = test.limit
			var log lines
			o.Logger = slog.New(slog.NewTextHandler(&log, nil))
			db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
			is.NotError(t, err)
			is.NotError(t, db.PingContext(t.Context()))
			is.EqualSlice(t, []int64{-2, 1}, values(t, db, select1))
			is.NotError(t, db.Close())
			events := log.of("catch_up")
			is.Equal(t, 1, len(events))
			is.True(t, strings.Contains(events[0], fmt.Sprintf(" catch_up.commits=3 catch_up.downloads=%v ", test.downloads)), events[0])
		}
	})

	t.Run("should write a snapshot after as many commits as the option says, which is a thousand by default, and none for a negative number", func(t *testing.T) {
		w := newWorld(t)
		for _, test := range []struct {
			option, commits, snapshots int
		}{{0, 999, 0}, {0, 1000, 1}, {-1, 1000, 0}, {2, 1, 0}, {2, 2, 1}} {
			name := fmt.Sprint("snapshots-", test.option, "-", test.commits)
			o := w.options(name)
			o.Prefix, o.SnapshotCommits = name, test.option
			var log lines
			o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			open := func() *sql.DB {
				db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
				is.NotError(t, err)
				is.NotError(t, db.PingContext(t.Context()))
				return db
			}
			// named counts the snapshots that the manifest names.
			named := func() int {
				data, _, ok := w.store.Object(o.Prefix + "/manifest.json")
				is.True(t, ok, "there is no manifest")
				return strings.Count(string(data), `"snapshot"`)
			}
			db := open()
			exec(t, db, t1)
			for i := range test.commits - 1 {
				is.Equal(t, 0, named())
				exec(t, db, fmt.Sprintf("insert into t1 (v1) values (%v)", i))
			}
			// The snapshot is written after the commit, which does not wait for it. Its event comes last, and a close before
			// that would cut it off.
			for len(log.of("snapshot")) < test.snapshots {
				is.NotError(t, w.host.Sleep(t.Context(), time.Millisecond))
			}
			is.NotError(t, db.Close())
			is.Equal(t, test.snapshots, named())
			// Nothing at the default level says that a snapshot was written.
			is.Equal(t, test.snapshots, len(log.of("snapshot")), name)
			for _, event := range log.of("snapshot") {
				is.True(t, strings.HasPrefix(event, "level=DEBUG ") && strings.Contains(event, " outcome=written "), event)
			}
			log.calm(t)

			// An instance with an empty cache starts from it, and says so in the event of its catch-up.
			o.CacheDir += "-empty"
			db = open()
			is.Equal(t, test.commits-1, len(values(t, db, select1)))
			is.NotError(t, db.Close())
			source, applied := "log", test.commits
			if test.snapshots > 0 {
				source, applied = "snapshot", 0
			}
			caughtUp := log.of("catch_up")
			is.True(t, strings.Contains(caughtUp[len(caughtUp)-1], fmt.Sprintf(" catch_up.commits=%v ", applied)), fmt.Sprint(caughtUp))
			is.True(t, strings.Contains(caughtUp[len(caughtUp)-1], fmt.Sprintf(" catch_up.source=%v ", source)), fmt.Sprint(caughtUp))
			log.calm(t)
		}
	})

	t.Run("should fail on local problems only", func(t *testing.T) {
		w := newWorld(t)
		file := filepath.Join(w.dir, "file")
		is.NotError(t, os.WriteFile(file, nil, 0o600))
		cases := []struct {
			name   string
			change func(o *s4ql.Options)
			want   string
		}{
			{name: "no cache directory", change: func(o *s4ql.Options) { o.CacheDir = "" }, want: "s4ql: open: the options name no cache directory"},
			{name: "a negative close timeout", change: func(o *s4ql.Options) { o.CloseTimeout = -time.Second }, want: "s4ql: open: the close timeout -1s is negative"},
			{name: "a negative limit of the spool of a catch-up", change: func(o *s4ql.Options) { o.CatchUpSpoolLimit = -1 }, want: "s4ql: open: the catch-up spool limit -1 is negative"},
			{name: "a cache directory that is a file", change: func(o *s4ql.Options) { o.CacheDir = file }, want: "s4ql: open: the cache directory: "},
			{name: "a prefix that cannot be part of a key", change: func(o *s4ql.Options) { o.Prefix = "a/../b" }, want: "s4ql: open: "},
		}
		for _, c := range cases {
			o := w.options("a")
			c.change(&o)
			_, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
			is.True(t, strings.HasPrefix(failed(t, err).Error(), c.want), fmt.Sprint(c.name, ": ", err))
		}

		// A cache that is no SQLite database cannot be opened.
		o := w.options("broken")
		is.NotError(t, os.MkdirAll(o.CacheDir, 0o700))
		is.NotError(t, os.WriteFile(filepath.Join(o.CacheDir, "cache.db"), []byte(strings.Repeat("no database ", 100)), 0o600))
		_, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
		is.True(t, strings.HasPrefix(failed(t, err).Error(), "s4ql: open the cache: "), err.Error())
	})

	t.Run("should bound the pool by a quarter of the process's limit of open files, which the application can change", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		is.Equal(t, s4ql.MaxOpenConns(s4ql.FileLimit()), db.Stats().MaxOpenConnections)

		db.SetMaxOpenConns(readers)
		is.Equal(t, readers, db.Stats().MaxOpenConnections)
		exec(t, db, t1, insert1)
		is.EqualSlice(t, []int64{1}, values(t, db, select1))

		db.SetMaxOpenConns(0)
		is.Equal(t, 0, db.Stats().MaxOpenConnections)
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
	})

	t.Run("should come up as a spare while another instance holds the lease, and serve with its commits after it has closed", func(t *testing.T) {
		w := newWorld(t)
		first := w.serve(t, "a")
		exec(t, first, t1, insert1)

		second := w.open(t, "b")
		// Nothing tells the test when the spare has looked at the lease, so it asks only what holds
		// at any time while the first holds the lease: the spare does not serve.
		for i := range 3 {
			_, err := second.ExecContext(t.Context(), "insert into t1 (v1) values (2)")
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
			_, err = second.QueryContext(t.Context(), select1)
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
			exec(t, first, fmt.Sprint("insert into t1 (v1) values (", 10+i, ")"))
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		is.Error(t, context.DeadlineExceeded, failed(t, second.PingContext(ctx)))
		is.Equal(t, 4, len(values(t, first, select1)))

		// The lease of the first lasts an hour, so the second serves only because the close of the
		// first releases it.
		is.NotError(t, first.Close())
		is.NotError(t, second.PingContext(t.Context()))
		is.Equal(t, 4, len(values(t, second, select1)))
		exec(t, second, "insert into t1 (v1) values (2)")
	})
}

func TestMaxOpenConns(t *testing.T) {
	tests := []struct {
		name    string
		limit   uint64
		limited bool
		want    int
	}{
		{name: "should give no bound for no limit", limit: 0, limited: false, want: 0},
		{name: "should give no bound for no limit, whatever the number", limit: 1024, limited: false, want: 0},
		{name: "should give 1 for a limit of 0", limit: 0, limited: true, want: 1},
		{name: "should give 1 for a limit of 1", limit: 1, limited: true, want: 1},
		{name: "should give 1 for a limit of 2", limit: 2, limited: true, want: 1},
		{name: "should give 1 for a limit of 3", limit: 3, limited: true, want: 1},
		{name: "should give 1 for a limit of 4", limit: 4, limited: true, want: 1},
		{name: "should give 1 for a limit of 5", limit: 5, limited: true, want: 1},
		{name: "should give 1 for a limit of 6", limit: 6, limited: true, want: 1},
		{name: "should give 1 for a limit of 7", limit: 7, limited: true, want: 1},
		{name: "should give 2 for a limit of 8", limit: 8, limited: true, want: 2},
		{name: "should give 2 for a limit of 11", limit: 11, limited: true, want: 2},
		{name: "should give a quarter of a limit of 1024", limit: 1024, limited: true, want: 256},
		{name: "should give a quarter of a limit of 61440", limit: 61440, limited: true, want: 15360},
		{name: "should give a quarter of a limit of 1048576", limit: 1048576, limited: true, want: 262144},
		{name: "should give a quarter of a very large limit, at most the largest int", limit: math.MaxUint64, limited: true, want: min(math.MaxUint64/4, math.MaxInt)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, s4ql.MaxOpenConns(test.limit, test.limited))
		})
	}
}

func TestOpen_cacheDir(t *testing.T) {
	t.Run("should make a second instance of the same database on the same cache directory a spare, which serves from the cache when it gets the lease", func(t *testing.T) {
		w := newWorld(t)
		first := w.serve(t, "a")
		exec(t, first, t1, insert1)

		second := w.open(t, "a")
		_, err := second.QueryContext(t.Context(), select1)
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		exec(t, first, "insert into t1 (v1) values (2)")

		is.NotError(t, first.Close())
		is.NotError(t, second.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1, 2}, values(t, second, select1))
		exec(t, second, "insert into t1 (v1) values (3)")
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, second, select1))
	})

	t.Run("should record in a new cache the endpoint, the bucket, and the prefix of its database", func(t *testing.T) {
		w := newWorld(t)
		for i, c := range []struct {
			endpoint, bucket, prefix, want string
		}{
			{endpoint: "", bucket: "bucket", prefix: "", want: "s3://bucket/"},
			{endpoint: "", bucket: "bucket", prefix: "app/one", want: "s3://bucket/app/one"},
			{endpoint: "https://t3.storage.dev", bucket: "bucket", prefix: "app", want: "s3://bucket/app at https://t3.storage.dev"},
			{endpoint: "http://127.0.0.1:9000", bucket: "my.bucket", prefix: "a b/smørrebrød?x", want: "s3://my.bucket/a%20b/sm%C3%B8rrebr%C3%B8d%3Fx at http://127.0.0.1:9000"},
		} {
			o := w.options(fmt.Sprint(i))
			o.Endpoint, o.Bucket, o.Prefix = c.endpoint, c.bucket, c.prefix
			db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
			is.NotError(t, err)
			is.NotError(t, db.Close())
			is.Equal(t, c.want, cacheIdentity(t, o.CacheDir))
		}
	})

	t.Run("should refuse at open a cache directory of another database, whether another instance runs on it or not, and leave the cache as it is", func(t *testing.T) {
		w := newWorld(t)
		o := w.options("a")
		o.Endpoint, o.Bucket = "https://t3.storage.dev", "bucket"
		first, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
		is.NotError(t, err)
		is.NotError(t, first.PingContext(t.Context()))
		exec(t, first, t1, insert1)

		for _, running := range []bool{true, false} {
			if !running {
				is.NotError(t, first.Close())
			}
			for _, c := range []struct {
				name   string
				change func(o *s4ql.Options)
				opens  string
			}{
				{name: "another prefix", change: func(o *s4ql.Options) { o.Prefix = "other" }, opens: "s3://bucket/other at https://t3.storage.dev"},
				{name: "another bucket", change: func(o *s4ql.Options) { o.Bucket = "other" }, opens: "s3://other/db at https://t3.storage.dev"},
				{name: "another endpoint", change: func(o *s4ql.Options) { o.Endpoint = "https://fly.storage.tigris.dev" }, opens: "s3://bucket/db at https://fly.storage.tigris.dev"},
				{name: "no endpoint", change: func(o *s4ql.Options) { o.Endpoint = "" }, opens: "s3://bucket/db"},
			} {
				other := o
				c.change(&other)
				_, err := s4ql.OpenStore(t.Context(), w.host, w.client(), other, coreOptions())
				want := fmt.Sprintf(`s4ql: open the cache: the cache belongs to another database: it records the database "s3://bucket/db at https://t3.storage.dev", and this instance opens the database %q`, c.opens)
				is.Equal(t, want, failed(t, err).Error(), c.name)
				is.True(t, !errors.Is(err, s4ql.ErrStopped), c.name)
			}
		}

		// The cache is as it was, and its own database opens on it.
		is.Equal(t, "s3://bucket/db at https://t3.storage.dev", cacheIdentity(t, o.CacheDir))
		again, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
		is.NotError(t, err)
		defer func() { is.NotError(t, again.Close()) }()
		is.NotError(t, again.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1}, values(t, again, select1))
	})

	t.Run("should open exactly one of two databases that open one new cache directory at once, many times", func(t *testing.T) {
		w := newWorld(t)
		for i := range 20 {
			prefixes := []string{fmt.Sprint("one", i), fmt.Sprint("two", i)}
			dbs := make([]*sql.DB, len(prefixes))
			errs := make([]error, len(prefixes))
			start := make(chan struct{})
			var wg sync.WaitGroup
			for j, prefix := range prefixes {
				o := w.options(fmt.Sprint(i))
				o.Prefix = prefix
				s := w.client()
				wg.Go(func() {
					<-start
					dbs[j], errs[j] = s4ql.OpenStore(t.Context(), w.host, s, o, coreOptions())
				})
			}
			close(start)
			wg.Wait()

			is.True(t, (errs[0] == nil) != (errs[1] == nil), fmt.Sprint("not exactly one opened: ", errs))
			winner := 0
			if errs[0] != nil {
				winner = 1
			}
			loser := 1 - winner
			is.True(t, strings.Contains(failed(t, errs[loser]).Error(), fmt.Sprintf(`it records the database "s3:///%v", and this instance opens the database "s3:///%v"`, prefixes[winner], prefixes[loser])), errs[loser].Error())
			db := dbs[winner]
			is.NotError(t, db.PingContext(t.Context()))
			exec(t, db, t1)
			is.NotError(t, db.Close())
		}
	})
}

// cacheIdentity is the identity of the database that the cache in the directory dir records.
func cacheIdentity(t *testing.T, dir string) string {
	t.Helper()
	c, err := sqlite.Open(filepath.Join(dir, "cache.db"))
	is.NotError(t, err)
	defer func() { is.NotError(t, c.Close()) }()
	s, err := c.Prepare("select database from s4ql_cache")
	is.NotError(t, err)
	ok, err := s.Step()
	is.NotError(t, err)
	is.True(t, ok, "the cache records no identity")
	identity := s.ColumnText(0)
	is.NotError(t, s.Finalize())
	return identity
}

func TestOpen_sync(t *testing.T) {
	// synced opens an instance with the syncs of the cache that Open has, through a VFS that fails
	// operations on demand, and waits until it serves.
	synced := func(t *testing.T) (*world, *sql.DB, *faultvfs.VFS) {
		t.Helper()
		w := newWorld(t)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		// The VFS is closed after the instance, whose cleanup is registered later.
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		co := syncedCoreOptions()
		co.VFS = vfs.Name()
		db := w.openOn(t, "a", w.client(), co)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, "create table t2 (k int primary key, b blob) strict, without rowid")
		return w, db, vfs
	}
	stopped := func(t *testing.T, db *sql.DB, cause string) {
		t.Helper()
		err := db.PingContext(t.Context())
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		is.True(t, strings.Contains(err.Error(), "local I/O failure: "+cause), err.Error())
		is.True(t, strings.Contains(err.Error(), "(code 1034)"), "not SQLITE_IOERR_FSYNC: "+err.Error())
	}

	t.Run("should stop the instance at the commit whose sync of the write-ahead log fails, which synchronous = full makes at every commit", func(t *testing.T) {
		_, db, vfs := synced(t)
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.WAL, Times: 1})
		// The store has taken the commit before the cache meets the failure, so the insert succeeds.
		_, err := db.ExecContext(t.Context(), "insert into t2 (k, b) values (1, x'00')")
		is.NotError(t, err)
		is.Equal(t, 1, vfs.Failures())
		stopped(t, db, "the commit of the cache after the manifest swap")
	})

	t.Run("should stop the instance when the core's checkpoint of the cache fails, from 1000 frames in the write-ahead log", func(t *testing.T) {
		_, db, vfs := synced(t)
		// Only a checkpoint that copies the whole log syncs the file of the cache. A blob of 5 MB
		// fills more than 1000 pages of 4096 bytes, so the commit of the cache leaves more than
		// 1000 frames in the log, and the core checkpoints after it.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: faultvfs.MainDB, Times: 1})
		_, err := db.ExecContext(t.Context(), "insert into t2 (k, b) values (1, ?)", make([]byte, 5<<20))
		is.NotError(t, err)
		is.Equal(t, 1, vfs.Failures())
		stopped(t, db, "a checkpoint of the cache")
	})
}

func TestOptions_Logger(t *testing.T) {
	t.Run("should log the open, the close, and the first answer of a stop, with the events of the core and of the engine", func(t *testing.T) {
		w := newWorld(t)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		co := coreOptions()
		co.VFS = vfs.Name()
		var log lines
		o := w.options("a")
		o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, co)
		is.NotError(t, err)
		defer func() { _ = db.Close() }()

		is.EqualSlice(t, []string{fmt.Sprint("level=INFO msg=open db.prefix=db cache.path=", filepath.Join(o.CacheDir, "cache.db"), " db.identity=s3:///db pool.max_open_conns=", s4ql.MaxOpenConns(s4ql.FileLimit()))}, log.of("open"))
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)
		is.Equal(t, 1, len(log.of("statement")))
		is.True(t, len(log.of("lease")) > 0, "no event of the core")
		is.Equal(t, 0, len(log.of("stop_seen")))

		// The cache fails at the insert, which stops the instance.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.WAL})
		_, _ = db.ExecContext(t.Context(), insert1)
		for range 3 {
			_, err = db.ExecContext(t.Context(), insert1)
			is.Error(t, s4ql.ErrStopped, failed(t, err))
		}
		is.Error(t, s4ql.ErrStopped, failed(t, db.PingContext(t.Context())))
		seen := log.of("stop_seen")
		is.Equal(t, 1, len(seen))
		is.True(t, strings.HasPrefix(seen[0], `level=WARN msg=stop_seen db.prefix=db error="s4ql: `), seen[0])
		is.Equal(t, 1, len(log.of("stop")))

		is.NotError(t, db.Close())
		is.EqualSlice(t, []string{"level=INFO msg=close db.prefix=db"}, log.of("close"))
	})

	t.Run("should log nothing above Info when a close cuts off a request in the background", func(t *testing.T) {
		names := func(body []byte) bool { return bytes.Contains(body, []byte(`"snapshot"`)) }
		for _, test := range []struct {
			name string
			// commits is the option SnapshotCommits, whose default is 1000, which the 0 selects.
			commits int
			// holds reports whether the store keeps the request without an answer.
			holds func(method, key string, body []byte) bool
			// event of the request that is cut off.
			event string
		}{
			{"an object of a snapshot", 2, func(method, key string, _ []byte) bool {
				return method == http.MethodPut && strings.HasPrefix(key, "db/snapshots/")
			}, "operation=create store.key=db/snapshots/"},
			{"an object of the first snapshot by default", 0, func(method, key string, _ []byte) bool {
				return method == http.MethodPut && strings.HasPrefix(key, "db/snapshots/")
			}, "operation=create store.key=db/snapshots/"},
			{"the renewal of the lease that names a snapshot", 2, func(method, key string, body []byte) bool {
				return method == http.MethodPut && key == "db/manifest.json" && names(body)
			}, "operation=swap store.key=db/manifest.json "},
			{"the read of the manifest", 2, func(method, key string, _ []byte) bool {
				return method == http.MethodGet && key == "db/manifest.json"
			}, "operation=get store.key=db/manifest.json "},
			{"the download of a commit", 2, func(method, key string, _ []byte) bool {
				return method == http.MethodGet && strings.HasPrefix(key, "db/commits/")
			}, "operation=get store.key=db/commits/"},
		} {
			t.Run(test.name, func(t *testing.T) {
				s3test.Isolate(t)
				w := newWorld(t)
				server := s3test.NewServer(t)
				// open an instance with the cache of the name on the server, with timeouts that no machine reaches.
				open := func(cache string, log io.Writer) *sql.DB {
					o := w.options(cache)
					o.SnapshotCommits = test.commits
					o.Logger = slog.New(slog.NewTextHandler(log, nil))
					client, err := s3store.New(t.Context(), s3store.Options{
						Bucket: "bucket", Endpoint: server.URL, Region: "us-east-1", PathStyle: true, AccessKeyID: "test", SecretAccessKey: "test", Logger: o.Logger,
					})
					is.NotError(t, err)
					co := coreOptions()
					co.StoreTimeout, co.ObjectTimeout = time.Hour/2, time.Hour
					db, err := s4ql.OpenOwnedStore(t.Context(), w.host, client, o, co)
					is.NotError(t, err)
					t.Cleanup(func() { _ = db.Close() })
					return db
				}
				db := open("a", io.Discard)
				is.NotError(t, db.PingContext(t.Context()))
				exec(t, db, t1)
				if test.commits == 0 {
					for i := range 998 {
						exec(t, db, fmt.Sprintf("insert into t1 (v1) values (%v)", 2+i))
					}
				}
				is.NotError(t, db.Close())

				held := make(chan struct{})
				var once sync.Once
				server.SetHook(func(w http.ResponseWriter, r *http.Request) bool {
					body, err := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					if err != nil || !test.holds(r.Method, server.Key(r), body) {
						return false
					}
					first := false
					once.Do(func() { first = true })
					if !first {
						return false
					}
					close(held)
					<-r.Context().Done()
					return true
				})
				var log lines
				db = open("b", &log)
				if strings.Contains(test.name, "snapshot") {
					is.NotError(t, db.PingContext(t.Context()))
					exec(t, db, insert1)
				}
				<-held
				is.NotError(t, db.Close())

				requests := log.of("store_request")
				is.Equal(t, 1, len(requests), strings.Join(requests, "\n"))
				is.True(t, strings.HasPrefix(requests[0], "level=INFO msg=store_request "+test.event), requests[0])
				log.calm(t)
			})
		}
	})

	t.Run("should log a close that fails as a warning", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		var log lines
		o := w.options("a")
		o.Logger = slog.New(slog.NewTextHandler(&log, nil))
		o.CloseTimeout = 100 * time.Millisecond
		db, err := s4ql.OpenStore(t.Context(), w.host, s, o, coreOptions())
		is.NotError(t, err)
		is.NotError(t, db.PingContext(t.Context()))
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		s.down(true)
		_ = failed(t, db.Close())
		closes := log.of("close")
		is.Equal(t, 1, len(closes))
		is.True(t, strings.HasPrefix(closes[0], "level=WARN msg=close db.prefix=db error="), closes[0])

		// A statement on a closed instance is answered with a stop, which is no stop to report.
		_, err = conn.ExecContext(t.Context(), t1)
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		is.NotError(t, conn.Close())
		is.Equal(t, 0, len(log.of("stop_seen")))
	})
}

func TestOptions_TracerProvider(t *testing.T) {
	const create = "create table t (k int primary key, v text, w text) strict, without rowid"

	t.Run("should trace a read in autocommit as the one span of its statement below the caller's span", func(t *testing.T) {
		db, spans, open := openTraced(t)
		execTraced(t, t.Context(), db, create)
		execTraced(t, t.Context(), db, "insert into t (k, v, w) values (1, 'hunter2', ?)", "hunter2")

		ctx, caller := spans.Provider.Tracer("test").Start(t.Context(), "caller")
		rows, err := db.QueryContext(ctx, "select k from t where v = 'hunter2' and w = ? order by k", "hunter2")
		is.NotError(t, err)
		var keys []int64
		for rows.Next() {
			var k int64
			is.NotError(t, rows.Scan(&k))
			keys = append(keys, k)
		}
		is.NotError(t, rows.Err())
		is.NotError(t, rows.Close())
		caller.End()
		is.EqualSlice(t, []int64{1}, keys)

		checkTrace(t, spans, open, caller, `
caller internal
  s4ql.statement client db.collection.name="t" db.operation.name="select" db.query.text="select k from t where v = ? and w = ? order by k" db.system.name="s4ql"
`)
	})

	t.Run("should trace a write in autocommit as its statement, its commit below that, and the requests of the commit below that", func(t *testing.T) {
		db, spans, open := openTraced(t)
		execTraced(t, t.Context(), db, create)

		ctx, caller := spans.Provider.Tracer("test").Start(t.Context(), "caller")
		execTraced(t, ctx, db, "insert into t (k, v, w) values (1, 'hunter2', ?)", "hunter2")
		caller.End()

		checkTrace(t, spans, open, caller, `
caller internal
  s4ql.statement client db.collection.name="t" db.operation.name="insert" db.query.text="insert into t (k, v, w) values (?, ?, ?)" db.system.name="s4ql"
    s4ql.commit internal
      s3.create client
      s3.swap client
`)
	})

	t.Run("should trace a commit that fills the write-ahead log with a checkpoint below the commit", func(t *testing.T) {
		db, spans, open := openTraced(t)
		execTraced(t, t.Context(), db, "create table b (k int primary key, v blob, w text, x text) strict, without rowid")

		// A commit checkpoints the cache from 1000 frames in its write-ahead log. A blob of 5 MiB
		// fills 1280 pages of SQLite's default size of 4096 bytes, so it puts more than that into the
		// log, and the few frames of the writes of the other cases into a new cache put far less.
		ctx, caller := spans.Provider.Tracer("test").Start(t.Context(), "caller")
		execTraced(t, ctx, db, "insert into b (k, v, w, x) values (1, ?, 'hunter2', ?)", make([]byte, 5<<20), "hunter2")
		caller.End()

		checkTrace(t, spans, open, caller, `
caller internal
  s4ql.statement client db.collection.name="b" db.operation.name="insert" db.query.text="insert into b (k, v, w, x) values (?, ?, ?, ?)" db.system.name="s4ql"
    s4ql.commit internal
      s3.create client
      s3.swap client
      s4ql.checkpoint internal
`)
	})

	t.Run("should trace a transaction below the span of its begin, its commit and the requests below the transaction, and its statements below the spans of their own calls", func(t *testing.T) {
		db, spans, open := openTraced(t)
		execTraced(t, t.Context(), db, create)

		tracer := spans.Provider.Tracer("test")
		ctx, caller := tracer.Start(t.Context(), "caller")
		beginCtx, begin := tracer.Start(ctx, "begin")
		tx, err := db.BeginTx(beginCtx, nil)
		is.NotError(t, err)
		begin.End()
		firstCtx, first := tracer.Start(ctx, "first")
		_, err = tx.ExecContext(firstCtx, "insert into t (k, v, w) values (1, 'hunter2', ?)", "hunter2")
		is.NotError(t, err)
		first.End()
		secondCtx, second := tracer.Start(ctx, "second")
		_, err = tx.ExecContext(secondCtx, "update t set w = 'hunter2' || ? where k = 1", "hunter2")
		is.NotError(t, err)
		second.End()
		is.NotError(t, tx.Commit())
		caller.End()

		checkTrace(t, spans, open, caller, `
caller internal
  begin internal
    s4ql.transaction internal db.system.name="s4ql"
      s4ql.commit internal
        s3.create client
        s3.swap client
  first internal
    s4ql.statement client db.collection.name="t" db.operation.name="insert" db.query.text="insert into t (k, v, w) values (?, ?, ?)" db.system.name="s4ql"
  second internal
    s4ql.statement client db.collection.name="t" db.operation.name="update" db.query.text="update t set w = ? || ? where k = ?" db.system.name="s4ql"
`)
	})

	t.Run("should trace a transaction that is rolled back below the span of its begin, without a commit or requests, and its statements below the spans of their own calls", func(t *testing.T) {
		db, spans, open := openTraced(t)
		execTraced(t, t.Context(), db, create)

		tracer := spans.Provider.Tracer("test")
		ctx, caller := tracer.Start(t.Context(), "caller")
		beginCtx, begin := tracer.Start(ctx, "begin")
		tx, err := db.BeginTx(beginCtx, nil)
		is.NotError(t, err)
		begin.End()
		firstCtx, first := tracer.Start(ctx, "first")
		_, err = tx.ExecContext(firstCtx, "insert into t (k, v, w) values (1, 'hunter2', ?)", "hunter2")
		is.NotError(t, err)
		first.End()
		secondCtx, second := tracer.Start(ctx, "second")
		var w string
		is.NotError(t, tx.QueryRowContext(secondCtx, "select w from t where v = 'hunter2' and w = ?", "hunter2").Scan(&w))
		second.End()
		is.NotError(t, tx.Rollback())
		caller.End()

		checkTrace(t, spans, open, caller, `
caller internal
  begin internal
    s4ql.transaction internal db.system.name="s4ql"
  first internal
    s4ql.statement client db.collection.name="t" db.operation.name="insert" db.query.text="insert into t (k, v, w) values (?, ?, ?)" db.system.name="s4ql"
  second internal
    s4ql.statement client db.collection.name="t" db.operation.name="select" db.query.text="select w from t where v = ? and w = ?" db.system.name="s4ql"
`)
	})
}

// execTraced runs the statement query with the arguments on db, in ctx, and fails the test if it
// fails.
func execTraced(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(ctx, query, args...)
	is.NotError(t, err, query)
}

// checkTrace of the span caller, which has ended, among the spans of the test, which opened its
// database in the context of the span open: that the spans of the caller's trace have all ended and
// are the tree want, as [spanTree.render] writes it, of the scope of s4ql but for the test's own, and
// none with a status; that the instance has begun background work (the lease, the watch of the
// manifest, catch-up, or the settling of unknown outcomes), none of which is in the trace of open or
// of caller; and that no span holds the marked value hunter2 in its name, an attribute, an event, or
// its status. It only looks at the caller's trace for the tree, so that background work during the
// test, such as a renewal of the lease, cannot change it.
func checkTrace(t *testing.T, spans *s3test.Spans, open, caller trace.Span, want string) {
	t.Helper()
	id := caller.SpanContext().TraceID()
	tree := treeOf(spans.Ended(), id)
	top, ok := tree[caller.SpanContext().SpanID()]
	is.True(t, ok, "the caller's span has ended")
	got, rendered := tree.render(top)
	is.Equal(t, strings.TrimPrefix(want, "\n"), got)
	is.Equal(t, len(tree), rendered, "every span of the trace descends from the caller's span")
	is.Equal(t, len(tree), len(treeOf(spans.Started(), id)), "every span of the trace has ended")
	for _, s := range tree {
		if s.InstrumentationScope().Name != "test" {
			is.Equal(t, "maragu.dev/s4ql", s.InstrumentationScope().Name, s.Name())
		}
		is.Equal(t, codes.Unset, s.Status().Code, s.Name())
	}

	opened := treeOf(spans.Started(), open.SpanContext().TraceID())
	is.Equal(t, 1, len(opened), "only the span of the open is in its trace")
	var background int
	for _, s := range spans.Started() {
		if slices.Contains([]string{"s4ql.lease", "s4ql.watch", "s4ql.catch_up", "s4ql.settle"}, s.Name()) {
			background++
			is.True(t, s.SpanContext().TraceID() != id, s.Name()+" is in the caller's trace")
		}
	}
	is.True(t, background > 0, "the instance has begun background work, such as the take of the lease")

	for _, s := range spans.Started() {
		is.True(t, !strings.Contains(s.Name(), "hunter2"), s.Name())
		is.True(t, !strings.Contains(s.Status().Description, "hunter2"), s.Name())
		for _, kv := range s.Attributes() {
			is.True(t, !strings.Contains(kv.Value.String(), "hunter2"), s.Name()+" "+string(kv.Key))
		}
		for _, e := range s.Events() {
			is.True(t, !strings.Contains(e.Name, "hunter2"), s.Name())
			for _, kv := range e.Attributes {
				is.True(t, !strings.Contains(kv.Value.String(), "hunter2"), s.Name()+" "+e.Name+" "+string(kv.Key))
			}
		}
	}
}

// openTraced opens a database on a server of objects in memory, whose spans it records, and waits
// until it serves, both in the context of the span that it gives, which has ended. The database is
// closed when the test ends.
func openTraced(t *testing.T) (*sql.DB, *s3test.Spans, trace.Span) {
	t.Helper()
	s3test.Isolate(t)
	srv := s3test.NewServer(t)
	spans := s3test.Trace(t)
	ctx, open := spans.Provider.Tracer("test").Start(t.Context(), "open")
	db, err := s4ql.Open(ctx, s4ql.Options{
		Bucket: "bucket", Prefix: "db", Endpoint: srv.URL, Region: "eu-north-1", AccessKeyID: "id", SecretAccessKey: "secret",
		PathStyle: true, CacheDir: t.TempDir(), TracerProvider: spans.Provider,
	})
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, db.Close()) })
	is.NotError(t, db.PingContext(ctx))
	open.End()
	return db, spans, open
}

// spanTree is the spans of one trace, by their IDs.
type spanTree map[trace.SpanID]sdktrace.ReadOnlySpan

// treeOf the spans of the trace with the ID among spans.
func treeOf(spans []sdktrace.ReadOnlySpan, id trace.TraceID) spanTree {
	tree := spanTree{}
	for _, s := range spans {
		if s.SpanContext().TraceID() == id {
			tree[s.SpanContext().SpanID()] = s
		}
	}
	return tree
}

// render the span top and the spans of the tree that descend from it, one line for each, and give
// the number of lines. A line has the span's name, its kind, and its attributes of the semantic
// conventions for databases, db.collection.name, db.operation.name, db.query.text, and
// db.system.name, in the order of their keys, indented by two spaces for each span above it, and each span
// is followed by its children in the order of their lines.
func (tree spanTree) render(top sdktrace.ReadOnlySpan) (string, int) {
	children := map[trace.SpanID][]sdktrace.ReadOnlySpan{}
	for _, s := range tree {
		children[s.Parent().SpanID()] = append(children[s.Parent().SpanID()], s)
	}
	var lines func(s sdktrace.ReadOnlySpan, depth int) []string
	lines = func(s sdktrace.ReadOnlySpan, depth int) []string {
		line := strings.Repeat("  ", depth) + s.Name() + " " + s.SpanKind().String()
		attrs := slices.Clone(s.Attributes())
		slices.SortFunc(attrs, func(a, b attribute.KeyValue) int { return strings.Compare(string(a.Key), string(b.Key)) })
		for _, kv := range attrs {
			if slices.Contains([]attribute.Key{"db.collection.name", "db.operation.name", "db.query.text", "db.system.name"}, kv.Key) {
				line += fmt.Sprintf(" %v=%q", kv.Key, kv.Value.String())
			}
		}
		var below [][]string
		for _, c := range children[s.SpanContext().SpanID()] {
			below = append(below, lines(c, depth+1))
		}
		slices.SortFunc(below, func(a, b []string) int { return strings.Compare(strings.Join(a, "\n"), strings.Join(b, "\n")) })
		return append([]string{line}, slices.Concat(below...)...)
	}
	all := lines(top, 0)
	return strings.Join(all, "\n") + "\n", len(all)
}

// lines of a log in the text format of log/slog.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// of the events with the given name, each without its time.
func (l *lines) of(event string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var events []string
	for line := range strings.Lines(l.b.String()) {
		_, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if strings.Contains(rest, " msg="+event+" ") || strings.HasSuffix(rest, " msg="+event) {
			events = append(events, rest)
		}
	}
	return events
}

// calm checks that no event is above the level Info.
func (l *lines) calm(t *testing.T) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.b.String()) {
		is.True(t, strings.Contains(line, " level=INFO ") || strings.Contains(line, " level=DEBUG "), line)
	}
}

// drivers counts the names that [driverName] has given.
var drivers atomic.Int64

// driverName that no test has registered a driver under: database/sql keeps every driver for the
// life of the process, and a test can run many times in it.
func driverName() string {
	return fmt.Sprint("s4ql-test-", drivers.Add(1))
}

func TestRegister(t *testing.T) {
	t.Run("should open an instance for each sql.Open with the name, and refuse a data source name", func(t *testing.T) {
		w := newWorld(t)
		name := driverName()
		s4ql.RegisterStore(name, w.host, w.client(), w.options("a"), coreOptions())

		_, err := sql.Open(name, "bucket/db")
		is.Equal(t, "s4ql: open: the data source name must be empty, because the options given to Register name the database", failed(t, err).Error())

		db, err := sql.Open(name, "")
		is.NotError(t, err)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1)
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		is.NotError(t, db.Close())

		// A second sql.Open is a second instance, which serves after the first has released the lease.
		db, err = sql.Open(name, "")
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1}, values(t, db, select1))

		// The driver of a database opens a connector and no single connection.
		_, err = db.Driver().Open("")
		is.True(t, strings.HasPrefix(failed(t, err).Error(), "s4ql: "), err.Error())
	})

	t.Run("should leave the pool without a bound, which database/sql sets, and log that", func(t *testing.T) {
		w := newWorld(t)
		name := driverName()
		var log lines
		o := w.options("a")
		o.Logger = slog.New(slog.NewTextHandler(&log, nil))
		s4ql.RegisterStore(name, w.host, w.client(), o, coreOptions())

		db, err := sql.Open(name, "")
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		is.Equal(t, 0, db.Stats().MaxOpenConnections)
		opens := log.of("open")
		is.Equal(t, 1, len(opens))
		is.True(t, strings.HasSuffix(opens[0], " pool.max_open_conns=0"), opens[0])
	})

	t.Run("should fail on a local problem at sql.Open", func(t *testing.T) {
		name := driverName()
		s4ql.Register(name, s4ql.Options{CacheDir: t.TempDir()})
		_, err := sql.Open(name, "")
		is.Equal(t, "s4ql: open: the options name no bucket", failed(t, err).Error())
	})

	t.Run("should panic for a name that is registered, as sql.Register does", func(t *testing.T) {
		name := driverName()
		s4ql.Register(name, s4ql.Options{})
		defer func() {
			is.Equal(t, "sql: Register called twice for driver "+name, fmt.Sprint(recover()))
		}()
		s4ql.Register(name, s4ql.Options{})
	})

	t.Run("should register nothing by itself", func(t *testing.T) {
		for _, name := range sql.Drivers() {
			is.True(t, strings.HasPrefix(name, "s4ql-test-"), name)
		}
	})
}

// TestOpen_s3 is [s4ql.Open] and [s4ql.Register] as an application calls them, on a server that
// answers every request with an error, because the tests use no real bucket: it shows what the
// options reach the store with, and that an instance whose store fails is a spare.
func TestOpen_s3(t *testing.T) {
	s3test.Isolate(t)
	// requests to the server, of which the test reads the first of each instance. It holds more
	// than the instances of the test send before they are closed, and a request beyond it is dropped.
	requests := make(chan string, 1000)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization"):
		default:
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	// conns that the instances have open to the server, which signals changed when one closes.
	var conns struct {
		sync.Mutex
		open    int
		changed chan struct{}
	}
	conns.changed = make(chan struct{}, 1)
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		conns.Lock()
		defer conns.Unlock()
		switch state {
		case http.StateNew:
			conns.open++
		case http.StateClosed, http.StateHijacked:
			conns.open--
			select {
			case conns.changed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	defer srv.Close()
	// allClosed waits until the server has seen every connection closed. An instance that closes
	// closes its connections at once, and one that left them idle would hold them for the 90
	// seconds of the transport's idle timeout, so the wait is bounded from that side alone.
	allClosed := func(t *testing.T) {
		t.Helper()
		limit := time.After(30 * time.Second)
		for {
			conns.Lock()
			open := conns.open
			conns.Unlock()
			if open == 0 {
				return
			}
			select {
			case <-conns.changed:
			case <-limit:
				t.Fatalf("%v connections to the store are open after the close of the instance", open)
			}
		}
	}
	options := func(prefix string) s4ql.Options {
		return s4ql.Options{
			Bucket: "bucket", Prefix: prefix, Endpoint: srv.URL, Region: "eu-north-1", AccessKeyID: "AKIDOFOPTIONS", SecretAccessKey: "secret",
			PathStyle: true, CacheDir: t.TempDir(),
		}
	}

	t.Run("should open on a store that fails, as a spare, and ask the store for the manifest of the database with the credentials of the options", func(t *testing.T) {
		for i, c := range []struct {
			open func(o s4ql.Options) (*sql.DB, error)
			// maxOpen is the bound of the pool that the instance comes with.
			maxOpen int
		}{
			{open: func(o s4ql.Options) (*sql.DB, error) { return s4ql.Open(t.Context(), o) }, maxOpen: s4ql.MaxOpenConns(s4ql.FileLimit())},
			{open: func(o s4ql.Options) (*sql.DB, error) {
				name := driverName()
				s4ql.Register(name, o)
				return sql.Open(name, "")
			}, maxOpen: 0},
		} {
			// A prefix of its own for each instance, so that no request of the other one is taken for
			// one of this.
			prefix := fmt.Sprint("app/db", i)
			db, err := c.open(options(prefix))
			is.NotError(t, err)
			is.Equal(t, c.maxOpen, db.Stats().MaxOpenConnections)
			_, err = db.ExecContext(t.Context(), t1)
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
			_, err = db.ExecContext(t.Context(), "selec")
			is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())

			// The instance reads the manifest as soon as it has started. No request of an instance
			// that was closed is left, because the close waits for the instance's requests.
			first := <-requests
			is.True(t, strings.HasPrefix(first, "GET /bucket/"+prefix+"/manifest.json AWS4-HMAC-SHA256 Credential=AKIDOFOPTIONS/"), first)
			is.True(t, strings.Contains(first, "/eu-north-1/s3/aws4_request"), first)
			is.NotError(t, db.Close())
			// The close of the instance closes its connections to the store.
			allClosed(t)
		}
	})

	t.Run("should fail on options that cannot reach a store", func(t *testing.T) {
		cases := []struct {
			name   string
			change func(o *s4ql.Options)
			want   string
		}{
			{name: "no bucket", change: func(o *s4ql.Options) { o.Bucket = "" }, want: "s4ql: open: the options name no bucket"},
			{name: "an endpoint that is no URL", change: func(o *s4ql.Options) { o.Endpoint = "store" }, want: "s4ql: open: "},
			{name: "no region", change: func(o *s4ql.Options) { o.Region = "" }, want: "s4ql: open: "},
			{name: "an access key without its secret", change: func(o *s4ql.Options) { o.SecretAccessKey = "" }, want: "s4ql: open: "},
			{name: "no cache directory", change: func(o *s4ql.Options) { o.CacheDir = "" }, want: "s4ql: open: the options name no cache directory"},
		}
		for _, c := range cases {
			o := options("app/db")
			c.change(&o)
			_, err := s4ql.Open(t.Context(), o)
			is.True(t, strings.HasPrefix(failed(t, err).Error(), c.want), fmt.Sprint(c.name, ": ", err))
		}
	})
}

// TestOpen_realBucket is [s4ql.Open] and [s4ql.Register] as an application calls them, on a real
// bucket, through database/sql and the public errors only. It skips under -short, and fails without
// the settings of the bucket; see internal/store/s3test. What the storage core does on the bucket
// below the driver is in TestClient_core of internal/store/s3store.
//
// The lease and the watch of a spare have their defaults: a lease of 30 seconds, and a spare that
// reads the manifest every 5 seconds. No subtest waits for a lease to run out, because a close
// releases the lease, so a spare serves at its next read of the manifest after the holder closed. A
// close that cannot release the lease leaves it to run out, which makes the next instance wait for
// it, but changes no answer.
func TestOpen_realBucket(t *testing.T) {
	c := s3test.Load(t)
	client, err := c.Client(t.Context())
	is.NotError(t, err)
	// The settings reach the store through the options only, so the SDK is left nothing else to take
	// them from.
	s3test.Isolate(t)
	dir := t.TempDir()
	// options of the database under the prefix, with the cache directory of the given name among
	// those of the database, since a cache directory is for one database. The close timeout is long,
	// so that a slow network does not make the release of the lease fail. The spans of the instance
	// are written to the log of the test t if it fails, as [s3test.Trace] does, so that a failure
	// shows what went over the wire.
	options := func(t *testing.T, prefix, cache string) s4ql.Options {
		return s4ql.Options{
			Bucket: c.Bucket, Prefix: prefix, Endpoint: c.Endpoint, Region: c.Region, AccessKeyID: c.AccessKeyID,
			SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle, CacheDir: filepath.Join(dir, filepath.FromSlash(prefix), cache),
			CloseTimeout: time.Minute, TracerProvider: s3test.Trace(t).Provider,
		}
	}
	// open an instance, which is closed when the test ends.
	open := func(t *testing.T, prefix, cache string) *sql.DB {
		t.Helper()
		db, err := s4ql.Open(t.Context(), options(t, prefix, cache))
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	// sqliteError requires that err is SQLite's error with the codes and the message.
	sqliteError := func(t *testing.T, code, extended int, message string, err error) {
		t.Helper()
		e, ok := errors.AsType[*s4ql.Error](failed(t, err))
		is.True(t, ok, fmt.Sprint("not SQLite's error: ", err))
		is.Equal(t, s4ql.Error{Code: code, ExtendedCode: extended, Message: message}, *e)
	}

	t.Run("should commit every statement of slice 1 to the bucket, and give the same answers from an empty cache after a restart", func(t *testing.T) {
		prefix := s3test.NewPrefix(t, client, c.Bucket, "s4ql") + "db"
		db := open(t, prefix, "a")
		is.NotError(t, db.PingContext(t.Context()))

		exec(t, db, t1, "create table t2 (k int primary key) strict, without rowid")
		for _, v := range []string{"1", "-9223372036854775808", "9223372036854775807", "-2"} {
			res, err := db.ExecContext(t.Context(), "insert into t1 (v1) values ("+v+")")
			is.NotError(t, err, v)
			n, err := res.RowsAffected()
			is.NotError(t, err)
			is.Equal(t, int64(1), n, v)
		}
		exec(t, db, "insert into t2 (k) values (7)", "drop table t2")

		// check the answers of the database after the statements above, and the errors of SQLite for
		// the statements that fail on that state, none of which is committed.
		check := func(t *testing.T, db *sql.DB) {
			t.Helper()
			is.EqualSlice(t, []int64{-9223372036854775808, -2, 1, 9223372036854775807}, values(t, db, select1))
			_, err := db.ExecContext(t.Context(), insert1)
			sqliteError(t, 19, 1555, "UNIQUE constraint failed: t1.v1", err)
			_, err = db.ExecContext(t.Context(), t1)
			sqliteError(t, 1, 1, "table t1 already exists", err)
			_, err = db.QueryContext(t.Context(), "select * from t2 order by v2")
			sqliteError(t, 1, 1, "no such table: t2", err)
			_, err = db.ExecContext(t.Context(), "insert into t2 (k) values (8)")
			sqliteError(t, 1, 1, "no such table: t2", err)
			_, err = db.ExecContext(t.Context(), "drop table t2")
			sqliteError(t, 1, 1, "no such table: t2", err)
			_, err = db.ExecContext(t.Context(), "insert into t1 (v2) values (3)")
			sqliteError(t, 1, 1, "table t1 has no column named v2", err)
		}
		check(t, db)
		is.NotError(t, db.Close())

		// An empty cache directory replays the log from the bucket.
		db = open(t, prefix, "b")
		is.NotError(t, db.PingContext(t.Context()))
		check(t, db)
		exec(t, db, "drop table t1")
		_, err := db.QueryContext(t.Context(), select1)
		sqliteError(t, 1, 1, "no such table: t1", err)
		is.NotError(t, db.Close())

		// The first cache directory catches up with the drop.
		db = open(t, prefix, "a")
		is.NotError(t, db.PingContext(t.Context()))
		_, err = db.QueryContext(t.Context(), select1)
		sqliteError(t, 1, 1, "no such table: t1", err)
	})

	t.Run("should make a second instance a spare while the first serves, and serve the first's rows after the first has closed", func(t *testing.T) {
		prefix := s3test.NewPrefix(t, client, c.Bucket, "s4ql") + "db"
		first := open(t, prefix, "a")
		is.NotError(t, first.PingContext(t.Context()))
		exec(t, first, t1, insert1)

		second := open(t, prefix, "b")
		// Nothing tells the test when the spare has read the manifest, so it checks only what holds
		// at any time while the first serves: the spare does not serve.
		for i := range 3 {
			_, err := second.ExecContext(t.Context(), "insert into t1 (v1) values (2)")
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
			_, err = second.QueryContext(t.Context(), select1)
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
			exec(t, first, fmt.Sprint("insert into t1 (v1) values (", 10+i, ")"))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		is.Error(t, context.DeadlineExceeded, failed(t, second.PingContext(ctx)))

		is.NotError(t, first.Close())
		is.NotError(t, second.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1, 10, 11, 12}, values(t, second, select1))
		exec(t, second, "insert into t1 (v1) values (2)")
		is.EqualSlice(t, []int64{1, 2, 10, 11, 12}, values(t, second, select1))
	})

	t.Run("should start an empty cache from a snapshot and the commits after it, and give the answers of the instance that wrote it", func(t *testing.T) {
		prefix := s3test.NewPrefix(t, client, c.Bucket, "s4ql") + "db"
		o := options(t, prefix, "a")
		o.SnapshotCommits = 4
		var log lines
		o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		db, err := s4ql.Open(t.Context(), o)
		is.NotError(t, err)
		defer func() { _ = db.Close() }()
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1, "create table t2 (k int primary key, t text unique, b blob, r real default 1.5) strict, without rowid",
			"insert into t2 (k, t, b) values (1, 'æ', x'00ff'), (2, null, null), (5, '', x'')")
		// The snapshot is written after the commit, which does not wait for it, and no other is due before the close.
		for len(log.of("snapshot")) == 0 {
			select {
			case <-t.Context().Done():
				t.Fatal("no snapshot is written")
			case <-time.After(10 * time.Millisecond):
			}
		}
		is.True(t, strings.Contains(log.of("snapshot")[0], " outcome=written "), log.of("snapshot")[0])
		exec(t, db, "create index i1 on t2 (r desc)", "insert into t2 (k, r) values (3, -0.5)")
		state := func(db *sql.DB) string {
			t.Helper()
			rows, err := db.QueryContext(t.Context(), "select k, t, b, r from t2 order by k")
			is.NotError(t, err)
			defer func() { _ = rows.Close() }()
			var all []string
			for rows.Next() {
				var k int64
				var text sql.NullString
				var blob []byte
				var r float64
				is.NotError(t, rows.Scan(&k, &text, &blob, &r))
				all = append(all, fmt.Sprintf("%v %v %#v %v", k, text, blob, r))
			}
			is.NotError(t, rows.Err())
			return fmt.Sprint(values(t, db, select1), all)
		}
		want := state(db)
		is.NotError(t, db.Close())

		o = options(t, prefix, "b")
		log = lines{}
		o.Logger = slog.New(slog.NewTextHandler(&log, nil))
		db, err = s4ql.Open(t.Context(), o)
		is.NotError(t, err)
		defer func() { _ = db.Close() }()
		is.NotError(t, db.PingContext(t.Context()))
		caughtUp := log.of("catch_up")
		is.Equal(t, 1, len(caughtUp))
		is.True(t, strings.Contains(caughtUp[0], " catch_up.source=snapshot ") && strings.Contains(caughtUp[0], " catch_up.commits=2 "), caughtUp[0])
		is.Equal(t, want, state(db))
		_, err = db.ExecContext(t.Context(), "insert into t2 (k, t) values (4, 'æ')")
		sqliteError(t, 19, 2067, "UNIQUE constraint failed: t2.t", err)
	})

	t.Run("should open an instance through Register and sql.Open by name, which serves after a ping", func(t *testing.T) {
		prefix := s3test.NewPrefix(t, client, c.Bucket, "s4ql") + "db"
		name := driverName()
		s4ql.Register(name, options(t, prefix, "a"))
		byName := func() *sql.DB {
			t.Helper()
			db, err := sql.Open(name, "")
			is.NotError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			return db
		}
		db := byName()
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1)
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		is.NotError(t, db.Close())

		// The next instance of the name starts on the cache that the first left.
		db = byName()
		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
	})
}

// faulty is a store that a test makes fail: it can be down, so that every request fails without
// reaching the store, and it can lose the answer of one swap.
type faulty struct {
	store.Store

	mu sync.Mutex
	// isDown makes every request fail.
	isDown bool
	// lose, if it is not nil, is called when the next swap has been applied, whose answer is then
	// lost, and the store is down from then on.
	lose func()
	// swapped, if it is not nil, is called when the next swap has been applied, whose answer is then
	// given as the store gave it.
	swapped func()
	// create, if it is not nil, is called before the next create is sent.
	create func()
}

var errFault = errors.New("fault of the test")

// closing is a [faulty] store that counts its closes.
type closing struct {
	faulty
	closes atomic.Int32
}

func (c *closing) Close() error {
	c.closes.Add(1)
	return nil
}

// down sets whether every request fails.
func (f *faulty) down(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.isDown = down
}

// loseNext makes the store apply the next swap, lose its answer, call then, and be down.
func (f *faulty) loseNext(then func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lose = then
}

// afterSwap makes the store call then once the next swap has been applied, and then give its answer.
func (f *faulty) afterSwap(then func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swapped = then
}

// beforeCreate makes the store call then before it sends the next create.
func (f *faulty) beforeCreate(then func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.create = then
}

func (f *faulty) check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.isDown {
		return errFault
	}
	return nil
}

func (f *faulty) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if err := f.check(); err != nil {
		return nil, "", err
	}
	return f.Store.Get(ctx, key)
}

func (f *faulty) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if err := f.check(); err != nil {
		return "", err
	}
	f.mu.Lock()
	then := f.create
	f.create = nil
	f.mu.Unlock()
	if then != nil {
		then()
	}
	return f.Store.Create(ctx, key, content, checksum)
}

func (f *faulty) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if err := f.check(); err != nil {
		return "", err
	}
	v, err := f.Store.Swap(ctx, key, from, content, checksum)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil && f.swapped != nil {
		then := f.swapped
		f.swapped = nil
		// then can make requests of its own, which take the lock.
		f.mu.Unlock()
		then()
		f.mu.Lock()
	}
	if err == nil && f.lose != nil {
		f.lose()
		f.lose, f.isDown = nil, true
		return "", errFault
	}
	return v, err
}
