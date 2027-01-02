package core

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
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

	t.Run("should keep SQLite from preparing a statement at rest again for a parameter of 0 or 1", func(t *testing.T) {
		cn := openText(t)
		is.NotError(t, cn.exec("create table t (a int primary key, b int not null) strict, without rowid"))
		is.NotError(t, cn.exec("create index i on t (b)"))
		const sql = "select * from t indexed by i where b = ?1 order by a"
		for _, b := range []int64{0, 1, 7, 0, 1, 1} {
			is.NotError(t, cn.exec(sql, b))
		}
		is.Equal(t, 0, cn.stmts[sql].Reprepared())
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

func TestConn_settle(t *testing.T) {
	open := func(t *testing.T) *conn {
		t.Helper()
		c, err := openConn(sqlite.OpenVFS, filepath.Join(t.TempDir(), "cache.db"), Options{BusyTimeout: time.Second, LengthLimit: 1 << 20})
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, c.close(false)) })
		return c
	}

	t.Run("should keep the statements that were used last, and fewer than twice the most, however many one transaction runs", func(t *testing.T) {
		c := open(t)
		for i := range 20 * maxResting {
			for _, sql := range []string{"select 0", fmt.Sprint("select ", i+1)} {
				is.NotError(t, c.exec(sql))
			}
			is.True(t, len(c.stmts) < 2*maxResting)
			is.True(t, c.stmts["select 0"] != nil)
			is.True(t, c.stmts[fmt.Sprint("select ", i+1)] != nil)
		}
		long := func(i int) string { return fmt.Sprint("select ", i, " -- ", strings.Repeat("x", maxRestingLength)) }
		rest := len(c.stmts)
		for i := range 3 * maxRestingLong {
			is.NotError(t, c.exec(long(i)))
			is.Equal(t, rest+min(i+1, maxRestingLong), len(c.stmts))
			is.True(t, c.stmts[long(i)] != nil)
		}
	})

	t.Run("should keep the statements that came to rest last, and none with a long text", func(t *testing.T) {
		c := open(t)
		sql := func(i int) string { return fmt.Sprint("select ", i) }
		for i := range maxResting + 10 {
			is.NotError(t, c.exec(sql(i)))
		}
		// The first one comes to rest again.
		is.NotError(t, c.exec(sql(0)))
		long := "select 1 -- " + strings.Repeat("x", maxRestingLength)
		is.NotError(t, c.exec(long))
		is.Equal(t, maxResting+11, len(c.stmts))

		c.settle()

		is.Equal(t, maxResting, len(c.stmts))
		is.True(t, c.stmts[sql(0)] != nil)
		is.True(t, c.stmts[sql(10)] == nil)
		is.True(t, c.stmts[sql(11)] != nil)
		is.True(t, c.stmts[long] == nil)
	})

	t.Run("should keep the memory of the texts that it builds, but not that of a long one", func(t *testing.T) {
		c := open(t)
		is.NotError(t, c.execText(c.text().add("select 1")))
		kept := cap(c.built.b)
		c.settle()
		is.Equal(t, kept, cap(c.built.b))
		is.NotError(t, c.execText(c.text().add("select 1 where 1 in (").parameters(maxScanValues).add(")")))
		is.True(t, cap(c.built.b) > maxRestingLength)
		c.settle()
		is.Equal(t, 0, cap(c.built.b))
		is.Equal(t, 1, len(c.stmts))
	})

	t.Run("should keep the memory of the arguments of most statements, but not that of many", func(t *testing.T) {
		c := open(t)
		is.NotError(t, c.exec("select ?1, ?2", "a", "b"))
		kept := cap(c.args)
		is.True(t, kept >= 2)
		c.settle()
		is.Equal(t, kept, cap(c.args))
		is.NotError(t, c.execText(c.text().add("select 1 where 1 in (").parameters(maxScanValues).add(")"), slices.Repeat([]any{"a"}, maxScanValues)...))
		is.True(t, cap(c.args) >= maxScanValues)
		c.settle()
		is.Equal(t, 0, cap(c.args))
	})

	t.Run("should let go of the values that were bound to a statement at rest", func(t *testing.T) {
		c := open(t)
		const sql = "select ?1 is null"
		is.NotError(t, c.exec(sql, "a value"))
		ok, err := c.stmts[sql].Step()
		is.NotError(t, err)
		is.True(t, ok)
		is.Equal(t, int64(1), c.stmts[sql].ColumnInt64(0))
	})

	t.Run("should keep the tables that were looked up, up to a number of them", func(t *testing.T) {
		c := open(t)
		for i := range maxTables {
			c.tables[fmt.Sprint("t", i)] = nil
		}
		c.settle()
		is.Equal(t, maxTables, len(c.tables))
		c.tables["one more"] = nil
		c.settle()
		is.Equal(t, 0, len(c.tables))
	})
}

func TestConn_snapshot(t *testing.T) {
	// open gives two connections to one new cache: one that reads, and one that writes.
	open := func(t *testing.T) (reads, writes *conn) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "cache.db")
		conns := []**conn{&writes, &reads}
		for _, c := range conns {
			var err error
			*c, err = openConn(sqlite.OpenVFS, path, Options{BusyTimeout: time.Second, LengthLimit: 1000})
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, (*c).close(false)) })
			is.NotError(t, (*c).setUp(true, "db-id"))
		}
		return reads, writes
	}
	version := func(t *testing.T, c *conn) (v int64) {
		t.Helper()
		is.NotError(t, c.query("pragma schema_version", func(s *sqlite.Stmt) error {
			v = s.ColumnInt64(0)
			return nil
		}))
		return v
	}

	t.Run("should give the position and the version of the schema of the state that the transaction sees, whatever another connection commits", func(t *testing.T) {
		reads, writes := open(t)
		for n := range 3 {
			expected, err := writes.position()
			is.NotError(t, err)
			schema := version(t, writes)
			position, got, begun, err := reads.snapshot()
			is.NotError(t, err)
			is.True(t, begun && !reads.c.Autocommit())
			is.Equal(t, expected, position)
			is.Equal(t, schema, got)

			next := format.Name{byte(n + 1)}
			is.NotError(t, writes.exec("update s4ql_cache set head = ?", next.String()))
			is.NotError(t, writes.exec(fmt.Sprint("create table t", n, " (k int primary key) strict, without rowid")))
			again, err := reads.position()
			is.NotError(t, err)
			is.Equal(t, position, again)
			is.Equal(t, got, version(t, reads))
			is.NotError(t, reads.rollback())
		}
	})

	t.Run("should say whether the transaction has begun with each error, and read again after it", func(t *testing.T) {
		for _, test := range []struct {
			name, breaks, mends string
			err                 error
		}{
			{"another version", "update s4ql_cache set version = version + 1", "update s4ql_cache set version = version - 1", ErrCacheVersion},
			{"a position that is no name", "update s4ql_cache set head = 'x' || head", "update s4ql_cache set head = substr(head, 2)", ErrCacheVersion},
			{"no position", "delete from s4ql_cache", "", ErrCacheVersion},
			{"no table", "alter table s4ql_cache rename to other", "alter table other rename to s4ql_cache", ErrCacheVersion},
		} {
			reads, writes := open(t)
			is.NotError(t, writes.c.Exec(test.breaks), test.name)
			// The first has the statements to prepare, and the second has them.
			for range 2 {
				_, _, begun, err := reads.snapshot()
				is.Error(t, test.err, err, test.name)
				is.Equal(t, begun, !reads.c.Autocommit(), test.name)
				if begun {
					is.NotError(t, reads.rollback())
				}
				if test.mends == "" {
					break
				}
				is.NotError(t, writes.c.Exec(test.mends), test.name)
				_, _, begun, err = reads.snapshot()
				is.NotError(t, err, test.name)
				is.True(t, begun)
				is.NotError(t, reads.rollback())
				is.NotError(t, writes.c.Exec(test.breaks), test.name)
			}
		}
	})

	// read runs a transaction of the connection, and gives whether it read the position. What it gives is what
	// SQLite reads in the same transaction, also after a commit of writes that comes once the state is fixed.
	read := func(t *testing.T, reads, writes *conn) bool {
		t.Helper()
		if reads.opening != nil {
			reads.opening.runs[2].Rows = 0
		}
		position, schema, begun, err := reads.snapshot()
		is.NotError(t, err)
		is.True(t, begun && !reads.c.Autocommit())
		again := reads.opening.runs[2].Rows == 1
		if writes != nil {
			is.NotError(t, writes.exec("update s4ql_cache set head = ?", format.Name{200}.String()))
			is.NotError(t, writes.changeSchema("create table later (k int primary key) strict, without rowid"))
		}
		expected, err := reads.position()
		is.NotError(t, err)
		is.Equal(t, expected, position)
		is.Equal(t, version(t, reads), schema)
		is.NotError(t, reads.rollback())
		return again
	}
	move := func(i byte) string { return fmt.Sprintf("update s4ql_cache set head = '%v'", format.Name{i}) }
	for _, test := range []struct {
		name string
		// before runs before the connection reads, and sql between two of its reads.
		before, sql []string
		// again is whether the next read must read the position, and maybe whether it may.
		again, maybe bool
	}{
		{name: "nothing"},
		{name: "a write that is open", sql: []string{"begin immediate", move(1)}},
		{name: "a write that was rolled back", sql: []string{"begin immediate", move(1), "create table t (k int primary key) strict", "rollback"}},
		{name: "a commit", sql: []string{move(1)}, again: true},
		{name: "three commits", sql: []string{move(1), move(2), move(3)}, again: true},
		{name: "a commit before a write that is open", sql: []string{move(1), "begin immediate", move(2)}, again: true},
		{name: "a change of the schema", sql: []string{"create table t (k int primary key) strict"}, again: true},
		{name: "a commit that changes neither", before: []string{"create table t (k int primary key) strict"}, sql: []string{"insert into t values (1)"}, again: true},
		{name: "a checkpoint", sql: []string{"pragma wal_checkpoint(passive)"}, maybe: true},
		{name: "a checkpoint that truncates the log", sql: []string{"pragma wal_checkpoint(truncate)"}, maybe: true},
		{name: "a commit and a checkpoint that truncates the log", sql: []string{move(1), "pragma wal_checkpoint(truncate)"}, again: true},
		{name: "a checkpoint that truncates the log and a commit", sql: []string{"pragma wal_checkpoint(truncate)", move(1)}, again: true},
	} {
		t.Run("should give the position and the version of its state after "+test.name+" of another connection", func(t *testing.T) {
			reads, writes := open(t)
			for _, sql := range test.before {
				is.NotError(t, writes.c.Exec(sql))
			}
			is.True(t, read(t, reads, nil), "the first read did not read the position")
			is.True(t, !read(t, reads, nil), "the second read read the position")
			for _, sql := range test.sql {
				is.NotError(t, writes.c.Exec(sql))
			}
			again := read(t, reads, nil)
			is.True(t, test.maybe || again == test.again, fmt.Sprint("read again: ", again))
			is.True(t, !read(t, reads, nil), "the read after that read the position")
			if !writes.c.Autocommit() {
				is.NotError(t, writes.c.Exec("commit"))
				is.True(t, read(t, reads, nil))
			}
			// The state of a read that reads nothing again is fixed too.
			is.True(t, !read(t, reads, writes))
			is.True(t, read(t, reads, nil))
		})
	}

	t.Run("should read the position again after an error, and after the connection has forgotten what it kept", func(t *testing.T) {
		reads, writes := open(t)
		is.True(t, read(t, reads, nil))
		is.NotError(t, writes.c.Exec(move(1)))
		reads.busyPositions = 1
		_, _, begun, err := reads.snapshot()
		is.Equal(t, kindBusy, classify(err))
		is.True(t, begun)
		is.NotError(t, reads.rollback())
		reads.busyPositions = 0
		is.True(t, read(t, reads, nil))
		is.True(t, !read(t, reads, nil))
		reads.forget()
		is.True(t, read(t, reads, nil))
	})

	t.Run("should give the position and the version of its state on each of three connections, while two others commit in a random order", func(t *testing.T) {
		var again, kept int
		for seed := range uint64(40) {
			rnd := rand.New(rand.NewPCG(seed, 0))
			path := filepath.Join(t.TempDir(), "cache.db")
			var conns [5]*conn
			for i := range conns {
				var err error
				conns[i], err = openConn(sqlite.OpenVFS, path, Options{BusyTimeout: time.Second, LengthLimit: 1000})
				is.NotError(t, err)
				is.NotError(t, conns[i].setUp(true, "db-id"))
			}
			// open are the connections that read and have a transaction open, with what it gave.
			type state struct {
				position format.Name
				schema   int64
			}
			open := map[*conn]state{}
			var moves, tables int
			check := func(c *conn) {
				position, err := c.position()
				is.NotError(t, err)
				is.Equal(t, open[c], state{position, version(t, c)}, fmt.Sprint("seed ", seed))
			}
			for range 200 {
				c, w := conns[rnd.IntN(3)], conns[3+rnd.IntN(2)]
				switch n := rnd.IntN(20); {
				case n < 11:
					if _, ok := open[c]; ok {
						check(c)
						is.NotError(t, c.rollback())
						delete(open, c)
						continue
					}
					if c.opening != nil {
						c.opening.runs[2].Rows = 0
					}
					position, schema, _, err := c.snapshot()
					is.NotError(t, err)
					open[c] = state{position, schema}
					if c.opening.runs[2].Rows == 1 {
						again++
					} else {
						kept++
					}
					if rnd.IntN(2) == 0 {
						check(c)
					}
				case n < 14:
					moves++
					is.NotError(t, w.exec("update s4ql_cache set head = ?", format.Name{byte(moves), byte(moves >> 8)}.String()))
				case n < 16:
					tables++
					is.NotError(t, w.changeSchema(fmt.Sprint("create table t", tables, " (k int primary key) strict")))
				case n < 18:
					is.NotError(t, w.c.Exec("begin immediate"))
					is.NotError(t, w.c.Exec(move(250)))
					is.NotError(t, w.c.Exec("rollback"))
				case n < 19:
					_, err := w.c.Checkpoint(sqlite.CheckpointPassive)
					is.NotError(t, err)
				case len(open) == 0:
					is.NotError(t, w.c.Exec("pragma wal_checkpoint(truncate)"))
				}
			}
			for _, c := range conns {
				is.NotError(t, c.close(false))
			}
		}
		is.True(t, again > 300 && kept > 300, fmt.Sprint(again, " reads read the position, and ", kept, " did not"))
	})

	t.Run("should fail inside a transaction, and leave that open", func(t *testing.T) {
		reads, _ := open(t)
		_, _, begun, err := reads.snapshot()
		is.NotError(t, err)
		is.True(t, begun)
		_, _, begun, err = reads.snapshot()
		is.True(t, err != nil)
		is.True(t, !begun)
		is.True(t, !reads.c.Autocommit())
		is.NotError(t, reads.rollback())
	})
}
