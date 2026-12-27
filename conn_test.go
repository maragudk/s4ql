package s4ql_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store/s3test"
)

// notSupported requires that err is "not supported", with a message that names what, and gives the
// message without its prefix.
func notSupported(t *testing.T, err error) string {
	t.Helper()
	is.Error(t, s4ql.ErrNotSupported, failed(t, err))
	_, isSQLite := errors.AsType[*s4ql.Error](err)
	is.True(t, !isSQLite, "not supported carries a result code of SQLite")
	what, ok := strings.CutPrefix(err.Error(), "s4ql: not supported: ")
	is.True(t, ok, err.Error())
	return what
}

// affected is the count of rows affected of res, which must have no last insert ID.
func affected(t *testing.T, res sql.Result, err error) int64 {
	t.Helper()
	is.NotError(t, err)
	noLastInsertID(t, res)
	n, err := res.RowsAffected()
	is.NotError(t, err)
	return n
}

// noLastInsertID checks that res refuses its last insert ID, and names what to write instead.
func noLastInsertID(t *testing.T, res sql.Result) {
	t.Helper()
	id, err := res.LastInsertId()
	is.Equal(t, int64(0), id)
	is.Equal(t, "LastInsertId, since no table has a rowid; the statement has run; to get a key, write insert ... returning <key> and read it with QueryRow", notSupported(t, err))
}

func TestResult_LastInsertId(t *testing.T) {
	t.Run("should refuse the last insert ID of every statement, on a database, a connection, a transaction, and a prepared statement", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		c, err := db.Conn(t.Context())
		is.NotError(t, err)
		for _, src := range []string{
			"create table if not exists l (k int primary key, v text) strict, without rowid",
			"insert into l values (1, 'a')",
			"insert into l values (1, 'b') on conflict (k) do nothing",
			"insert into l values (1, 'b') on conflict (k) do update set v = excluded.v",
			"insert into l values (2, 'c') returning k",
			"update l set v = 'd'",
			"select k from l",
			"create index i on l (v)",
			"alter table l add column w int",
			"insert into l (k) values (3); insert into l (k) values (4)",
			"drop index i",
			"delete from l",
			"drop table if exists l",
		} {
			res, err := c.ExecContext(t.Context(), src)
			is.NotError(t, err, src)
			noLastInsertID(t, res)
		}
		is.NotError(t, c.Close())

		exec(t, db, "create table l (k int primary key, v text) strict, without rowid")
		tx := begin(t, db, nil)
		res, err := tx.ExecContext(t.Context(), "insert into l values (1, 'a')")
		is.NotError(t, err)
		noLastInsertID(t, res)
		is.NotError(t, tx.Commit())
		p, err := db.PrepareContext(t.Context(), "insert into l values (?, 'a')")
		is.NotError(t, err)
		res, err = p.ExecContext(t.Context(), 2)
		is.NotError(t, err)
		noLastInsertID(t, res)
		is.NotError(t, p.Close())
	})

	t.Run("should give the key by the statement that its error names, for a key that the application gives and for one that a default makes", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		exec(t, db, "create table l (k int primary key, v text) strict, without rowid",
			"create table m (id text primary key default (lower(hex(randomblob(16)))), v text) strict, without rowid")
		var k int64
		is.NotError(t, db.QueryRowContext(t.Context(), "insert into l values (?, 'a') returning k", 7).Scan(&k))
		is.Equal(t, int64(7), k)
		var id, found string
		is.NotError(t, db.QueryRowContext(t.Context(), "insert into m (v) values ('a') returning id").Scan(&id))
		is.NotError(t, db.QueryRowContext(t.Context(), "select id from m where v = 'a'").Scan(&found))
		is.Equal(t, 32, len(id))
		is.Equal(t, found, id)
	})
}

func TestResult_RowsAffected(t *testing.T) {
	t.Run("should give the count of the statement before on the connection for a statement that sets none", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		c, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		run := func(src string) int64 {
			t.Helper()
			res, err := c.ExecContext(t.Context(), src)
			is.NotError(t, err, src)
			n, err := res.RowsAffected()
			is.NotError(t, err)
			return n
		}
		// A new connection has counted nothing.
		is.Equal(t, int64(0), run("create table l (k int primary key, v text) strict, without rowid"))
		is.Equal(t, int64(3), run("insert into l values (1, 'a'), (2, 'b'), (3, 'c')"))
		for _, src := range []string{
			"create table n (k int primary key) strict, without rowid",
			"create table if not exists n (k int primary key) strict, without rowid",
			"create table if not exists n2 (k int primary key) strict, without rowid",
			"alter table l add column w int",
			"alter table l add column x int not null default 5",
			"create index i on l (v)",
			"create unique index j on l (k, v)",
			"create index if not exists i on l (v)",
			"select k from l",
			"select k from l where k = 99",
			"select count(*) from l",
			"with c as (select k from l) select k from c",
			"select k from l union all select k from n",
			"drop index i",
			"drop index if exists i",
			"drop table n",
			"drop table if exists n",
			"drop table if exists l",
		} {
			is.Equal(t, int64(3), run(src), src)
		}
	})

	t.Run("should count every statement that changes rows, also one that changes none", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		c, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		for _, test := range []struct {
			src string
			n   int64
		}{
			{"create table l (k int primary key, v text) strict, without rowid", 0},
			{"insert into l values (1, 'a'), (2, 'b'), (3, 'c')", 3},
			{"insert into l values (1, 'z') on conflict (k) do nothing", 0},
			{"insert into l values (1, 'z') on conflict (k) do update set v = excluded.v", 1},
			{"insert into l values (11, 'a'), (12, 'b'), (13, 'c') on conflict do nothing", 3},
			{"update l set v = 'y' where k > 10", 3},
			{"update l set v = 'y' where k > 99", 0},
			{"update l set v = 'x' where k < 3 returning k", 2},
			{"delete from l where k > 99", 0},
			{"delete from l where k = 1; select k from l", 1},
			{"delete from l", 5},
		} {
			res, err := c.ExecContext(t.Context(), test.src)
			is.NotError(t, err, test.src)
			n, err := res.RowsAffected()
			is.NotError(t, err)
			is.Equal(t, test.n, n, test.src)
		}
	})
}

func TestExec(t *testing.T) {
	t.Run("should run each statement of slice 1 as a transaction of its own", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1, "insert into t1 (v1) values (-9223372036854775808)", select1,
			`create table "T 2" ("K" int primary key) strict, without rowid`, `insert into "T 2" ("K") values (9223372036854775807);`)
		is.EqualSlice(t, []int64{-9223372036854775808, 1}, values(t, db, select1))
		is.EqualSlice(t, []int64{9223372036854775807}, values(t, db, `select * from "t 2"`))
		exec(t, db, "drop table t1")
		_, err := db.ExecContext(t.Context(), select1)
		is.Equal(t, "no such table: t1", failed(t, err).Error())
	})

	t.Run("should give the count of changes as SQLite does, for each connection, and no last insert ID", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		run := func(query string) int64 {
			t.Helper()
			res, err := conn.ExecContext(t.Context(), query)
			return affected(t, res, err)
		}

		// A statement that sets no count leaves the one of the statement before, which is 0 on a new
		// connection.
		is.Equal(t, int64(0), run(t1))
		is.Equal(t, int64(1), run(insert1))
		is.Equal(t, int64(1), run("create table t2 (v1 int primary key) strict, without rowid"))
		is.Equal(t, int64(1), run(select1))
		is.Equal(t, int64(1), run("drop table t2"))

		// An insert of the rows of a select counts them.
		is.Equal(t, int64(1), run("create table t3 (v1 int primary key) strict, without rowid"))
		is.Equal(t, int64(3), run("insert into t3 (v1) values (1), (2), (3)"))
		is.Equal(t, int64(2), run("insert into t3 (v1) select v1 + 10 from t3 where v1 > 1"))
		is.Equal(t, int64(1), run("insert into t3 (v1) select v1 + 20 from t1"))
		is.EqualSlice(t, []int64{1, 2, 3, 12, 13, 21}, values(t, conn, "select v1 from t3 order by v1"))
		is.Equal(t, int64(1), run("drop table t3"))

		// An insert that fails on its key sets the count to 0.
		_, err = conn.ExecContext(t.Context(), insert1)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.Equal(t, int64(0), run(select1))

		// A statement that SQLite fails when it prepares it sets no count.
		is.Equal(t, int64(1), run("insert into t1 (v1) values (2)"))
		_, err = conn.ExecContext(t.Context(), "insert into t9 (v1) values (2)")
		is.Equal(t, "no such table: t9", failed(t, err).Error())
		_, err = conn.ExecContext(t.Context(), "insert into")
		is.Equal(t, "incomplete input", failed(t, err).Error())
		is.Equal(t, int64(1), run(select1))

		// An insert that is run as a query sets the count too, also one that fails.
		_, err = conn.QueryContext(t.Context(), insert1)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.Equal(t, int64(0), run(select1))
		rows, err := conn.QueryContext(t.Context(), "insert into t1 (v1) values (3)")
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		is.Equal(t, int64(1), run(select1))

		// Another connection has a count of its own.
		other, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, other.Close()) }()
		res, err := other.ExecContext(t.Context(), select1)
		is.Equal(t, int64(0), affected(t, res, err))
		_, err = other.ExecContext(t.Context(), insert1)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.Equal(t, int64(1), run(select1))
	})

	t.Run("should refuse what is not supported with an error of s4ql's own, and run none of it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)

		_, err := db.ExecContext(t.Context(), "select * from t1 group by v1")
		is.Equal(t, "GROUP BY clause (at offset 17)", notSupported(t, err))
		_, err = db.QueryContext(t.Context(), "insert or ignore into t1 (v1) values (1)")
		is.True(t, notSupported(t, err) != "")
		_, err = db.QueryContext(t.Context(), insert1+"; "+insert1)
		is.Equal(t, "second statement (at offset 32)", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "begin")
		is.True(t, notSupported(t, err) != "")

		// A text with no statement.
		for _, src := range []string{"", " ; -- nothing\n;"} {
			_, err = db.ExecContext(t.Context(), src)
			is.Equal(t, "a text that holds no statement", notSupported(t, err))
			_, err = db.QueryContext(t.Context(), src)
			is.Equal(t, "a text that holds no statement", notSupported(t, err))
			_, err = db.PrepareContext(t.Context(), src)
			is.Equal(t, "a text that holds no statement", notSupported(t, err))
		}

		// The text of a parameter of a form that s4ql does not read, which SQLite's parser accepts.
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?01)", 1)
		is.Equal(t, "parameter with a number that starts with 0; write ?1 (at offset 28)", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (#v)", sql.Named("v", 1))
		is.Equal(t, "parameter that starts with #; write : in its place, before a name that no other parameter has (at offset 28)", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (-(-1))")
		is.Equal(t, "parentheses; compute the value in the application and pass it as a ? (at offset 29)", notSupported(t, err))

		// Transactions as SQL text, also in a transaction, which stays open.
		texts := []string{"begin", "begin immediate", "commit", "end", "rollback", "savepoint s1", "release s1"}
		for _, src := range texts {
			_, err = db.ExecContext(t.Context(), src)
			is.True(t, notSupported(t, err) != "", src)
		}
		tx, err := db.Begin()
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), insert1)
		is.NotError(t, err)
		for _, src := range texts {
			_, err = tx.ExecContext(t.Context(), src)
			is.True(t, notSupported(t, err) != "", src)
		}
		is.NotError(t, tx.Rollback())

		is.EqualSlice(t, []int64{}, values(t, db, select1))
	})

	t.Run("should judge the text before its arguments, through Exec, Query, and a prepared statement, and run none of it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)

		// Each call runs the text src with the arguments args, and gives its error.
		calls := map[string]func(src string, args ...any) error{
			"Exec": func(src string, args ...any) error {
				_, err := db.ExecContext(t.Context(), src, args...)
				return err
			},
			"Query": func(src string, args ...any) error {
				rows, err := db.QueryContext(t.Context(), src, args...)
				if err == nil {
					is.NotError(t, rows.Close())
				}
				return err
			},
			"QueryRow": func(src string, args ...any) error {
				return db.QueryRowContext(t.Context(), src, args...).Scan(new(int64))
			},
		}
		// Arguments of any kind and number, also where the text has no parameter.
		argss := [][]any{{1}, {1, 2}, {"1", 2}, {sql.Named("v", 1)}, {struct{}{}}, {nil}, {[]string{"a"}}, {uint64(1 << 63)}}

		for name, call := range calls {
			for _, args := range argss {
				// A syntax error gets SQLite's error, also in SQL that s4ql does not support.
				for src, message := range map[string]string{
					"drop table":                       "incomplete input",
					"selec * from t1":                  `near "selec": syntax error`,
					"insert into t1 (v1) values (":     "incomplete input",
					"insert into t1 (v1) values (? ?)": `near "?": syntax error`,
					"select v1 from t1 where":          "incomplete input",
				} {
					err := call(src, args...)
					sqlite, ok := errors.AsType[*s4ql.Error](failed(t, err))
					is.True(t, ok, name, src, err.Error())
					is.Equal(t, s4ql.Error{Code: 1, ExtendedCode: 1, Message: message}, *sqlite, name, src)
				}

				// A text that s4ql does not support gets the "not supported" that it gets without arguments.
				for _, src := range []string{"select * from t1 where v1 between ? and 2", "select * from t1 group by v1", "insert into t1 (v1) values (?1), (:a)", "insert or ignore into t1 (v1) values (?)", "begin", "", " ; -- nothing"} {
					err := call(src, args...)
					is.Equal(t, notSupported(t, call(src)), notSupported(t, err), name, src)
				}
			}
		}

		// A prepared statement checks its text when it is prepared, with SQLite's syntax error and
		// "not supported", and its arguments when it is run.
		_, err := db.PrepareContext(t.Context(), "insert into t1 (v1) values (? ?)")
		is.Equal(t, `near "?": syntax error`, failed(t, err).Error())
		_, err = db.PrepareContext(t.Context(), "insert into t1 (v1) values (?1), (?)")
		is.Equal(t, "parameters of two kinds, ?1 and ?; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name (at offset 34)", notSupported(t, err))

		// Nothing was committed after the create table of t1, which still holds no row.
		is.EqualSlice(t, []int64{}, values(t, db, select1))
		is.Equal(t, 1, len(commits(t, w)))
	})

	t.Run("should end with its context, also in its commit, with an error that is none of the instance", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		db := w.openOn(t, "a", s, coreOptions())
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)
		ended := func(err error) {
			t.Helper()
			is.Error(t, context.Canceled, failed(t, err))
			is.True(t, strings.HasPrefix(err.Error(), "s4ql: "), err.Error())
			for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped} {
				is.True(t, !errors.Is(err, sentinel), sentinel.Error())
			}
		}

		// The context ends while the commit uploads its commit object, before the manifest swap, so
		// the statement is known not to be committed.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.beforeCreate(cancel)
		_, err := db.ExecContext(ctx, insert1)
		ended(err)
		is.True(t, ctx.Err() != nil, "the commit did not reach the store")

		// database/sql answers a context that has ended already by itself, so the driver is asked
		// directly.
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		is.NotError(t, conn.Raw(func(driverConn any) error {
			_, err := driverConn.(driver.ExecerContext).ExecContext(ctx, insert1, nil)
			ended(err)
			_, err = driverConn.(driver.QueryerContext).QueryContext(ctx, select1, nil)
			ended(err)
			// A ping has nothing to wait for on an instance that serves.
			return driverConn.(driver.Pinger).Ping(ctx)
		}))

		// A ping of an instance that does not serve ends with its context, and with that error only.
		down := &faulty{Store: w.client()}
		down.down(true)
		spare, err := w.openOn(t, "b", down, coreOptions()).Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, spare.Close()) }()
		is.NotError(t, spare.Raw(func(driverConn any) error {
			ended(driverConn.(driver.Pinger).Ping(ctx))
			return nil
		}))

		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{}, values(t, db, select1))
		is.Equal(t, 1, len(commits(t, w)))
	})
}

func TestQuery(t *testing.T) {
	t.Run("should give the rows in the order of the key or in its reverse, with the names and the declared types of the columns", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, `create table "Foo" ("Bar x" int primary key) strict, without rowid`,
			"insert into foo (\"bar X\") values (3)", "insert into foo (\"bar X\") values (-1)", "insert into foo (\"bar X\") values (2)")

		rows, err := db.QueryContext(t.Context(), "select * from FOO")
		is.NotError(t, err)
		defer func() { is.NotError(t, rows.Close()) }()
		columns, err := rows.Columns()
		is.NotError(t, err)
		is.EqualSlice(t, []string{"Bar x"}, columns)
		types, err := rows.ColumnTypes()
		is.NotError(t, err)
		is.Equal(t, 1, len(types))
		is.Equal(t, "Bar x", types[0].Name())
		is.Equal(t, "INT", types[0].DatabaseTypeName())

		var got []any
		for rows.Next() {
			var v any
			is.NotError(t, rows.Scan(&v))
			got = append(got, v)
		}
		is.NotError(t, rows.Err())
		// The query reads forward, which is the order of the key, or backward, as the engine draws it.
		want := []any{int64(-1), int64(2), int64(3)}
		if len(got) > 0 && got[0] == want[2] {
			slices.Reverse(want)
		}
		is.EqualSlice(t, want, got)
	})

	t.Run("should give one row to QueryRow, and sql.ErrNoRows for an empty table", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		var v int64
		is.Error(t, sql.ErrNoRows, db.QueryRowContext(t.Context(), select1).Scan(&v))
		exec(t, db, "insert into t1 (v1) values (7)", "insert into t1 (v1) values (8)")
		is.NotError(t, db.QueryRowContext(t.Context(), select1).Scan(&v))
		// The one row is the first that the query reads, forward or backward.
		is.True(t, v == 7 || v == 8, fmt.Sprint(v))
		err := db.QueryRowContext(t.Context(), "select * from t2").Scan(&v)
		is.Equal(t, "no such table: t2", failed(t, err).Error())
		readersFree(t, db)
	})

	t.Run("should run a statement that is no query, and give no columns and no rows for it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		for _, query := range []string{t1, insert1, "create table t2 (v1 int primary key) strict, without rowid", "drop table t2"} {
			rows, err := db.QueryContext(t.Context(), query)
			is.NotError(t, err)
			columns, err := rows.Columns()
			is.NotError(t, err)
			is.Equal(t, 0, len(columns))
			is.True(t, !rows.Next())
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
		}
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		is.Error(t, sql.ErrNoRows, db.QueryRowContext(t.Context(), "insert into t1 (v1) values (2)").Scan())
		is.EqualSlice(t, []int64{1, 2}, values(t, db, select1))
	})
}

func TestPrepare(t *testing.T) {
	t.Run("should run a prepared statement of each kind, any number of times", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		prepare := func(query string) *sql.Stmt {
			t.Helper()
			s, err := db.PrepareContext(t.Context(), query)
			is.NotError(t, err)
			t.Cleanup(func() { _ = s.Close() })
			return s
		}
		// A statement is prepared before its table exists: the check reads no table.
		create, insert, query, drop := prepare(t1), prepare(insert1), prepare(select1), prepare("drop table t1")

		_, err := query.QueryContext(t.Context())
		is.Equal(t, "no such table: t1", failed(t, err).Error())
		for range 2 {
			res, err := create.ExecContext(t.Context())
			affected(t, res, err)
			res, err = insert.ExecContext(t.Context())
			is.Equal(t, int64(1), affected(t, res, err))
			_, err = insert.ExecContext(t.Context())
			is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())

			var v int64
			is.NotError(t, query.QueryRowContext(t.Context()).Scan(&v))
			is.Equal(t, int64(1), v)
			rows, err := query.QueryContext(t.Context())
			is.NotError(t, err)
			is.True(t, rows.Next())
			is.True(t, !rows.Next())
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
			_, err = query.ExecContext(t.Context())
			is.NotError(t, err)

			_, err = drop.ExecContext(t.Context())
			is.NotError(t, err)
		}

		_, err = insert.ExecContext(t.Context(), 1)
		is.Equal(t, "s4ql: wrong number of arguments: 1 for a statement with 0 parameters", failed(t, err).Error())
		_, err = query.QueryContext(t.Context(), "a", "b")
		is.Equal(t, "s4ql: wrong number of arguments: 2 for a statement with 0 parameters", failed(t, err).Error())
		for _, s := range []*sql.Stmt{create, insert, query, drop} {
			is.NotError(t, s.Close())
		}
		exec(t, db, t1)
		readersFree(t, db)
	})

	t.Run("should give SQLite's syntax error and not supported when the statement is prepared, also on an instance that does not serve", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		s.down(true)
		db := w.openOn(t, "a", s, coreOptions())

		_, err := db.PrepareContext(t.Context(), "selec * from t1")
		sqlite, ok := errors.AsType[*s4ql.Error](failed(t, err))
		is.True(t, ok, err.Error())
		is.Equal(t, s4ql.Error{Code: 1, ExtendedCode: 1, Message: `near "selec": syntax error`}, *sqlite)
		_, err = db.PrepareContext(t.Context(), "select * from t1 where v1 between 1 and 2")
		is.Equal(t, "BETWEEN (at offset 23)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "select * from t1 where v1 = 1 group by v1")
		is.Equal(t, "GROUP BY clause (at offset 30)", notSupported(t, err))
		// A select with WHERE, ORDER BY, and LIMIT that s4ql supports prepares without the instance, and
		// one with a term of ORDER BY or LIMIT that s4ql does not support is refused from the text.
		for _, src := range []string{"select * from t1 where v1 = ? and v1 is not null", "select * from t1 where v1 > ? order by v1 desc limit ?", "select v1 from t1 limit 0"} {
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			is.NotError(t, p.Close())
		}
		_, err = db.PrepareContext(t.Context(), "select * from t1 order by 1 + 1")
		is.Equal(t, "value in ORDER BY; leave out the term, which orders nothing (at offset 26)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "select * from t1 limit -1")
		is.Equal(t, "negative LIMIT (at offset 23)", notSupported(t, err))
		// A statement with RETURNING is prepared, and one with a column of RETURNING that the pass does
		// not support is refused for that column.
		p, err := db.PrepareContext(t.Context(), "insert into t1 (v1) values (?) returning v1")
		is.NotError(t, err)
		is.NotError(t, p.Close())
		_, err = db.PrepareContext(t.Context(), "delete from t1 returning t1.*")
		is.Equal(t, "* of a table in RETURNING; write * (at offset 25)", notSupported(t, err))
		// A statement with an arithmetic expression is prepared, and one with a token of an expression
		// that the pass does not support is refused for that token.
		for _, src := range []string{"update t1 set v1 = v1 + 1", "select * from t1 where v1 * 2 = ?"} {
			p, err = db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			is.NotError(t, p.Close())
		}
		_, err = db.PrepareContext(t.Context(), "update t1 set v1 = v1 / 0")
		is.Equal(t, "division by zero (at offset 24)", notSupported(t, err))
		// A statement with a subquery is prepared, and one with a token of its subquery that the pass
		// does not support is refused for that token.
		p, err = db.PrepareContext(t.Context(), "select * from t1 where v1 = (select v1 from t1 where v1 > ?)")
		is.NotError(t, err)
		is.NotError(t, p.Close())
		_, err = db.PrepareContext(t.Context(), "delete from t1 where v1 = (select v1, v1 from t1)")
		is.Equal(t, "subquery of more than one column (at offset 38)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "insert into t1 (v1) values ($v::w)")
		is.Equal(t, "parameter with another name than ASCII letters, digits, and _; write one such as $name, which no other parameter has (at offset 28)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "create table t2 (v2 int(10) primary key) strict, without rowid")
		is.Equal(t, "column type other than INT, INTEGER, REAL, TEXT, or BLOB (at offset 23)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "insert into t1 (v1) values (1e999)")
		is.Equal(t, "infinite real number (at offset 28)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "create table t2 (v1 int primary key, v2 text null) strict, without rowid")
		is.Equal(t, "NULL constraint (at offset 45)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "insert into t1 (v1) values (-null)")
		is.Equal(t, "NULL after a sign; compute the value in the application and pass it as a ? (at offset 29)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), "insert into t1 (v1, V1) values (1, 2)")
		is.Equal(t, "column named twice (at offset 20)", notSupported(t, err))
		// An index that s4ql does not support is refused from the text alone, and one that it supports,
		// and its drop, prepare without the instance.
		_, err = db.PrepareContext(t.Context(), "create unique index i on t1 (v1) where v1 > 0")
		is.True(t, strings.HasPrefix(notSupported(t, err), "partial UNIQUE INDEX; "), err.Error())
		for _, src := range []string{"create index i on t1 (v1)", "create unique index i on t1 (v1)", "drop index i"} {
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			is.NotError(t, p.Close())
		}
		// The type of a column is looked up when the statement runs, and so are the columns.
		for _, src := range []string{
			"create table t2 (v2 real primary key) strict, without rowid", "insert into t1 (v1) values ('a')", "insert into t1 (v1) values (x'')",
			"create table t2 (v1 int primary key, v1 text not null) strict, without rowid", "insert into t1 values (1, 2, 3)", "select v2, v2 from t1",
			// NULL too, which the text alone does not refuse.
			"create table t2 (v1 int primary key, v2 text) strict, without rowid", "insert into t1 (v1) values (null)", "insert into t1 values (?, NULL)",
		} {
			prepared, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			is.NotError(t, prepared.Close())
		}

		// A statement that is supported is prepared, and refused when it is run.
		prepared, err := db.PrepareContext(t.Context(), insert1)
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		_, err = prepared.ExecContext(t.Context())
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		_, err = prepared.QueryContext(t.Context())
		is.Error(t, s4ql.ErrNotServing, failed(t, err))

		// The arguments are judged before the instance, which refuses only what it would run.
		withParameter, err := db.PrepareContext(t.Context(), "insert into t1 (v1) values (?)")
		is.NotError(t, err)
		defer func() { is.NotError(t, withParameter.Close()) }()
		_, err = withParameter.ExecContext(t.Context())
		is.Equal(t, "s4ql: wrong number of arguments: 0 for a statement with 1 parameter", failed(t, err).Error())
		_, err = withParameter.ExecContext(t.Context(), true)
		is.Equal(t, "argument 1 of type bool", notSupported(t, err))
		_, err = withParameter.ExecContext(t.Context(), "1\x00")
		is.Equal(t, "argument 1, which is text that holds the character NUL", notSupported(t, err))
		// The type of the column needs the instance.
		for _, arg := range []any{1, "1", 1.5, []byte{}} {
			_, err = withParameter.ExecContext(t.Context(), arg)
			is.Error(t, s4ql.ErrNotServing, failed(t, err))
		}
	})

	t.Run("should fail with the error of a context that has ended, on a connection and in a transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		tx := begin(t, db, nil)

		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		_, err = conn.PrepareContext(canceled, select1)
		is.Error(t, context.Canceled, failed(t, err))
		is.True(t, strings.HasPrefix(err.Error(), "s4ql: "), err.Error())
		is.True(t, !errors.Is(err, driver.ErrBadConn), err.Error())

		_, err = tx.PrepareContext(canceled, select1)
		is.Error(t, context.Canceled, failed(t, err))
		is.True(t, !errors.Is(err, driver.ErrBadConn), err.Error())

		// What the text alone decides is still reported before checking the context.
		_, err = conn.PrepareContext(canceled, "selec * from t1")
		is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())
		_, err = conn.PrepareContext(canceled, "select * from t1 group by v1")
		is.Equal(t, "GROUP BY clause (at offset 17)", notSupported(t, err))

		// Preparing with a live context still works on both the connection and the transaction.
		s, err := conn.PrepareContext(t.Context(), select1)
		is.NotError(t, err)
		is.NotError(t, s.Close())
		ts, err := tx.PrepareContext(t.Context(), select1)
		is.NotError(t, err)
		is.NotError(t, ts.Close())
		is.NotError(t, tx.Rollback())
	})
}

// insertParameter is the insert of slice 2, whose value is its one parameter.
const insertParameter = "insert into t1 (v1) values (?)"

// valuer is a [driver.Valuer] of an int64.
type valuer int64

func (v valuer) Value() (driver.Value, error) {
	return int64(v), nil
}

// bigValuer is a [driver.Valuer] of the int64 15, whose own value is an unsigned integer, which may
// be above the largest int64: the value is what Value gives, and not its own.
type bigValuer uint

func (bigValuer) Value() (driver.Value, error) {
	return int64(15), nil
}

// errNoValue is the error of a [failingValuer].
var errNoValue = errors.New("no value for the secret 4815162342")

// failingValuer is a [driver.Valuer] that fails.
type failingValuer struct{}

func (failingValuer) Value() (driver.Value, error) {
	return nil, errNoValue
}

// annotations of the commit objects of the database "db" in the world's store, in the order of the
// log: the text of each statement, which is all that an annotation holds.
func annotations(t *testing.T, w *world) []string {
	t.Helper()
	data, _, ok := w.store.Object("db/manifest.json")
	is.True(t, ok)
	m, err := format.ParseManifest(data)
	is.NotError(t, err)
	var notes []string
	for name := m.Head; name != format.EmptyLog; {
		key := name.String()
		data, _, ok := w.store.Object("db/commits/" + key[:2] + "/" + key)
		is.True(t, ok, key)
		r := format.NewCommitReader(bytes.NewReader(data), name)
		h, err := r.Header()
		is.NotError(t, err)
		var commit []string
		for {
			_, a, err := r.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			is.NotError(t, err)
			if a != nil {
				commit = append(commit, a.GetStatement().GetSql())
			}
		}
		notes = append(commit, notes...)
		name, err = format.NameFromBytes(h.GetParent())
		is.NotError(t, err)
	}
	return notes
}

func TestParameters(t *testing.T) {
	t.Run("should insert the argument of a parameter, directly and through a prepared statement run several times", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)

		res, err := db.ExecContext(t.Context(), insertParameter, 1)
		is.Equal(t, int64(1), affected(t, res, err))
		rows, err := db.QueryContext(t.Context(), insertParameter, 2)
		is.NotError(t, err)
		is.True(t, !rows.Next())
		is.NotError(t, rows.Close())

		prepared, err := db.PrepareContext(t.Context(), "INSERT INTO T1 (V1) VALUES ( /* the value */ ? );")
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		for _, v := range []int64{-9223372036854775808, 9223372036854775807, 0, -3} {
			res, err := prepared.ExecContext(t.Context(), v)
			is.Equal(t, int64(1), affected(t, res, err), v)
		}
		rows, err = prepared.QueryContext(t.Context(), 3)
		is.NotError(t, err)
		is.NotError(t, rows.Close())

		is.EqualSlice(t, []int64{-9223372036854775808, -3, 0, 1, 2, 3, 9223372036854775807}, values(t, db, select1))
		readersFree(t, db)
	})

	t.Run("should take an integer of any Go type that fits a signed 64-bit integer, as database/sql converts it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		type id int16
		args := []any{int(1), int8(-2), int16(3), int32(-4), int64(5), uint(6), uint8(7), uint16(8), uint32(9),
			uint64(9223372036854775807), id(10), new(int64(11)), sql.NullInt64{Int64: 12, Valid: true}, valuer(13), new(uint(14)),
			uint(9223372036854775806), bigValuer(9223372036854775808)}
		for _, a := range args {
			_, err := db.ExecContext(t.Context(), insertParameter, a)
			is.NotError(t, err, fmt.Sprintf("%T", a))
		}
		is.EqualSlice(t, []int64{-4, -2, 1, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 9223372036854775806, 9223372036854775807}, values(t, db, select1))
	})

	t.Run("should give SQLite's errors for a parameter as for a literal", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1)
		prepared, err := db.PrepareContext(t.Context(), insertParameter)
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()

		_, literal := db.ExecContext(t.Context(), insert1)
		sqlite, ok := errors.AsType[*s4ql.Error](failed(t, literal))
		is.True(t, ok)
		is.Equal(t, s4ql.Error{Code: 19, ExtendedCode: 1555, Message: "UNIQUE constraint failed: t1.v1"}, *sqlite)
		for _, call := range []func() error{
			func() error { _, err := db.ExecContext(t.Context(), insertParameter, 1); return err },
			func() error { _, err := db.QueryContext(t.Context(), insertParameter, 1); return err },
			func() error { _, err := prepared.ExecContext(t.Context(), 1); return err },
		} {
			err := call()
			got, ok := errors.AsType[*s4ql.Error](failed(t, err))
			is.True(t, ok, err.Error())
			is.Equal(t, *sqlite, *got)
		}

		for src, message := range map[string]string{
			"insert into t2 (v1) values (?)": "no such table: t2",
			"insert into t1 (v2) values (?)": "table t1 has no column named v2",
		} {
			_, err := db.ExecContext(t.Context(), src, 1)
			got, ok := errors.AsType[*s4ql.Error](failed(t, err))
			is.True(t, ok, err.Error())
			is.Equal(t, s4ql.Error{Code: 1, ExtendedCode: 1, Message: message}, *got)
		}
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
	})

	t.Run("should refuse another number of arguments than parameters, directly and prepared, and run nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		cases := []struct {
			src  string
			args []any
			want string
		}{
			{src: insertParameter, want: "s4ql: wrong number of arguments: 0 for a statement with 1 parameter"},
			{src: insertParameter, args: []any{1, 2}, want: "s4ql: wrong number of arguments: 2 for a statement with 1 parameter"},
			// The number is judged before what each argument is.
			{src: insertParameter, args: []any{"1", 2.5}, want: "s4ql: wrong number of arguments: 2 for a statement with 1 parameter"},
			{src: insert1, args: []any{1}, want: "s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
			{src: select1, args: []any{1}, want: "s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
			{src: select1, args: []any{"x"}, want: "s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
			{src: "drop table t1", args: []any{1, 2}, want: "s4ql: wrong number of arguments: 2 for a statement with 0 parameters"},
			{src: "create table t2 (v2 int primary key) strict, without rowid", args: []any{1, 2, 3}, want: "s4ql: wrong number of arguments: 3 for a statement with 0 parameters"},
			// SQLite would give that the table does not exist; the arguments are judged first.
			{src: "insert into t9 (v1) values (?)", want: "s4ql: wrong number of arguments: 0 for a statement with 1 parameter"},
		}
		for _, c := range cases {
			prepared, err := db.PrepareContext(t.Context(), c.src)
			is.NotError(t, err)
			for name, call := range map[string]func() error{
				"Exec":          func() error { _, err := db.ExecContext(t.Context(), c.src, c.args...); return err },
				"Query":         func() error { _, err := db.QueryContext(t.Context(), c.src, c.args...); return err },
				"QueryRow":      func() error { return db.QueryRowContext(t.Context(), c.src, c.args...).Scan(new(int64)) },
				"prepared Exec": func() error { _, err := prepared.ExecContext(t.Context(), c.args...); return err },
				"prepared Query": func() error {
					_, err := prepared.QueryContext(t.Context(), c.args...)
					return err
				},
				"prepared QueryRow": func() error { return prepared.QueryRowContext(t.Context(), c.args...).Scan(new(int64)) },
			} {
				err := call()
				is.Equal(t, c.want, failed(t, err).Error(), name, c.src)
				_, isSQLite := errors.AsType[*s4ql.Error](err)
				is.True(t, !isSQLite, name, c.src)
				for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped} {
					is.True(t, !errors.Is(err, sentinel), name, c.src)
				}
			}
			is.NotError(t, prepared.Close())
		}
		// Nothing was committed after the create table of t1, which still holds no row.
		is.EqualSlice(t, []int64{}, values(t, db, select1))
		is.Equal(t, 1, len(commits(t, w)))
	})

	t.Run("should refuse an argument that no column holds, as not supported, and run nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		prepared, err := db.PrepareContext(t.Context(), insertParameter)
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		type flag bool
		cases := []struct {
			arg  any
			want string
		}{
			// A nil []byte does not say whether it means NULL or the empty blob. database/sql hands the
			// driver one also for a pointer to one, and for a valid sql.Null of one.
			{arg: []byte(nil), want: "argument 1 of type []byte, which is nil"},
			{arg: new([]byte), want: "argument 1 of type []byte, which is nil"},
			{arg: sql.Null[[]byte]{Valid: true}, want: "argument 1 of type []byte, which is nil"},
			{arg: sql.RawBytes(nil), want: "argument 1 of type []byte, which is nil"},
			{arg: true, want: "argument 1 of type bool"},
			{arg: flag(true), want: "argument 1 of type bool"},
			{arg: time.Time{}, want: "argument 1 of type time.Time"},
			{arg: math.NaN(), want: "argument 1, which is a real that is not a number"},
			{arg: float32(math.Inf(1)), want: "argument 1, which is an infinite real"},
			{arg: math.Inf(-1), want: "argument 1, which is an infinite real"},
			{arg: "a\x00", want: "argument 1, which is text that holds the character NUL"},
			{arg: "\xff", want: "argument 1, which is text that is not valid UTF-8"},
			{arg: uint64(9223372036854775808), want: "argument 1 of type uint64, whose value does not fit a signed 64-bit integer"},
			// database/sql's conversion would make these a negative int64.
			{arg: uint(9223372036854775808), want: "argument 1 of type uint, whose value does not fit a signed 64-bit integer"},
			{arg: new(uint(18446744073709551615)), want: "argument 1 of type *uint, whose value does not fit a signed 64-bit integer"},
			{arg: uintptr(9223372036854775808), want: "argument 1 of type uintptr, whose value does not fit a signed 64-bit integer"},
			{arg: sql.Null[uint]{V: 1 << 63, Valid: true}, want: "argument 1 of type sql.Null[uint], whose value does not fit a signed 64-bit integer"},
			{arg: sql.Null[uintptr]{V: 1 << 63, Valid: true}, want: "argument 1 of type sql.Null[uintptr], whose value does not fit a signed 64-bit integer"},
			{arg: sql.Null[*uint]{V: new(uint(1 << 63)), Valid: true}, want: "argument 1 of type sql.Null[*uint], whose value does not fit a signed 64-bit integer"},
			{arg: new(sql.Null[uint]{V: 1 << 63, Valid: true}), want: "argument 1 of type *sql.Null[uint], whose value does not fit a signed 64-bit integer"},
			{arg: struct{}{}, want: "argument 1 of type struct {}, which database/sql cannot convert"},
			{arg: failingValuer{}, want: "argument 1 of type s4ql_test.failingValuer, which database/sql cannot convert"},
		}
		for _, c := range cases {
			_, err := db.ExecContext(t.Context(), insertParameter, c.arg)
			is.Equal(t, c.want, notSupported(t, err), fmt.Sprintf("%T", c.arg))
			_, err = db.QueryContext(t.Context(), insertParameter, c.arg)
			is.Equal(t, c.want, notSupported(t, err), fmt.Sprintf("%T", c.arg))
			_, err = prepared.ExecContext(t.Context(), c.arg)
			is.Equal(t, c.want, notSupported(t, err), fmt.Sprintf("%T", c.arg))
		}

		// The error of a driver.Valuer is the cause, and its text is not in the message.
		_, err = db.ExecContext(t.Context(), insertParameter, failingValuer{})
		is.Error(t, errNoValue, err)
		is.Error(t, s4ql.ErrNotSupported, err)
		is.True(t, !strings.Contains(err.Error(), "4815162342"), err.Error())
		is.EqualSlice(t, []int64{}, values(t, db, select1))
		is.Equal(t, 1, len(commits(t, w)))
	})

	t.Run("should take valid in-range sql.Null[uint], invalid sql.Null[uint] as NULL, and sql.Null of a driver.Valuer", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table nu (k int primary key, v int) strict, without rowid")

		_, err := db.ExecContext(t.Context(), "insert into nu (k, v) values (1, ?)", sql.Null[uint]{V: 7, Valid: true})
		is.NotError(t, err)
		_, err = db.ExecContext(t.Context(), "insert into nu (k, v) values (2, ?)", sql.Null[uint]{V: 1 << 63, Valid: false})
		is.NotError(t, err)
		_, err = db.ExecContext(t.Context(), "insert into nu (k, v) values (3, ?)", sql.Null[bigValuer]{V: bigValuer(1 << 63), Valid: true})
		is.NotError(t, err)
		_, err = db.ExecContext(t.Context(), "insert into nu (k, v) values (4, ?)", (*sql.Null[uint])(nil))
		is.NotError(t, err)

		is.Equal(t, "k INT, v INT: 1 7; 2 <nil>; 3 15; 4 <nil>", rowsText(t, db, "select k, v from nu order by k"))
	})

	t.Run("should annotate the commit with the text alone, and give the same rows from an empty cache after a restart", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		_, err := db.ExecContext(t.Context(), insertParameter, -9223372036854775808)
		is.NotError(t, err)
		prepared, err := db.PrepareContext(t.Context(), "insert into t1 (v1) values ( ? ) -- after")
		is.NotError(t, err)
		for _, v := range []int64{7, 9223372036854775807} {
			_, err = prepared.ExecContext(t.Context(), v)
			is.NotError(t, err)
		}
		_, err = prepared.ExecContext(t.Context(), 7)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.NotError(t, prepared.Close())
		exec(t, db, "insert into t1 (v1) values (1)")
		is.EqualSlice(t, []string{
			t1,
			"insert into t1 (v1) values (?)",
			"insert into t1 (v1) values ( ? )",
			"insert into t1 (v1) values ( ? )",
			"insert into t1 (v1) values (1)",
		}, annotations(t, w))
		want := values(t, db, select1)
		is.EqualSlice(t, []int64{-9223372036854775808, 1, 7, 9223372036854775807}, want)
		is.NotError(t, db.Close())

		db = w.serve(t, "b")
		is.EqualSlice(t, want, values(t, db, select1))
		_, err = db.ExecContext(t.Context(), insertParameter, 7)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
	})
}

// blobValuer is a [driver.Valuer] that gives its own bytes, which [driver.DefaultParameterConverter]
// passes on as they are.
type blobValuer []byte

func (v blobValuer) Value() (driver.Value, error) {
	return []byte(v), nil
}

// rawBytes is a type whose kind is a slice of bytes, which [driver.DefaultParameterConverter]
// converts to a []byte over the same array.
type rawBytes []byte

func TestArgument(t *testing.T) {
	t.Run("should give the blob that the insert stored in the row of its RETURNING, also when the caller changes the bytes of the argument before it reads the row", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table r (k int primary key, b blob) strict, without rowid")

		b := []byte{1}
		rows, err := db.QueryContext(t.Context(), "insert into r values (1, ?) returning b", b)
		is.NotError(t, err)
		defer func() { _ = rows.Close() }()
		// The statement has run and is committed. The bytes are the caller's again, such as a buffer
		// that it fills for its next statement.
		b[0] = 2

		is.True(t, rows.Next(), "the insert gives a row")
		var returned []byte
		is.NotError(t, rows.Scan(&returned))
		is.NotError(t, rows.Close())

		var stored []byte
		is.NotError(t, db.QueryRowContext(t.Context(), "select b from r where k = 1").Scan(&stored))
		is.EqualSlice(t, []byte{1}, stored, "the row that is stored")
		is.EqualSlice(t, []byte{1}, returned, "the row that RETURNING gives")
	})

	t.Run("should give the rows of a query for the blob that its argument was when the query ran, directly, prepared, and in a transaction, also when the caller changes the bytes before it reads the rows", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table q (k blob primary key, v int) strict, without rowid", "insert into q values (x'01', 10)", "insert into q values (x'02', 20)")
		const src = "select v from q where k = ?"
		prepared, err := db.PrepareContext(t.Context(), src)
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()

		for _, conv := range []struct {
			name string
			arg  func([]byte) any
		}{
			{"a []byte", func(k []byte) any { return k }},
			{"a type whose kind is a slice of bytes", func(k []byte) any { return rawBytes(k) }},
			{"a sql.RawBytes", func(k []byte) any { return sql.RawBytes(k) }},
			{"a driver.Valuer of a []byte", func(k []byte) any { return blobValuer(k) }},
		} {
			for _, how := range []struct {
				name string
				run  func(tx *sql.Tx, k any) (*sql.Rows, error)
			}{
				{"directly", func(_ *sql.Tx, k any) (*sql.Rows, error) { return db.QueryContext(t.Context(), src, k) }},
				{"prepared", func(_ *sql.Tx, k any) (*sql.Rows, error) { return prepared.QueryContext(t.Context(), k) }},
				{"in a transaction", func(tx *sql.Tx, k any) (*sql.Rows, error) { return tx.QueryContext(t.Context(), src, k) }},
				{"prepared in a transaction", func(tx *sql.Tx, k any) (*sql.Rows, error) {
					return tx.StmtContext(t.Context(), prepared).QueryContext(t.Context(), k)
				}},
			} {
				name := conv.name + " " + how.name
				tx := begin(t, db, nil)
				k := []byte{1}
				rows, err := how.run(tx, conv.arg(k))
				is.NotError(t, err, name)
				k[0] = 2

				var got []int64
				for rows.Next() {
					var v int64
					is.NotError(t, rows.Scan(&v), name)
					got = append(got, v)
				}
				is.NotError(t, rows.Err(), name)
				is.NotError(t, rows.Close(), name)
				is.NotError(t, tx.Rollback(), name)
				is.EqualSlice(t, []int64{10}, got, name)
			}
		}
	})

	t.Run("should commit the blobs that the arguments were when each write ran, to the cache and to the commit object, also when the caller changes the bytes before the commit", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table r (k int primary key, b blob) strict, without rowid")
		prepared, err := db.PrepareContext(t.Context(), "insert into r values (?, ?)")
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()

		tx := begin(t, db, nil)
		b := []byte{1}
		_, err = tx.ExecContext(t.Context(), "insert into r values (1, ?)", b)
		is.NotError(t, err)
		b[0] = 9
		b = []byte{2}
		_, err = tx.StmtContext(t.Context(), prepared).ExecContext(t.Context(), 2, rawBytes(b))
		is.NotError(t, err)
		b[0] = 9
		b, c := []byte{3}, []byte{4}
		_, err = tx.ExecContext(t.Context(), "insert into r values (3, ?); insert into r values (4, ?)", sql.RawBytes(b), blobValuer(c))
		is.NotError(t, err)
		b[0], c[0] = 9, 9
		b = []byte{5}
		rows, err := tx.QueryContext(t.Context(), "insert into r values (5, ?) returning b", b)
		is.NotError(t, err)
		b[0] = 9
		is.True(t, rows.Next())
		var returned []byte
		is.NotError(t, rows.Scan(&returned))
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []byte{5}, returned, "the row that RETURNING gives")
		is.NotError(t, tx.Commit())

		const want = "k INT, b BLOB: 1 [1]; 2 [2]; 3 [3]; 4 [4]; 5 [5]"
		is.Equal(t, want, rowsText(t, db, "select * from r"), "the cache")
		is.EqualSlice(t, []string{
			"create table r (k int primary key, b blob) strict, without rowid",
			"insert into r values (1, ?)",
			"insert into r values (?, ?)",
			"insert into r values (3, ?);",
			"insert into r values (4, ?)",
			"insert into r values (5, ?) returning b",
		}, annotations(t, w), "the commit object")
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from r"), "the cache of another instance")
	})
}

// typedTables are a table of each of the five types of a column, each named by its type with an "s".
var typedTables = []string{
	"create table ints (v int primary key) strict, without rowid",
	"create table integers (v integer primary key) strict, without rowid",
	"create table reals (v real primary key) strict, without rowid",
	"create table texts (v text primary key) strict, without rowid",
	"create table blobs (v blob primary key) strict, without rowid",
}

// rowKeys of the rows vs, each a row of one value, as database/sql gives it to an any: the texts of
// the values in ascending order, where the text of a value is its Go type and its Go syntax, which
// no two different values share: 0.0 and -0.0, nil and a text, and a blob and the text of its bytes
// each have two. Two lists of rows have the same keys only if they hold the same rows, each as
// often, so a test that compares the keys of two lists element by element compares the rows as a
// multiset, in which a wrong row, a missing row, and a row that is there twice all show. A query
// without ORDER BY gives its rows forward or backward, as the engine draws it, and a test of the
// driver cannot fix the direction.
func rowKeys(vs []any) []string {
	keys := make([]string, len(vs))
	for i, v := range vs {
		keys[i] = fmt.Sprintf("%T %#v", v, v)
	}
	slices.Sort(keys)
	return keys
}

// rowsOf the query src on db: each row as its one value, as database/sql gives it to an any, in the
// order in which the rows came.
func rowsOf(t *testing.T, db querier, src string) []any {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), src)
	is.NotError(t, err)
	vs := []any{}
	for rows.Next() {
		var v any
		is.NotError(t, rows.Scan(&v))
		vs = append(vs, v)
	}
	is.NotError(t, rows.Err())
	is.NotError(t, rows.Close())
	return vs
}

func TestTypes(t *testing.T) {
	t.Run("should insert and give values of each type, through literals and arguments of the Go types that database/sql converts", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables...)
		type name string
		type number float64
		type bytes []byte
		cases := []struct {
			table   string
			literal string
			args    []any
			want    []any
		}{
			{table: "ints", literal: "-9223372036854775808", args: []any{int8(1), uint32(2), 9223372036854775807}, want: []any{int64(-9223372036854775808), int64(1), int64(2), int64(9223372036854775807)}},
			{table: "integers", literal: "0", args: []any{-1, int64(7)}, want: []any{int64(-1), int64(0), int64(7)}},
			{table: "reals", literal: "1.5", args: []any{float32(0.5), number(-2.25), math.MaxFloat64, math.SmallestNonzeroFloat64, sql.NullFloat64{Float64: 3, Valid: true}},
				want: []any{-2.25, 4.9e-324, 0.5, 1.5, 3.0, math.MaxFloat64}},
			{table: "texts", literal: "'it''s'", args: []any{"", name("日本"), "á", sql.NullString{String: "b", Valid: true}, new("c")},
				want: []any{"", "á", "b", "c", "it's", "日本"}},
			{table: "blobs", literal: "x'00'", args: []any{[]byte{}, bytes{0, 0}, []byte("ab"), new(bytes("1"))},
				want: []any{[]byte{}, []byte{0}, []byte{0, 0}, []byte("1"), []byte("ab")}},
		}
		for _, c := range cases {
			exec(t, db, "insert into "+c.table+" (v) values ("+c.literal+")")
			prepared, err := db.PrepareContext(t.Context(), "insert into "+c.table+" (v) values (?)")
			is.NotError(t, err)
			for i, a := range c.args {
				var res sql.Result
				if i%2 == 0 {
					res, err = db.ExecContext(t.Context(), "insert into "+c.table+" (v) values (?)", a)
				} else {
					res, err = prepared.ExecContext(t.Context(), a)
				}
				is.Equal(t, int64(1), affected(t, res, err), fmt.Sprintf("%T", a))
			}
			is.NotError(t, prepared.Close())
			got := rowsOf(t, db, "select * from "+c.table)
			is.EqualSlice(t, rowKeys(c.want), rowKeys(got), c.table)
		}
		// Each type as declared, INT and INTEGER apart, also after a replay of the log into an empty
		// cache.
		check := func(db *sql.DB) {
			t.Helper()
			for _, typ := range []string{"INT", "INTEGER", "REAL", "TEXT", "BLOB"} {
				rows, err := db.QueryContext(t.Context(), "select * from "+typ+"s")
				is.NotError(t, err)
				types, err := rows.ColumnTypes()
				is.NotError(t, err)
				is.Equal(t, typ, types[0].DatabaseTypeName())
				is.NotError(t, rows.Close())
			}
			is.EqualSlice(t, rowKeys(cases[4].want), rowKeys(rowsOf(t, db, "select * from blobs")))
			is.EqualSlice(t, rowKeys(cases[2].want), rowKeys(rowsOf(t, db, "select * from reals")))
		}
		check(db)
		is.NotError(t, db.Close())
		check(w.serve(t, "b"))
	})

	t.Run("should refuse a value of another type than its column as not supported, after SQLite's errors of the names, and run nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables...)
		cases := []struct {
			src  string
			args []any
			want string
		}{
			// SQLite would convert these.
			{src: "insert into ints (v) values ('1')", want: "a string literal for the column ints.v of type INT"},
			{src: "insert into integers (v) values (?)", args: []any{"1"}, want: "argument 1, which is text, for the column integers.v of type INTEGER"},
			{src: "insert into ints (v) values (1.0)", want: "a real literal for the column ints.v of type INT"},
			{src: "insert into reals (v) values (1)", want: "an integer literal for the column reals.v of type REAL"},
			{src: "insert into reals (v) values (?)", args: []any{1}, want: "argument 1, which is an integer, for the column reals.v of type REAL"},
			{src: "insert into texts (v) values (1.5)", want: "a real literal for the column texts.v of type TEXT"},
			{src: "insert into texts (v) values (?)", args: []any{2}, want: "argument 1, which is an integer, for the column texts.v of type TEXT"},
			// SQLite would give an error of its own for these.
			{src: "insert into ints (v) values ('a')", want: "a string literal for the column ints.v of type INT"},
			{src: "insert into blobs (v) values ('a')", want: "a string literal for the column blobs.v of type BLOB"},
			{src: "insert into blobs (v) values (?)", args: []any{"a"}, want: "argument 1, which is text, for the column blobs.v of type BLOB"},
			{src: "insert into texts (v) values (x'61')", want: "a blob literal for the column texts.v of type TEXT"},
			{src: "insert into texts (v) values (?)", args: []any{[]byte("a")}, want: "argument 1, which is a blob, for the column texts.v of type TEXT"},
			{src: `insert into "REALS" (V) values (?)`, args: []any{"1.5"}, want: "argument 1, which is text, for the column reals.v of type REAL"},
		}
		for _, c := range cases {
			_, err := db.ExecContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			_, err = db.QueryContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}
		_, err := db.ExecContext(t.Context(), "insert into nosuch (v) values (?)", "a")
		sqliteError(t, 1, 1, "no such table: nosuch", err)
		_, err = db.ExecContext(t.Context(), "insert into ints (w) values ('a')")
		sqliteError(t, 1, 1, "table ints has no column named w", err)
		is.Equal(t, len(typedTables), len(commits(t, w)))
	})

	t.Run("should store -0.0 with its sign, give it back so, take it for the key 0.0, and annotate the statement by its text", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables[2])
		_, err := db.ExecContext(t.Context(), "insert into reals (v) values (?)", math.Copysign(0, -1))
		is.NotError(t, err)
		var v float64
		is.NotError(t, db.QueryRowContext(t.Context(), "select * from reals").Scan(&v))
		is.True(t, v == 0 && math.Signbit(v), fmt.Sprint(v))
		for _, src := range []string{"insert into reals (v) values (0.0)", "insert into reals (v) values (-0.0)"} {
			_, err = db.ExecContext(t.Context(), src)
			sqliteError(t, 19, 1555, "UNIQUE constraint failed: reals.v", err)
		}
		_, err = db.ExecContext(t.Context(), "insert into reals (v) values (?)", 0.0)
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: reals.v", err)
		is.EqualSlice(t, []string{typedTables[2], "insert into reals (v) values (?)"}, annotations(t, w))
		is.NotError(t, db.Close())
		is.NotError(t, w.serve(t, "b").QueryRowContext(t.Context(), "select * from reals").Scan(&v))
		is.True(t, v == 0 && math.Signbit(v), fmt.Sprint(v))
	})

	t.Run("should give SQLite's error of a key that exists for every type", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables...)
		for table, arg := range map[string]any{"ints": 1, "integers": -1, "reals": 1.5, "texts": "é", "blobs": []byte{}} {
			src := "insert into " + table + " (v) values (?)"
			_, err := db.ExecContext(t.Context(), src, arg)
			is.NotError(t, err)
			res, err := db.ExecContext(t.Context(), src, arg)
			sqliteError(t, 19, 1555, "UNIQUE constraint failed: "+table+".v", err)
			is.True(t, res == nil)
		}
	})

	t.Run("should give each application a []byte of its own", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables[4], "insert into blobs (v) values (x'6162')")
		var b []byte
		is.NotError(t, db.QueryRowContext(t.Context(), "select * from blobs").Scan(&b))
		b[0] = 'x'
		var raw any
		is.NotError(t, db.QueryRowContext(t.Context(), "select * from blobs").Scan(&raw))
		is.Equal(t, "ab", string(raw.([]byte)))
		raw.([]byte)[0] = 'y'

		rows, err := db.QueryContext(t.Context(), "select * from blobs")
		is.NotError(t, err)
		is.True(t, rows.Next())
		var r sql.RawBytes
		is.NotError(t, rows.Scan(&r))
		is.Equal(t, "ab", string(r))
		is.NotError(t, rows.Close())
	})

	t.Run("should give SQLite's error for a text or a blob that is too long, and keep the transaction usable", func(t *testing.T) {
		const limit = 1000
		w := newWorld(t)
		co := coreOptions()
		co.LengthLimit = limit
		db := w.openOn(t, "a", w.client(), co)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, typedTables[3], typedTables[4])
		for _, arg := range []any{strings.Repeat("a", limit+1), make([]byte, limit+1), make([]byte, limit)} {
			_, err := db.ExecContext(t.Context(), "insert into blobs (v) values (?)", arg)
			sqliteError(t, 18, 18, "string or blob too big", err)
		}
		_, err := db.ExecContext(t.Context(), "insert into ints (v) values (?)", strings.Repeat("a", limit+1))
		sqliteError(t, 1, 1, "no such table: ints", err)

		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "insert into texts (v) values ('a')")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into texts (v) values (?)", strings.Repeat("b", limit+1))
		sqliteError(t, 18, 18, "string or blob too big", err)
		_, err = tx.ExecContext(t.Context(), "insert into texts (v) values (?)", strings.Repeat("c", limit))
		sqliteError(t, 18, 18, "string or blob too big", err)
		_, err = tx.ExecContext(t.Context(), "insert into texts (v) values (?)", strings.Repeat("d", limit-10))
		is.NotError(t, err)
		is.NotError(t, tx.Commit())
		is.EqualSlice(t, rowKeys([]any{"a", strings.Repeat("d", limit-10)}), rowKeys(rowsOf(t, db, "select * from texts")))
	})

	t.Run("should run values of every type in a read-only transaction, and undo them at a roll back", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, typedTables[3], "insert into texts (v) values ('a')")
		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		is.EqualSlice(t, rowKeys([]any{"a"}), rowKeys(rowsOf(t, ro, "select * from texts")))
		for _, arg := range []any{"b", 1} {
			_, err := ro.ExecContext(t.Context(), "insert into texts (v) values (?)", arg)
			sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		}
		is.NotError(t, ro.Commit())

		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into texts (v) values (?)", "b")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into texts (v) values (?)", 1)
		is.Equal(t, "argument 1, which is an integer, for the column texts.v of type TEXT", notSupported(t, err))
		is.EqualSlice(t, rowKeys([]any{"a", "b"}), rowKeys(rowsOf(t, tx, "select * from texts")))
		is.NotError(t, tx.Rollback())
		is.EqualSlice(t, rowKeys([]any{"a"}), rowKeys(rowsOf(t, db, "select * from texts")))
	})
}

// t3 is the table of the example of slice 5: three columns of three types, with the key first.
const t3 = "create table t3 (v1 int primary key, v2 text not null, v3 real not null) strict, without rowid"

// rowsText of the rows of the query src on db, which must succeed: its column names, its declared
// types, and each row as its values, with the rows in the order of their texts, each as often as the
// query gives it: the rows as a multiset, since a query without ORDER BY gives its rows forward or
// backward, as the engine draws it, and a test of the driver cannot fix the direction.
func rowsText(t *testing.T, db querier, src string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), src, args...)
	is.NotError(t, err, src)
	return textOf(t, rows)
}

// textOf rows is their text as [rowsText] gives it. It closes them.
func textOf(t *testing.T, rows *sql.Rows) string {
	t.Helper()
	columns, err := rows.Columns()
	is.NotError(t, err)
	types, err := rows.ColumnTypes()
	is.NotError(t, err)
	var names []string
	for i, c := range columns {
		is.Equal(t, c, types[i].Name())
		names = append(names, c+" "+types[i].DatabaseTypeName())
	}
	var rs []string
	for rows.Next() {
		vs := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range vs {
			dest[i] = &vs[i]
		}
		is.NotError(t, rows.Scan(dest...))
		rs = append(rs, strings.TrimSuffix(fmt.Sprintln(vs...), "\n"))
	}
	is.NotError(t, rows.Err())
	is.NotError(t, rows.Close())
	slices.Sort(rs)
	return strings.Join(names, ", ") + ": " + strings.Join(rs, "; ")
}

func TestColumns(t *testing.T) {
	t.Run("should insert rows of several values, with and without a list of columns, and give named columns in any order, with the names as the table stores them", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t3, "insert into t3 values (2, 'b', 2.5)", "insert into T3 (V3, v1, \"V2\") values (1.5, 1, 'a')")
		res, err := db.ExecContext(t.Context(), "insert into t3 (v1, v2, v3) values (?, ?, ?)", 4, "d", 4.5)
		is.Equal(t, int64(1), affected(t, res, err))
		prepared, err := db.PrepareContext(t.Context(), "insert into t3 (v2, v3, v1) values (?, ?, ?)")
		is.NotError(t, err)
		_, err = prepared.ExecContext(t.Context(), "c", 3.5, 3)
		is.NotError(t, err)
		_, err = prepared.ExecContext(t.Context(), "z", 9.5, 3)
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: t3.v1", err)
		is.NotError(t, prepared.Close())

		want := "v1 INT, v2 TEXT, v3 REAL: 1 a 1.5; 2 b 2.5; 3 c 3.5; 4 d 4.5"
		is.Equal(t, want, rowsText(t, db, "select * from t3"))
		is.Equal(t, "v2 TEXT, v1 INT, v2 TEXT: a 1 a; b 2 b; c 3 c; d 4 d", rowsText(t, db, `select V2, "V1", v2 from T3`))
		var v2 string
		var v3 float64
		is.NotError(t, db.QueryRowContext(t.Context(), "select v2, v3 from t3").Scan(&v2, &v3))
		// The one row is the first that the query reads, forward or backward.
		one := fmt.Sprint(v2, " ", v3)
		is.True(t, one == "a 1.5" || one == "d 4.5", one)

		is.EqualSlice(t, []string{
			t3, "insert into t3 values (2, 'b', 2.5)", `insert into T3 (V3, v1, "V2") values (1.5, 1, 'a')`,
			`insert into t3 (v1, v2, v3) values (?, ?, ?)`,
			`insert into t3 (v2, v3, v1) values (?, ?, ?)`,
		}, annotations(t, w))
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from t3"))
	})

	t.Run("should give SQLite's errors of several columns when the statement runs, also prepared, and set the count of changes as SQLite does", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t3, "insert into t3 values (1, 'a', 1.5)")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		cases := []struct {
			src     string
			code    int
			ext     int
			message string
		}{
			{"insert into t3 values (2, 'b')", 1, 1, "table t3 has 3 columns but 2 values were supplied"},
			{"insert into t3 (v1, v2) values (2, 'b', 2.5)", 1, 1, "3 values for 2 columns"},
			{"insert into t3 (v1, x) values (2)", 1, 1, "table t3 has no column named x"},
			{"insert into t3 (v2, v3) values ('b', 2.5)", 19, 1299, "NOT NULL constraint failed: t3.v1"},
			{"insert into t3 (v1, v3) values (2, 'x')", 19, 1299, "NOT NULL constraint failed: t3.v2"},
			{"insert into t3 values (1, 'b', 2.5)", 19, 1555, "UNIQUE constraint failed: t3.v1"},
			{"select v1, x from t3", 1, 1, "no such column: x"},
			{`select "x" from t3`, 1, 1, `no such column: "x" - should this be a string literal in single-quotes?`},
			{"create table t3 (v int primary key, v text not null) strict, without rowid", 1, 1, "table t3 already exists"},
			{"create table t4 (v int primary key, V text not null) strict, without rowid", 1, 1, "duplicate column name: V"},
		}
		for i, c := range cases {
			// The count of changes is 1 before each, and a constraint that fails sets it to 0, as in
			// SQLite.
			_, err := conn.ExecContext(t.Context(), fmt.Sprint("insert into t3 values (", 100+i, ", 'x', 0.5)"))
			is.NotError(t, err)
			prepared, err := conn.PrepareContext(t.Context(), c.src)
			is.NotError(t, err, "Prepare checks only the text: "+c.src)
			_, err = prepared.ExecContext(t.Context())
			sqliteError(t, c.code, c.ext, c.message, err)
			is.NotError(t, prepared.Close())
			res, err := conn.ExecContext(t.Context(), "select * from t3")
			want := int64(1)
			if c.code == 19 {
				want = 0
			}
			is.Equal(t, want, affected(t, res, err), c.src)
		}
		is.Equal(t, 1+len(cases), len(commits(t, w))-1)
	})

	t.Run("should keep a transaction usable after an insert of several values that fails, which changes nothing, and refuse a write in a read-only one after the errors of the names and the number of values", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t3)
		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into t3 values (?, ?, ?)", 1, "a", 1.5)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into t3 (v1, v2) values (?, ?)", 2, "b")
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: t3.v3", err)
		_, err = tx.ExecContext(t.Context(), "insert into t3 values (2, 'b', ?)", "c")
		is.Equal(t, "argument 1, which is text, for the column t3.v3 of type REAL", notSupported(t, err))
		is.Equal(t, "v3 REAL, v1 INT: 1.5 1", rowsText(t, tx, "select v3, v1 from t3"))
		is.NotError(t, tx.Commit())
		is.Equal(t, "v1 INT, v2 TEXT, v3 REAL: 1 a 1.5", rowsText(t, db, "select * from t3"))

		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		_, err = ro.ExecContext(t.Context(), "insert into t3 values (2, 'b')")
		sqliteError(t, 1, 1, "table t3 has 3 columns but 2 values were supplied", err)
		_, err = ro.ExecContext(t.Context(), "insert into t3 (v1, y) values (2, 'b')")
		sqliteError(t, 1, 1, "table t3 has no column named y", err)
		for _, src := range []string{"insert into t3 (v1, v2) values (2, 'b')", "insert into t3 values (2, 'b', 'c')", "insert into t3 values (2, 'b', 2.5)"} {
			_, err = ro.ExecContext(t.Context(), src)
			sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		}
		is.Equal(t, "v2 TEXT: a", rowsText(t, ro, "select v2 from t3"))
		is.NotError(t, ro.Commit())
	})
}

func TestNulls(t *testing.T) {
	const create = "create table n (k int primary key, t text, i integer, r real, b blob, s text not null) strict, without rowid"

	t.Run("should take every kind of nil that database/sql hands the driver as NULL, in a column of any type, directly and prepared, and annotate the statement by its text", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create)
		type valuer struct{ sql.NullString }
		var nilValuer *nullValuer
		nils := []any{nil, (*int64)(nil), (*string)(nil), (*[]byte)(nil), sql.NullString{}, sql.NullInt64{}, sql.NullFloat64{}, sql.Null[[]byte]{}, sql.Null[string]{}, valuer{}, nullValuer{}, nilValuer}
		src := "insert into n (k, t, i, r, b, s) values (?, ?, ?, ?, ?, ?)"
		prepared, err := db.PrepareContext(t.Context(), src)
		is.NotError(t, err)
		for k, v := range nils {
			_, err := db.ExecContext(t.Context(), src, 2*k, v, v, v, v, "x")
			is.NotError(t, err, fmt.Sprintf("%T", v))
			_, err = prepared.ExecContext(t.Context(), 2*k+1, v, v, v, v, "x")
			is.NotError(t, err, fmt.Sprintf("%T", v))
		}
		is.NotError(t, prepared.Close())
		var rows []string
		for range 2 * len(nils) {
			rows = append(rows, "<nil> <nil> <nil> <nil> x")
		}
		is.Equal(t, "t TEXT, i INTEGER, r REAL, b BLOB, s TEXT: "+strings.Join(rows, "; "), rowsText(t, db, "select t, i, r, b, s from n"))
		is.Equal(t, `insert into n (k, t, i, r, b, s) values (?, ?, ?, ?, ?, ?)`, annotations(t, w)[1])
		is.NotError(t, db.Close())
		is.Equal(t, int64(2*len(nils)), rowCount(t, w.serve(t, "b"), "select k from n"))
	})

	t.Run("should take the literal NULL, and give NULL to a column that the list leaves out, and give NULL back as nil, which scans into a sql.Null, a pointer, and an any", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "insert into n values (1, null, NULL, null, null, 'x')", "insert into n (s, k) values ('y', 2)", "insert into n (k, t, i, r, b, s) values (3, 'a', 4, 1.5, x'01', 'z')")
		is.Equal(t, "k INT, t TEXT, i INTEGER, r REAL, b BLOB, s TEXT: 1 <nil> <nil> <nil> <nil> x; 2 <nil> <nil> <nil> <nil> y; 3 a 4 1.5 [1] z", rowsText(t, db, "select * from n"))

		var (
			ns       sql.NullString
			ni       sql.NullInt64
			nf       sql.NullFloat64
			nb       sql.Null[[]byte]
			ps       *string
			pi       *int64
			anyValue any = "not nil"
		)
		// The row of the key 1, whose other columns but the last are NULL: without the condition, the one
		// row of QueryRow is the first that the query reads, forward or backward.
		is.NotError(t, db.QueryRowContext(t.Context(), "select t, i, r, b, t, i, t from n where k = 1").Scan(&ns, &ni, &nf, &nb, &ps, &pi, &anyValue))
		is.True(t, !ns.Valid && !ni.Valid && !nf.Valid && !nb.Valid, "a sql.Null of NULL is not valid")
		is.True(t, ps == nil && pi == nil, "a pointer of NULL is nil")
		is.True(t, anyValue == nil, "an any of NULL is nil")

		// A scan of NULL into a plain value is database/sql's own error.
		var s string
		var i int64
		err := db.QueryRowContext(t.Context(), "select t from n where k = 1").Scan(&s)
		is.True(t, err != nil && strings.Contains(err.Error(), "converting NULL to string is unsupported"), fmt.Sprint(err))
		err = db.QueryRowContext(t.Context(), "select i from n where k = 1").Scan(&i)
		is.True(t, err != nil && strings.Contains(err.Error(), "converting NULL to int64 is unsupported"), fmt.Sprint(err))
		_, ok := errors.AsType[*s4ql.Error](err)
		is.True(t, !ok, "the driver reports nothing wrong itself")

		is.NotError(t, db.Close())
		is.Equal(t, "k INT, t TEXT, i INTEGER, r REAL, b BLOB, s TEXT: 1 <nil> <nil> <nil> <nil> x; 2 <nil> <nil> <nil> <nil> y; 3 a 4 1.5 [1] z", rowsText(t, w.serve(t, "b"), "select * from n"))
	})

	t.Run("should give SQLite's NOT NULL constraint failed for a nil argument or NULL in the key or a column that does not take NULL, for the first in the order of the table, and set the count of changes to 0", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		cases := []struct {
			src     string
			args    []any
			message string
		}{
			{"insert into n (k, s) values (?, ?)", []any{nil, "x"}, "NOT NULL constraint failed: n.k"},
			{"insert into n (k, s) values (?, ?)", []any{sql.NullInt64{}, nil}, "NOT NULL constraint failed: n.k"},
			{"insert into n (k, s) values (?, ?)", []any{1, (*string)(nil)}, "NOT NULL constraint failed: n.s"},
			{"insert into n (k, t) values (?, ?)", []any{1, "x"}, "NOT NULL constraint failed: n.s"},
			{"insert into n (t, s) values (?, null)", []any{"x"}, "NOT NULL constraint failed: n.k"},
			{"insert into n (s, i) values (null, ?)", []any{"not an integer"}, "NOT NULL constraint failed: n.k"},
		}
		for j, c := range cases {
			_, err := conn.ExecContext(t.Context(), fmt.Sprint("insert into n (k, s) values (", 100+j, ", 'x')"))
			is.NotError(t, err)
			_, err = conn.ExecContext(t.Context(), c.src, c.args...)
			sqliteError(t, 19, 1299, c.message, err)
			res, err := conn.ExecContext(t.Context(), "select * from n")
			is.Equal(t, int64(0), affected(t, res, err), c.src)
		}
	})

	t.Run("should take NULL in transactions, also after a statement that failed, and refuse the write in a read-only one", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create)
		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into n (k, t, s) values (?, ?, ?)", 1, nil, "x")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into n (k, t, s) values (?, ?, ?)", 2, "a", nil)
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: n.s", err)
		is.Equal(t, "k INT, t TEXT: 1 <nil>", rowsText(t, tx, "select k, t from n"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT: ", rowsText(t, db, "select k from n"))

		tx = begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "insert into n (k, t, s) values (?, ?, ?)", 1, nil, "x")
		is.NotError(t, err)
		is.NotError(t, tx.Commit())
		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		_, err = ro.ExecContext(t.Context(), "insert into n (k, s) values (?, ?)", 2, nil)
		sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		is.Equal(t, "t TEXT: <nil>", rowsText(t, ro, "select t from n"))
		is.NotError(t, ro.Commit())
		is.NotError(t, db.Close())
		is.Equal(t, "k INT, t TEXT, s TEXT: 1 <nil> x", rowsText(t, w.serve(t, "b"), "select k, t, s from n"))
	})
}

func TestWhere(t *testing.T) {
	const create = "create table w (k int primary key, s text, r real not null, b blob) strict, without rowid"
	fill := func(t *testing.T, db *sql.DB) {
		t.Helper()
		exec(t, db, create, "insert into w values (1, 'a', 1.5, x'01')", "insert into w values (2, null, 2.5, null)", "insert into w values (3, 'c', 3.5, x'')", "insert into w values (10, 'a', -0.0, x'0a')")
	}

	t.Run("should give the rows of the conditions, directly, prepared, several times with other arguments, and through QueryRow, and none for a comparison with a nil argument", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		is.Equal(t, "k INT, s TEXT, r REAL, b BLOB: 1 a 1.5 [1]; 10 a -0 [10]", rowsText(t, db, "select * from w where s = ?", "a"))
		is.Equal(t, "s TEXT: a; c", rowsText(t, db, "select s from w where k >= 1 and k < 10 and s is not null"))
		is.Equal(t, "k INT: 2", rowsText(t, db, "select k from w where s is null"))
		is.Equal(t, "k INT: 10", rowsText(t, db, "select k from w where r = 0.0 and r == -0.0 and b > x'01'"))
		is.Equal(t, "k INT: 1; 10", rowsText(t, db, "select k from w where s <> 'c' and b != ?", []byte{}))

		p, err := db.PrepareContext(t.Context(), "select k from w where k > ? and k <= ? and s is not null")
		is.NotError(t, err)
		for args, want := range map[[2]int]string{{0, 10}: "k INT: 1; 3; 10", {1, 3}: "k INT: 3", {3, 1}: "k INT: ", {-1, 1}: "k INT: 1"} {
			rows, err := p.QueryContext(t.Context(), args[0], args[1])
			is.NotError(t, err)
			// The keys in ascending order, since the query reads forward or backward.
			var ks []string
			for _, k := range rest(t, rows) {
				ks = append(ks, fmt.Sprint(k))
			}
			is.Equal(t, want, "k INT: "+strings.Join(ks, "; "), fmt.Sprint(args))
		}
		is.NotError(t, p.Close())

		var s sql.NullString
		is.NotError(t, db.QueryRowContext(t.Context(), "select s from w where k = ?", 3).Scan(&s))
		is.Equal(t, "c", s.String)
		err = db.QueryRowContext(t.Context(), "select s from w where k = ?", 4).Scan(&s)
		is.True(t, errors.Is(err, sql.ErrNoRows), fmt.Sprint(err))

		for _, arg := range []any{nil, sql.NullString{}, (*string)(nil), sql.Null[[]byte]{}} {
			is.Equal(t, "k INT: ", rowsText(t, db, "select k from w where s = ? and s is not null", arg), fmt.Sprintf("%T", arg))
		}
	})

	t.Run("should give SQLite's errors of the names, and refuse a value of another type and an argument that no column holds as not supported", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		for src, message := range map[string]string{
			"select * from nosuch where k = 1":                  "no such table: nosuch",
			"select x from w where y = 1":                       "no such column: x",
			"select * from w where k = 1 and x = 1":             "no such column: x",
			"select * from w where x is null and y is not null": "no such column: y",
			"select * from w where x is null and k = 1":         "no such column: x",
			`select * from w where "x" = 1`:                     `no such column: "x" - should this be a string literal in single-quotes?`,
			"select * from w where k = 'x' and x = 1":           "no such column: x",
		} {
			_, err := db.QueryContext(t.Context(), src)
			sqliteError(t, 1, 1, message, err)
		}
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "select * from w where k = '1'", want: "a string literal compared with the column w.k of type INT"},
			{src: "select * from w where r > 1", want: "an integer literal compared with the column w.r of type REAL"},
			{src: "select * from w where k = 1 and s = ?", args: []any{1}, want: "argument 1, which is an integer, compared with the column w.s of type TEXT"},
			{src: "select * from w where b = ?", args: []any{"x"}, want: "argument 1, which is text, compared with the column w.b of type BLOB"},
			{src: "select * from w where k = ? and s = ?", args: []any{1.5, 1}, want: "argument 1, which is a real, compared with the column w.k of type INT"},
			{src: "select * from w where b = ?", args: []any{[]byte(nil)}, want: "argument 1 of type []byte, which is nil"},
			{src: "select * from w where s = ?", args: []any{true}, want: "argument 1 of type bool"},
			{src: "select * from w where s = ?", args: []any{"a\x00"}, want: "argument 1, which is text that holds the character NUL"},
		} {
			_, err := db.QueryContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			p, err := db.PrepareContext(t.Context(), c.src)
			is.NotError(t, err, c.src)
			_, err = p.QueryContext(t.Context(), c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			is.NotError(t, p.Close())
		}
		_, err := db.QueryContext(t.Context(), "select * from w where k = ? and s = ?", 1)
		is.Equal(t, "s4ql: wrong number of arguments: 1 for a statement with 2 parameters", fmt.Sprint(err))
	})

	t.Run("should select in a write transaction from its own writes, in a read-only one from the state of its beginning, and after a restart with an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		before := len(commits(t, w))
		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into w values (?, ?, ?, ?)", 4, "d", 4.5, nil)
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT: 3 c; 4 d", rowsText(t, tx, "select k, s from w where k > ? and k < ?", 2, 10))
		is.Equal(t, "k INT: ", rowsText(t, db, "select k from w where k = 4"))
		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		is.NotError(t, tx.Commit())
		is.Equal(t, before+1, len(commits(t, w)))
		is.Equal(t, "k INT: ", rowsText(t, ro, "select k from w where k = 4"))
		is.Equal(t, "k INT: 3", rowsText(t, ro, "select k from w where k >= 3 and k <= 4"))
		is.NotError(t, ro.Commit())
		is.Equal(t, "k INT: 3; 4", rowsText(t, db, "select k from w where k >= 3 and k <= 4"))
		// A select writes nothing, also in a transaction.
		is.Equal(t, before+1, len(commits(t, w)))
		is.NotError(t, db.Close())
		is.Equal(t, "k INT, b BLOB: 2 <nil>; 4 <nil>", rowsText(t, w.serve(t, "b"), "select k, b from w where b is null"))
	})
}

func TestUpdateDelete(t *testing.T) {
	const create = "create table u (k int primary key, s text, r real not null) strict, without rowid"
	fill := func(t *testing.T, db *sql.DB) {
		t.Helper()
		exec(t, db, create, "insert into u values (1, 'a', 1.5)", "insert into u values (2, null, 2.5)", "insert into u values (3, 'c', 3.5)")
	}
	// affected runs src with args on db, and gives the rows that it affected.
	affected := func(t *testing.T, db interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}, src string, args ...any) int64 {
		t.Helper()
		res, err := db.ExecContext(t.Context(), src, args...)
		is.NotError(t, err, src)
		n, err := res.RowsAffected()
		is.NotError(t, err)
		noLastInsertID(t, res)
		return n
	}

	t.Run("should update and delete, directly and prepared, with the arguments of SET before those of WHERE, and give every row that they find as affected", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		is.Equal(t, int64(3), affected(t, db, "update u set r = 0.5"))
		is.Equal(t, int64(3), affected(t, db, "update u set r = 0.5"))
		is.Equal(t, int64(1), affected(t, db, "update u set s = ?, r = ? where k = ? and s is null", "b", 9.5, 2))
		is.Equal(t, int64(0), affected(t, db, "update u set s = ? where k = ?", "z", 9))
		is.Equal(t, "k INT, s TEXT, r REAL: 1 a 0.5; 2 b 9.5; 3 c 0.5", rowsText(t, db, "select * from u"))

		p, err := db.PrepareContext(t.Context(), "update u set k = ? where k = ?")
		is.NotError(t, err)
		for _, args := range [][2]int{{4, 1}, {1, 4}, {5, 3}} {
			res, err := p.ExecContext(t.Context(), args[0], args[1])
			is.NotError(t, err)
			n, err := res.RowsAffected()
			is.NotError(t, err)
			is.Equal(t, int64(1), n, fmt.Sprint(args))
		}
		is.NotError(t, p.Close())
		is.Equal(t, "k INT: 1; 2; 5", rowsText(t, db, "select k from u"))

		is.Equal(t, int64(1), affected(t, db, "delete from u where k = ?", 5))
		is.Equal(t, int64(0), affected(t, db, "delete from u where s = ?", nil))
		is.Equal(t, "k INT, s TEXT, r REAL: 1 a 0.5; 2 b 9.5", rowsText(t, db, "select * from u"))
		is.Equal(t, int64(2), affected(t, db, "delete from u"))
		is.Equal(t, "k INT: ", rowsText(t, db, "select k from u"))
		is.NotError(t, db.Close())
		is.Equal(t, "k INT: ", rowsText(t, w.serve(t, "b"), "select k from u"))
	})

	t.Run("should give SQLite's errors, refuse a value of another type as not supported, and change nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		for _, c := range []struct {
			src               string
			args              []any
			code, extended    int
			message           string
			notSupportedWhich string
		}{
			{src: "update nosuch set s = 'x'", code: 1, extended: 1, message: "no such table: nosuch"},
			{src: "delete from nosuch", code: 1, extended: 1, message: "no such table: nosuch"},
			{src: `update u set s = 'x', "z" = 1 where y = 1`, code: 1, extended: 1, message: "no such column: z"},
			{src: "update u set s = 'x' where y is null and k = 1", code: 1, extended: 1, message: "no such column: y"},
			{src: "delete from u where z = ?", args: []any{1}, code: 1, extended: 1, message: "no such column: z"},
			{src: "update u set r = ? where k = 1", args: []any{nil}, code: 19, extended: 1299, message: "NOT NULL constraint failed: u.r"},
			{src: "update u set k = null where k = 1", code: 19, extended: 1299, message: "NOT NULL constraint failed: u.k"},
			{src: "update u set k = 3 where k = 1", code: 19, extended: 1555, message: "UNIQUE constraint failed: u.k"},
			{src: "update u set k = ? where k > ?", args: []any{7, 1}, code: 19, extended: 1555, message: "UNIQUE constraint failed: u.k"},
			{src: "update u set s = 1 where k = 9", notSupportedWhich: "an integer literal for the column u.s of type TEXT"},
			{src: "update u set r = ? where k = 1", args: []any{"1.5"}, notSupportedWhich: "argument 1, which is text, for the column u.r of type REAL"},
			{src: "delete from u where k = ?", args: []any{"1"}, notSupportedWhich: "argument 1, which is text, compared with the column u.k of type INT"},
			{src: "update u set s = ?", args: []any{true}, notSupportedWhich: "argument 1 of type bool"},
		} {
			_, err := db.ExecContext(t.Context(), c.src, c.args...)
			if c.notSupportedWhich != "" {
				is.Equal(t, c.notSupportedWhich, notSupported(t, err), c.src)
			} else {
				sqliteError(t, c.code, c.extended, c.message, err)
			}
		}
		_, err := db.ExecContext(t.Context(), "update u set s = ? where k = ?", "x")
		is.Equal(t, "s4ql: wrong number of arguments: 1 for a statement with 2 parameters", fmt.Sprint(err))
		_, err = db.PrepareContext(t.Context(), "update u set s = 'x' returning s x")
		is.Equal(t, "alias without AS in RETURNING; write AS before it (at offset 33)", notSupported(t, err))
		is.Equal(t, "k INT, s TEXT, r REAL: 1 a 1.5; 2 <nil> 2.5; 3 c 3.5", rowsText(t, db, "select * from u"))
	})

	t.Run("should update and delete in a write transaction, which reads its own changes, keeps them after a statement that fails, and commits them as one", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		before := len(commits(t, w))
		tx := begin(t, db, nil)
		is.Equal(t, int64(2), affected(t, tx, "update u set s = 'q' where k >= ?", 2))
		_, err := tx.ExecContext(t.Context(), "update u set k = 1 where k = 2")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: u.k", err)
		is.Equal(t, int64(1), affected(t, tx, "update u set k = 9 where k = 3"))
		is.Equal(t, int64(1), affected(t, tx, "delete from u where k = 1"))
		is.Equal(t, "k INT, s TEXT: 2 q; 9 q", rowsText(t, tx, "select k, s from u"))
		is.Equal(t, "k INT: 1; 2; 3", rowsText(t, db, "select k from u"))
		is.NotError(t, tx.Commit())
		is.Equal(t, before+1, len(commits(t, w)))
		is.NotError(t, db.Close())
		is.Equal(t, "k INT, s TEXT: 2 q; 9 q", rowsText(t, w.serve(t, "b"), "select k, s from u"))
	})

	t.Run("should refuse an update and a delete in a read-only transaction with SQLite's error, after the errors of the names", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		for _, src := range []string{"update u set s = 'x'", "update u set s = 'x' where k = 9", "delete from u", "delete from u where k = 9"} {
			_, err := ro.ExecContext(t.Context(), src)
			sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		}
		_, err := ro.ExecContext(t.Context(), "update u set z = 1")
		sqliteError(t, 1, 1, "no such column: z", err)
		_, err = ro.ExecContext(t.Context(), "delete from v")
		sqliteError(t, 1, 1, "no such table: v", err)
		is.NotError(t, ro.Commit())
		is.Equal(t, "k INT: 1; 2; 3", rowsText(t, db, "select k from u"))
	})
}

func TestIndexes(t *testing.T) {
	const create = "create table x (k int primary key, s text, r real not null) strict, without rowid"
	fill := func(t *testing.T, db *sql.DB) {
		t.Helper()
		exec(t, db, create, "insert into x values (1, 'a', 1.5)", "insert into x values (2, null, 2.5)", "insert into x values (3, 'a', 3.5)")
	}

	t.Run("should create and drop an index, directly and prepared, with no last insert ID, and give the rows of a query through it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)

		// A create index and a drop index leave SQLite's count of changes as the statement before on
		// their connection left it, so only the last insert ID is pinned for them.
		res, err := db.ExecContext(t.Context(), "create index xs on x (s, r desc)")
		affected(t, res, err)
		is.Equal(t, "k INT, s TEXT, r REAL: 1 a 1.5; 3 a 3.5", rowsText(t, db, "select * from x where s = ?", "a"))
		is.Equal(t, "k INT: 3", rowsText(t, db, "select k from x where s = ? and r > ?", "a", 2.0))
		is.Equal(t, "k INT: 2", rowsText(t, db, "select k from x where s is null"))
		res, err = db.ExecContext(t.Context(), "update x set r = 9.5 where s = 'a'")
		is.Equal(t, int64(2), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "insert into x values (4, 'a', 0.5)")
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "drop index xs")
		affected(t, res, err)
		is.Equal(t, "k INT: 1; 3; 4", rowsText(t, db, "select k from x where s = ?", "a"))

		p, err := db.PrepareContext(t.Context(), "create index xr on x (r)")
		is.NotError(t, err)
		_, err = p.ExecContext(t.Context())
		is.NotError(t, err)
		_, err = p.ExecContext(t.Context())
		sqliteError(t, 1, 1, "index xr already exists", err)
		is.NotError(t, p.Close())
		is.Equal(t, "k INT: 1; 3", rowsText(t, db, "select k from x where r = 9.5"))

		// Another instance replays the index, and reads by it.
		is.NotError(t, db.Close())
		is.Equal(t, "k INT: 1; 3", rowsText(t, w.serve(t, "b"), "select k from x where r = 9.5"))
	})

	t.Run("should have a unique index hold for statements that were prepared before it, and no more for them after its drop", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table y (k int primary key, u int, n int not null) strict, without rowid", "insert into y values (1, 1, 0)")
		prepared := func(src string) *sql.Stmt {
			t.Helper()
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err)
			t.Cleanup(func() { _ = p.Close() })
			return p
		}
		insert, update := prepared("insert into y values (?, ?, 0)"), prepared("update y set u = ? where k = ?")
		nothing := prepared("insert into y values (?, ?, 0) on conflict do nothing")
		target := prepared("insert into y values (?, ?, 0) on conflict (u) do update set n = n + 1")
		run := func(p *sql.Stmt, args ...any) int64 {
			t.Helper()
			res, err := p.ExecContext(t.Context(), args...)
			return affected(t, res, err)
		}
		fails := func(p *sql.Stmt, code int, message string, args ...any) {
			t.Helper()
			_, err := p.ExecContext(t.Context(), args...)
			sqliteError(t, code&0xff, code, message, err)
		}
		is.Equal(t, 1, run(insert, 2, 2))
		is.Equal(t, 1, run(nothing, 3, 3))
		fails(target, 1, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", 4, 4)

		exec(t, db, "create unique index yu on y (u)")
		fails(insert, 2067, "UNIQUE constraint failed: y.u", 4, 1)
		fails(update, 2067, "UNIQUE constraint failed: y.u", 1, 2)
		is.Equal(t, 0, run(nothing, 4, 1))
		is.Equal(t, 1, run(target, 4, 1))
		is.Equal(t, "k INT, u INT, n INT: 1 1 1; 2 2 0; 3 3 0", rowsText(t, db, "select * from y"))

		exec(t, db, "drop index yu")
		fails(target, 1, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", 4, 1)
		is.Equal(t, 1, run(insert, 4, 1))
		is.Equal(t, 1, run(update, 1, 2))
		is.Equal(t, 1, run(nothing, 5, 1))
		is.Equal(t, "k INT, u INT, n INT: 1 1 1; 2 1 0; 3 3 0; 4 1 0; 5 1 0", rowsText(t, db, "select * from y"))
	})

	t.Run("should give SQLite's errors of a create index and of a drop index, and refuse what s4ql does not support", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		exec(t, db, "create index xs on x (s)")

		for src, want := range map[string]string{
			"create index i on nosuch (s)":                              "no such table: main.nosuch",
			"create unique index XS on x (s)":                           "index XS already exists",
			"create index x on x (s)":                                   "there is already a table named x",
			"create index XS on x (r)":                                  "index XS already exists",
			"create index i on x (s, z)":                                "no such column: z",
			"drop index nosuch":                                         "no such index: nosuch",
			"drop index x":                                              "no such index: x",
			"create table xs (k int primary key) strict, without rowid": "there is already an index named xs",
		} {
			_, err := db.ExecContext(t.Context(), src)
			sqliteError(t, 1, 1, want, err)
		}
		for src, want := range map[string]string{
			"create index i on x (s) where s = 'a'":  "partial index",
			"select * from x indexed by xs":          "INDEXED BY",
			"select * from x not indexed":            "NOT INDEXED",
			"explain query plan select * from x":     "EXPLAIN QUERY PLAN",
			"reindex xs":                             "REINDEX",
			"analyze":                                "ANALYZE",
			"create index i on x (s collate nocase)": "COLLATE",
			"create index i on x (lower(s))":         "index on an expression",
		} {
			_, err := db.ExecContext(t.Context(), src)
			is.True(t, strings.HasPrefix(notSupported(t, err), want), fmt.Sprint(src, ": ", err))
		}
		is.Equal(t, "k INT: 1; 3", rowsText(t, db, "select k from x where s = 'a'"))
		got, err := rowsInOrder(t, db, "select k from x where s = 'a' order by k desc")
		is.NotError(t, err)
		is.Equal(t, "int64 3; int64 1", strings.Join(got, "; "))
	})

	t.Run("should create and drop an index in a transaction, undo both with a roll back, and refuse both in a read-only one", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		exec(t, db, "create index kept on x (r)")

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "create index xs on x (s)")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "drop index kept")
		is.NotError(t, err)
		is.Equal(t, "k INT: 1; 3", rowsText(t, tx, "select k from x where s = 'a'"))
		is.NotError(t, tx.Rollback())
		_, err = db.ExecContext(t.Context(), "drop index xs")
		sqliteError(t, 1, 1, "no such index: xs", err)

		ro, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		is.NotError(t, err)
		_, err = ro.ExecContext(t.Context(), "create index xs on x (s)")
		sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		_, err = ro.ExecContext(t.Context(), "drop index kept")
		sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		_, err = ro.ExecContext(t.Context(), "drop index xs")
		sqliteError(t, 1, 1, "no such index: xs", err)
		is.NotError(t, ro.Commit())

		tx, err = db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "drop index kept")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "create index xs on x (s desc, k)")
		is.NotError(t, err)
		is.NotError(t, tx.Commit())
		_, err = db.ExecContext(t.Context(), "drop index kept")
		sqliteError(t, 1, 1, "no such index: kept", err)
		is.Equal(t, "k INT: 1; 3", rowsText(t, db, "select k from x where s >= 'a'"))
	})
}

func TestAddColumn(t *testing.T) {
	const create = "create table x (k int primary key, s text) strict, without rowid"

	t.Run("should run statements that were prepared before a column was added with the column, on their connection and on another, and after a roll back without it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "insert into x values (1, 'a')")
		prepare := func(src string) *sql.Stmt {
			t.Helper()
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, p.Close()) })
			return p
		}
		read := func(p *sql.Stmt, args ...any) string {
			t.Helper()
			rows, err := p.QueryContext(t.Context(), args...)
			is.NotError(t, err)
			return textOf(t, rows)
		}
		all, named, every := prepare("select * from x"), prepare("insert into x (s, k) values (?, ?)"), prepare("insert into x values (?, ?)")
		add, back := prepare("alter table x add column n int not null default 7"), prepare("insert into x (k) values (?) returning *")
		_, err := every.ExecContext(t.Context(), 2, "b")
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT: 1 a; 2 b", read(all))

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.StmtContext(t.Context(), add).ExecContext(t.Context())
		is.NotError(t, err)
		rows, err := tx.StmtContext(t.Context(), all).QueryContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT, n INT: 1 a 7; 2 b 7", textOf(t, rows))
		is.Equal(t, "k INT, s TEXT: 1 a; 2 b", read(all))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT, s TEXT: 1 a; 2 b", read(all))

		_, err = add.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT, n INT: 1 a 7; 2 b 7", read(all))
		_, err = named.ExecContext(t.Context(), "c", 3)
		is.NotError(t, err)
		_, err = every.ExecContext(t.Context(), 4, "d")
		sqliteError(t, 1, 1, "table x has 3 columns but 2 values were supplied", err)
		is.Equal(t, "k INT, s TEXT, n INT: 5 <nil> 7", read(back, 5))
		_, err = add.ExecContext(t.Context())
		sqliteError(t, 1, 1, "duplicate column name: n", err)

		// Another instance replays the column.
		want := "k INT, s TEXT, n INT: 1 a 7; 2 b 7; 3 c 7; 5 <nil> 7"
		is.Equal(t, want, read(all))
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from x"))
	})

	t.Run("should give SQLite's errors, and refuse the other forms of alter table when they are prepared", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "insert into x values (1, 'a')")
		for src, want := range map[string]string{
			"alter table nosuch add n int":                    "no such table: nosuch",
			"alter table x add S int":                         "duplicate column name: S",
			"alter table x add n int primary key":             "Cannot add a PRIMARY KEY column",
			"alter table x add n int not null":                "Cannot add a NOT NULL column with default value NULL",
			"alter table x add n text default current_date":   "Cannot add a column with non-constant default",
			"alter table x add n int not null default (s)":    "default value of column [n] is not constant",
			"alter table x add n int default (1) not null, m": "near \",\": syntax error",
		} {
			_, err := db.ExecContext(t.Context(), src)
			sqliteError(t, 1, 1, want, err)
		}
		for src, want := range map[string]string{
			"alter table x add n int unique": "UNIQUE on an added column; ",
		} {
			_, err := db.PrepareContext(t.Context(), src)
			is.True(t, strings.HasPrefix(notSupported(t, err), want), fmt.Sprint(src, ": ", err))
		}
		is.Equal(t, "k INT, s TEXT: 1 a", rowsText(t, db, "select * from x"))
	})
}

func TestDropColumn(t *testing.T) {
	const create = "create table x (k int primary key, s text, n int default 5) strict, without rowid"

	t.Run("should run statements that were prepared before a column was dropped without the column, on their connection and on another, and after a roll back with it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "create index i on x (n)", "insert into x values (1, 'a', 1), (2, 'b', 2)")
		prepare := func(src string) *sql.Stmt {
			t.Helper()
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, p.Close()) })
			return p
		}
		read := func(p *sql.Stmt, args ...any) string {
			t.Helper()
			rows, err := p.QueryContext(t.Context(), args...)
			is.NotError(t, err)
			return textOf(t, rows)
		}
		all, named, every := prepare("select * from x"), prepare("select n, s from x where n > ? order by n"), prepare("insert into x values (?, ?)")
		drop, set, back := prepare("alter table x drop column s"), prepare("update x set s = ? where k = ?"), prepare("insert into x (n, k) values (?, ?) returning *")
		_, err := every.ExecContext(t.Context(), 3, 4)
		sqliteError(t, 1, 1, "table x has 3 columns but 2 values were supplied", err)
		is.Equal(t, "n INT, s TEXT: 1 a; 2 b", read(named, 0))

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.StmtContext(t.Context(), drop).ExecContext(t.Context())
		is.NotError(t, err)
		rows, err := tx.StmtContext(t.Context(), all).QueryContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, n INT: 1 1; 2 2", textOf(t, rows))
		is.Equal(t, "k INT, s TEXT, n INT: 1 a 1; 2 b 2", read(all))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT, s TEXT, n INT: 1 a 1; 2 b 2", read(all))

		_, err = drop.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, n INT: 1 1; 2 2", read(all))
		_, err = every.ExecContext(t.Context(), 3, 4)
		is.NotError(t, err)
		_, err = named.QueryContext(t.Context(), 0)
		sqliteError(t, 1, 1, "no such column: s", err)
		_, err = set.ExecContext(t.Context(), "c", 1)
		sqliteError(t, 1, 1, "no such column: s", err)
		_, err = drop.ExecContext(t.Context())
		sqliteError(t, 1, 1, `no such column: "s"`, err)
		is.Equal(t, "k INT, n INT: 5 <nil>", read(back, nil, 5))

		// A column of the name that is added again is another one, for the statements that were prepared too.
		exec(t, db, "alter table x add s int default 9")
		is.Equal(t, "n INT, s INT: 1 9; 2 9; 4 9", read(named, 0))
		_, err = set.ExecContext(t.Context(), 7, 1)
		is.NotError(t, err)

		// Another instance replays the drop.
		want := "k INT, n INT, s INT: 1 1 7; 2 2 9; 3 4 9; 5 <nil> 9"
		is.Equal(t, want, read(all))
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from x"))
	})

	t.Run("should give SQLite's errors, and refuse a column that something holds when the statement runs", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "create index i on x (n)", "insert into x values (1, 'a', 1)")
		for src, want := range map[string]string{
			"alter table nosuch drop n":           "no such table: nosuch",
			"alter table x drop nosuch":           `no such column: "nosuch"`,
			"alter table x drop K":                `cannot drop PRIMARY KEY column: "K"`,
			"alter table x drop column n cascade": "near \"cascade\": syntax error",
		} {
			_, err := db.ExecContext(t.Context(), src)
			sqliteError(t, 1, 1, want, err)
		}
		_, err := db.ExecContext(t.Context(), "alter table x drop n")
		is.Equal(t, "ALTER TABLE DROP COLUMN of the column n, which an index holds; first write DROP INDEX i", strings.TrimSuffix(notSupported(t, err), " (at offset 19)"))
		is.Equal(t, "k INT, s TEXT, n INT: 1 a 1", rowsText(t, db, "select * from x"))
	})
}

func TestRename(t *testing.T) {
	t.Run("should run statements that were prepared before a rename by the names that the tables have when they run", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table x (k int primary key, s text) strict, without rowid", "insert into x values (1, 'a')")
		prepare := func(src string) *sql.Stmt {
			t.Helper()
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, p.Close()) })
			return p
		}
		read := func(p *sql.Stmt) string {
			t.Helper()
			rows, err := p.QueryContext(t.Context())
			is.NotError(t, err)
			return textOf(t, rows)
		}
		fails := func(message string, p *sql.Stmt, args ...any) {
			t.Helper()
			_, err := p.ExecContext(t.Context(), args...)
			sqliteError(t, 1, 1, message, err)
		}
		all, named, insert := prepare("select * from x"), prepare("select s from x"), prepare("insert into x (k, s) values (?, ?)")
		// Neither the table nor the column is there yet.
		later, column := prepare("select * from y"), prepare("alter table x rename s to n")
		table, back := prepare("alter table x rename to y"), prepare("alter table y rename to x")

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.StmtContext(t.Context(), column).ExecContext(t.Context())
		is.NotError(t, err)
		_, err = tx.StmtContext(t.Context(), table).ExecContext(t.Context())
		is.NotError(t, err)
		rows, err := tx.StmtContext(t.Context(), later).QueryContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, n TEXT: 1 a", textOf(t, rows))
		is.Equal(t, "k INT, s TEXT: 1 a", read(all))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "s TEXT: a", read(named))

		_, err = column.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, n TEXT: 1 a", read(all))
		fails("table x has no column named s", insert, 2, "b")
		fails(`no such column: "s"`, column)

		_, err = table.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT, n TEXT: 1 a", read(later))
		fails("no such table: x", insert, 2, "b")
		fails("no such table: x", table)

		// The old name is of another table now, which the statements then mean.
		exec(t, db, "create table x (k int primary key, s text) strict, without rowid")
		_, err = insert.ExecContext(t.Context(), 2, "b")
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT: 2 b", read(all))
		fails("there is already another table or index with this name: x", back)

		// Another instance replays the renames.
		is.NotError(t, db.Close())
		db = w.serve(t, "b")
		is.Equal(t, "k INT, n TEXT: 1 a", rowsText(t, db, "select * from y"))
		is.Equal(t, "k INT, s TEXT: 2 b", rowsText(t, db, "select * from x"))
	})
}

func TestExists(t *testing.T) {
	const create = "create table x (k int primary key, s text) strict, without rowid"

	t.Run("should run the statements of IF NOT EXISTS and IF EXISTS, directly and prepared, leave the count of changes as the plain statements do, and write nothing for one that does nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "create index xs on x (s)")
		res, err := db.ExecContext(t.Context(), "insert into x values (1, 'a')")
		is.Equal(t, int64(1), affected(t, res, err))
		before := len(commits(t, w))

		// SQLite's count of changes stays as the insert left it, whether a statement does something or
		// nothing, as it does for the plain statements.
		for _, src := range []string{
			"create table if not exists x (k int primary key) strict, without rowid", "create table if not exists X (z text primary key, z int) strict, without rowid",
			"drop table if exists nosuch", "drop table if exists xs", "create index if not exists xs on x (k)",
			"create index if not exists XS on x (nosuch)", "drop index if exists nosuch", "drop index if exists x",
		} {
			res, err := db.ExecContext(t.Context(), src)
			is.Equal(t, int64(1), affected(t, res, err), src)
		}
		is.Equal(t, before, len(commits(t, w)), "the commit objects after the statements that do nothing")

		p, err := db.PrepareContext(t.Context(), "create table if not exists y (k int primary key) strict, without rowid")
		is.NotError(t, err)
		for range 2 {
			res, err := p.ExecContext(t.Context())
			is.Equal(t, int64(1), affected(t, res, err))
		}
		is.NotError(t, p.Close())
		is.Equal(t, before+1, len(commits(t, w)), "one commit object of the create table that created")
		exec(t, db, "create index if not exists yk on y (k)", "drop index if exists xs", "drop table if exists x")
		is.Equal(t, before+4, len(commits(t, w)))

		_, err = db.ExecContext(t.Context(), "create table if not exists yk (k int primary key) strict, without rowid")
		sqliteError(t, 1, 1, "there is already an index named yk", err)
		_, err = db.ExecContext(t.Context(), "create index if not exists i on x (s)")
		sqliteError(t, 1, 1, "no such table: main.x", err)
		_, err = db.ExecContext(t.Context(), "create index if not exists y on y (k)")
		sqliteError(t, 1, 1, "there is already a table named y", err)
		_, err = db.ExecContext(t.Context(), "create index if not exists i on y (nosuch)")
		sqliteError(t, 1, 1, "no such column: nosuch", err)

		// Another instance replays the log.
		is.NotError(t, db.Close())
		b := w.serve(t, "b")
		is.Equal(t, "k INT: ", rowsText(t, b, "select k from y where k = 1"))
		_, err = b.ExecContext(t.Context(), "drop index yk")
		is.NotError(t, err)
		_, err = b.ExecContext(t.Context(), "select * from x")
		sqliteError(t, 1, 1, "no such table: x", err)
	})

	t.Run("should run them in a transaction, undo them with a roll back, and run those that do nothing in a read-only one", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "insert into x values (1, 'a')")
		before := len(commits(t, w))

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		for _, src := range []string{"drop table if exists x", "drop table if exists x", "create table if not exists x (k text primary key) strict, without rowid", "create table if not exists x (k int primary key) strict, without rowid"} {
			_, err = tx.ExecContext(t.Context(), src)
			is.NotError(t, err, src)
		}
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT, s TEXT: 1 a", rowsText(t, db, "select * from x"))

		tx, err = db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		for _, src := range []string{"create table if not exists x (k text primary key) strict, without rowid", "drop index if exists nosuch"} {
			_, err = tx.ExecContext(t.Context(), src)
			is.NotError(t, err, src)
		}
		is.NotError(t, tx.Commit())
		is.Equal(t, before, len(commits(t, w)), "a transaction of statements that do nothing writes no commit object")

		ro, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		is.NotError(t, err)
		_, err = ro.ExecContext(t.Context(), "create table if not exists x (k int primary key) strict, without rowid")
		is.NotError(t, err)
		_, err = ro.ExecContext(t.Context(), "drop table if exists nosuch")
		is.NotError(t, err)
		_, err = ro.ExecContext(t.Context(), "drop table if exists x")
		sqliteError(t, 8, 8, "attempt to write a readonly database", err)
		is.NotError(t, ro.Commit())
		is.Equal(t, "k INT, s TEXT: 1 a", rowsText(t, db, "select * from x"))
	})
}

// nullValuer is a [driver.Valuer] that gives nil. database/sql takes a nil pointer to it for nil
// too, without a call.
type nullValuer struct{}

func (nullValuer) Value() (driver.Value, error) {
	return nil, nil
}

// rowCount of the query src on db.
func rowCount(t *testing.T, db querier, src string) int64 {
	t.Helper()
	return int64(len(rowsOf(t, db, src)))
}

func TestDefaults(t *testing.T) {
	const create = "create table d (k int primary key, n integer not null default 0, r real default -0.0, s text default 'it''s', b blob default x'0a', u text default null) strict, without rowid"

	t.Run("should create a table with defaults and store them for the columns that an insert leaves out, directly, prepared, and in a transaction, with the count of rows and no last insert ID", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		res, err := db.ExecContext(t.Context(), create)
		affected(t, res, err)
		res, err = db.ExecContext(t.Context(), "insert into d (k) values (?)", 1)
		is.Equal(t, int64(1), affected(t, res, err))
		p, err := db.PrepareContext(t.Context(), "insert into d (s, k) values (?, ?)")
		is.NotError(t, err)
		res, err = p.ExecContext(t.Context(), nil, 2)
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = p.ExecContext(t.Context(), "x", 3)
		is.Equal(t, int64(1), affected(t, res, err))
		_, err = p.ExecContext(t.Context(), "y", 3)
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: d.k", err)
		is.NotError(t, p.Close())
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		res, err = tx.ExecContext(t.Context(), "insert into d (k, n, u) values (4, 5, 'u')")
		is.Equal(t, int64(1), affected(t, res, err))
		_, err = tx.ExecContext(t.Context(), "insert into d (k, n) values (5, null)")
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: d.n", err)
		is.NotError(t, tx.Commit())
		const want = "k INT, n INTEGER, r REAL, s TEXT, b BLOB, u TEXT: 1 0 -0 it's [10] <nil>; 2 0 -0 <nil> [10] <nil>; 3 0 -0 x [10] <nil>; 4 5 -0 it's [10] u"
		is.Equal(t, want, rowsText(t, db, "select * from d"))
		is.Equal(t, "insert into d (k) values (?)", annotations(t, w)[1])

		// Another instance replays the table with its defaults, and fills them in.
		is.NotError(t, db.Close())
		db = w.serve(t, "b")
		is.Equal(t, want, rowsText(t, db, "select * from d"))
		exec(t, db, "insert into d (k) values (6)")
		is.Equal(t, "k INT, n INTEGER, r REAL, s TEXT, b BLOB, u TEXT: 6 0 -0 it's [10] <nil>", rowsText(t, db, "select * from d where k = 6"))
	})

	t.Run("should refuse at once what s4ql does not support of a DEFAULT", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		for src, want := range map[string]string{
			"create table d (k int primary key, v real default 1) strict, without rowid":                              "DEFAULT of another type than its column (at offset 50)",
			"create table d (k int primary key, v real default (1 + 1)) strict, without rowid":                        "DEFAULT of another type than its column (at offset 50)",
			"create table d (k int primary key, v int default (quote(1))) strict, without rowid":                      "function that s4ql does not have; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 50)",
			"create table d (k int primary key, v text default (strftime('%Y', 'now', 'utc'))) strict, without rowid": "modifier of a date and time function; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 73)",
			"create table d (k int primary key, v int default (random())) strict, without rowid":                      "random other than randomblob (at offset 50)",
			"create table d (k int primary key, v int default (1 = 1)) strict, without rowid":                         "comparison in a DEFAULT (at offset 50)",
			"create table d (k int primary key, v int default current_time) strict, without rowid":                    "DEFAULT of another type than its column (at offset 49)",
			"create table d (k int primary key, v text default (date('now', '+1 day'))) strict, without rowid":        "modifier of a date and time function; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT (at offset 63)",
			"insert into d default values": "DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out (at offset 14)",
		} {
			_, err := db.PrepareContext(t.Context(), src)
			is.Equal(t, want, notSupported(t, err), src)
		}
	})

	// expressions is a table whose defaults are expressions, of each type that an expression gives,
	// with the form of goqite's id on its key.
	const expressions = "create table e (id text primary key default ('m_' || lower(hex(x'00FF'))), n integer not null default (2 * 3 + 1), " +
		"r real default (1 / 2.0), s text default (lower('A') || 'b'), v int default (1), u text) strict, without rowid"

	t.Run("should create a table whose defaults are expressions and compute them for the columns that an insert leaves out, directly, prepared, in a transaction, in RETURNING, and for the row that an upsert proposes", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		res, err := db.ExecContext(t.Context(), expressions)
		affected(t, res, err)
		res, err = db.ExecContext(t.Context(), "insert into e (u) values (?)", "first")
		is.Equal(t, int64(1), affected(t, res, err))
		_, err = db.ExecContext(t.Context(), "insert into e (u) values (?)", "second")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: e.id", err)
		p, err := db.PrepareContext(t.Context(), "insert into e (id, s, n) values (?, ?, ?) returning id, n, r, s, v")
		is.NotError(t, err)
		var id string
		var n int64
		var r float64
		var s, v any
		is.NotError(t, p.QueryRowContext(t.Context(), "a", nil, 5).Scan(&id, &n, &r, &s, &v))
		is.Equal(t, "a 5 0.5 <nil> 1\n", fmt.Sprintln(id, n, r, s, v))
		_, err = p.ExecContext(t.Context(), "b", "x", nil)
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: e.n", err)
		is.NotError(t, p.Close())
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.Equal(t, "id TEXT, n INTEGER, s TEXT: c 7 ab", rowsText(t, tx, "insert into e (id) values ('c') returning id, n, s"))
		// The row that the upsert proposes has its defaults: excluded reads them.
		res, err = tx.ExecContext(t.Context(), "insert into e (u) values ('again') on conflict (id) do update set u = excluded.u || excluded.s, n = n + excluded.n")
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = tx.ExecContext(t.Context(), "insert into e (u) values ('never') on conflict (id) do nothing")
		is.Equal(t, int64(0), affected(t, res, err))
		is.NotError(t, tx.Commit())
		const want = "id TEXT, n INTEGER, r REAL, s TEXT, v INT, u TEXT: a 5 0.5 <nil> 1 <nil>; c 7 0.5 ab 1 <nil>; m_00ff 14 0.5 ab 1 againab"
		is.Equal(t, want, rowsText(t, db, "select * from e"))

		// Another instance has the table from the log, with the trees of its defaults and no text of
		// them, and computes the same values.
		is.NotError(t, db.Close())
		db = w.serve(t, "b")
		is.Equal(t, want, rowsText(t, db, "select * from e"))
		is.Equal(t, "id TEXT, n INTEGER, r REAL, s TEXT, v INT, u TEXT: d 7 0.5 ab 1 <nil>", rowsText(t, db, "insert into e (id) values ('d') returning *"))
		_, err = db.ExecContext(t.Context(), "insert into e (u) values ('third')")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: e.id", err)
	})

	t.Run("should give SQLite's error for a default that is not constant when the statement runs, after a table of the name, and nothing with if not exists where the table exists", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table d (k int primary key) strict, without rowid")
		for src, args := range map[string][]any{
			"create table e (k int primary key, v int default (k)) strict, without rowid":                       nil,
			"create table e (k int primary key, v int default (?)) strict, without rowid":                       {1},
			"create table e (k int primary key, v int default (v + ?)) strict, without rowid":                   {1},
			"create table if not exists e (k int primary key, v text default (lower(k))) strict, without rowid": nil,
		} {
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			_, err = p.ExecContext(t.Context(), args...)
			sqliteError(t, 1, 1, "default value of column [v] is not constant", err)
			is.NotError(t, p.Close())
		}
		_, err := db.ExecContext(t.Context(), "create table d (k int primary key, v int default (k)) strict, without rowid")
		sqliteError(t, 1, 1, "table d already exists", err)
		exec(t, db, "create table if not exists d (k int primary key, v int default (k)) strict, without rowid")
		res, err := db.ExecContext(t.Context(), "create table if not exists d (k int primary key, v int default (?)) strict, without rowid", 1)
		affected(t, res, err)
		is.Equal(t, "k INT: ", rowsText(t, db, "select * from d"))
	})

	t.Run("should give an evaluation error that names the column for a default that s4ql cannot compute, with its kind, change nothing, and leave a transaction usable", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table e (k int primary key, o int default (9223372036854775807 + 1), d int default (1 / (1 - 1)), f real default (1e308 * 10.0)) strict, without rowid")
		for _, c := range []struct {
			src  string
			kind error
			msg  string
		}{
			{"insert into e (k) values (1)", s4ql.ErrOverflow, "s4ql: integer overflow in + in the DEFAULT of the column e.o"},
			{"insert into e (k, o) values (1, 1) returning d", s4ql.ErrDivisionByZero, "s4ql: division by zero in / in the DEFAULT of the column e.d"},
			{"insert into e (k, o, d) values (1, 1, 1) on conflict (k) do update set o = excluded.o", s4ql.ErrNotFinite, "s4ql: real result that is not finite in * in the DEFAULT of the column e.f"},
		} {
			check := func(err error) {
				t.Helper()
				is.Error(t, s4ql.ErrEvaluation, failed(t, err), c.src)
				is.Error(t, c.kind, err, c.src)
				is.Equal(t, c.msg, err.Error(), c.src)
				_, isSQLite := errors.AsType[*s4ql.Error](err)
				is.True(t, !isSQLite, c.src)
				for _, other := range []error{s4ql.ErrNotSupported, s4ql.ErrOverflow, s4ql.ErrDivisionByZero, s4ql.ErrNotFinite, s4ql.ErrSubqueryRows} {
					is.True(t, other == c.kind || !errors.Is(err, other), c.src)
				}
			}
			_, err := db.ExecContext(t.Context(), c.src)
			check(err)
			tx, err := db.BeginTx(t.Context(), nil)
			is.NotError(t, err)
			_, err = tx.ExecContext(t.Context(), c.src)
			check(err)
			// The transaction goes on after the error.
			res, err := tx.ExecContext(t.Context(), "insert into e values (9, 1, 1, 1.5)")
			is.Equal(t, int64(1), affected(t, res, err))
			is.NotError(t, tx.Rollback())
		}
		is.Equal(t, "k INT, o INT, d INT, f REAL: ", rowsText(t, db, "select * from e"))
		exec(t, db, "insert into e values (1, 2, 3, 4.5)", "insert into e (k, o, d, f) values (2, null, null, null)")
		is.Equal(t, "k INT, o INT, d INT, f REAL: 1 2 3 4.5; 2 <nil> <nil> <nil>", rowsText(t, db, "select * from e"))
	})
}

func TestValueFirst(t *testing.T) {
	// The table of goqite's queue, as far as slices 1 to 12 take it.
	const create = "create table goqite (id text primary key, queue text not null, body blob not null, timeout text not null, " +
		"received integer not null default 0, priority integer not null default 0) strict, without rowid"
	fill := func(t *testing.T, db *sql.DB) {
		t.Helper()
		exec(t, db, create, "create index goqite_queue_timeout on goqite (queue, timeout)",
			"insert into goqite (id, queue, body, timeout) values ('m1', 'q', x'01', '2026-11-21T10:00:00.000Z')",
			"insert into goqite (id, queue, body, timeout, received) values ('m2', 'q', x'02', '2026-11-21T12:00:00.000Z', 3)",
			"insert into goqite (id, queue, body, timeout) values ('m3', 'q', x'03', '2026-11-21T14:00:00.000Z')",
			"insert into goqite (id, queue, body, timeout) values ('m4', 'r', x'04', '2026-11-21T10:00:00.000Z')")
	}
	// goqite's receive, without its ORDER BY and its LIMIT, which slice 13 brings, as goqite writes it,
	// and with its column first.
	const receive = "select id from goqite where queue = ? and ? >= timeout and received < ?"
	const columnFirst = "select id from goqite where queue = ? and timeout <= ? and received < ?"

	t.Run("should give the rows of a comparison with its value on the left, directly, prepared, several times with other arguments, and in a transaction, as with its column first", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		for args, want := range map[[3]any]string{
			{"q", "2026-11-21T13:00:00.000Z", 3}: "id TEXT: m1",
			{"q", "2026-11-21T13:00:00.000Z", 4}: "id TEXT: m1; m2",
			{"q", "2026-11-21T09:00:00.000Z", 4}: "id TEXT: ",
			{"r", "2026-11-21T10:00:00.000Z", 1}: "id TEXT: m4",
		} {
			is.Equal(t, want, rowsText(t, db, receive, args[:]...), fmt.Sprint(args))
			is.Equal(t, want, rowsText(t, db, columnFirst, args[:]...), fmt.Sprint(args))
		}
		is.Equal(t, "id TEXT: m3; m4", rowsText(t, db, "select id from goqite where 'm2' < id and 'm4' >= id"))
		is.Equal(t, "id TEXT: ", rowsText(t, db, "select id from goqite where null = queue"))
		is.Equal(t, "id TEXT: ", rowsText(t, db, "select id from goqite where ? <> queue", nil))

		p, err := db.PrepareContext(t.Context(), receive)
		is.NotError(t, err)
		for received, want := range map[int]string{0: "", 1: "m1 m3", 4: "m1 m2 m3"} {
			rows, err := p.QueryContext(t.Context(), "q", "2026-11-21T15:00:00.000Z", received)
			is.NotError(t, err)
			var ids []string
			for rows.Next() {
				var id string
				is.NotError(t, rows.Scan(&id))
				ids = append(ids, id)
			}
			is.NotError(t, rows.Err())
			slices.Sort(ids)
			is.Equal(t, want, strings.Join(ids, " "), fmt.Sprint(received))
		}
		is.NotError(t, p.Close())

		var id string
		is.NotError(t, db.QueryRowContext(t.Context(), "select id from goqite where ? = id", "m3").Scan(&id))
		is.Equal(t, "m3", id)

		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "insert into goqite (id, queue, body, timeout) values ('m5', 'q', x'05', '2026-11-21T11:00:00.000Z')")
		is.NotError(t, err)
		is.Equal(t, "id TEXT: m1; m5", rowsText(t, tx, receive, "q", "2026-11-21T13:00:00.000Z", 3))
		is.NotError(t, tx.Commit())
	})

	t.Run("should change and delete the rows of a comparison with its value on the left, with arguments numbered in the order of the text, and the count of rows, directly, prepared, and after a replay", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		// goqite's extend and delete are shaped so, with the value of a condition on the left.
		res, err := db.ExecContext(t.Context(), "update goqite set timeout = ?, received = ? where ? = queue and id = ?", "2026-11-21T20:00:00.000Z", 1, "q", "m1")
		is.Equal(t, int64(1), affected(t, res, err))
		p, err := db.PrepareContext(t.Context(), "update goqite set priority = ? where ? > timeout and queue = ?")
		is.NotError(t, err)
		res, err = p.ExecContext(t.Context(), 7, "2026-11-21T13:00:00.000Z", "q")
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = p.ExecContext(t.Context(), 8, "2026-11-21T23:00:00.000Z", "q")
		is.Equal(t, int64(3), affected(t, res, err))
		is.NotError(t, p.Close())
		res, err = db.ExecContext(t.Context(), "delete from goqite where ? <= timeout and 'q' = queue", "2026-11-21T14:00:00.000Z")
		is.Equal(t, int64(2), affected(t, res, err))
		const want = "id TEXT, priority INTEGER, received INTEGER: m2 8 3; m4 0 0"
		is.Equal(t, want, rowsText(t, db, "select id, priority, received from goqite"))
		is.Equal(t, `delete from goqite where ? <= timeout and 'q' = queue`, annotations(t, w)[len(annotations(t, w))-1])

		is.NotError(t, db.Close())
		db = w.serve(t, "b")
		is.Equal(t, want, rowsText(t, db, "select id, priority, received from goqite"))
		is.Equal(t, "id TEXT: m4", rowsText(t, db, "select id from goqite where 0 = received"))
	})

	t.Run("should give SQLite's errors of the names, and refuse a value of another type and an argument that no column holds, on the left too", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		fill(t, db)
		for src, message := range map[string]string{
			"select * from goqite where 1 = nope":                   "no such column: nope",
			`select * from goqite where 'q' = "nope"`:               `no such column: "nope" - should this be a string literal in single-quotes?`,
			"select * from goqite where nope is null and 1 < nope2": "no such column: nope",
			"update goqite set received = 1 where 'x' > nope":       "no such column: nope",
			"delete from goqite where 'q' = queue and x'00' = nope": "no such column: nope",
		} {
			_, err := db.ExecContext(t.Context(), src)
			sqliteError(t, 1, 1, message, err)
		}
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "select * from goqite where 1 = queue", want: "an integer literal compared with the column goqite.queue of type TEXT"},
			{src: "select * from goqite where queue = ? and ? >= timeout", args: []any{"q", 5}, want: "argument 2, which is an integer, compared with the column goqite.timeout of type TEXT"},
			{src: "delete from goqite where ? < received", args: []any{true}, want: "argument 1 of type bool"},
			{src: "update goqite set received = 1 where 1.5 < received", want: "a real literal compared with the column goqite.received of type INTEGER"},
		} {
			_, err := db.ExecContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			p, err := db.PrepareContext(t.Context(), c.src)
			is.NotError(t, err, c.src)
			_, err = p.ExecContext(t.Context(), c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			is.NotError(t, p.Close())
		}
		_, err := db.QueryContext(t.Context(), receive, "q", "2026-11-21T13:00:00.000Z")
		is.Equal(t, "s4ql: wrong number of arguments: 2 for a statement with 3 parameters", fmt.Sprint(err))
	})
}

// ordered is a select with ORDER BY or LIMIT, in its parts, so that a test can ask SQLite for the
// rows of the same select without its LIMIT, and their ranks under the ORDER BY, and compare the
// rows of s4ql with them as [ordered.differs] says.
type ordered struct {
	// columns of the select list, table, and the conditions of WHERE, or empty for none.
	columns, table, where string
	// by holds the terms of ORDER BY, or is empty for none.
	by string
	// limit is the number of LIMIT as the text writes it, "?" for a parameter, or empty for none.
	limit string
	// args of the parameters of where, and then of limit, each as SQLite binds it.
	args []any
}

// src is the text of the select.
func (q ordered) src() string {
	src := "select " + q.columns + " from " + q.table
	if q.where != "" {
		src += " where " + q.where
	}
	if q.by != "" {
		src += " order by " + q.by
	}
	if q.limit != "" {
		src += " limit " + q.limit
	}
	return src
}

// first is the select with a LIMIT of 1 in place of its own, which gives the row that a QueryRow of
// the select gives, if its own LIMIT is not 0.
func (q ordered) first() ordered {
	if q.limit == "?" {
		q.args = q.args[:len(q.args)-1]
	}
	q.limit = "1"
	return q
}

// differs says how the rows got, which s4ql gave for the select in the order in which they came, as
// [rowText] gives them, differ from what SQLite, o, gives for it, or "" if they do not:
//
//   - The number of rows is SQLite's.
//   - With ORDER BY, the rows are in SQLite's order. SQLite gives the rows of the select without its
//     LIMIT, and separately the dense rank of each under the ORDER BY, in the same order, so that two
//     rows have one rank exactly if they tie. The row of s4ql at each place must be a row of the rank
//     that SQLite has at that place: where no rows tie, that is the same row at the same place, and
//     the rows of a rank are compared as a multiset, of which a LIMIT that cuts a rank leaves any
//     part. The ranks at each place do not depend on the order in which SQLite gives tied rows, so
//     the two queries need not give those in one order.
//   - Without ORDER BY, the rows are rows of the select without its LIMIT, each no more often than
//     that select gives it: with a LIMIT, any of them are right, and without one, they are all of
//     them.
func (q ordered) differs(t *testing.T, o *oracle, got []string) string {
	t.Helper()
	want, err := o.rows(t, q.src(), q.args...)
	is.True(t, err == nil, fmt.Sprint(q.src(), ": SQLite gives ", err))
	if len(got) != len(want) {
		return fmt.Sprintf("%v: s4ql gives %v rows, %q, and SQLite %v, %q", q.src(), len(got), got, len(want), want)
	}
	args := q.args
	if q.limit == "?" {
		args = args[:len(args)-1]
	}
	unlimited := q
	unlimited.limit, unlimited.args = "", args
	rows, err := o.rows(t, unlimited.src(), args...)
	is.True(t, err == nil, fmt.Sprint(unlimited.src(), ": SQLite gives ", err))
	ranks := make([]string, len(rows))
	if q.by != "" {
		ranked := unlimited
		ranked.columns = "dense_rank() over (order by " + q.by + ")"
		ranks, err = o.rows(t, ranked.src(), args...)
		is.True(t, err == nil, fmt.Sprint(ranked.src(), ": SQLite gives ", err))
		is.Equal(t, len(rows), len(ranks))
	}
	if len(got) > len(rows) {
		return fmt.Sprintf("%v: s4ql gives %v rows, and the select without its LIMIT has %v in SQLite", q.src(), len(got), len(rows))
	}
	for start := 0; start < len(got); {
		end := start
		left := map[string]int{}
		for end < len(rows) && ranks[end] == ranks[start] {
			left[rows[end]]++
			end++
		}
		for n := start; n < min(end, len(got)); n++ {
			if left[got[n]]--; left[got[n]] < 0 {
				return fmt.Sprintf("%v: s4ql gives the row %v at the place %v, where SQLite has the rows %q; s4ql's rows are %q", q.src(), got[n], n, rows[start:end], got)
			}
		}
		start = end
	}
	return ""
}

// rowQuerier is where a query of one row runs: a [sql.DB], a [sql.Conn], or a [sql.Tx].
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// inOrder requires that the select q gives on db, through Query and through QueryRow, the rows that
// SQLite, o, gives for it, as [ordered.differs] says, and gives the rows of the Query.
func inOrder(t *testing.T, db interface {
	querier
	rowQuerier
}, o *oracle, q ordered) []string {
	t.Helper()
	got, err := rowsInOrder(t, db, q.src(), q.args...)
	is.NotError(t, err, q.src())
	is.Equal(t, "", q.differs(t, o, got))

	width := strings.Count(q.columns, ",") + 1
	if q.columns == "*" {
		width = len(strings.Split(o.columnsOf(t, q.table), ","))
	}
	values := make([]any, width)
	dest := make([]any, width)
	for i := range values {
		dest[i] = &values[i]
	}
	err = db.QueryRowContext(t.Context(), q.src(), q.args...).Scan(dest...)
	if len(got) == 0 {
		is.Error(t, sql.ErrNoRows, err, q.src())
		return got
	}
	is.NotError(t, err, q.src())
	is.Equal(t, "", q.first().differs(t, o, []string{rowText(values)}))
	return got
}

// columnsOf the table in SQLite: their names, joined by commas.
func (o *oracle) columnsOf(t *testing.T, table string) string {
	t.Helper()
	rows, err := o.rows(t, "select group_concat(name) from pragma_table_info(?)", table)
	is.True(t, err == nil && len(rows) == 1, fmt.Sprint(table, ": ", err))
	names, ok := strings.CutPrefix(rows[0], `string "`)
	is.True(t, ok, rows[0])
	return strings.TrimSuffix(names, `"`)
}

// orderTable is the table of the tests of ORDER BY and LIMIT, with a column of each type, rows that
// tie in each column but the key, NULL in the columns that take it, 0.0 and -0.0, the largest and
// the smallest integer, the empty text and the empty blob, and text that sorts by its bytes.
var orderTable = []string{
	"create table o (k int primary key, i integer, r real, s text, b blob, n int not null) strict, without rowid",
	"insert into o values (1, 3, 1.5, 'm', x'01', 1)",
	"insert into o values (2, null, 2.5, null, x'02', 2)",
	"insert into o values (3, 0, null, 'a', null, 0)",
	"insert into o values (4, 3, 0.5, 'z', x'', 1)",
	"insert into o values (5, -7, 2.5, 'm', x'ff', 2)",
	"insert into o values (6, null, -0.0, null, x'00', 0)",
	"insert into o values (7, 0, 1.5, 'b', null, 1)",
	"insert into o values (8, 9223372036854775807, 0.0, 'a', x'0100', 2)",
	"insert into o values (9, -9223372036854775808, null, 'z', x'01', 0)",
	"insert into o values (10, 3, 3.5, '', x'7f', 1)",
	"insert into o values (11, 0, -1.5, 'b', x'80', 2)",
	"insert into o values (12, null, 2.5, 'M', x'02', 0)",
}

func TestOrderBy(t *testing.T) {
	// The terms of ORDER BY: each column ascending and descending, two and three columns, and a
	// column that ties in most rows, alone, which leaves its ties in any order.
	bys := []string{"k", "k desc", "i", "i desc", "r", "r asc", "r desc", "s", "s desc", "b", "b desc", "n", "n desc",
		"n, s desc", "n desc, r", "i, r desc, k", "s, b desc", "b desc, i desc, k"}
	// The limits, as the text writes them: none, 0, 1, a few, more than all rows, and a parameter.
	limits := []string{"", "0", "1", "3", "100", "?"}
	// The shapes of the select that the terms and limits go with.
	shapes := []ordered{
		{columns: "k"},
		{columns: "*"},
		{columns: "s, k", where: "n = ?", args: []any{int64(1)}},
		{columns: "b, r", where: "s is not null"},
		{columns: "n", where: "r > 0.0"},
	}

	t.Run("should give the rows of each type, with NULL, in the order of ORDER BY, ascending and descending, by several columns, with ties, and as many as LIMIT says, through Query and QueryRow, as SQLite gives them", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, orderTable...)
		o := newOracle(t, orderTable...)

		for _, shape := range shapes {
			for _, by := range append([]string{""}, bys...) {
				for _, limit := range limits {
					q := shape
					q.table, q.by, q.limit = "o", by, limit
					// A LIMIT needs an ORDER BY that holds the key, which a select with one gets last.
					if limit != "" && !slices.Contains(strings.Fields(strings.ReplaceAll(by, ",", " ")), "k") {
						q.by = strings.TrimPrefix(by+", k", ", ")
					}
					q.args = slices.Clone(shape.args)
					if limit == "?" {
						q.args = append(q.args, int64(2))
					}
					inOrder(t, db, o, q)
				}
			}
		}

		// The rows of an order without ties, pinned, also of a column of each type and with NULL.
		for src, want := range map[string]string{
			"select k from o order by i desc, k limit 4":            "int64 8; int64 1; int64 4; int64 10",
			"select k from o order by r, k limit 4":                 "int64 3; int64 9; int64 11; int64 6",
			"select s from o where n = 0 order by s desc":           `string "z"; string "a"; string "M"; <nil> <nil>`,
			"select b from o where k < 5 order by b, k limit 3":     "<nil> <nil>; []uint8 []byte{}; []uint8 []byte{0x1}",
			"select k from o order by n desc, s desc, b, k limit 2": "int64 5; int64 11",
			"select k from o order by k desc limit 0":               "",
		} {
			got, err := rowsInOrder(t, db, src)
			is.NotError(t, err, src)
			is.Equal(t, want, strings.Join(got, "; "), src)
		}
	})

	t.Run("should take a LIMIT argument of an integer from 0 of each Go type that database/sql converts to one, and refuse every other, the driver's types before the names and the engine's after them", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, orderTable...)
		o := newOracle(t, orderTable...)
		type count uint16
		// numbered is the message want with the number of the argument of LIMIT, n, for its %v.
		numbered := func(want string, n int) string {
			return strings.ReplaceAll(want, "%v", fmt.Sprint(n))
		}
		for _, c := range []struct {
			arg any
			n   int64
		}{
			{arg: int64(2), n: 2}, {arg: int64(0), n: 0}, {arg: int(1), n: 1}, {arg: int8(3), n: 3}, {arg: int16(4), n: 4},
			{arg: int32(5), n: 5}, {arg: uint(6), n: 6}, {arg: uint8(7), n: 7}, {arg: uint16(8), n: 8}, {arg: uint32(9), n: 9},
			{arg: uint64(100), n: 100}, {arg: int64(math.MaxInt64), n: math.MaxInt64}, {arg: uint64(math.MaxInt64), n: math.MaxInt64},
			{arg: count(2), n: 2}, {arg: new(int64(3)), n: 3}, {arg: valuer(1), n: 1},
			{arg: sql.NullInt64{Int64: 4, Valid: true}, n: 4}, {arg: bigValuer(1 << 63), n: 15},
		} {
			for _, by := range []string{"k", "n desc, k"} {
				q := ordered{columns: "k", table: "o", by: by, limit: "?", args: []any{c.n}}
				got, err := rowsInOrder(t, db, q.src(), c.arg)
				is.NotError(t, err, fmt.Sprintf("%T", c.arg))
				is.Equal(t, "", q.differs(t, o, got), fmt.Sprintf("%T", c.arg))
			}
		}

		// Each refusal is s4ql's "not supported". The engine refuses a value that is no integer from 0
		// when the statement runs, after the errors of the names; the driver refuses a type that no
		// column holds, and an argument that database/sql does not convert, before the engine, so also
		// where the table does not exist.
		for _, c := range []struct {
			arg    any
			want   string
			driver bool
		}{
			{arg: 2.0, want: "argument %v, which is a real, for LIMIT, which takes an integer from 0"},
			{arg: float32(2), want: "argument %v, which is a real, for LIMIT, which takes an integer from 0"},
			{arg: "2", want: "argument %v, which is text, for LIMIT, which takes an integer from 0"},
			{arg: []byte("2"), want: "argument %v, which is a blob, for LIMIT, which takes an integer from 0"},
			{arg: []byte{}, want: "argument %v, which is a blob, for LIMIT, which takes an integer from 0"},
			{arg: nil, want: "argument %v, which is NULL, for LIMIT, which takes an integer from 0"},
			{arg: (*int64)(nil), want: "argument %v, which is NULL, for LIMIT, which takes an integer from 0"},
			{arg: sql.NullInt64{}, want: "argument %v, which is NULL, for LIMIT, which takes an integer from 0"},
			{arg: nullValuer{}, want: "argument %v, which is NULL, for LIMIT, which takes an integer from 0"},
			{arg: int64(-1), want: "argument %v, which is a negative integer, for LIMIT, which takes an integer from 0"},
			{arg: int(-3), want: "argument %v, which is a negative integer, for LIMIT, which takes an integer from 0"},
			{arg: int64(math.MinInt64), want: "argument %v, which is a negative integer, for LIMIT, which takes an integer from 0"},
			{arg: []byte(nil), want: "argument %v of type []byte, which is nil", driver: true},
			{arg: true, want: "argument %v of type bool", driver: true},
			{arg: time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC), want: "argument %v of type time.Time", driver: true},
			{arg: uint64(1 << 63), want: "argument %v of type uint64, whose value does not fit a signed 64-bit integer", driver: true},
			{arg: uint(1 << 63), want: "argument %v of type uint, whose value does not fit a signed 64-bit integer", driver: true},
			{arg: failingValuer{}, want: "argument %v of type s4ql_test.failingValuer, which database/sql cannot convert", driver: true},
			{arg: struct{}{}, want: "argument %v of type struct {}, which database/sql cannot convert", driver: true},
		} {
			what := fmt.Sprintf("%T %v", c.arg, c.arg)
			for _, src := range []string{"select k from o order by k limit ?", "select * from o limit ?", "select k from o where k = ? order by n desc limit ?"} {
				args := []any{c.arg}
				if strings.Count(src, "?") == 2 {
					args = []any{int64(1), c.arg}
				}
				want := numbered(c.want, len(args))
				_, err := db.QueryContext(t.Context(), src, args...)
				is.Equal(t, want, notSupported(t, err), what, src)
				err = db.QueryRowContext(t.Context(), src, args...).Scan(new(any))
				is.Equal(t, want, notSupported(t, err), what, src)
				_, err = db.ExecContext(t.Context(), src, args...)
				is.Equal(t, want, notSupported(t, err), what, src)
				p, err := db.PrepareContext(t.Context(), src)
				is.NotError(t, err)
				_, err = p.QueryContext(t.Context(), args...)
				is.Equal(t, want, notSupported(t, err), what, src)
				is.NotError(t, p.Close())
			}

			_, err := db.QueryContext(t.Context(), "select k from nope order by k limit ?", c.arg)
			if c.driver {
				is.Equal(t, numbered(c.want, 1), notSupported(t, err), what)
			} else {
				sqliteError(t, 1, 1, "no such table: nope", err)
			}
			_, err = db.QueryContext(t.Context(), "select k from o order by x limit ?", c.arg)
			if c.driver {
				is.Equal(t, numbered(c.want, 1), notSupported(t, err), what)
			} else {
				sqliteError(t, 1, 1, "no such column: x", err)
			}
		}
		exec(t, db, t1)
		readersFree(t, db)
	})

	t.Run("should prepare a select with ORDER BY and LIMIT ?, and run it several times with other limits, also in a write transaction that wrote rows and in a read-only transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, orderTable...)
		o := newOracle(t, orderTable...)

		const src = "select k, s from o where n = ? order by s desc, k limit ?"
		p, err := db.PrepareContext(t.Context(), src)
		is.NotError(t, err)
		defer func() { is.NotError(t, p.Close()) }()
		// run the prepared statement p, or its statement in tx, with n and limit, and compare with SQLite.
		run := func(t *testing.T, tx *sql.Tx, n, limit int64) {
			t.Helper()
			s := p
			if tx != nil {
				s = tx.StmtContext(t.Context(), p)
			}
			rows, err := s.QueryContext(t.Context(), n, limit)
			is.NotError(t, err)
			got := []string{}
			for rows.Next() {
				var k, v any
				is.NotError(t, rows.Scan(&k, &v))
				got = append(got, rowText([]any{k, v}))
			}
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
			q := ordered{columns: "k, s", table: "o", where: "n = ?", by: "s desc, k", limit: "?", args: []any{n, limit}}
			is.Equal(t, "", q.differs(t, o, got))
		}
		for _, limit := range []int64{0, 1, 2, 3, 100, 1, 0} {
			for n := range int64(3) {
				run(t, nil, n, limit)
			}
		}

		// In a write transaction, after writes of its own, which the statement reads.
		writes := []string{
			"insert into o values (13, 1, 1.0, 'y', x'03', 1)",
			"insert into o values (14, 1, 1.0, null, x'04', 1)",
			"update o set s = 'zz' where k = 7",
			"delete from o where k = 4",
		}
		tx := begin(t, db, nil)
		execIn(t, tx, writes...)
		o.exec(t, writes...)
		for _, limit := range []int64{2, 0, 100, 1} {
			run(t, tx, 1, limit)
		}
		inOrder(t, tx, o, ordered{columns: "*", table: "o", by: "r desc, k", limit: "?", args: []any{int64(5)}})
		tp, err := tx.PrepareContext(t.Context(), "select k from o order by b desc, k limit ?")
		is.NotError(t, err)
		for _, limit := range []int64{3, 1, 20} {
			rows, err := tp.QueryContext(t.Context(), limit)
			is.NotError(t, err)
			var got []string
			for rows.Next() {
				var k any
				is.NotError(t, rows.Scan(&k))
				got = append(got, rowText([]any{k}))
			}
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
			is.Equal(t, "", ordered{columns: "k", table: "o", by: "b desc, k", limit: "?", args: []any{limit}}.differs(t, o, got))
		}
		is.NotError(t, tp.Close())
		is.NotError(t, tx.Commit())
		run(t, nil, 1, 3)

		// In a read-only transaction.
		ro := begin(t, db, readOnly)
		for _, limit := range []int64{1, 3, 0, 100} {
			run(t, ro, 1, limit)
			run(t, ro, 2, limit)
		}
		inOrder(t, ro, o, ordered{columns: "k, i", table: "o", by: "i desc, k desc", limit: "?", args: []any{int64(4)}})
		is.NotError(t, ro.Commit())
		exec(t, db, t1)
		readersFree(t, db)
	})

	t.Run("should receive with goqite's statement the message with the highest priority and then the oldest, with and without goqite's index, as SQLite does", func(t *testing.T) {
		const table = "create table goqite (id text primary key, created text not null, updated text not null, queue text not null, " +
			"body blob not null, timeout text not null, received int not null, priority int not null) strict, without rowid"
		const index = "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"
		const receive = "select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1"
		const extend = "update goqite set timeout = ?, received = ? where queue = ? and id = ?"
		const now = "2026-11-21T12:00:00.000Z"

		// message of goqite's table, as far as the receive reads it.
		type message struct {
			id, created, queue, timeout string
			received, priority          int64
		}
		messages := []message{
			{id: "m01", created: "2026-11-21T10:00:05.000Z", queue: "q", timeout: "2026-11-21T10:00:05.000Z", priority: 0},
			{id: "m02", created: "2026-11-21T10:00:01.000Z", queue: "q", timeout: "2026-11-21T10:00:01.000Z", priority: 0},
			{id: "m03", created: "2026-11-21T10:00:09.000Z", queue: "q", timeout: "2026-11-21T10:00:09.000Z", priority: 2},
			{id: "m04", created: "2026-11-21T10:00:03.000Z", queue: "q", timeout: "2026-11-21T10:00:03.000Z", priority: 2},
			{id: "m05", created: "2026-11-21T10:00:02.000Z", queue: "q", timeout: "2026-11-21T13:00:00.000Z", priority: 5},
			{id: "m06", created: "2026-11-21T10:00:04.000Z", queue: "q", timeout: "2026-11-21T10:00:04.000Z", priority: 1, received: 3},
			{id: "m07", created: "2026-11-21T10:00:00.000Z", queue: "r", timeout: "2026-11-21T10:00:00.000Z", priority: 9},
			{id: "m08", created: "2026-11-21T10:00:07.000Z", queue: "q", timeout: "2026-11-21T10:00:07.000Z", priority: 1, received: 1},
			{id: "m09", created: "2026-11-21T10:00:06.000Z", queue: "q", timeout: "2026-11-21T10:00:06.000Z", priority: -1},
			{id: "m10", created: "2026-11-21T10:00:08.000Z", queue: "q", timeout: now, priority: 2},
		}
		var inserts []string
		for _, m := range messages {
			inserts = append(inserts, fmt.Sprintf("insert into goqite values ('%v', '%v', '%v', '%v', x'00', '%v', %v, %v)",
				m.id, m.created, m.created, m.queue, m.timeout, m.received, m.priority))
		}
		// next is the message that the receive must give, as the test computes it: of the queue q, due
		// at now, received fewer than 3 times, with the highest priority, and then the oldest.
		next := func(messages []message) string {
			var due []message
			for _, m := range messages {
				if m.queue == "q" && now >= m.timeout && m.received < 3 {
					due = append(due, m)
				}
			}
			slices.SortFunc(due, func(a, b message) int {
				if a.priority != b.priority {
					return int(b.priority - a.priority)
				}
				return strings.Compare(a.created, b.created)
			})
			if len(due) == 0 {
				return ""
			}
			return due[0].id
		}

		for _, indexed := range []bool{false, true} {
			t.Run(fmt.Sprint("indexed: ", indexed), func(t *testing.T) {
				w := newWorld(t)
				db := w.serve(t, "a")
				statements := append([]string{table}, inserts...)
				if indexed {
					statements = append(statements, index)
				}
				exec(t, db, statements...)
				o := newOracle(t, statements...)
				messages := slices.Clone(messages)

				p, err := db.PrepareContext(t.Context(), receive)
				is.NotError(t, err)
				defer func() { is.NotError(t, p.Close()) }()
				q := ordered{columns: "id", table: "goqite", where: "queue = ? and ? >= timeout and received < ?", by: "priority desc, created, id", limit: "1",
					args: []any{"q", now, int64(3)}}
				is.Equal(t, receive, q.src())

				// Receive until no message is due, and extend each received message past now, as goqite does,
				// once in a transaction.
				var order []string
				for round := 0; ; round++ {
					want := next(messages)
					var id string
					err := p.QueryRowContext(t.Context(), "q", now, 3).Scan(&id)
					if want == "" {
						is.Error(t, sql.ErrNoRows, err)
						break
					}
					is.NotError(t, err)
					is.Equal(t, want, id, fmt.Sprint("round ", round))
					is.Equal(t, "", q.differs(t, o, []string{rowText([]any{id})}))
					got := inOrder(t, db, o, q)
					is.Equal(t, rowText([]any{want}), got[0])
					order = append(order, id)

					i := slices.IndexFunc(messages, func(m message) bool { return m.id == id })
					messages[i].timeout, messages[i].received = "2026-11-21T12:30:00.000Z", messages[i].received+1
					args := []any{messages[i].timeout, messages[i].received, "q", id}
					if round == 2 {
						tx := begin(t, db, nil)
						var again string
						is.NotError(t, tx.QueryRowContext(t.Context(), receive, "q", now, 3).Scan(&again))
						is.Equal(t, id, again)
						res, err := tx.ExecContext(t.Context(), extend, args...)
						is.Equal(t, int64(1), affected(t, res, err))
						// The transaction reads its own extend, and receives the next message.
						err = tx.QueryRowContext(t.Context(), receive, "q", now, 3).Scan(&again)
						if n := next(messages); n == "" {
							is.Error(t, sql.ErrNoRows, err)
						} else {
							is.NotError(t, err)
							is.Equal(t, n, again)
						}
						is.NotError(t, tx.Commit())
					} else {
						res, err := db.ExecContext(t.Context(), extend, args...)
						is.Equal(t, int64(1), affected(t, res, err))
					}
					o.exec(t, fmt.Sprintf("update goqite set timeout = '%v', received = %v where queue = 'q' and id = '%v'", args[0], args[1], id))
				}
				is.Equal(t, "m04 m10 m03 m08 m02 m01 m09", strings.Join(order, " "))
			})
		}
	})

	t.Run("should give SQLite's error for a column of ORDER BY that the table does not have, after the errors of the select list and of WHERE, through Query and a prepared statement", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, orderTable...)
		o := newOracle(t, orderTable...)
		for src, message := range map[string]string{
			"select k from o order by x":                       "no such column: x",
			"select k from o order by x desc limit 0":          "no such column: x",
			`select k from o order by "x" desc limit 1`:        `no such column: "x" - should this be a string literal in single-quotes?`,
			"select k from o order by n, x, y":                 "no such column: x",
			"select k from o where n = ? order by x limit ?":   "no such column: x",
			"select y from o where z = 1 order by x":           "no such column: y",
			"select k from o where z is null order by x":       "no such column: z",
			"select k from nope order by x":                    "no such table: nope",
			"select k from o where n = 1 order by x, k desc":   "no such column: x",
			"select * from o where k > 0 order by K, S, nope2": "no such column: nope2",
		} {
			var args []any
			for range strings.Count(src, "?") {
				args = append(args, int64(1))
			}
			_, want := o.rows(t, src, args...)
			is.True(t, want != nil, src)
			is.Equal(t, s4ql.Error{Code: 1, ExtendedCode: 1, Message: message}, *want, src)

			_, err := db.QueryContext(t.Context(), src, args...)
			sqliteError(t, 1, 1, message, err)
			err = db.QueryRowContext(t.Context(), src, args...).Scan(new(any))
			sqliteError(t, 1, 1, message, err)
			p, err := db.PrepareContext(t.Context(), src)
			is.NotError(t, err, src)
			_, err = p.QueryContext(t.Context(), args...)
			sqliteError(t, 1, 1, message, err)
			_, err = p.ExecContext(t.Context(), args...)
			sqliteError(t, 1, 1, message, err)
			is.NotError(t, p.Close())
		}
		exec(t, db, t1)
		readersFree(t, db)
	})

	t.Run("should refuse a LIMIT without ORDER BY, and one whose ORDER BY does not hold the primary key, of a select and of a subquery, as not supported when it runs", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, orderTable...)
		const (
			unordered = "LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of o, such as its primary key k (at offset %v)"
			ties      = "LIMIT under an ORDER BY that can tie; add the columns of a unique key of o to the ORDER BY, such as its primary key k (at offset %v)"
		)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "select k from o limit 1", want: fmt.Sprintf(unordered, 22)},
			{src: "select k from o limit 0", want: fmt.Sprintf(unordered, 22)},
			{src: "select k from o where k = ? limit ?", args: []any{int64(1), int64(1)}, want: fmt.Sprintf(unordered, 34)},
			{src: "select k from o order by n limit 2", want: fmt.Sprintf(ties, 33)},
			{src: "select k from o order by n desc, s limit ?", args: []any{int64(2)}, want: fmt.Sprintf(ties, 41)},
			{src: "select k from o where k = (select k from o order by n limit 1)", want: fmt.Sprintf(ties, 60)},
			{src: "update o set n = 1 where k = (select k from o limit 1)", want: fmt.Sprintf(unordered, 52)},
		} {
			_, err := db.QueryContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			_, err = db.ExecContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			// Prepare reads no table, so a prepared statement is refused when it runs.
			p, err := db.PrepareContext(t.Context(), c.src)
			is.NotError(t, err, c.src)
			_, err = p.QueryContext(t.Context(), c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
			is.NotError(t, p.Close())
		}
		// SQLite's errors of the names come first, and the key in any place and direction runs.
		_, err := db.QueryContext(t.Context(), "select k from nope limit 1")
		sqliteError(t, 1, 1, "no such table: nope", err)
		_, err = db.QueryContext(t.Context(), "select x from o order by n limit 1")
		sqliteError(t, 1, 1, "no such column: x", err)
		o := newOracle(t, orderTable...)
		for _, by := range []string{"k", "k desc", "n, k", "n desc, k desc", "k, n"} {
			inOrder(t, db, o, ordered{columns: "k", table: "o", by: by, limit: "3"})
		}
	})
}

func TestReturning(t *testing.T) {
	const create = "create table r (k int primary key, n integer, x real default 0.5, s text not null default 'x', b blob) strict, without rowid"

	t.Run("should give the rows of RETURNING through Query, directly, prepared, and in a transaction, with the columns and types of a select of them, and drop them in Exec", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "create index rs on r (s)")
		is.Equal(t, "k INT, n INTEGER, x REAL, s TEXT, b BLOB: 1 <nil> 0.5 x <nil>", rowsText(t, db, "insert into r (k) values (?) returning *", 1))
		is.Equal(t, "s TEXT, k INT, s TEXT: a 2 a", rowsText(t, db, "insert into r (k, s, x) values (2, ?, -0.0) returning s, K, s", "a"))
		res, err := db.ExecContext(t.Context(), "insert into r (k, b) values (3, ?) returning b", []byte{1})
		is.Equal(t, int64(1), affected(t, res, err))

		p, err := db.PrepareContext(t.Context(), "update r set n = ? where k >= ? returning k, n, x")
		is.NotError(t, err)
		rows, err := p.QueryContext(t.Context(), 7, 2)
		is.NotError(t, err)
		types, err := rows.ColumnTypes()
		is.NotError(t, err)
		is.Equal(t, "INT INTEGER REAL", types[0].DatabaseTypeName()+" "+types[1].DatabaseTypeName()+" "+types[2].DatabaseTypeName())
		var got []int64
		for rows.Next() {
			var k, n int64
			var x float64
			is.NotError(t, rows.Scan(&k, &n, &x))
			is.Equal(t, int64(7), n)
			got = append(got, k)
		}
		is.NotError(t, rows.Err())
		is.NotError(t, rows.Close())
		is.True(t, inKeyOrder(got), fmt.Sprint(got))
		is.Equal(t, 2, len(got))
		// The same values again count as a change of each row, and give each row.
		res, err = p.ExecContext(t.Context(), 7, 2)
		is.Equal(t, int64(2), affected(t, res, err))
		is.NotError(t, p.Close())
		// No row: the columns are known.
		is.Equal(t, "k INT: ", rowsText(t, db, "delete from r where k > 100 returning k"))

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.Equal(t, "k INT, s TEXT: 4 y", rowsText(t, tx, "insert into r (k, s) values (4, 'y') returning k, s"))
		is.Equal(t, "k INT, s TEXT: 1 z; 2 z; 3 z; 4 z", rowsText(t, tx, "update r set s = 'z' returning k, s"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT, s TEXT: 1 x; 2 a; 3 x", rowsText(t, db, "select k, s from r"))
		tx, err = db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.Equal(t, "k INT, n INTEGER: 1 <nil>", rowsText(t, tx, "delete from r where s = ? and n is null returning k, n", "x"))
		is.NotError(t, tx.Commit())
		is.Equal(t, "k INT, s TEXT: 2 a; 3 x", rowsText(t, db, "select k, s from r"))

		// Another instance replays the changes of the statements with RETURNING.
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.Equal(t, "k INT, n INTEGER, x REAL, s TEXT, b BLOB: 2 7 -0 a <nil>; 3 7 0.5 x [1]", rowsText(t, other, "select * from r"))
	})

	t.Run("should give SQLite's errors of a statement with RETURNING, and no rows", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, create, "insert into r (k) values (1)")
		_, err := db.QueryContext(t.Context(), "insert into r (k) values (1) returning k")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: r.k", failed(t, err))
		_, err = db.QueryContext(t.Context(), "update r set s = null returning k")
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: r.s", failed(t, err))
		_, err = db.QueryContext(t.Context(), "delete from r returning nope")
		sqliteError(t, 1, 1, "no such column: nope", failed(t, err))
		_, err = db.QueryContext(t.Context(), "update r set s = 1 returning k")
		is.Equal(t, "an integer literal for the column r.s of type TEXT", notSupported(t, err))
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		is.NotError(t, err)
		_, err = tx.QueryContext(t.Context(), "delete from r returning k")
		sqliteError(t, 8, 8, "attempt to write a readonly database", failed(t, err))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT: 1", rowsText(t, db, "select k from r"))
	})

	t.Run("should give no rows where the outcome of the commit is unknown, and commit the statement once", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		db := w.openOn(t, "a", s, coreOptions())
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.loseNext(cancel)
		rows, err := db.QueryContext(ctx, "insert into t1 (v1) values (1) returning v1")
		is.Error(t, s4ql.ErrOutcomeUnknown, failed(t, err))
		is.True(t, rows == nil)
		s.down(false)
		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		is.Equal(t, 2, len(commits(t, w)))
	})

	t.Run("should give the rows of a committed statement with RETURNING when the database closes between the commit and the end of Query", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		db, c, err := s4ql.OpenStoreConnector(t.Context(), w.host, s, w.options("a"), coreOptions())
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)
		closed := make(chan error, 1)
		// The close begins once the commit is applied, and before the instance knows it: the
		// connector is closed when Query has its rows from the engine.
		s.afterSwap(func() {
			go func() { closed <- db.Close() }()
			for !c.Closing() {
				runtime.Gosched()
			}
		})
		rows, err := db.QueryContext(t.Context(), "insert into t1 (v1) values (1) returning v1")
		is.NotError(t, err)
		var got []int64
		for rows.Next() {
			var v int64
			is.NotError(t, rows.Scan(&v))
			got = append(got, v)
		}
		is.NotError(t, rows.Err())
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []int64{1}, got)
		is.NotError(t, <-closed)
		other := w.serve(t, "b")
		is.EqualSlice(t, []int64{1}, values(t, other, select1))
	})

	t.Run("should commit a statement with RETURNING whose Query returns no error, also when its context ends once the commit is applied, whatever its rows then give", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		db := w.openOn(t, "a", s, coreOptions())
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)

		ctx, cancel := context.WithCancel(t.Context())
		s.afterSwap(cancel)
		rows, err := db.QueryContext(ctx, "insert into t1 (v1) values (1) returning v1")
		is.NotError(t, err)
		// database/sql closes the rows of a context that has ended, at a time of its own, so they give
		// the row or the error of the context, also between Next and Scan, which says nothing about
		// the commit.
		for rows.Next() {
			var v int64
			if err := rows.Scan(&v); err != nil {
				is.Error(t, context.Canceled, err)
				continue
			}
			is.Equal(t, int64(1), v)
		}
		if err := rows.Err(); err != nil {
			is.Error(t, context.Canceled, err)
		}
		_ = rows.Close()
		is.EqualSlice(t, []int64{1}, values(t, db, select1))

		ctx, cancel = context.WithCancel(t.Context())
		s.afterSwap(cancel)
		var v int64
		if err := db.QueryRowContext(ctx, "insert into t1 (v1) values (2) returning v1").Scan(&v); err != nil {
			is.Error(t, context.Canceled, err)
		} else {
			is.Equal(t, int64(2), v)
		}
		is.EqualSlice(t, []int64{1, 2}, values(t, db, select1))
		is.Equal(t, 3, len(commits(t, w)))
	})
}

func TestSubquery(t *testing.T) {
	const (
		table = "create table goqite (id text primary key, created text not null, updated text not null, queue text not null, " +
			"body blob not null, timeout text not null, received integer not null, priority integer not null) strict, without rowid"
		index   = "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"
		send    = "insert into goqite (id, created, updated, queue, body, timeout, received, priority) values (?, ?, ?, ?, ?, ?, 0, ?) returning id"
		receive = "update goqite set timeout = ?, received = ? where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1) returning id, body, received"
		now     = "2026-11-24T12:00:00.000Z"
		later   = "2026-11-24T12:01:00.000Z"
	)
	// sendAll sends the messages m_1, of priority 0, m_2 and m_3, of priority 1, the earlier of which is
	// m_3, and o_1 to another queue.
	sendAll := func(t *testing.T, db querier) {
		t.Helper()
		for _, m := range []struct {
			id, queue, created string
			priority           int
		}{{"m_1", "default", "2026-11-24T11:50:00.000Z", 0}, {"m_2", "default", "2026-11-24T11:52:00.000Z", 1}, {"m_3", "default", "2026-11-24T11:51:00.000Z", 1}, {"o_1", "other", "2026-11-24T11:40:00.000Z", 5}} {
			is.Equal(t, "id TEXT: "+m.id, rowsText(t, db, send, m.id, m.created, m.created, m.queue, []byte("body "+m.id), now, m.priority))
		}
	}

	t.Run("should run goqite's receive without its arithmetic, each receive picking the next message, and none on an empty queue, directly, prepared, and in a transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, index)
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: ", rowsText(t, db, receive, later, 1, "default", "default", now, 3))
		sendAll(t, db)
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: m_3 [98 111 100 121 32 109 95 51] 1", rowsText(t, db, receive, later, 1, "default", "default", now, 3))

		p, err := db.PrepareContext(t.Context(), receive)
		is.NotError(t, err)
		var id string
		var body []byte
		var received int64
		is.NotError(t, p.QueryRowContext(t.Context(), later, 1, "default", "default", now, 3).Scan(&id, &body, &received))
		is.Equal(t, "m_2 body m_2 1", fmt.Sprint(id, " ", string(body), " ", received))

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.NotError(t, tx.StmtContext(t.Context(), p).QueryRowContext(t.Context(), later, 1, "default", "default", now, 3).Scan(&id, &body, &received))
		is.Equal(t, "m_1", id)
		// The queue is empty in the transaction, and the message is back after its roll back.
		err = tx.StmtContext(t.Context(), p).QueryRowContext(t.Context(), later, 1, "default", "default", now, 3).Scan(&id, &body, &received)
		is.Error(t, sql.ErrNoRows, err)
		is.NotError(t, tx.Rollback())
		res, err := p.ExecContext(t.Context(), later, 1, "default", "default", now, 3)
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = p.ExecContext(t.Context(), later, 1, "default", "default", now, 3)
		is.Equal(t, int64(0), affected(t, res, err))
		is.NotError(t, p.Close())
		// The other queue has its message, and a message whose timeout has passed is received again.
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: o_1 [98 111 100 121 32 111 95 49] 1", rowsText(t, db, receive, later, 1, "other", "other", now, 3))
		is.Equal(t, "id TEXT: m_3", rowsText(t, db, "update goqite set timeout = ?, received = ? where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1) returning id",
			"2026-11-24T12:02:00.000Z", 2, "default", "default", later, 3))

		// Another instance, with an empty cache, replays the receives, and runs a receive on them.
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.Equal(t, "id TEXT, received INTEGER, timeout TEXT: m_1 1 2026-11-24T12:01:00.000Z; m_2 1 2026-11-24T12:01:00.000Z; m_3 2 2026-11-24T12:02:00.000Z; o_1 1 2026-11-24T12:01:00.000Z",
			rowsText(t, other, "select id, received, timeout from goqite"))
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: m_2 [98 111 100 121 32 109 95 50] 2", rowsText(t, other, receive, "2026-11-24T12:03:00.000Z", 2, "default", "default", "2026-11-24T12:01:30.000Z", 3))
	})

	t.Run("should run a select and a delete with a subquery, with arguments before, inside, and after it", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, index)
		sendAll(t, db)
		is.Equal(t, "id TEXT: m_2; m_3", rowsText(t, db, "select id from goqite where priority = (select priority from goqite where queue = ? order by priority desc, id limit 1) and queue = ?", "default", "default"))
		is.Equal(t, "id TEXT: ", rowsText(t, db, "select id from goqite where priority = (select priority from goqite where queue = ?)", "nope"))
		res, err := db.ExecContext(t.Context(), "delete from goqite where queue = ? and id = (select id from goqite where queue = ? order by created, id limit 1)", "default", "default")
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "id TEXT: m_2; m_3; o_1", rowsText(t, db, "select id from goqite"))
	})

	t.Run("should give SQLite's errors and s4ql's refusals of a statement with a subquery", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, index)
		_, err := db.ExecContext(t.Context(), "delete from goqite where id = (select id from nope)")
		is.Equal(t, "no such table: nope", sqliteMessage(t, err))
		_, err = db.ExecContext(t.Context(), "delete from goqite where id = (select * from goqite)")
		is.Equal(t, "sub-select returns 8 columns - expected 1", sqliteMessage(t, err))
		_, err = db.QueryContext(t.Context(), "select id from goqite where id = (select * from goqite)")
		is.Equal(t, "row value misused", sqliteMessage(t, err))
		_, err = db.QueryContext(t.Context(), "select id from goqite where priority = (select received from goqite where id = ?)", 1)
		is.Equal(t, "argument 1, which is an integer, compared with the column goqite.id of type TEXT", typeRefused(t, err))
		_, err = db.QueryContext(t.Context(), "select id from goqite where queue = (select priority from goqite)")
		is.Equal(t, "subquery 1, of the column goqite.priority of type INTEGER, compared with the column goqite.queue of type TEXT", typeRefused(t, err))
	})

	t.Run("should give an evaluation error that matches ErrSubqueryRows for a subquery that finds more than one row, through Exec, Query, and QueryRow, change nothing, and leave a transaction usable", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, index)
		sendAll(t, db)
		state := "id TEXT, received INTEGER: m_1 0; m_2 0; m_3 0; o_1 0"
		check := func(how, src string, err error) {
			t.Helper()
			is.Error(t, s4ql.ErrEvaluation, err, how+": "+src)
			is.Error(t, s4ql.ErrSubqueryRows, err, how+": "+src)
			is.Equal(t, fmt.Sprintf("s4ql: subquery used as a value gave more than one row (at offset %v)", strings.Index(src, "(select")), err.Error(), how+": "+src)
			_, isSQLite := errors.AsType[*s4ql.Error](err)
			is.True(t, !isSQLite, how+": "+src)
			for _, other := range []error{s4ql.ErrNotSupported, s4ql.ErrOverflow, s4ql.ErrDivisionByZero, s4ql.ErrNotFinite} {
				is.True(t, !errors.Is(err, other), how+": "+src)
			}
		}
		for _, c := range []struct {
			src  string
			args []any
		}{
			// goqite's receive without its LIMIT, on a queue of three messages, and with a LIMIT of 2.
			{"update goqite set received = ? where id = (select id from goqite where queue = ? order by priority desc, created, id) returning id", []any{1, "default"}},
			{"update goqite set received = ? where id = (select id from goqite where queue = ? order by priority desc, created, id limit 2) returning id", []any{1, "default"}},
			{"select id from goqite where priority = (select priority from goqite where queue = ?)", []any{"default"}},
			{"delete from goqite where id = (select id from goqite where priority = ?) returning id", []any{1}},
		} {
			_, err := db.ExecContext(t.Context(), c.src, c.args...)
			check("Exec", c.src, err)
			_, err = rowsInOrder(t, db, c.src, c.args...)
			check("Query", c.src, err)
			var id string
			check("QueryRow", c.src, db.QueryRowContext(t.Context(), c.src, c.args...).Scan(&id))

			tx, err := db.BeginTx(t.Context(), nil)
			is.NotError(t, err)
			_, err = tx.ExecContext(t.Context(), "update goqite set received = 9 where id = 'o_1'")
			is.NotError(t, err)
			_, err = tx.ExecContext(t.Context(), c.src, c.args...)
			check("Exec in a transaction", c.src, err)
			check("QueryRow in a transaction", c.src, tx.QueryRowContext(t.Context(), c.src, c.args...).Scan(&id))
			// The transaction is usable, and holds its update and nothing of the failed statements.
			is.Equal(t, "id TEXT, received INTEGER: m_1 0; m_2 0; m_3 0; o_1 9", rowsText(t, tx, "select id, received from goqite"))
			is.NotError(t, tx.Rollback())
			is.Equal(t, state, rowsText(t, db, "select id, received from goqite"))
		}
		// With LIMIT 1, and on a queue of one message, the receive finds one row.
		is.Equal(t, "id TEXT: m_3", rowsText(t, db, "update goqite set received = ? where id = (select id from goqite where queue = ? order by priority desc, created, id limit 1) returning id", 1, "default"))
		is.Equal(t, "id TEXT: o_1", rowsText(t, db, "update goqite set received = ? where id = (select id from goqite where queue = ?) returning id", 1, "other"))
	})
}

func TestArithmetic(t *testing.T) {
	const (
		table = "create table goqite (id text primary key, created text not null, updated text not null, queue text not null, " +
			"body blob not null, timeout text not null, received integer not null, priority integer not null) strict, without rowid"
		index   = "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"
		send    = "insert into goqite (id, created, updated, queue, body, timeout, received, priority) values (?, ?, ?, ?, ?, ?, 0, ?) returning id"
		receive = "update goqite set timeout = ?, received = received + 1 where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1) returning id, body, received"
		now     = "2026-11-25T12:00:00.000Z"
	)
	// at is the time of the n-th minute after now.
	at := func(n int) string {
		return fmt.Sprintf("2026-11-25T12:%02d:00.000Z", n)
	}

	t.Run("should run goqite's whole receive, which counts received up until the message is received as often as allowed, directly, prepared, in a transaction, and after a restart with an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, index)
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: ", rowsText(t, db, receive, at(1), "default", "default", now, 3))
		for _, m := range []struct {
			id, created string
			priority    int
		}{{"m_1", "2026-11-25T11:50:00.000Z", 0}, {"m_2", "2026-11-25T11:51:00.000Z", 1}} {
			is.Equal(t, "id TEXT: "+m.id, rowsText(t, db, send, m.id, m.created, m.created, "default", []byte("body "+m.id), now, m.priority))
		}

		// m_2 has the higher priority; once received, it is not visible until its timeout.
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: m_2 [98 111 100 121 32 109 95 50] 1", rowsText(t, db, receive, at(1), "default", "default", now, 3))
		p, err := db.PrepareContext(t.Context(), receive)
		is.NotError(t, err)
		var id string
		var body []byte
		var received int64
		is.NotError(t, p.QueryRowContext(t.Context(), at(1), "default", "default", now, 3).Scan(&id, &body, &received))
		is.Equal(t, "m_1 1", fmt.Sprint(id, " ", received))
		err = p.QueryRowContext(t.Context(), at(2), "default", "default", now, 3).Scan(&id, &body, &received)
		is.Error(t, sql.ErrNoRows, err)

		// After the timeout, m_2 is received again, and its count goes up, in a transaction too, and back
		// after its roll back.
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.NotError(t, tx.StmtContext(t.Context(), p).QueryRowContext(t.Context(), at(2), "default", "default", at(1), 3).Scan(&id, &body, &received))
		is.Equal(t, "m_2 2", fmt.Sprint(id, " ", received))
		is.NotError(t, tx.Rollback())
		for _, want := range []string{"m_2 2", "m_1 2"} {
			is.NotError(t, p.QueryRowContext(t.Context(), at(2), "default", "default", at(1), 3).Scan(&id, &body, &received))
			is.Equal(t, want, fmt.Sprint(id, " ", received))
		}
		res, err := p.ExecContext(t.Context(), at(3), "default", "default", at(2), 3)
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "id TEXT, received INTEGER: m_1 2; m_2 3", rowsText(t, db, "select id, received from goqite"))
		// m_2 has been received three times, and is received no more.
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: m_1 [98 111 100 121 32 109 95 49] 3", rowsText(t, db, receive, at(4), "default", "default", at(3), 3))
		is.Equal(t, "id TEXT, body BLOB, received INTEGER: ", rowsText(t, db, receive, at(5), "default", "default", at(4), 3))
		is.NotError(t, p.Close())
		notes := annotations(t, w)
		is.Equal(t, receive, notes[len(notes)-1])

		// Another instance, with an empty cache, replays the receives, which the commits hold as rows.
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.Equal(t, "id TEXT, received INTEGER, timeout TEXT: m_1 3 2026-11-25T12:04:00.000Z; m_2 3 2026-11-25T12:03:00.000Z", rowsText(t, other, "select id, received, timeout from goqite"))
		is.Equal(t, "id TEXT: m_1; m_2", rowsText(t, other, "select id from goqite where received + 0 = 3 and received * 2 > ? - 1", 5))
	})

	t.Run("should give an evaluation error that matches ErrEvaluation and its kind through Exec, Query, and QueryRow, change nothing, and leave a transaction usable", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table t (k int primary key, a int, r real) strict, without rowid", "insert into t values (1, 9223372036854775807, 1e308)", "insert into t values (2, 0, 2.5)")
		cases := []struct {
			src  string
			args []any
			kind error
			msg  string
		}{
			{"update t set a = a + 1 returning k", nil, s4ql.ErrOverflow, "s4ql: integer overflow in + (at offset 17)"},
			{"update t set a = 1 / a returning k", nil, s4ql.ErrDivisionByZero, "s4ql: division by zero in / (at offset 17)"},
			{"update t set r = r * ? where k = 1 returning k", []any{10}, s4ql.ErrNotFinite, "s4ql: real result that is not finite in * (at offset 17)"},
			{"delete from t where k = 1 + ? returning k", []any{int64(math.MaxInt64)}, s4ql.ErrOverflow, "s4ql: integer overflow in + (at offset 24)"},
			{"select k from t where k > 0 and k / a > 0", nil, s4ql.ErrDivisionByZero, "s4ql: division by zero in / (at offset 32)"},
			{"select k from t where k = (select k from t where a - ? < 0)", []any{int64(math.MinInt64)}, s4ql.ErrOverflow, "s4ql: integer overflow in - (at offset 49)"},
		}
		state := "k INT, a INT, r REAL: 1 9223372036854775807 1e+308; 2 0 2.5"
		check := func(how, src string, err error, kind error, msg string) {
			t.Helper()
			is.Error(t, s4ql.ErrEvaluation, err, how+": "+src)
			is.Error(t, kind, err, how+": "+src)
			is.Equal(t, msg, err.Error(), how+": "+src)
			_, isSQLite := errors.AsType[*s4ql.Error](err)
			is.True(t, !isSQLite, how+": "+src)
			for _, other := range []error{s4ql.ErrNotSupported, s4ql.ErrOverflow, s4ql.ErrDivisionByZero, s4ql.ErrNotFinite, s4ql.ErrSubqueryRows} {
				is.True(t, other == kind || !errors.Is(err, other), how+": "+src)
			}
		}
		for _, c := range cases {
			_, err := db.ExecContext(t.Context(), c.src, c.args...)
			check("Exec", c.src, err, c.kind, c.msg)
			_, err = rowsInOrder(t, db, c.src, c.args...)
			check("Query", c.src, err, c.kind, c.msg)
			var k int64
			check("QueryRow", c.src, db.QueryRowContext(t.Context(), c.src, c.args...).Scan(&k), c.kind, c.msg)

			tx, err := db.BeginTx(t.Context(), nil)
			is.NotError(t, err)
			_, err = tx.ExecContext(t.Context(), "insert into t values (3, -3, 3.5)")
			is.NotError(t, err)
			_, err = tx.ExecContext(t.Context(), c.src, c.args...)
			check("Exec in a transaction", c.src, err, c.kind, c.msg)
			check("QueryRow in a transaction", c.src, tx.QueryRowContext(t.Context(), c.src, c.args...).Scan(&k), c.kind, c.msg)
			// The transaction is usable, and holds its insert and nothing of the failed statements.
			res, err := tx.ExecContext(t.Context(), "update t set a = a - 1 where k = 3")
			is.Equal(t, int64(1), affected(t, res, err))
			is.Equal(t, state+"; 3 -4 3.5", rowsText(t, tx, "select * from t"))
			is.NotError(t, tx.Rollback())
			is.Equal(t, state, rowsText(t, db, "select * from t"))
		}
	})

	t.Run("should store -0.0 from arithmetic in a REAL column with its sign, as SQLite does, in the cache, in the commit object, after a replay, and through RETURNING", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		setUp := []string{"create table t (k int primary key, r real) strict, without rowid", "insert into t values (1, 1.5)"}
		exec(t, db, setUp...)
		o := newOracle(t, setUp...)
		for _, src := range []string{"update t set r = -0.0 * 1 returning r", "select r from t", "select r from t where r = 0.0 * -1"} {
			want, se := o.rows(t, src)
			is.True(t, se == nil, src)
			got, err := rowsInOrder(t, db, src)
			is.NotError(t, err, src)
			is.EqualSlice(t, want, got, src)
			is.EqualSlice(t, []string{"float64 -0"}, got, src)
		}
		var r float64
		is.NotError(t, db.QueryRowContext(t.Context(), "update t set r = r * 1 returning r").Scan(&r))
		is.True(t, r == 0 && math.Signbit(r))
		is.EqualSlice(t, []string{"real -0"}, committedReals(t, w))
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.NotError(t, other.QueryRowContext(t.Context(), "select r from t").Scan(&r))
		is.True(t, r == 0 && math.Signbit(r))
	})
}

func TestText(t *testing.T) {
	const table = "create table goqite (id text primary key, queue text not null, body blob not null) strict, without rowid"
	// id is goqite's id of the 16 bytes of the blob b, as its default computes it from
	// randomblob(16).
	id := func(b []byte) string {
		return "m_" + hex.EncodeToString(b)
	}
	first, second := []byte("0123456789abcdef"), []byte{0, 1, 2, 0xab, 0xcd, 0xef, 0xff, 9, 10, 11, 12, 13, 14, 15, 16, 17}

	t.Run("should compute goqite's id, 'm_' || lower(hex(?)) of 16 random bytes, in SET and in WHERE, as SQLite does, directly, prepared, in a transaction, and after a restart with an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		setUp := []string{table, "insert into goqite values ('m_', 'default', x'00')"}
		exec(t, db, setUp...)
		o := newOracle(t, setUp...)
		same := func(src string, args ...any) []string {
			t.Helper()
			want, se := o.rows(t, src, args...)
			is.True(t, se == nil, src)
			got, err := rowsInOrder(t, db, src, args...)
			is.NotError(t, err, src)
			is.EqualSlice(t, want, got, src)
			return got
		}
		is.EqualSlice(t, []string{fmt.Sprintf("string %q", id(first))}, same("update goqite set id = 'm_' || lower(hex(?)) where id = 'm_' returning id", first))
		is.Equal(t, 1, len(same("select id, body from goqite where id = 'm_' || lower(hex(?))", first)))
		is.EqualSlice(t, []string{}, same("select id from goqite where id = 'm_' || lower(hex(?))", second))

		p, err := db.PrepareContext(t.Context(), "update goqite set id = 'm_' || lower(hex(?)) where id = 'm_' || lower(hex(?))")
		is.NotError(t, err)
		res, err := p.ExecContext(t.Context(), second, first)
		is.Equal(t, int64(1), affected(t, res, err))
		_, se := o.rows(t, "update goqite set id = 'm_' || lower(hex(?)) where id = 'm_' || lower(hex(?))", second, first)
		is.True(t, se == nil)
		res, err = p.ExecContext(t.Context(), second, first)
		is.Equal(t, int64(0), affected(t, res, err))
		is.NotError(t, p.Close())
		same("select id from goqite")
		is.Equal(t, "id TEXT: "+id(second), rowsText(t, db, "select id from goqite"))

		// In a transaction, rolled back, and with the arguments of the driver's types: a string for
		// lower, and nil, which || gives as NULL and hex as the empty text.
		tx := begin(t, db, nil)
		var got string
		is.NotError(t, tx.QueryRowContext(t.Context(), "update goqite set queue = lower(?) || queue where id = ? returning queue", "OTHER_", id(second)).Scan(&got))
		is.Equal(t, "other_default", got)
		_, err = tx.ExecContext(t.Context(), "update goqite set queue = ? || queue", nil)
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: goqite.queue", err)
		is.NotError(t, tx.QueryRowContext(t.Context(), "update goqite set queue = hex(?) returning queue", nil).Scan(&got))
		is.Equal(t, "", got)
		is.NotError(t, tx.Rollback())
		is.Equal(t, "id TEXT, queue TEXT: "+id(second)+" default", rowsText(t, db, "select id, queue from goqite"))

		// The commits hold the rows, which another instance replays into an empty cache.
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.Equal(t, "id TEXT: "+id(second), rowsText(t, other, "select id from goqite where id = 'm_' || lower(hex(?))", second))
	})

	t.Run("should refuse text against a number, and a number in text, with ErrNotSupported, through Prepare, Exec, and Query", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, "create table n (k int primary key, s text) strict, without rowid")
		p, err := db.PrepareContext(t.Context(), "update goqite set id = 'm_' || lower(hex(body)) where queue = ?")
		is.NotError(t, err)
		is.NotError(t, p.Close())
		_, err = db.ExecContext(t.Context(), "update n set k = lower(s)")
		is.Equal(t, "an expression of type text for the column n.k of type INT", typeRefused(t, err))
		_, err = rowsInOrder(t, db, "select k from n where lower(s) = ?", 1)
		is.Equal(t, "argument 1, which is an integer, compared with an expression of type text", typeRefused(t, err))
		_, err = rowsInOrder(t, db, "select k from n where s = hex(?)", 1.5)
		is.Equal(t, "argument 1 in a call of hex, which is a real (at offset 30)", typeRefused(t, err))
		_, err = db.ExecContext(t.Context(), "delete from n where k || s = 'a'")
		is.Equal(t, "column of type INT in a concatenation (at offset 20)", typeRefused(t, err))
		_, err = db.ExecContext(t.Context(), "delete from nosuch where lower(queue) = ?", "default")
		is.Equal(t, "no such table: nosuch", sqliteMessage(t, err))
	})

	t.Run("should give SQLite's string or blob too big for text longer than the limit, change nothing, and keep the transaction usable", func(t *testing.T) {
		const limit = 1000
		w := newWorld(t)
		co := coreOptions()
		co.LengthLimit = limit
		db := w.openOn(t, "a", w.client(), co)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, "create table t (k int primary key, s text) strict, without rowid", "insert into t values (1, 'a')", "insert into t values (2, 'b')")
		_, err := rowsInOrder(t, db, "select k from t where s = hex(?)", make([]byte, limit/2))
		sqliteError(t, 18, 18, "string or blob too big", err)
		// A text without a column is computed before any row, also where no row has the key.
		_, err = db.ExecContext(t.Context(), "update t set s = lower(? || ?) where k = 99", strings.Repeat("a", 600), strings.Repeat("b", 600))
		sqliteError(t, 18, 18, "string or blob too big", err)
		// In DO UPDATE, before the insert, also without a conflict, and so is a part without a column of
		// an expression with a column.
		_, err = db.ExecContext(t.Context(), "insert into t values (9, 'x') on conflict (k) do update set s = lower(? || ?)", strings.Repeat("a", 600), strings.Repeat("b", 600))
		sqliteError(t, 18, 18, "string or blob too big", err)
		_, err = db.ExecContext(t.Context(), "insert into t values (1, 'x') on conflict (k) do update set s = ? || ? || s", strings.Repeat("a", 600), strings.Repeat("b", 600))
		sqliteError(t, 18, 18, "string or blob too big", err)
		_, err = db.ExecContext(t.Context(), "insert into t values (9, 'x') on conflict (k) do update set s = ? || ? || s", strings.Repeat("a", 600), strings.Repeat("b", 600))
		sqliteError(t, 18, 18, "string or blob too big", err)
		is.Equal(t, "k INT, s TEXT: 1 a; 2 b", rowsText(t, db, "select * from t"))
		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "update t set s = ? where k = 2", strings.Repeat("c", 600))
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "update t set s = s || s")
		sqliteError(t, 18, 18, "string or blob too big", err)
		is.Equal(t, "k INT, s TEXT: 1 a; 2 "+strings.Repeat("c", 600), rowsText(t, tx, "select * from t"))
		is.NotError(t, tx.Commit())
	})
}

// committedReals of the last commit object of the log of w: each real of each row that it upserts, as
// "real" and its value, with the sign of a zero, in the order of the commit object.
func committedReals(t *testing.T, w *world) []string {
	t.Helper()
	data, _, ok := w.store.Object("db/manifest.json")
	is.True(t, ok)
	m, err := format.ParseManifest(data)
	is.NotError(t, err)
	key := m.Head.String()
	data, _, ok = w.store.Object("db/commits/" + key[:2] + "/" + key)
	is.True(t, ok, key)
	r := format.NewCommitReader(bytes.NewReader(data), m.Head)
	_, err = r.Header()
	is.NotError(t, err)
	var reals []string
	for {
		c, _, err := r.Next()
		if errors.Is(err, io.EOF) {
			return reals
		}
		is.NotError(t, err)
		for _, row := range c.GetUpsertRows().GetRows() {
			for _, v := range row.GetValues() {
				if v.HasReal() {
					reals = append(reals, "real "+strconv.FormatFloat(v.GetReal(), 'g', -1, 64))
				}
			}
		}
	}
}

// sqliteMessage of err, which must be SQLite's error: its message.
func sqliteMessage(t *testing.T, err error) string {
	t.Helper()
	se, ok := errors.AsType[*s4ql.Error](err)
	is.True(t, ok, fmt.Sprint(err))
	return se.Message
}

// typeRefused of err, which must be s4ql's "not supported" of a value of another type than its
// column: its message without the prefix.
func typeRefused(t *testing.T, err error) string {
	t.Helper()
	is.Error(t, s4ql.ErrNotSupported, err)
	return strings.TrimPrefix(err.Error(), "s4ql: not supported: ")
}

func TestConn_parameters(t *testing.T) {
	// ways to run a statement for its rows, and the error of each.
	ways := func(t *testing.T, db *sql.DB, src string, args ...any) map[string]error {
		t.Helper()
		errs := map[string]error{}
		_, errs["exec"] = db.ExecContext(t.Context(), src, args...)
		rows, err := db.QueryContext(t.Context(), src, args...)
		if errs["query"] = err; err == nil {
			for rows.Next() {
			}
			is.NotError(t, rows.Close())
		}
		p, err := db.PrepareContext(t.Context(), src)
		if errs["prepared"] = err; err == nil {
			_, errs["prepared"] = p.ExecContext(t.Context(), args...)
			is.NotError(t, p.Close())
		}
		return errs
	}
	setUp := func(t *testing.T) *sql.DB {
		t.Helper()
		db := newWorld(t).serve(t, "a")
		exec(t, db, "create table p (k int primary key, n int, s text) strict, without rowid")
		exec(t, db, "insert into p values (1, 10, 'a'), (2, 20, 'b'), (3, 30, 'c')")
		return db
	}

	t.Run("should bind numbered and named parameters by position and by name, each to every place that it stands in", func(t *testing.T) {
		db := setUp(t)
		for _, tc := range []struct {
			src  string
			args []any
			want []int64
		}{
			{"select k from p where k > ?2 and n < ?1 order by k", []any{30, 1}, []int64{2}},
			{"select k from p where k >= ?1 and (k > ?1 or n = ?2) order by k", []any{2, 20}, []int64{2, 3}},
			{"select k from p where k = ?1 or k = ?3 order by k", []any{1, 99, 3}, []int64{1, 3}},
			{"select k from p where k >= :k and s <> :s and n >= :k order by k", []any{2, "b"}, []int64{3}},
			{"select k from p where k >= :k and s <> :s and n >= :k order by k", []any{sql.Named("s", "b"), sql.Named("k", 2)}, []int64{3}},
			{"select k from p where k = @K or k = @k order by k", []any{sql.Named("k", 1), sql.Named("K", 3)}, []int64{1, 3}},
			{"select k from p where k = $1 or k = $2 order by k", []any{1, 3}, []int64{1, 3}},
			{"select k from p where s = :s and k in (select k from p where n = :n or s = :s) order by k limit :l", []any{sql.Named("l", 1), sql.Named("n", 5), sql.Named("s", "c")}, []int64{3}},
			// A correlated subquery reads a column of the row between two parameters.
			{"select k from p as x where n = (select max(n) from p as y where y.k <= x.k and y.k > :low) and k <= :high order by k", []any{sql.Named("high", 2), sql.Named("low", 1)}, []int64{2}},
		} {
			is.Equal(t, fmt.Sprint(tc.want), fmt.Sprint(listRows(t, db, tc.src, tc.args...)), tc.src)
			p, err := db.PrepareContext(t.Context(), tc.src)
			is.NotError(t, err)
			rows, err := p.QueryContext(t.Context(), tc.args...)
			is.NotError(t, err)
			var got []int64
			for rows.Next() {
				var k int64
				is.NotError(t, rows.Scan(&k))
				got = append(got, k)
			}
			is.NotError(t, rows.Err())
			is.EqualSlice(t, tc.want, got, tc.src)
			is.NotError(t, p.Close())
		}
	})

	t.Run("should write with numbered and named parameters", func(t *testing.T) {
		db := setUp(t)
		for _, tc := range []struct {
			src  string
			args []any
		}{
			{"insert into p (k, n, s) values (?2, ?2, ?1), (?3, ?2, ?1)", []any{"x", 4, 5}},
			{"insert into p (k, n) values (:k, :n) on conflict (k) do update set n = :n + excluded.k, s = :s where n <> :n", []any{sql.Named("s", "y"), sql.Named("n", 7), sql.Named("k", 4)}},
			{"update p set n = @n, s = coalesce(@s, s) where k = @k", []any{sql.Named("k", 5), sql.Named("n", nil), sql.Named("s", nil)}},
			{"delete from p where k <= $k or n = $k", []any{sql.Named("k", 2)}},
		} {
			_, err := db.ExecContext(t.Context(), tc.src, tc.args...)
			is.NotError(t, err, tc.src)
		}
		is.EqualSlice(t, []string{"3 30 c", "4 11 y", "5 <nil> x"}, listRows(t, db, "select k, n, s from p order by k"))
	})

	t.Run("should refuse arguments that are not one for each parameter, name the parameter or the argument, and run nothing", func(t *testing.T) {
		db := setUp(t)
		a, b, c := sql.Named("a", 1), sql.Named("b", 2), sql.Named("c", 3)
		const plain, numbered, name = "delete from p where k = ? or n = ?", "delete from p where k = ?1 or n = ?2", "delete from p where k = :a or n = :b"
		for _, tc := range []struct {
			src  string
			args []any
			want string
		}{
			{plain, []any{1}, "wrong number of arguments: 1 for a statement with 2 parameters"},
			{numbered, []any{1}, "wrong number of arguments: 1 for a statement with 2 parameters, none for ?2"},
			{numbered, []any{1, 2, 3}, "wrong number of arguments: 3 for a statement with 2 parameters"},
			{"delete from p where k = ?1 or n = ?4", []any{1, 2}, "wrong number of arguments: 2 for a statement with 4 parameters, none for ?4; SQLite counts every number up to the largest, also 2, which no parameter has"},
			{name, []any{1}, "wrong number of arguments: 1 for a statement with 2 parameters, none for :b"},
			{name, nil, "wrong number of arguments: 0 for a statement with 2 parameters, none for :a"},
			{name, []any{1, 2, 3}, "wrong number of arguments: 3 for a statement with 2 parameters"},
			{name, []any{a}, `wrong arguments: no argument named "b" for the parameter :b`},
			{name, []any{b}, `wrong arguments: no argument named "a" for the parameter :a`},
			{name, []any{a, b, c}, `wrong arguments: the argument named "c", and no parameter of that name; the names, whose case counts, are :a, :b`},
			{name, []any{a, sql.Named("B", 2)}, `wrong arguments: the argument named "B", and no parameter of that name; the names, whose case counts, are :a, :b`},
			{name, []any{a, b, a}, `wrong arguments: two arguments named "a"`},
			{name, []any{a, 2}, `wrong arguments: argument 2 has no name, and argument 1 is named "a"; pass every argument by name, or every one by position`},
			{name, []any{1, b}, `wrong arguments: argument 1 has no name, and argument 2 is named "b"; pass every argument by name, or every one by position`},
			{plain, []any{a, b}, `wrong arguments: the argument named "a" for parameters without names; pass the arguments by position, or write :name for each ? of the statement`},
			{numbered, []any{a, b}, `wrong arguments: the argument named "a" for parameters without names; pass the arguments by position, or write :name for each ? of the statement`},
			{"delete from p", []any{a}, `wrong arguments: the argument named "a", and no parameter`},
			// An argument that no column holds is judged after the names.
			{name, []any{a, sql.Named("c", true)}, `wrong arguments: the argument named "c", and no parameter of that name; the names, whose case counts, are :a, :b`},
		} {
			for way, err := range ways(t, db, tc.src, tc.args...) {
				is.Equal(t, "s4ql: "+tc.want, failed(t, err).Error(), way, tc.src)
				is.True(t, !errors.Is(err, s4ql.ErrNotSupported), way, tc.src)
			}
		}
		is.Equal(t, 3, len(listRows(t, db, "select k from p")))
	})

	t.Run("should name a parameter with a name in the message of its argument, and the argument by its name", func(t *testing.T) {
		db := setUp(t)
		for _, tc := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from p where k = :a and s = :b", []any{sql.Named("b", 2), sql.Named("a", 1)}, "argument :b, which is an integer, compared with the column p.s of type TEXT"},
			{"select k from p where k = :a limit :b", []any{sql.Named("b", "x"), sql.Named("a", 1)}, "argument :b, which is text, for LIMIT, which takes an integer from 0"},
			{"select k from p where k = :a limit :b", []any{1, "x"}, "argument :b, which is text, for LIMIT, which takes an integer from 0"},
			{"select k from p where k = ?2 limit ?1", []any{"x", 1}, "argument 1, which is text, for LIMIT, which takes an integer from 0"},
			{"select k + @b from p where k = @a", []any{sql.Named("a", 1), sql.Named("b", "x")}, "argument @b in arithmetic, which is text (at offset 11)"},
			{"insert into p (k, n) values (:k, :n)", []any{sql.Named("n", "x"), sql.Named("k", 9)}, "argument :n, which is text, for the column p.n of type INT"},
			{"update p set n = :n where k = :k", []any{sql.Named("k", 9), sql.Named("n", 1.5)}, "argument :n, which is a real, for the column p.n of type INT"},
			{"update p set n = :n where k = :k", []any{sql.Named("k", math.NaN()), sql.Named("n", 1)}, "argument :k, which is a real that is not a number"},
			{"update p set n = :n where k = :k", []any{sql.Named("k", true), sql.Named("n", 1)}, `the argument named "k" of type bool`},
			{"update p set n = :n where k = :k", []any{sql.Named("n", 1), sql.Named("k", []byte(nil))}, `the argument named "k" of type []byte, which is nil`},
			{"update p set n = :n where k = :k", []any{sql.Named("n", uint64(1<<63)), sql.Named("k", 1)}, `the argument named "n" of type uint64, whose value does not fit a signed 64-bit integer`},
		} {
			for way, err := range ways(t, db, tc.src, tc.args...) {
				is.Equal(t, tc.want, notSupported(t, err), way, tc.src)
			}
		}
	})

	t.Run("should give every statement of a text the arguments that it has the names of, and by position those after the ones before it", func(t *testing.T) {
		db := setUp(t)
		_, err := db.ExecContext(t.Context(), "insert into p (k, n) values (:k, :n); update p set s = :s where k = :k; delete from p where k = 1", sql.Named("s", "z"), sql.Named("k", 9), sql.Named("n", 90))
		is.NotError(t, err)
		_, err = db.ExecContext(t.Context(), "insert into p (k, n) values (:k, :n); insert into p (k, n) values (?2, ?1); delete from p where k = ?", 7, 70, 80, 8, 2)
		is.NotError(t, err)
		is.EqualSlice(t, []string{"3 30 c", "7 70 <nil>", "8 80 <nil>", "9 90 z"}, listRows(t, db, "select k, n, s from p order by k"))

		// A name that no statement has, and one that is given twice, run none of them; a name that a statement lacks
		// ends the text there.
		const text = "delete from p where k = :a; delete from p where k = :b"
		for _, tc := range []struct {
			src  string
			args []any
			want string
			rows int
		}{
			{text, []any{sql.Named("a", 3), sql.Named("b", 7), sql.Named("c", 1)}, `s4ql: wrong arguments: the argument named "c", and no parameter of that name; the names, whose case counts, are :a, :b`, 4},
			{"delete from p where k = :a; update p set k = :b where k = :a", []any{sql.Named("a", 3), sql.Named("c", 1)}, `s4ql: wrong arguments: the argument named "c", and no parameter of that name; the names, whose case counts, are :a, :b`, 4},
			{text, []any{sql.Named("a", 3), sql.Named("b", 7), sql.Named("a", 1)}, `s4ql: wrong arguments: two arguments named "a"`, 4},
			{text, []any{sql.Named("a", 3), 7}, `s4ql: wrong arguments: argument 2 has no name, and argument 1 is named "a"; pass every argument by name, or every one by position`, 4},
			{text, []any{3, 7, 8}, "s4ql: wrong number of arguments: 3 for a text whose 2 statements have 2 parameters", 4},
			{text, []any{sql.Named("a", 3)}, `s4ql: wrong arguments: no argument named "b" for the parameter :b`, 3},
			{text, []any{7}, "s4ql: wrong number of arguments: 1 for a text whose statements up to the one at offset 28 have 2 parameters, none for :b", 2},
			{"delete from p where k = :a; delete from p where k = ?", []any{sql.Named("a", 8)}, `s4ql: wrong arguments: the argument named "a" for parameters without names; pass the arguments by position, or write :name for each ? of the statement`, 1},
			{"delete from p where k = 9; delete from p where k = 1", []any{sql.Named("a", 8)}, `s4ql: wrong arguments: the argument named "a", and no parameter`, 1},
			{"delete from p where k = :a; vacuum", []any{sql.Named("a", 9), sql.Named("other", 1)}, "s4ql: not supported: VACUUM (at offset 28)", 0},
		} {
			_, err := db.ExecContext(t.Context(), tc.src, tc.args...)
			is.Equal(t, tc.want, failed(t, err).Error(), tc.src)
			is.Equal(t, tc.rows, len(listRows(t, db, "select k from p")), tc.src)
		}
	})
}

// listRows of the query src, each as its values with a space between them.
func listRows(t *testing.T, db *sql.DB, src string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), src, args...)
	is.NotError(t, err)
	defer func() { is.NotError(t, rows.Close()) }()
	columns, err := rows.Columns()
	is.NotError(t, err)
	var list []string
	for rows.Next() {
		row := make([]any, len(columns))
		to := make([]any, len(columns))
		for i := range row {
			to[i] = &row[i]
		}
		is.NotError(t, rows.Scan(to...))
		list = append(list, strings.TrimSuffix(fmt.Sprintln(row...), "\n"))
	}
	is.NotError(t, rows.Err())
	return list
}

func TestConn_Raw(t *testing.T) {
	t.Run("should run the calls of the driver's interfaces that database/sql makes no more, as it runs those with a context", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)

		is.NotError(t, conn.Raw(func(driverConn any) error {
			c := driverConn.(driver.Conn)
			tx, err := c.Begin() //nolint:staticcheck // The call is deprecated, and the driver has it.
			is.NotError(t, err)
			is.NotError(t, tx.Rollback())
			_, err = c.Prepare("selec")
			is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())

			insert, err := c.Prepare(insert1)
			is.NotError(t, err)
			is.Equal(t, -1, insert.NumInput())
			res, err := insert.Exec(nil) //nolint:staticcheck // As above.
			is.Equal(t, int64(1), affected(t, res, err))
			_, err = insert.Exec([]driver.Value{int64(1)}) //nolint:staticcheck // As above.
			is.Equal(t, "s4ql: wrong number of arguments: 1 for a statement with 0 parameters", failed(t, err).Error())
			is.NotError(t, insert.Close())

			// The arguments go to the statement by position, with no name.
			insertParameter, err := c.Prepare("insert into t1 (v1) values (?)")
			is.NotError(t, err)
			_, err = insertParameter.Exec([]driver.Value{int64(1)}) //nolint:staticcheck // As above.
			is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
			_, err = insertParameter.Query([]driver.Value{true}) //nolint:staticcheck // As above.
			is.Equal(t, "argument 1 of type bool", notSupported(t, err))
			_, err = insertParameter.Query([]driver.Value{"1"}) //nolint:staticcheck // As above.
			is.Equal(t, "argument 1, which is text, for the column t1.v1 of type INT", notSupported(t, err))
			is.NotError(t, insertParameter.Close())

			query, err := c.Prepare(select1)
			is.NotError(t, err)
			_, err = query.Query([]driver.Value{int64(1)}) //nolint:staticcheck // As above.
			is.Equal(t, "s4ql: wrong number of arguments: 1 for a statement with 0 parameters", failed(t, err).Error())
			rows, err := query.Query(nil) //nolint:staticcheck // As above.
			is.NotError(t, err)
			is.EqualSlice(t, []string{"v1"}, rows.Columns())
			dest := make([]driver.Value, 1)
			is.NotError(t, rows.Next(dest))
			is.Equal(t, driver.Value(int64(1)), dest[0])
			is.Error(t, io.EOF, rows.Next(dest))
			is.NotError(t, rows.Close())
			return query.Close()
		}))
		// The connection goes back to the pool, where its read must be free.
		is.NotError(t, conn.Close())
		readersFree(t, db)
	})
}

// counted opens an instance on a new world, with its cache opened through a VFS that counts the
// files that are open through it, and waits until it serves. A connection to the cache that has
// read it has two files open, the cache and its write-ahead log: the write connection of the
// instance, from its start on, and each reader that has read.
func counted(t *testing.T) (*world, *sql.DB, *faultvfs.VFS) {
	t.Helper()
	w := newWorld(t)
	vfs, err := faultvfs.New()
	is.NotError(t, err)
	// The VFS is closed after the instance, whose cleanup is registered later.
	t.Cleanup(func() { is.NotError(t, vfs.Close()) })
	co := coreOptions()
	co.VFS = vfs.Name()
	db := w.openOn(t, "a", w.client(), co)
	is.NotError(t, db.PingContext(t.Context()))
	return w, db, vfs
}

// rest of the values of the one column of rows, to their end, in ascending order, as [query] gives
// the values of all rows.
func rest(t *testing.T, rows *sql.Rows) []int64 {
	t.Helper()
	vs := []int64{}
	for rows.Next() {
		var v int64
		is.NotError(t, rows.Scan(&v))
		vs = append(vs, v)
	}
	is.NotError(t, rows.Err())
	slices.Sort(vs)
	return vs
}

// from the row that rows is at to their end: the value of the one column of that row and of each
// row after it, in ascending order. A test that has read one row of a query cannot tell which it
// was, the first or the last in the order of the key, so it checks that row with those after it.
func from(t *testing.T, rows *sql.Rows) []int64 {
	t.Helper()
	var v int64
	is.NotError(t, rows.Scan(&v))
	vs := append(rest(t, rows), v)
	slices.Sort(vs)
	return vs
}

func TestReaders(t *testing.T) {
	t.Run("should run a query on each of twenty connections at once, each with a reader of its own and on the state of its start, while writes commit", func(t *testing.T) {
		_, db, vfs := counted(t)
		exec(t, db, t1)
		is.Equal(t, 2, vfs.OpenFiles())

		// Each connection starts its query after one more insert than the connection before it, and
		// has run that insert itself, which opened no reader.
		const n = 20
		var conns []*sql.Conn
		var open []*sql.Rows
		var want []int64
		for k := range n {
			exec(t, db, fmt.Sprint("insert into t1 (v1) values (", k, ")"))
			want = append(want, int64(k))
			is.Equal(t, 2+2*k, vfs.OpenFiles())
			conn, err := db.Conn(t.Context())
			is.NotError(t, err)
			rows, err := conn.QueryContext(t.Context(), select1)
			is.NotError(t, err)
			conns, open = append(conns, conn), append(open, rows)
			is.Equal(t, 2+2*(k+1), vfs.OpenFiles())
		}
		is.Equal(t, n, db.Stats().InUse)

		// A write commits while the twenty reads are open, on one more connection, which opens no
		// reader for it.
		exec(t, db, fmt.Sprint("insert into t1 (v1) values (", n, ")"))
		is.Equal(t, 2+2*n, vfs.OpenFiles())

		for k, rows := range open {
			is.EqualSlice(t, want[:k+1], rest(t, rows))
			is.NotError(t, rows.Close())
		}
		// The rows have ended, and each connection reads again, on the reader that it has, what is
		// committed now.
		want = append(want, n)
		for _, conn := range conns {
			rows, err := conn.QueryContext(t.Context(), select1)
			is.NotError(t, err)
			is.EqualSlice(t, want, rest(t, rows))
			is.NotError(t, rows.Close())
		}
		is.Equal(t, 2+2*n, vfs.OpenFiles())
		for _, conn := range conns {
			is.NotError(t, conn.Close())
		}
		readersFree(t, db)
	})

	t.Run("should open the reader of a connection at its first read, keep it while the pool keeps the connection, and close it when the pool closes the connection", func(t *testing.T) {
		_, db, vfs := counted(t)
		exec(t, db, t1, insert1)
		is.Equal(t, 2, vfs.OpenFiles())

		// A connection that writes, pings, and prepares opens no reader.
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		_, err = conn.ExecContext(t.Context(), "insert into t1 (v1) values (2)")
		is.NotError(t, err)
		is.NotError(t, conn.PingContext(t.Context()))
		prepared, err := conn.PrepareContext(t.Context(), select1)
		is.NotError(t, err)
		_, err = conn.ExecContext(t.Context(), "selec")
		is.True(t, err != nil)
		is.Equal(t, 2, vfs.OpenFiles())

		// Its first read opens one, which it keeps for its later reads.
		for range 3 {
			rows, err := prepared.QueryContext(t.Context())
			is.NotError(t, err)
			is.Equal(t, 4, vfs.OpenFiles())
			is.EqualSlice(t, []int64{1, 2}, rest(t, rows))
			is.NotError(t, rows.Close())
			_, err = conn.ExecContext(t.Context(), select1)
			is.NotError(t, err)
			is.Equal(t, 4, vfs.OpenFiles())
		}
		is.NotError(t, prepared.Close())

		// The pool keeps the connection, and the connection its reader.
		is.NotError(t, conn.Close())
		is.Equal(t, 4, vfs.OpenFiles())
		is.EqualSlice(t, []int64{1, 2}, values(t, db, select1))
		is.Equal(t, 4, vfs.OpenFiles())

		// The pool closes its idle connections, and the reader closes with its connection.
		db.SetMaxIdleConns(0)
		is.Equal(t, 0, db.Stats().OpenConnections)
		is.Equal(t, 2, vfs.OpenFiles())

		// A pool that keeps no idle connection closes each connection after its statement.
		rows, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.Equal(t, 4, vfs.OpenFiles())
		is.EqualSlice(t, []int64{1, 2}, rest(t, rows))
		is.NotError(t, rows.Close())
		is.Equal(t, 2, vfs.OpenFiles())

		// A pool that keeps one idle connection keeps one reader of those of its connections.
		db.SetMaxIdleConns(1)
		all := held(t, db, t.Context)
		is.Equal(t, 2+2*readers, vfs.OpenFiles())
		for _, rows := range all {
			is.NotError(t, rows.Close())
		}
		is.Equal(t, 1, db.Stats().OpenConnections)
		is.Equal(t, 4, vfs.OpenFiles())
		readersFree(t, db)

		is.NotError(t, db.Close())
		is.Equal(t, 0, vfs.OpenFiles())
	})

	t.Run("should close the reader of every connection when the database is closed, under the rows that are open and the connections that are held", func(t *testing.T) {
		w, db, vfs := counted(t)
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")

		// Rows that are open on twelve connections, and a connection that is held with its reader.
		const n = 12
		var open []*sql.Rows
		for range n {
			rows, err := db.QueryContext(t.Context(), select1)
			is.NotError(t, err)
			is.True(t, rows.Next())
			open = append(open, rows)
		}
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		_, err = conn.ExecContext(t.Context(), select1)
		is.NotError(t, err)
		is.Equal(t, 2+2*(n+1), vfs.OpenFiles())

		// The close of the database leaves no connection to the cache, before the application has
		// closed the rows and the connection.
		is.NotError(t, db.Close())
		is.Equal(t, 0, vfs.OpenFiles())
		for _, rows := range open {
			is.True(t, !rows.Next())
			is.True(t, closedError(failed(t, rows.Err())), rows.Err().Error())
			is.NotError(t, rows.Close())
		}
		_, err = conn.QueryContext(t.Context(), select1)
		is.True(t, closedError(failed(t, err)), err.Error())
		is.NotError(t, conn.Close())
		is.Equal(t, 0, vfs.OpenFiles())

		// The lease is released, and the next instance serves from the cache.
		is.EqualSlice(t, []int64{1, 2}, values(t, w.serve(t, "a"), select1))
	})
}

func TestClose(t *testing.T) {
	t.Run("should release the lease, so that the next instance serves without waiting for it to run out", func(t *testing.T) {
		w := newWorld(t)
		first := w.serve(t, "a")
		exec(t, first, t1)
		is.NotError(t, first.Close())
		is.NotError(t, first.Close())

		// The lease of the first lasts an hour.
		second := w.serve(t, "b")
		exec(t, second, insert1)
	})

	t.Run("should prepare a statement on a connection, and close it and the connection, without an error after the close of the database", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		s, err := conn.PrepareContext(t.Context(), "select v1 from t1")
		is.NotError(t, err)
		is.NotError(t, db.Close())
		is.NotError(t, s.Close())
		// The close of the database is no failure: preparing checks the text, and the statement fails
		// when it runs.
		later, err := conn.PrepareContext(t.Context(), "select v1 from t1")
		is.NotError(t, err)
		_, err = later.ExecContext(t.Context())
		is.True(t, closedError(err), fmt.Sprint(err))
		is.NotError(t, later.Close())
		is.NotError(t, conn.Close())
	})

	t.Run("should fail when the lease cannot be released, within the close timeout", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		// The instance tries to release the lease for half of the close timeout. A slower machine
		// makes the close fail too.
		o := w.options("a")
		o.CloseTimeout = 100 * time.Millisecond
		db, err := s4ql.OpenStore(t.Context(), w.host, s, o, coreOptions())
		is.NotError(t, err)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)

		s.down(true)
		err = failed(t, db.Close())
		is.True(t, strings.HasPrefix(err.Error(), "s4ql: close: the lease is not released"), err.Error())
		is.True(t, !errors.Is(err, s4ql.ErrStopped) && !errors.Is(err, s4ql.ErrNotServing), err.Error())

		// The database is closed all the same.
		_, err = db.ExecContext(t.Context(), insert1)
		is.Equal(t, "sql: database is closed", failed(t, err).Error())
		is.NotError(t, db.Close())
	})

	t.Run("should close a store that it owns once, after the instance, also when the close fails", func(t *testing.T) {
		for _, fails := range []bool{false, true} {
			w := newWorld(t)
			s := &closing{faulty: faulty{Store: w.client()}}
			o := w.options("a")
			if fails {
				// The close fails at the timeout, which a slower machine cannot change.
				o.CloseTimeout = 100 * time.Millisecond
			}
			db, err := s4ql.OpenOwnedStore(t.Context(), w.host, s, o, coreOptions())
			is.NotError(t, err)
			is.NotError(t, db.PingContext(t.Context()))
			exec(t, db, t1)
			is.Equal(t, int32(0), s.closes.Load())

			// A store that is down makes the release of the lease fail, and so the close.
			s.down(fails)
			err = db.Close()
			is.Equal(t, fails, err != nil, fmt.Sprint(err))
			is.Equal(t, int32(1), s.closes.Load())
			is.NotError(t, db.Close())
			is.Equal(t, int32(1), s.closes.Load())
		}
	})

	t.Run("should close a store that it owns when the instance cannot be opened", func(t *testing.T) {
		w := newWorld(t)
		s := &closing{faulty: faulty{Store: w.client()}}
		o := w.options("a")
		o.CacheDir = ""
		_, err := s4ql.OpenOwnedStore(t.Context(), w.host, s, o, coreOptions())
		is.True(t, err != nil)
		is.Equal(t, int32(1), s.closes.Load())
	})

	t.Run("should commit an insert if and only if it was acknowledged, when the database is closed while writes and queries run in many goroutines", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)

		const writers, queriers = 4, 8
		var mu sync.Mutex
		// acked are the inserts that succeeded.
		acked := map[int64]bool{}
		var count atomic.Int64
		// some is closed once some inserts are acknowledged, and writing once the writers have all
		// returned, so that the test waits for neither if the other does not come.
		some, writing := make(chan struct{}), make(chan struct{})
		var once sync.Once
		// Each goroutine sends one error at the most.
		errs := make(chan error, writers+queriers)
		var writes, all sync.WaitGroup
		for range writers {
			writes.Go(func() {
				for {
					v := count.Add(1)
					_, err := db.ExecContext(t.Context(), fmt.Sprint("insert into t1 (v1) values (", v, ")"))
					if err != nil {
						if !closedError(err) {
							errs <- fmt.Errorf("the insert of %v: %w", v, err)
						}
						return
					}
					mu.Lock()
					acked[v] = true
					n := len(acked)
					mu.Unlock()
					if n >= 5 {
						once.Do(func() { close(some) })
					}
				}
			})
		}
		all.Go(func() {
			writes.Wait()
			close(writing)
		})
		for g := range queriers {
			all.Go(func() {
				// left are the rows that the goroutine has left open, which it closes before its next
				// query, so that it holds one read at the most.
				var left *sql.Rows
				for {
					if left != nil {
						if err := left.Close(); err != nil {
							errs <- fmt.Errorf("the rows of a query: %w", err)
							return
						}
						left = nil
					}
					rows, err := db.QueryContext(t.Context(), select1)
					if err != nil {
						if !closedError(err) {
							errs <- fmt.Errorf("a query: %w", err)
						}
						return
					}
					// The rows come in the order of the key or in its reverse, as the engine draws it for the
					// query.
					var got []int64
					for n := 1; rows.Next(); n++ {
						var v int64
						err := rows.Scan(&v)
						got = append(got, v)
						if err != nil || !inKeyOrder(got) {
							errs <- fmt.Errorf("the rows of a query are not in the order of the key or in its reverse, or cannot be scanned: %v: %w", got, err)
							return
						}
						// Every other goroutine stops early.
						if g%2 == 0 && n == 2 {
							break
						}
					}
					err = rows.Err()
					// Every third leaves its rows open, for the close of the database if it comes now.
					if g%3 == 0 {
						left = rows
					} else {
						err = errors.Join(err, rows.Close())
					}
					if err != nil {
						if !closedError(err) {
							errs <- fmt.Errorf("the rows of a query: %w", err)
						}
						return
					}
				}
			})
		}

		select {
		case <-some:
		case <-writing:
		}
		closeErr := db.Close()
		writes.Wait()
		all.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		is.NotError(t, closeErr)
		is.True(t, len(acked) >= 5, fmt.Sprint(len(acked), " inserts are acknowledged"))

		var want []int64
		for v := range acked {
			want = append(want, v)
		}
		slices.Sort(want)
		is.EqualSlice(t, want, values(t, w.serve(t, "b"), select1))
	})

	t.Run("should end the rows that goroutines read while the database is closed, each at its last row or with the error of an instance that was closed", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		for i := range 50 {
			exec(t, db, fmt.Sprint("insert into t1 (v1) values (", i, ")"))
		}

		var wg sync.WaitGroup
		// Each goroutine sends one error at the most.
		errs := make(chan error, readers)
		for range readers {
			rows, err := db.QueryContext(t.Context(), select1)
			is.NotError(t, err)
			wg.Go(func() {
				n := 0
				for rows.Next() {
					n++
				}
				err := errors.Join(rows.Err(), rows.Close())
				switch {
				case err == nil && n != 50:
					errs <- fmt.Errorf("the rows ended without an error after %v of 50 rows", n)
				case err != nil && (!errors.Is(err, s4ql.ErrStopped) || errors.Is(err, driver.ErrBadConn)):
					errs <- fmt.Errorf("the rows of a query: %w", err)
				}
			})
		}
		is.NotError(t, db.Close())
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	})

	t.Run("should refuse a query that comes while the close closes the rows that are open, before the instance has stopped", func(t *testing.T) {
		w := newWorld(t)
		h := &rowHost{Free: w.host}
		db, err := s4ql.OpenStore(t.Context(), h, w.client(), w.options("a"), coreOptions())
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()

		// A Next that waits between two rows, which the close waits for before it closes the rows,
		// and so before it closes the instance.
		rows, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.True(t, rows.Next())
		reached, gate := make(chan struct{}), make(chan struct{})
		h.at(func() {
			h.at(nil)
			close(reached)
			<-gate
		})
		read := make(chan error, 1)
		go func() {
			for rows.Next() {
			}
			read <- errors.Join(rows.Err(), rows.Close())
		}()
		<-reached
		closed := make(chan error, 1)
		go func() { closed <- db.Close() }()

		// Queries on the connection that the application holds succeed until the close has begun,
		// and are refused from then on. The bound is far above what the close needs to begin.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for {
			r, err := conn.QueryContext(ctx, select1)
			if err != nil {
				is.Error(t, s4ql.ErrStopped, failed(t, err))
				is.Equal(t, "s4ql: the instance has stopped: closed", err.Error())
				break
			}
			is.NotError(t, r.Close())
		}
		// The refused query left no rows open on the connection, so the next is refused alike, and not
		// for the rows of the one before.
		_, err = conn.QueryContext(ctx, select1)
		is.Equal(t, "s4ql: the instance has stopped: closed", failed(t, err).Error())
		// The instance has not stopped: the refusal is the connector's.
		is.NotError(t, conn.PingContext(t.Context()))

		close(gate)
		is.NotError(t, <-closed)
		if err := <-read; err != nil {
			is.Error(t, s4ql.ErrStopped, failed(t, err))
		}
		is.Error(t, s4ql.ErrStopped, failed(t, conn.PingContext(t.Context())))
	})

	t.Run("should commit no insert whose commit waits in the store while the database closes, whether it goes on during the close or after the close has timed out", func(t *testing.T) {
		for _, after := range []bool{false, true} {
			// The clocks are fake, so the close times out only when nothing else can happen.
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				s := &faulty{Store: w.client()}
				db := w.openOn(t, "a", s, coreOptions())
				is.NotError(t, db.PingContext(t.Context()))
				exec(t, db, t1)

				// The insert uploads its commit object and waits there, before the manifest swap.
				reached, gate := make(chan struct{}), make(chan struct{})
				s.beforeCreate(func() {
					close(reached)
					<-gate
				})
				inserted := make(chan error, 1)
				go func() {
					_, err := db.ExecContext(t.Context(), insert1)
					inserted <- err
				}()
				<-reached

				var closeErr error
				if after {
					closeErr = db.Close()
					close(gate)
				} else {
					closed := make(chan error, 1)
					go func() { closed <- db.Close() }()
					// The close has stopped the instance and waits for the insert.
					synctest.Wait()
					close(gate)
					closeErr = <-closed
				}
				err := <-inserted
				is.Error(t, s4ql.ErrStopped, failed(t, err))
				is.True(t, !errors.Is(err, s4ql.ErrOutcomeUnknown), err.Error())
				if after {
					is.True(t, strings.HasPrefix(failed(t, closeErr).Error(), "s4ql: close: a call still uses the cache"), closeErr.Error())
				} else {
					is.NotError(t, closeErr)
				}

				// The lease is released either way. The cache is closed when the insert has ended, which
				// the world checks when the test ends.
				is.EqualSlice(t, []int64{}, values(t, w.serve(t, "b"), select1))
			})
		}
	})

	t.Run("should close the rows of a connection while the database is closed, beside statements on the connection", func(t *testing.T) {
		closeBeside(t, func(t *testing.T, db *sql.DB) (*sql.Rows, func() (bool, error), func() error) {
			conn, err := db.Conn(t.Context())
			is.NotError(t, err)
			rows, err := conn.QueryContext(t.Context(), select1)
			is.NotError(t, err)
			// A write, which needs no reader and runs beside the rows, and a query, which needs the
			// reader of the connection, by turns, with a new key for each write.
			n := 3
			statement := func() (bool, error) {
				n++
				var err error
				if n%2 == 0 {
					_, err = conn.ExecContext(t.Context(), "insert into t1 (v1) values (?)", n)
				} else {
					var r *sql.Rows
					if r, err = conn.QueryContext(t.Context(), select1); err == nil {
						err = r.Close()
					}
				}
				switch {
				case err == nil:
					return true, nil
				case closedError(err):
					return false, nil
				case errors.Is(err, s4ql.ErrNotSupported) && strings.Contains(err.Error(), "whose rows of an earlier query are open"):
					return true, nil
				}
				return false, err
			}
			return rows, statement, conn.Close
		})
	})

	t.Run("should hand the connection to a statement that comes while the close of the database closes rows of the connection, and answer it as closed", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		h := &turnHost{Free: w.host}
		db := openLogged(t, w, h, log)
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		rows, err := conn.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.True(t, rows.Next())

		// The close of the rows ends the loop over them, whose task logs the event of the query
		// while the close holds the connection: the log holds the close there until the statement
		// waits for the connection.
		held, release := make(chan struct{}), make(chan struct{})
		log.at(func() {
			log.at(nil)
			close(held)
			<-release
		})
		closedDB := make(chan error, 1)
		go func() { closedDB <- db.Close() }()
		<-held

		waits := make(chan struct{})
		h.at(func() {
			h.at(nil)
			close(waits)
		})
		answered := make(chan error, 1)
		go func() {
			var v int64
			answered <- conn.QueryRowContext(t.Context(), select1).Scan(&v)
		}()
		<-waits
		is.Equal(t, int64(0), h.spare.Load(), "the statement did not wait for the close of the rows")
		close(release)

		// The close of the rows hands the connection to the statement, which then runs on an
		// instance that is closing.
		err = <-answered
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		is.Equal(t, "s4ql: the instance has stopped: closed", err.Error())
		is.NotError(t, <-closedDB)
		is.True(t, !rows.Next())
		is.Error(t, s4ql.ErrStopped, failed(t, rows.Err()))
		is.NotError(t, rows.Close())
		is.NotError(t, conn.Close())
	})

	t.Run("should free the connection when the close of rows that the close of the database left to a statement panics, and raise the panic", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, t1, insert1)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		// No loop reads the rows, so their close logs the event of the query on the goroutine that
		// closes them.
		rows, err := conn.QueryContext(t.Context(), select1)
		is.NotError(t, err)

		// The log holds the insert at its event, while it holds the connection, so that the close
		// of the database leaves the close of the rows to it. The close of the rows panics.
		held, release := make(chan struct{}), make(chan struct{})
		log.at(func() {
			log.at(nil)
			log.arm(true)
			close(held)
			<-release
		})
		raised := make(chan any, 1)
		go func() {
			defer func() { raised <- recover() }()
			_, _ = conn.ExecContext(t.Context(), "insert into t1 (v1) values (2)")
		}()
		<-held
		is.NotError(t, db.Close())
		close(release)
		is.Equal(t, any(errPanic), <-raised)
		log.arm(false)

		// Neither the rows nor the connection are held.
		is.True(t, !rows.Next())
		is.Error(t, s4ql.ErrStopped, failed(t, rows.Err()))
		is.NotError(t, rows.Close())
		is.NotError(t, conn.Close())
		is.EqualSlice(t, []int64{1, 2}, values(t, w.serve(t, "b"), select1))
	})

	t.Run("should close the instance when the close of rows by the close of the database panics, log the panic, and give it as an internal error", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, t1, insert1)
		// No loop reads the rows, so their close by the close of the database logs the event of the
		// query on its goroutine. The close of the first of them panics there, and the other closes
		// as usual.
		rows, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		other, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)

		log.at(func() {
			log.at(nil)
			panic(errPanic)
		})
		v, err := closeDB(db)
		is.True(t, v == nil, fmt.Sprint(v))
		is.Equal(t, "s4ql: internal error: the query panicked: a panic of the test", failed(t, err).Error())
		panics := log.lines.of("panic")
		is.Equal(t, 1, len(panics))
		is.True(t, strings.HasPrefix(panics[0], `level=ERROR msg=panic db.prefix=db panic="a panic of the test" stack="goroutine `), panics[0])
		is.EqualSlice(t, []string{"level=INFO msg=close db.prefix=db"}, log.lines.of("close"))

		for _, rows := range []*sql.Rows{rows, other} {
			is.True(t, !rows.Next())
			is.Error(t, s4ql.ErrStopped, failed(t, rows.Err()))
			is.NotError(t, rows.Close())
		}
		// The lease is released, and the cache is closed, which the world checks when the test ends.
		is.EqualSlice(t, []int64{1}, values(t, w.serve(t, "b"), select1))
	})
}

// closeDB is [sql.DB.Close] of db, with the value of a panic in it, if it panicked.
func closeDB(db *sql.DB) (v any, err error) {
	defer func() { v = recover() }()
	return nil, db.Close()
}

// openLogged opens an instance of the world w on the host h with the cache directory "a", which
// logs to log, and waits until it serves.
func openLogged(t *testing.T, w *world, h host.Host, log *panickyLog) *sql.DB {
	t.Helper()
	o := w.options("a")
	o.Logger = slog.New(log.handler())
	db, err := s4ql.OpenStore(t.Context(), h, w.client(), o, coreOptions())
	is.NotError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	is.NotError(t, db.PingContext(t.Context()))
	return db
}

// turnHost is the host of the world, which calls a function of the test when a connection of the
// driver waits for its turn, while one is set.
type turnHost struct {
	*sim.Free
	waits atomic.Pointer[func()]
	// spare counts the waits that found a permit free, of the connections of the host. The one permit of
	// a connection is taken when it is made, so a call that finds one free runs beside the call that it
	// waits for.
	spare atomic.Int64
}

// at a wait for the turn of a connection, call f from now on, or nothing if f is nil. f can set the
// next.
func (h *turnHost) at(f func()) {
	if f == nil {
		h.waits.Store(nil)
		return
	}
	h.waits.Store(&f)
}

func (h *turnHost) NewSemaphore(name string, n int) host.Semaphore {
	s := h.Free.NewSemaphore(name, n)
	if name != "turn of the connection" {
		return s
	}
	turn := &turnSemaphore{Semaphore: s, h: h}
	turn.free.Store(int64(n))
	return turn
}

// turnSemaphore is the semaphore of the turn of a connection on a [turnHost].
type turnSemaphore struct {
	host.Semaphore
	h *turnHost
	// free permits. A release counts before the permit is free, so it is never too low.
	free atomic.Int64
}

func (s *turnSemaphore) Acquire(ctx context.Context) error {
	if f := s.h.waits.Load(); f != nil {
		if s.free.Load() > 0 {
			s.h.spare.Add(1)
		}
		(*f)()
	}
	err := s.Semaphore.Acquire(ctx)
	if err == nil {
		s.free.Add(-1)
	}
	return err
}

func (s *turnSemaphore) Release(ctx context.Context) {
	s.free.Add(1)
	s.Semaphore.Release(ctx)
}

// closeBeside closes a database many times over, each time a new one that holds t1 with three rows,
// while the rows of a query on one of its connections are open, and while another goroutine runs
// statements on that connection. The close of the database closes those rows from its own goroutine,
// as it closes all rows that are open, so under -race the test shows whether that close and the
// statements touch the state of the connection without an order between them. It does not depend on
// how the two goroutines interleave: the race detector sees accesses without an order between them
// whenever they come.
//
// open gives the rows, of a query on the connection, the statement, which runs on the connection
// and gives whether to run it again, and its error, if it is one that the test does not expect, and
// end, which ends what open began. The goroutine runs the statement once before the close begins,
// and then until it is not to run again, and then closes the rows and calls end. Every second time,
// the rows are read up to their first row first, so that the close ends a loop of the engine over
// them; the other times no loop reads them.
func closeBeside(t *testing.T, open func(t *testing.T, db *sql.DB) (rows *sql.Rows, statement func() (bool, error), end func() error)) {
	t.Helper()
	for i := range 20 {
		db := newWorld(t).serve(t, "a")
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)", "insert into t1 (v1) values (3)")
		rows, statement, end := open(t, db)
		if i%2 == 0 {
			is.True(t, rows.Next())
		}
		started, done := make(chan struct{}), make(chan error, 1)
		go func() {
			var err error
			for again, n := true, 0; again && err == nil; n++ {
				again, err = statement()
				if n == 0 {
					close(started)
				}
			}
			done <- errors.Join(err, rows.Close(), end())
		}()
		<-started
		is.NotError(t, db.Close())
		is.NotError(t, <-done)
	}
}

// closedError reports whether err is the error of a statement on a database that is closed: that of
// the instance, or that of database/sql. It is never driver.ErrBadConn.
func closedError(err error) bool {
	if errors.Is(err, driver.ErrBadConn) {
		return false
	}
	return errors.Is(err, s4ql.ErrStopped) && strings.HasSuffix(err.Error(), "the instance has stopped: closed") || err.Error() == "sql: database is closed"
}

func TestStop(t *testing.T) {
	t.Run("should answer every statement and every ping with the stop and its cause, after a local failure of the cache", func(t *testing.T) {
		w := newWorld(t)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		// The VFS is closed after the instance, whose cleanup is registered later.
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		co := coreOptions()
		co.VFS = vfs.Name()
		db := w.openOn(t, "a", w.client(), co)
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")

		// What is open when the instance stops: the rows of a query, the rows of further queries on
		// connections of their own, a connection, and a prepared statement.
		rows, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.True(t, rows.Next())
		more := held(t, db, t.Context)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		prepared, err := db.PrepareContext(t.Context(), "insert into t1 (v1) values (4)")
		is.NotError(t, err)

		// Every write to the write-ahead log of the cache fails from now on. The insert meets the
		// failure: before its commit, and it fails, or in the commit of the cache after the store has
		// taken the commit, and it succeeds. The instance stops either way.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.WAL})
		_, insertErr := db.ExecContext(t.Context(), "insert into t1 (v1) values (3)")
		is.True(t, vfs.Failures() > 0, "no write failed")

		stopped := func(err error) {
			t.Helper()
			is.Error(t, s4ql.ErrStopped, failed(t, err))
			is.True(t, strings.HasPrefix(err.Error(), "s4ql: "), err.Error())
			is.True(t, strings.Contains(err.Error(), "the instance has stopped: local I/O failure"), err.Error())
			_, isSQLite := errors.AsType[*s4ql.Error](err)
			is.True(t, !isSQLite, err.Error())
			is.True(t, !errors.Is(err, s4ql.ErrNotServing) && !errors.Is(err, s4ql.ErrOutcomeUnknown) && !errors.Is(err, s4ql.ErrNotSupported) && !errors.Is(err, s4ql.ErrTooLarge), err.Error())
		}
		if insertErr != nil {
			stopped(insertErr)
		}
		for range 2 {
			_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (5)")
			stopped(err)
			_, err = db.ExecContext(t.Context(), select1)
			stopped(err)
			_, err = db.QueryContext(t.Context(), select1)
			stopped(err)
			stopped(db.QueryRowContext(t.Context(), select1).Scan(new(int64)))
			_, err = db.ExecContext(t.Context(), t1)
			stopped(err)
			_, err = db.ExecContext(t.Context(), "drop table t1")
			stopped(err)
			_, err = prepared.ExecContext(t.Context())
			stopped(err)
			_, err = prepared.QueryContext(t.Context())
			stopped(err)
			_, err = conn.ExecContext(t.Context(), insert1)
			stopped(err)
			_, err = conn.QueryContext(t.Context(), select1)
			stopped(err)
			stopped(conn.PingContext(t.Context()))
			stopped(db.PingContext(t.Context()))
			stopped(db.Ping())
			_, err = db.BeginTx(t.Context(), nil)
			stopped(err)
			_, err = conn.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			stopped(err)
		}
		// The rows that were open fail at their next row, on every connection.
		for _, rows := range append(more, rows) {
			is.True(t, !rows.Next())
			stopped(rows.Err())
			is.NotError(t, rows.Close())
		}

		// What the text alone decides does not depend on the instance.
		_, err = db.ExecContext(t.Context(), "selec")
		is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())
		_, err = db.ExecContext(t.Context(), "")
		notSupported(t, err)
		_, err = db.PrepareContext(t.Context(), "selec")
		is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())
		// A text that passes the check is prepared on the instance, and gets the stop, also with a
		// canceled context.
		_, err = db.PrepareContext(t.Context(), select1)
		stopped(err)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = conn.PrepareContext(canceled, select1)
		stopped(err)

		// What the text and the arguments decide does not either, and a statement with arguments that
		// reaches the instance gets the stop.
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (? ?)", 1)
		is.Equal(t, `near "?": syntax error`, failed(t, err).Error())
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?)", 1, 2)
		is.Equal(t, "s4ql: wrong number of arguments: 2 for a statement with 1 parameter", failed(t, err).Error())
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?)", math.NaN())
		is.Equal(t, "argument 1, which is a real that is not a number", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?)", 6)
		stopped(err)
		// The type of the column needs the instance.
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?)", 1.5)
		stopped(err)

		// Recovery is a normal start: the application closes the database and opens it again, and
		// the insert is there if and only if it was acknowledged.
		is.NotError(t, conn.Close())
		is.NotError(t, db.Close())
		// The close has closed the cache, with the reader of every connection.
		is.Equal(t, 0, vfs.OpenFiles())
		vfs.Fail(faultvfs.Fault{})
		want := []int64{1, 2}
		if insertErr == nil {
			want = append(want, 3)
		}
		is.EqualSlice(t, want, values(t, w.serve(t, "a"), select1))
	})

	t.Run("should stop the instance when the cache cannot be opened for the reader of a connection, as after any local failure of the cache", func(t *testing.T) {
		w, db, vfs := counted(t)
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")
		rows, err := db.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.True(t, rows.Next())

		// The next open of the file of the cache fails, as it does for a process that has no file
		// descriptor left: the first read of a new connection.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Open, Files: faultvfs.MainDB, Times: 1})
		stopped := func(err error) {
			t.Helper()
			is.Error(t, s4ql.ErrStopped, failed(t, err))
			is.True(t, strings.HasPrefix(err.Error(), "s4ql: the instance has stopped: local I/O failure: open a reader: "), err.Error())
		}
		_, err = db.QueryContext(t.Context(), select1)
		stopped(err)
		is.Equal(t, 1, vfs.Failures())

		// The stop is for good, for every connection, though the cache opens again.
		_, err = db.QueryContext(t.Context(), select1)
		stopped(err)
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (3)")
		stopped(err)
		stopped(db.PingContext(t.Context()))
		// The rows that were open fail at their next row.
		is.True(t, !rows.Next())
		stopped(rows.Err())
		is.NotError(t, rows.Close())
		is.Equal(t, 1, vfs.Failures())

		// Recovery is a normal start.
		is.NotError(t, db.Close())
		is.Equal(t, 0, vfs.OpenFiles())
		is.EqualSlice(t, []int64{1, 2}, values(t, w.serve(t, "a"), select1))
	})

	t.Run("should stop the instance when the files of the cache are deleted under it, at the first read of a new connection, and make no empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1, insert1, "insert into t1 (v1) values (2)")
		// A connection that is held has its reader, so the next query takes a new connection.
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		rows, err := conn.QueryContext(t.Context(), select1)
		is.NotError(t, err)
		is.NotError(t, rows.Close())

		dir := filepath.Join(w.dir, "a")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			is.NotError(t, os.Remove(filepath.Join(dir, "cache.db"+suffix)))
		}

		_, err = db.QueryContext(t.Context(), select1)
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		is.Equal(t, "s4ql: the instance has stopped: local I/O failure: open a reader: sqlite: unable to open database file (code 14)", err.Error())
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (3)")
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		_, err = conn.QueryContext(t.Context(), select1)
		is.Error(t, s4ql.ErrStopped, failed(t, err))
		is.Error(t, s4ql.ErrStopped, failed(t, db.PingContext(t.Context())))

		is.NotError(t, conn.Close())
		is.NotError(t, db.Close())
		entries, err := os.ReadDir(dir)
		is.NotError(t, err)
		for _, e := range entries {
			t.Errorf("the file %v is left", e.Name())
		}

		// Recovery is a normal start, which makes a cache and replays the log into it.
		is.EqualSlice(t, []int64{1, 2}, values(t, w.serve(t, "a"), select1))
	})
}

func TestOutcomeUnknown(t *testing.T) {
	t.Run("should say that the outcome of a commit is unknown when the context ends before the store has answered, and never run the statement again", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		db := w.openOn(t, "a", s, coreOptions())
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, t1)

		// The store applies the manifest swap of the commit and loses its answer, the context of the
		// statement ends at that moment, and the store cannot be reached from then on, so the instance
		// cannot find out.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.loseNext(cancel)
		_, err := db.ExecContext(ctx, insert1)
		is.Error(t, s4ql.ErrOutcomeUnknown, failed(t, err))
		is.True(t, strings.HasPrefix(err.Error(), "s4ql: "), err.Error())
		// It matches no other error: every other error means "not committed".
		is.True(t, !errors.Is(err, context.Canceled) && !errors.Is(err, s4ql.ErrNotServing) && !errors.Is(err, s4ql.ErrStopped), err.Error())
		is.True(t, ctx.Err() != nil)

		// The instance serves nothing until it knows.
		_, err = db.QueryContext(t.Context(), select1)
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		_, err = db.ExecContext(t.Context(), insert1)
		is.Error(t, s4ql.ErrNotServing, failed(t, err))

		// It finds out by itself: the statement is committed, once. Had database/sql run it again,
		// as it does after driver.ErrBadConn, the store would have refused the second run, and the
		// error would not have been that of an unknown outcome.
		s.down(false)
		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
		// The commit objects are those of the table and of the one insert.
		is.Equal(t, 2, len(commits(t, w)))
	})
}

// inKeyOrder reports whether the values vs of a key of integers are in the order of the key or in
// its reverse, with none twice: the two orders in which a query without ORDER BY gives the rows that
// it reads by the primary key, forward or backward, as the engine draws it.
func inKeyOrder(vs []int64) bool {
	up, down := true, true
	for i := 1; i < len(vs); i++ {
		up, down = up && vs[i-1] < vs[i], down && vs[i-1] > vs[i]
	}
	return up || down
}

// some values of t1 on db, in the order in which the rows came: the first limit of them, with the
// rows closed after those, or all of them if limit is negative.
func some(ctx context.Context, db *sql.DB, limit int) ([]int64, error) {
	rows, err := db.QueryContext(ctx, select1)
	if err != nil {
		return nil, err
	}
	var got []int64
	for len(got) != limit && rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		got = append(got, v)
	}
	return got, errors.Join(rows.Err(), rows.Close())
}

// commits of the database "db" in the store of w: the keys of its commit objects.
func commits(t *testing.T, w *world) []string {
	t.Helper()
	var keys []string
	for _, key := range w.store.Keys() {
		if key != "db/manifest.json" {
			keys = append(keys, key)
		}
	}
	return keys
}

func TestConcurrent(t *testing.T) {
	t.Run("should run writes and queries from many goroutines, each write once and each query with its rows in the order of the key or in its reverse", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)

		const writers, each = 6, 15
		var wg sync.WaitGroup
		// Each goroutine sends one error at the most.
		errs := make(chan error, 2*writers)
		for g := range writers {
			wg.Go(func() {
				for i := range each {
					if _, err := db.ExecContext(t.Context(), fmt.Sprint("insert into t1 (v1) values (", g*each+i, ")")); err != nil {
						errs <- err
						return
					}
				}
			})
			// As many queries at once as writes, each on a connection of the pool.
			wg.Go(func() {
				for range each {
					// Every other goroutine closes its rows early.
					limit := -1
					if g%2 == 0 {
						limit = 3
					}
					got, err := some(t.Context(), db, limit)
					if err != nil {
						errs <- err
						return
					}
					if !inKeyOrder(got) {
						errs <- fmt.Errorf("the rows of a query are not in the order of the key or in its reverse: %v", got)
						return
					}
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}

		want := make([]int64, writers*each)
		for i := range want {
			want[i] = int64(i)
		}
		is.EqualSlice(t, want, values(t, db, select1))
		readersFree(t, db)
	})
}

// statementEvents records the outcome and the text of each event of a statement of the engine.
type statementEvents struct {
	mu     sync.Mutex
	events []string
}

func (h *statementEvents) Enabled(context.Context, slog.Level) bool { return true }
func (h *statementEvents) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *statementEvents) WithGroup(string) slog.Handler            { return h }

func (h *statementEvents) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "statement" {
		return nil
	}
	var sql, outcome string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "statement.sql":
			sql = a.Value.String()
		case "outcome":
			outcome = a.Value.String()
		}
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, outcome+": "+sql)
	return nil
}

func TestExec_several(t *testing.T) {
	t.Run("should run the statements of a text one after another, each committed by itself, and keep them after a restart with an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		// goqite's schema, as far as s4ql runs it: a table, and an index on it.
		schema := "create table goqite (\n  id text primary key,\n  queue text not null,\n  body blob not null\n) strict, without rowid;\n\n" +
			"-- The index of the receive.\ncreate index goqite_queue_idx on goqite (queue);\n"
		res, err := db.ExecContext(t.Context(), schema)
		is.Equal(t, int64(0), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "insert into goqite (id, queue, body) values (?, ?, ?);\ninsert into goqite (id, queue, body) values (?, 'q', x'02')",
			"m1", "q", []byte{1}, "m2")
		is.Equal(t, int64(1), affected(t, res, err))
		is.EqualSlice(t, []string{
			"create table goqite (\n  id text primary key,\n  queue text not null,\n  body blob not null\n) strict, without rowid;",
			"create index goqite_queue_idx on goqite (queue);",
			`insert into goqite (id, queue, body) values (?, ?, ?);`,
			`insert into goqite (id, queue, body) values (?, 'q', x'02')`,
		}, annotations(t, w))
		is.Equal(t, 4, len(commits(t, w)))
		want := rowsText(t, db, "select id, queue, body from goqite where queue = 'q' order by id")
		is.NotError(t, db.Close())

		db = w.serve(t, "b")
		is.Equal(t, want, rowsText(t, db, "select id, queue, body from goqite where queue = 'q' order by id"))
	})

	t.Run("should keep the statements before one that fails, committed, run none after it, and give the error of the one that failed", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		_, err := db.ExecContext(t.Context(), t1+"; "+insert1+"; "+insert1+"; insert into t1 (v1) values (2)")
		e, ok := errors.AsType[*s4ql.Error](failed(t, err))
		is.True(t, ok)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", e.Message)
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (3); selec; insert into t1 (v1) values (4)")
		e, ok = errors.AsType[*s4ql.Error](failed(t, err))
		is.True(t, ok)
		is.Equal(t, `near "selec": syntax error`, e.Message)
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (5); begin; insert into t1 (v1) values (6)")
		is.Equal(t, "BEGIN (at offset 32)", notSupported(t, err))
		is.EqualSlice(t, []int64{1, 3, 5}, values(t, db, select1))
		is.NotError(t, db.Close())

		db = w.serve(t, "b")
		is.EqualSlice(t, []int64{1, 3, 5}, values(t, db, select1))
	})

	t.Run("should run the statements in a transaction as statements of it, keep those before one that fails in it, and undo them all with a roll back", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), insert1+"; "+insert1+"; insert into t1 (v1) values (2)")
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.EqualSlice(t, []int64{1}, values(t, tx, select1))
		is.NotError(t, tx.Rollback())
		is.EqualSlice(t, []int64{}, values(t, db, select1))

		tx, err = db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), insert1+"; insert into t1 (v1) values (2)")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into t1 (v1) values (3); "+insert1)
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		is.NotError(t, tx.Commit())
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, db, select1))
		is.EqualSlice(t, []string{t1, insert1 + ";", "insert into t1 (v1) values (2)", "insert into t1 (v1) values (3);"}, annotations(t, w))
	})

	t.Run("should give each statement the arguments of its parameters in order, refuse more arguments before any statement runs, and too few at the statement that lacks them", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		_, err := db.ExecContext(t.Context(), "insert into t1 (v1) values (?); update t1 set v1 = ? where v1 = ?; insert into t1 (v1) values (?)", 1, 2, 1, 3)
		is.NotError(t, err)
		is.EqualSlice(t, []int64{2, 3}, values(t, db, select1))

		two := "insert into t1 (v1) values (?); insert into t1 (v1) values (?)"
		_, err = db.ExecContext(t.Context(), two, 4, 5, 6)
		is.Equal(t, "s4ql: wrong number of arguments: 3 for a text whose 2 statements have 2 parameters", failed(t, err).Error())
		_, err = db.ExecContext(t.Context(), two, 4)
		is.Equal(t, "s4ql: wrong number of arguments: 1 for a text whose statements up to the one at offset 32 have 2 parameters", failed(t, err).Error())
		is.EqualSlice(t, []int64{2, 3, 4}, values(t, db, select1))

		// An argument that s4ql does not support runs nothing, after the errors that come before any
		// statement runs.
		_, err = db.ExecContext(t.Context(), two, 5, true)
		is.Equal(t, "argument 2 of type bool", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?); selec", 5, true)
		is.Equal(t, "argument 2 of type bool", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), two, true)
		is.Equal(t, "argument 1 of type bool", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?); selec", true)
		is.Equal(t, "space after a statement that SQLite reads as part of a token (at offset 31)", notSupported(t, err))
		_, err = db.ExecContext(t.Context(), two, 5, true, 6)
		is.Equal(t, "s4ql: wrong number of arguments: 3 for a text whose 2 statements have 2 parameters", failed(t, err).Error())
		is.EqualSlice(t, []int64{2, 3, 4}, values(t, db, select1))

		// More arguments than parameters run the statements before one that s4ql refuses, which may
		// take them.
		_, err = db.ExecContext(t.Context(), "insert into t1 (v1) values (?); selec", 5, 6)
		is.Equal(t, `near "selec": syntax error`, failed(t, err).Error())
		is.EqualSlice(t, []int64{2, 3, 4, 5}, values(t, db, select1))
	})

	t.Run("should give SQLite's count of changes after the last statement that sets it, also after a statement that sets none", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		run := func(query string) int64 {
			t.Helper()
			res, err := conn.ExecContext(t.Context(), query)
			return affected(t, res, err)
		}
		is.Equal(t, int64(0), run(t1+"; "+select1))
		is.Equal(t, int64(1), run(insert1+"; insert into t1 (v1) values (2); delete from t1 where v1 = 2"))
		is.Equal(t, int64(1), run("insert into t1 (v1) values (2); create table t2 (v1 int primary key) strict, without rowid; "+select1))
		// mattn/go-sqlite3 gives 0 for these two, for the empty statement at the end.
		is.Equal(t, int64(1), run("insert into t1 (v1) values (3); -- c"))
		is.Equal(t, int64(1), run("insert into t1 (v1) values (4);;"))
		is.Equal(t, int64(4), run("update t1 set v1 = v1 + 10 returning v1; "+select1))
		// mattn gives the count of the statement before a last statement with RETURNING, 1.
		is.Equal(t, int64(5), run("insert into t1 (v1) values (5); delete from t1 returning v1"))
		is.Equal(t, int64(5), run("drop table t2"))
	})

	t.Run("should refuse several statements in Query, QueryRow, and Prepare, and run a prepared statement that a comment follows", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		src := insert1 + "; insert into t1 (v1) values (2)"
		_, err := db.QueryContext(t.Context(), src)
		is.Equal(t, "second statement (at offset 32)", notSupported(t, err))
		var v int64
		err = db.QueryRowContext(t.Context(), select1+"; "+select1).Scan(&v)
		is.Equal(t, "second statement (at offset 18)", notSupported(t, err))
		_, err = db.PrepareContext(t.Context(), src)
		is.Equal(t, "second statement (at offset 32)", notSupported(t, err))
		is.EqualSlice(t, []int64{}, values(t, db, select1))

		// A prepared statement runs its one statement, as mattn's does, whatever comment follows it.
		prepared, err := db.PrepareContext(t.Context(), insert1+"; /* ")
		is.NotError(t, err)
		_, err = prepared.ExecContext(t.Context())
		is.NotError(t, err)
		is.NotError(t, prepared.Close())
		is.EqualSlice(t, []int64{1}, values(t, db, select1))
	})

	t.Run("should refuse a text whose spaces mattn/go-sqlite3 and SQLite read differently, before any statement runs", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, t1)
		for src, want := range map[string]string{
			insert1 + ";\u00a0insert into t1 (v1) values (2)":  "space after a statement that SQLite reads as part of a token (at offset 31)",
			insert1 + ";\vinsert into t1 (v1) values (2)":      "space after a statement that SQLite reads as part of a token (at offset 31)",
			insert1 + "; insert into t1 (v1) values (2)\u00a0": "space at the end of the text that SQLite reads as part of a token (at offset 62)",
			insert1 + "; /* ": "space at the end of the text that SQLite reads as part of a token (at offset 34)",
		} {
			_, err := db.ExecContext(t.Context(), src)
			is.Equal(t, want, notSupported(t, err), src)
		}
		is.EqualSlice(t, []int64{}, values(t, db, select1))
	})

	t.Run("should log an event for each statement, with the text of its part, as if it ran alone", func(t *testing.T) {
		w := newWorld(t)
		h := &statementEvents{}
		o := w.options("a")
		o.Logger = slog.New(h)
		db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
		is.NotError(t, err)
		defer func() { is.NotError(t, db.Close()) }()
		is.NotError(t, db.PingContext(t.Context()))
		_, err = db.ExecContext(t.Context(), t1+";\n"+insert1+"; "+insert1+"; insert into t1 (v1) values (2)")
		is.Equal(t, "UNIQUE constraint failed: t1.v1", failed(t, err).Error())
		h.mu.Lock()
		defer h.mu.Unlock()
		is.EqualSlice(t, []string{"ok: " + t1 + ";", "ok: \n" + insert1 + ";", "sqlite_error:  " + insert1 + ";"}, h.events)
	})
}

func TestUpsert(t *testing.T) {
	const (
		table = "create table settings (key text primary key, value text not null, version int not null default 1) strict, without rowid"
		set   = "insert into settings (key, value) values (?, ?) on conflict (key) do update set value = excluded.value, version = version + 1 returning key, value, version"
	)

	t.Run("should insert, update, and do nothing through Exec, Query, Prepare, a transaction, and several statements in one Exec, and replay into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table)
		is.Equal(t, "key TEXT, value TEXT, version INT: theme dark 1", rowsText(t, db, set, "theme", "dark"))
		is.Equal(t, "key TEXT, value TEXT, version INT: theme light 2", rowsText(t, db, set, "theme", "light"))

		res, err := db.ExecContext(t.Context(), "insert into settings (key, value) values (?, ?) on conflict (key) do nothing", "theme", "blue")
		is.Equal(t, int64(0), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('lang', 'da') on conflict (key) do update set value = excluded.value where value != excluded.value")
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('lang', 'da') on conflict (key) do update set value = excluded.value where value != excluded.value")
		is.Equal(t, int64(0), affected(t, res, err))

		p, err := db.PrepareContext(t.Context(), set)
		is.NotError(t, err)
		var key, value string
		var version int64
		is.NotError(t, p.QueryRowContext(t.Context(), "theme", "green").Scan(&key, &value, &version))
		is.Equal(t, "theme green 3", fmt.Sprint(key, " ", value, " ", version))

		// In a transaction, which its roll back takes back.
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		is.NotError(t, tx.StmtContext(t.Context(), p).QueryRowContext(t.Context(), "theme", "red").Scan(&key, &value, &version))
		is.Equal(t, "theme red 4", fmt.Sprint(key, " ", value, " ", version))
		is.NotError(t, tx.Rollback())
		is.NotError(t, p.Close())

		// Several statements in one Exec, which counts the changes of the last.
		res, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('a', '1') on conflict (key) do nothing; "+
			"insert into settings (key, value) values ('a', '2') on conflict (key) do update set value = excluded.value || value")
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "value TEXT: 21", rowsText(t, db, "select value from settings where key = 'a'"))

		// Text in DO UPDATE, prepared, with an argument.
		p, err = db.PrepareContext(t.Context(), "insert into settings (key, value) values (?, 'x') on conflict (key) do update set value = 'm_' || lower(hex(?)) where lower(value) != 'm_ab' returning value")
		is.NotError(t, err)
		is.NotError(t, p.QueryRowContext(t.Context(), "a", []byte{0xab}).Scan(&value))
		is.Equal(t, "m_ab", value)
		is.Equal(t, sql.ErrNoRows, p.QueryRowContext(t.Context(), "a", []byte{0xab}).Scan(&value))
		is.NotError(t, p.Close())

		res, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('a', '1') on conflict (key) do nothing; "+
			"insert into settings (key, value) values ('a', '2') on conflict (key) do update set value = excluded.value")
		is.Equal(t, int64(1), affected(t, res, err))

		want := "key TEXT, value TEXT, version INT: a 2 1; lang da 1; theme green 3"
		is.Equal(t, want, rowsText(t, db, "select * from settings"))
		notes := annotations(t, w)
		is.Equal(t, `insert into settings (key, value) values ('a', '2') on conflict (key) do update set value = excluded.value`, notes[len(notes)-1])

		// Another instance, with an empty cache, replays the upserts.
		is.NotError(t, db.Close())
		other := w.serve(t, "b")
		is.Equal(t, want, rowsText(t, other, "select * from settings"))
	})

	t.Run("should fail as SQLite does for a target that is not the key, refuse a value of another type, and change nothing", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, "insert into settings (key, value) values ('theme', 'dark')")
		_, err := db.ExecContext(t.Context(), "insert into settings (key, value) values ('theme', 'x') on conflict (value) do nothing")
		is.Equal(t, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", fmt.Sprint(err))
		_, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('theme', 'x') on conflict (key) do update set version = excluded.value")
		is.Error(t, s4ql.ErrNotSupported, err)
		_, err = db.ExecContext(t.Context(), "insert into settings (key, value) values ('theme', 'x') on conflict (key) do update set value = excluded.version || value")
		is.Equal(t, "s4ql: not supported: column of type INT in a concatenation (at offset 96)", fmt.Sprint(err))
		is.Equal(t, "key TEXT, value TEXT, version INT: theme dark 1", rowsText(t, db, "select * from settings"))
	})
}

func TestInsertRows(t *testing.T) {
	const table = "create table sites (id int primary key, url text not null, up int not null default 1) strict, without rowid"

	t.Run("should insert several rows through Exec, Query, Prepare, a transaction, and several statements in one Exec, and replay into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table)
		res, err := db.ExecContext(t.Context(), "insert into sites (id, url) values (?, ?), (?, ?), (3, 'c')", 1, "a", 2, "b")
		is.Equal(t, int64(3), affected(t, res, err))
		is.Equal(t, "id INT, up INT: 4 1; 5 0", rowsText(t, db, "insert into sites (url, id, up) values ('d', 4, 1), ('e', ?, 0) returning id, up", 5))

		p, err := db.PrepareContext(t.Context(), "insert into sites (id, url) values (?, ?), (?, ?) on conflict (id) do update set url = excluded.url, up = up + 1")
		is.NotError(t, err)
		res, err = p.ExecContext(t.Context(), 6, "f", 6, "g")
		is.Equal(t, int64(2), affected(t, res, err))

		// A row that fails takes back its statement and not its transaction.
		tx := begin(t, db, nil)
		res, err = tx.StmtContext(t.Context(), p).ExecContext(t.Context(), 7, "h", 8, "i")
		is.Equal(t, int64(2), affected(t, res, err))
		_, err = tx.ExecContext(t.Context(), "insert into sites (id, url) values (9, 'j'), (1, 'k')")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: sites.id", err)
		_, err = tx.ExecContext(t.Context(), "insert into sites (id, url) values (9, 'j'), (10, ?)", nil)
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: sites.url", err)
		is.NotError(t, tx.Commit())
		is.NotError(t, p.Close())

		res, err = db.ExecContext(t.Context(), "insert into sites (id, url) values (11, 'l'); insert into sites (id, url) values (11, 'm'), (12, 'n') on conflict (id) do nothing")
		is.Equal(t, int64(1), affected(t, res, err))

		_, err = db.ExecContext(t.Context(), "insert into sites (id, url) values (13, 'o'), (14)")
		sqliteError(t, 1, 1, "all VALUES must have the same number of terms", err)
		_, err = db.ExecContext(t.Context(), "insert into sites (id, url) values (13, 'o'), (14, 5)")
		is.Error(t, s4ql.ErrNotSupported, err)

		want := "id INT, url TEXT, up INT: 1 a 1; 11 l 1; 12 n 1; 2 b 1; 3 c 1; 4 d 1; 5 e 0; 6 g 2; 7 h 1; 8 i 1"
		is.Equal(t, want, rowsText(t, db, "select * from sites"))
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from sites"))
	})
}

func TestValues(t *testing.T) {
	const table = "create table users (id text primary key, created int not null, email text not null, n int, at text not null default current_timestamp) strict, without rowid"

	t.Run("should compute the values of an insert as SQLite does, through Exec, Query, Prepare, and a transaction, and replay them into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table)
		o := newOracle(t, table)
		const src = "insert into users (id, created, email, n) values ('u_' || ?, ? * 1000, lower(?), ? + 1), (lower(hex(?)), 7 / 2, 'x' || 'y', -?) on conflict (id) do update set email = excluded.email || '!', n = excluded.n returning id, created, email, n"
		p, err := db.PrepareContext(t.Context(), src)
		is.NotError(t, err)
		for _, args := range [][]any{
			{"1", int64(5), "ANN@EXAMPLE.COM", int64(1), []byte{0xab}, int64(2)},
			{"2", int64(6), "Bob@example.com", nil, []byte{0xab}, int64(math.MaxInt64)},
		} {
			want, se := o.rows(t, src, args...)
			is.True(t, se == nil)
			got, err := rowsInOrder(t, preparedQuerier{p}, src, args...)
			is.NotError(t, err)
			is.EqualSlice(t, slices.Sorted(slices.Values(want)), slices.Sorted(slices.Values(got)))
		}
		is.NotError(t, p.Close())

		// The time and the random bytes are the host's, and each of them is of its column's type.
		res, err := db.ExecContext(t.Context(), "insert into users (id, created, email) values ('m_' || lower(hex(randomblob(16))), unixepoch(), current_timestamp), ('m_' || lower(hex(randomblob(16))), unixepoch(), datetime('now'))")
		is.Equal(t, int64(2), affected(t, res, err))
		is.Equal(t, "count(*) INT, count(distinct) INT: 2 1", "count(*) INT, count(distinct) INT: "+orderedText(t, db, "select count(*), max(created) - min(created) + 1 from users where id > 'm_' and id < 'n' and email = at"))

		// A row that fails takes back its statement, and not its transaction.
		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "insert into users (id, created, email) values ('t_' || ?, 1 + 1, 'z')", "1")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into users (id, created, email) values ('t_' || 2, 1, 'z')")
		is.Error(t, s4ql.ErrNotSupported, err)
		_, err = tx.ExecContext(t.Context(), "insert into users (id, created, email) values ('t_2', 1, 'z'), ('t_3', 1 / ?, 'z')", 0)
		is.Error(t, s4ql.ErrEvaluation, err)
		is.Equal(t, "s4ql: division by zero in / (at offset 71)", err.Error())
		_, err = tx.ExecContext(t.Context(), "insert into users (id, created, email) values ('t_2', ? + 1, 'z')", nil)
		sqliteError(t, 19, 1299, "NOT NULL constraint failed: users.created", err)
		is.NotError(t, tx.Commit())
		is.Equal(t, "id TEXT, created INT: t_1 2", rowsText(t, db, "select id, created from users where id > 't' and id < 'u'"))

		_, err = db.ExecContext(t.Context(), "insert into users (id, created, email) values ('a', created + 1, 'z')")
		sqliteError(t, 1, 1, "no such column: created", err)

		want := rowsText(t, db, "select * from users")
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select * from users"))
	})
}

// orderedText of the rows of the query src on db with args, which must succeed: each row as its
// values, in the order that the query gives them.
func orderedText(t *testing.T, db querier, src string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), src, args...)
	is.NotError(t, err, src)
	columns, err := rows.Columns()
	is.NotError(t, err)
	var rs []string
	for rows.Next() {
		vs := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range vs {
			dest[i] = &vs[i]
		}
		is.NotError(t, rows.Scan(dest...))
		rs = append(rs, strings.TrimSuffix(fmt.Sprintln(vs...), "\n"))
	}
	is.NotError(t, rows.Err())
	is.NotError(t, rows.Close())
	return strings.Join(rs, "; ")
}

// preparedQuerier queries the prepared statement s, whatever the text of the query.
type preparedQuerier struct{ s *sql.Stmt }

// QueryContext of the prepared statement with args.
func (p preparedQuerier) QueryContext(ctx context.Context, _ string, args ...any) (*sql.Rows, error) {
	return p.s.QueryContext(ctx, args...)
}

func TestSelectList(t *testing.T) {
	const (
		table = "create table items (k int primary key, n int, r real, s text, b blob) strict, without rowid"
		one   = "insert into items values (1, 10, 1.5, 'Ab', x'01ff')"
		two   = "insert into items values (2, -3, -0.5, 'c', x'')"
		three = "insert into items values (3, null, null, null, null)"
	)

	t.Run("should give the alias, the name of the column, or SQLite's name of an expression as the name of each column, with the declared type of a column and none of an expression", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one, two, three)
		is.Equal(t, "m , lower(s) , k INT, key INT, k INT, n INT, r REAL, s TEXT, b BLOB, r  *  2 : "+
			"11 ab 1 1 1 10 1.5 Ab [1 255] 3; <nil> <nil> 3 3 3 <nil> <nil> <nil> <nil> <nil>",
			rowsText(t, db, "select n + 1 as m, lower(s), k, k as key, *, r  *  2 from items where k <> ?", 2))
		is.Equal(t, "n INT, n , N TEXT: -3 -2 c; 10 11 Ab; <nil> <nil> <nil>", rowsText(t, db, "select n, n + 1 as n, s as N from items"))
		is.Equal(t, "k INT, x : 1 Ab!; 2 c!; 3 <nil>", rowsText(t, db, "select k, s || '!' as x from items"))
	})

	t.Run("should scan a value of each type, NULL, and a parameter of each type from the select list, numbered before those of the WHERE", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one, two, three)
		var (
			i, p    int64
			f       float64
			s, h    string
			b, pb   []byte
			null    sql.NullString
			ps      string
			nothing any
		)
		row := db.QueryRowContext(t.Context(), "select n * 2, r / 2, s || 'x', hex(b), b, null, ? + 1, ?, ?, ? from items where k = ?", 41, []byte{7}, "q", nil, 1)
		is.NotError(t, row.Scan(&i, &f, &s, &h, &b, &null, &p, &pb, &ps, &nothing))
		is.Equal(t, "20 0.75 Abx 01FF false 42 q <nil>\n", fmt.Sprintln(i, f, s, h, null.Valid, p, ps, nothing))
		is.EqualSlice(t, []byte{1, 255}, b)
		is.EqualSlice(t, []byte{7}, pb)
		prepared, err := db.PrepareContext(t.Context(), "select k, n + ? as m from items where k = ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		for _, c := range []struct {
			args []any
			want string
		}{{[]any{1, 1}, "1 11"}, {[]any{-10, 2}, "2 -13"}, {[]any{1, 3}, "3 <nil>"}} {
			is.Equal(t, "k INT, m : "+c.want, rowsText(t, preparedQuerier{prepared}, "", c.args...))
		}
	})

	t.Run("should order by an alias, ascending and descending, with and without LIMIT, where the alias wins over a column of its name", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one, two, three)
		is.Equal(t, "3 <nil>; 2 -2; 1 11", orderedText(t, db, "select k, n + 1 as m from items order by m, k"))
		is.Equal(t, "1 11; 2 -2; 3 <nil>", orderedText(t, db, "select k, n + 1 as m from items order by m desc, k"))
		is.Equal(t, "1 11", orderedText(t, db, "select k, n + 1 as m from items order by m desc, k limit 1"))
		is.Equal(t, "3 1; 2 2; 1 3", orderedText(t, db, "select k as n, 4 - k as k from items order by k"))
		is.Equal(t, "3; 2; 1", orderedText(t, db, "select k as key from items order by key desc limit ?", 5))
	})

	t.Run("should give the rows before a row whose result column fails, then the evaluation error, and none for LIMIT 0", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one, two, three)
		rows, err := db.QueryContext(t.Context(), "select k, 6 / (k - 2) from items order by k")
		is.NotError(t, err)
		var given []string
		for rows.Next() {
			var k, v int64
			is.NotError(t, rows.Scan(&k, &v))
			given = append(given, fmt.Sprint(k, " ", v))
		}
		is.EqualSlice(t, []string{"1 -6"}, given)
		is.Error(t, s4ql.ErrDivisionByZero, rows.Err())
		is.Error(t, s4ql.ErrEvaluation, rows.Err())
		is.Equal(t, "s4ql: division by zero in / (at offset 10)", rows.Err().Error())
		is.NotError(t, rows.Close())
		is.Equal(t, "", orderedText(t, db, "select k, 6 / (k - 2) from items order by k limit 0"))
		is.Equal(t, "1 -6", orderedText(t, db, "select k, 6 / (k - 2) from items order by k limit 1"))
		// An expression that the ORDER BY sorts by is computed for every row before the first.
		rows, err = db.QueryContext(t.Context(), "select k, 6 / (k - 2) as m from items order by m, k")
		is.NotError(t, err)
		is.True(t, !rows.Next(), "a row before the error of the sort")
		is.Error(t, s4ql.ErrDivisionByZero, rows.Err())
		is.NotError(t, rows.Close())
	})

	t.Run("should refuse an alias in WHERE, an alias without AS, an alias as a string, an aggregate, DISTINCT, and a subquery in RETURNING, after SQLite's errors of names", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one)
		for _, c := range []struct{ src, want string }{
			{"select n + 1 as m from items where m > 1", "alias in WHERE (at offset 35)"},
			{"select n + 1 m from items", "alias without AS (at offset 13)"},
			{"select n + 1 as 'm' from items", "single-quoted name (at offset 16)"},
			{"select total(n) from items", "aggregate other than count, min, max, sum, or avg (at offset 7)"},
			{"select distinct n from items order by k", "ORDER BY k outside the list of SELECT DISTINCT; add k to the list, and drop the duplicates in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(k) (at offset 38)"},
			{"delete from items returning (select k from items)", "subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row (at offset 28)"},
		} {
			_, err := db.QueryContext(t.Context(), c.src)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}
		_, err := db.QueryContext(t.Context(), "select nope + 1 as m from items where m > 1")
		sqliteError(t, 1, 1, "no such column: nope", err)
		_, err = db.QueryContext(t.Context(), "select n + 1 as m from items where m > 1 order by nope")
		sqliteError(t, 1, 1, "no such column: nope", err)
	})

	t.Run("should give one row for a select without FROM, with SQLite's names and no declared types, and scan a value of each type", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		is.Equal(t, "1 : 1", rowsText(t, db, "select 1"))
		is.Equal(t, "value : test", rowsText(t, db, "select 'test' as value"))
		is.Equal(t, "n , lower(?) , null , x'00ff' , 1.5 /* c */ : 3 ab <nil> [0 255] 1.5", rowsText(t, db, "select ? + 1 as n, lower(?), null, x'00ff', 1.5 /* c */", 2, "AB"))

		var (
			one     int64
			value   string
			i, p    int64
			f       float64
			s       string
			b, pb   []byte
			null    sql.NullString
			ps      string
			nothing any
		)
		is.NotError(t, db.QueryRowContext(t.Context(), "select 1").Scan(&one))
		is.Equal(t, int64(1), one)
		is.NotError(t, db.QueryRowContext(t.Context(), "select 'test' as value").Scan(&value))
		is.Equal(t, "test", value)
		row := db.QueryRowContext(t.Context(), "select 41 * 2, 1.5 / 2, 'a' || 'b', x'01ff', null, ? + 1, ?, ?, ?, ?", 41, []byte{7}, "q", nil, -2.5)
		is.NotError(t, row.Scan(&i, &f, &s, &b, &null, &p, &pb, &ps, &nothing, new(float64)))
		is.Equal(t, "82 0.75 ab false 42 q <nil>\n", fmt.Sprintln(i, f, s, null.Valid, p, ps, nothing))
		is.EqualSlice(t, []byte{1, 255}, b)
		is.EqualSlice(t, []byte{7}, pb)

		// Exec runs it, and changes nothing.
		res, err := db.ExecContext(t.Context(), "select 1")
		is.Equal(t, int64(0), affected(t, res, err))
	})

	t.Run("should run a prepared select without FROM again with other arguments, outside a transaction and in both kinds", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one)
		prepared, err := db.PrepareContext(t.Context(), "select ? + 1 as n, lower(?) as l")
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		is.Equal(t, "n , l : 2 ab", rowsText(t, preparedQuerier{prepared}, "", 1, "AB"))
		is.Equal(t, "n , l : -9 x", rowsText(t, preparedQuerier{prepared}, "", -10, "X"))
		is.Equal(t, "n , l : 2.5 <nil>", rowsText(t, preparedQuerier{prepared}, "", 1.5, nil))

		for _, readOnly := range []bool{false, true} {
			tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: readOnly})
			is.NotError(t, err)
			if !readOnly {
				_, err = tx.ExecContext(t.Context(), "insert into items (k) values (2)")
				is.NotError(t, err)
			}
			is.Equal(t, "1 , v : 1 x", rowsText(t, tx, "select 1, ? as v", "x"))
			var n int64
			is.NotError(t, tx.QueryRowContext(t.Context(), "select ? * 2", 21).Scan(&n))
			is.Equal(t, int64(42), n)
			inTx := tx.StmtContext(t.Context(), prepared)
			is.Equal(t, "n , l : 4 y", rowsText(t, preparedQuerier{inTx}, "", 3, "Y"))
			is.Equal(t, "n , l : 5 z", rowsText(t, preparedQuerier{inTx}, "", 4, "Z"))
			_, err = tx.ExecContext(t.Context(), "select 1")
			is.NotError(t, err)
			_, err = tx.QueryContext(t.Context(), "select *")
			sqliteError(t, 1, 1, "no tables specified", err)
			is.NotError(t, tx.Commit())
		}
	})

	t.Run("should give the evaluation error of a select without FROM from its first row, through Rows.Err and QueryRow.Scan", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		rows, err := db.QueryContext(t.Context(), "select 1, 6 / (2 - 2)")
		is.NotError(t, err)
		is.True(t, !rows.Next(), "a row with a division by zero")
		is.Error(t, s4ql.ErrDivisionByZero, rows.Err())
		is.Error(t, s4ql.ErrEvaluation, rows.Err())
		is.Equal(t, "s4ql: division by zero in / (at offset 10)", rows.Err().Error())
		is.NotError(t, rows.Close())
		err = db.QueryRowContext(t.Context(), "select ? + 1", int64(math.MaxInt64)).Scan(new(int64))
		is.Error(t, s4ql.ErrOverflow, failed(t, err))
		_, err = db.ExecContext(t.Context(), "select ? / ?", 1, 0)
		is.Error(t, s4ql.ErrDivisionByZero, failed(t, err))
	})

	t.Run("should give SQLite's errors of a select without FROM, and refuse WHERE, ORDER BY, LIMIT, and what a select with FROM refuses", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table)
		_, err := db.QueryContext(t.Context(), "select *")
		sqliteError(t, 1, 1, "no tables specified", err)
		_, err = db.QueryContext(t.Context(), "select k, *")
		sqliteError(t, 1, 1, "no tables specified", err)
		_, err = db.QueryContext(t.Context(), "select 1, k")
		sqliteError(t, 1, 1, "no such column: k", err)
		err = db.QueryRowContext(t.Context(), "select x").Scan(new(int64))
		sqliteError(t, 1, 1, "no such column: x", err)
		_, err = db.ExecContext(t.Context(), "select 1 where")
		sqliteError(t, 1, 1, "incomplete input", err)
		for _, c := range []struct{ src, want string }{
			{"select 1 where 1", "WHERE without FROM (at offset 9)"},
			{"select 1 as n order by n", "ORDER BY without FROM (at offset 14)"},
			{"select 1 limit ?", "LIMIT without FROM (at offset 9)"},
			{"select count(*)", "aggregate without FROM (at offset 15)"},
			{"select 1 n", "alias without AS (at offset 9)"},
			{"select (1 = 1)", "parentheses; leave them out, which gives the same value (at offset 7)"},
			{"select exists (select 1)", "SELECT without FROM (at offset 23)"},
			{"select * from items where k = (select k)", "SELECT without FROM (at offset 39)"},
		} {
			_, err := db.QueryContext(t.Context(), c.src)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}
		_, err = db.QueryContext(t.Context(), "select ? + 1", "x")
		is.Equal(t, "argument 1 in arithmetic, which is text (at offset 7)", notSupported(t, err))
	})

	t.Run("should prepare a select without FROM on an instance that does not serve, refuse to run it there, and fail it after the database is closed", func(t *testing.T) {
		w := newWorld(t)
		s := &faulty{Store: w.client()}
		s.down(true)
		spare := w.openOn(t, "b", s, coreOptions())
		prepared, err := spare.PrepareContext(t.Context(), "select 1")
		is.NotError(t, err)
		_, err = prepared.QueryContext(t.Context())
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		is.Error(t, s4ql.ErrNotServing, failed(t, spare.QueryRowContext(t.Context(), "select 'test' as value").Scan(new(string))))
		_, err = spare.ExecContext(t.Context(), "select 1")
		is.Error(t, s4ql.ErrNotServing, failed(t, err))
		is.NotError(t, prepared.Close())

		db := w.serve(t, "a")
		is.NotError(t, db.Close())
		_, err = db.QueryContext(t.Context(), "select 1")
		is.Equal(t, "sql: database is closed", failed(t, err).Error())
	})

	t.Run("should give 1, 0, or NULL for a comparison, a test for NULL, and EXISTS, with SQLite's names and no declared type, which scan into bool, int64, and sql.NullBool", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, one, two, three, "create table migrations (version text primary key) strict, without rowid")
		is.Equal(t, "k INT, n = 10 , missing , exists (select * from items where n > 5) , e : "+
			"1 1 0 1 0; 2 0 0 1 0; 3 <nil> 1 1 0",
			rowsText(t, db, "select k, n = 10, s is null as missing, exists (select * from items where n > 5), exists (select * from migrations) as e from items"))
		is.Equal(t, "1 >= ? : 1", rowsText(t, db, "select 1 >= ?", 1))

		// glue's check for a table of migrations.
		var found bool
		is.NotError(t, db.QueryRowContext(t.Context(), "select exists (select * from migrations)").Scan(&found))
		is.True(t, !found)
		exec(t, db, "insert into migrations values ('1')")
		is.NotError(t, db.QueryRowContext(t.Context(), "select exists (select * from migrations)").Scan(&found))
		is.True(t, found)

		var (
			equal, less    bool
			count          int64
			nullBool, none sql.NullBool
		)
		is.NotError(t, db.QueryRowContext(t.Context(), "select n = 10, r < 0.0, k is not null, s = 'Ab', n < ? from items where k = 1", nil).Scan(&equal, &less, &count, &nullBool, &none))
		is.True(t, equal && !less)
		is.Equal(t, int64(1), count)
		is.True(t, nullBool.Valid && nullBool.Bool)
		is.True(t, !none.Valid)
		err := db.QueryRowContext(t.Context(), "select k from items where exists (select * from migrations where version = ?) order by k limit 1", "2").Scan(&count)
		is.Error(t, sql.ErrNoRows, err)
		is.NotError(t, db.QueryRowContext(t.Context(), "select k from items where exists (select * from migrations where version = ?) order by k limit 1", "1").Scan(&count))
		is.Equal(t, int64(1), count)
	})

	t.Run("should run a prepared statement with EXISTS again on the table as it changed, in and out of a transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, "create table migrations (version text primary key) strict, without rowid")
		prepared, err := db.PrepareContext(t.Context(), "select exists (select * from migrations where version > ?)")
		is.NotError(t, err)
		defer func() { is.NotError(t, prepared.Close()) }()
		var found bool
		is.NotError(t, prepared.QueryRowContext(t.Context(), "").Scan(&found))
		is.True(t, !found)
		exec(t, db, "insert into migrations values ('1')")
		is.NotError(t, prepared.QueryRowContext(t.Context(), "").Scan(&found))
		is.True(t, found)
		is.NotError(t, prepared.QueryRowContext(t.Context(), "1").Scan(&found))
		is.True(t, !found)

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "insert into migrations values ('2')")
		is.NotError(t, err)
		is.NotError(t, tx.StmtContext(t.Context(), prepared).QueryRowContext(t.Context(), "1").Scan(&found))
		is.True(t, found)
		is.NotError(t, tx.Rollback())
		is.NotError(t, prepared.QueryRowContext(t.Context(), "1").Scan(&found))
		is.True(t, !found)

		deleted, err := db.PrepareContext(t.Context(), "delete from items where exists (select * from migrations)")
		is.NotError(t, err)
		defer func() { is.NotError(t, deleted.Close()) }()
		exec(t, db, one)
		_, err = deleted.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT: ", rowsText(t, db, "select k from items"))
		exec(t, db, "delete from migrations", one)
		_, err = deleted.ExecContext(t.Context())
		is.NotError(t, err)
		is.Equal(t, "k INT: 1", rowsText(t, db, "select k from items"))
	})

	t.Run("should give SQLite's errors of EXISTS and refuse what s4ql does not support", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table)
		_, err := db.QueryContext(t.Context(), "select exists (select * from migrations)")
		sqliteError(t, 1, 1, "no such table: migrations", err)
		_, err = db.QueryContext(t.Context(), "select k from items where exists (select nope from items)")
		sqliteError(t, 1, 1, "no such column: nope", err)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select not exists (select * from items)", nil, "NOT operator; select EXISTS (...), which is 0 where NOT EXISTS is 1 (at offset 7)"},
			{"select n = 1 and s = 'a' from items", nil, "AND as a value (at offset 7)"},
			{"select k in (select k from items) from items", nil, "IN of a subquery as a value; run the subquery as a statement of its own first, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 7)"},
			{"select n = 'a' from items", nil, "an integer compared with text (at offset 7)"},
			{"select ? = n from items", []any{"a"}, "text compared with an integer (at offset 7)"},
			{"select exists (select * from items where n = s)", nil, "the column items.s of type TEXT compared with the column items.n of type INT"},
			{"select exists (select * from items where s = k) from items", nil, "the column items.k of type INT compared with the column items.s of type TEXT"},
			{"select k from items where exists (select * from items where n = k + s)", nil, "column of type TEXT in arithmetic (at offset 68)"},
		} {
			_, err := db.QueryContext(t.Context(), c.src, c.args...)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}
	})
}

// clockHost is the host of the world whose wall clock stands at the time that a test sets.
type clockHost struct {
	*sim.Free
	at atomic.Pointer[time.Time]
}

// set the wall clock to at.
func (h *clockHost) set(at time.Time) {
	h.at.Store(&at)
}

func (h *clockHost) Wall() time.Time {
	return *h.at.Load()
}

func TestStrftime(t *testing.T) {
	const (
		table  = "create table goqite (id text primary key, created text not null default '', updated text not null default '', received int not null default 0) strict, without rowid"
		goqite = "%Y-%m-%dT%H:%M:%fZ"
	)
	// The wall clock stands, or goes back, from the time at which the instance takes its lease, so
	// that the lease never runs out.
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ms := time.Millisecond
	// open an instance of the world w on h with the cache directory of the given name, and wait
	// until it serves.
	open := func(t *testing.T, w *world, h *clockHost, cache string) *sql.DB {
		t.Helper()
		db, err := s4ql.OpenStore(t.Context(), h, w.client(), w.options(cache), coreOptions())
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		is.NotError(t, db.PingContext(t.Context()))
		return db
	}

	t.Run("should compute strftime at the time of each statement, directly, prepared, in a transaction, and after a replay into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		h := &clockHost{Free: w.host}
		h.set(start)
		db := open(t, w, h, "a")
		exec(t, db, table, "insert into goqite (id) values ('m_1')", "insert into goqite (id) values ('m_2')")

		h.set(start.Add(-1 * ms))
		exec(t, db, "update goqite set created = strftime('%Y-%m-%dT%H:%M:%fZ'), updated = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')")
		is.Equal(t, "id TEXT, created TEXT, updated TEXT: m_1 2026-12-03T11:59:59.999Z 2026-12-03T11:59:59.999Z; m_2 2026-12-03T11:59:59.999Z 2026-12-03T11:59:59.999Z",
			rowsText(t, db, "select id, created, updated from goqite"))
		h.set(start.Add(-2 * ms))
		is.Equal(t, "strftime(?) , n : 2026-12-03T11:59:59.998Z 1796299199", rowsText(t, db, "select strftime(?), strftime('%s') as n", goqite))
		is.Equal(t, "id TEXT: m_1; m_2", rowsText(t, db, "select id from goqite where updated > strftime(?, 'now') || ? order by id", "%Y", "-"))

		// A prepared statement reads the clock at each run.
		p, err := db.PrepareContext(t.Context(), "update goqite set updated = strftime(?), received = received + 1 where id = ? returning updated")
		is.NotError(t, err)
		for _, c := range []struct {
			at   time.Time
			id   string
			want string
		}{
			{start.Add(-10 * ms), "m_1", "2026-12-03T11:59:59.990Z"},
			{start.Add(-20 * ms), "m_1", "2026-12-03T11:59:59.980Z"},
			{start.Add(-30 * ms), "m_2", "2026-12-03T11:59:59.970Z"},
		} {
			h.set(c.at)
			var got string
			is.NotError(t, p.QueryRowContext(t.Context(), goqite, c.id).Scan(&got))
			is.Equal(t, c.want, got)
		}
		is.NotError(t, p.Close())

		// Each statement of a transaction reads it again.
		tx := begin(t, db, nil)
		for i, id := range []string{"m_1", "m_2"} {
			h.set(start.Add(time.Duration(-100-i) * ms))
			_, err := tx.ExecContext(t.Context(), "update goqite set created = strftime(?) where id = ?", goqite, id)
			is.NotError(t, err)
		}
		h.set(start.Add(-200 * ms))
		var now string
		is.NotError(t, tx.QueryRowContext(t.Context(), "select strftime('%f')").Scan(&now))
		is.Equal(t, "59.800", now)
		is.NotError(t, tx.Commit())
		want := "id TEXT, created TEXT, updated TEXT, received INT: m_1 2026-12-03T11:59:59.900Z 2026-12-03T11:59:59.980Z 2; m_2 2026-12-03T11:59:59.899Z 2026-12-03T11:59:59.970Z 1"
		is.Equal(t, want, rowsText(t, db, "select * from goqite"))

		// The commits hold the texts, which another instance replays into an empty cache at another
		// time.
		is.NotError(t, db.Close())
		h.set(start.Add(-time.Hour))
		is.Equal(t, want, rowsText(t, open(t, w, h, "b"), "select * from goqite"))
	})

	t.Run("should give one time to every current_timestamp, current_date, current_time, date, time, datetime, unixepoch, and julianday of a statement, a DEFAULT among them, and keep it in the log", func(t *testing.T) {
		w := newWorld(t)
		h := &clockHost{Free: w.host}
		h.set(start)
		db := open(t, w, h, "a")
		exec(t, db, "create table d (k int primary key, at text not null default current_timestamp, day text default (date('now')), sec int default (unixepoch()), jd real default (julianday())) strict, without rowid")
		// The time of the insert is another than that of the create table. The clock of the host stands for
		// the lease too, so another instance runs the insert.
		is.NotError(t, db.Close())
		h.set(start.Add(25 * time.Hour))
		db = open(t, w, h, "b")
		exec(t, db, "insert into d (k) values (1)")
		is.Equal(t, "at TEXT, day TEXT, sec INT, jd REAL: 2026-12-04 13:00:00 2026-12-04 1796389200 2.4613790416666665e+06", rowsText(t, db, "select at, day, sec, jd from d"))
		is.Equal(t, "k INT: 1", rowsText(t, db, "select k from d where at = current_timestamp and day = current_date and sec = unixepoch() and jd = julianday()"))

		tx := begin(t, db, nil)
		for i, want := range []string{"13:00:01", "13:00:02"} {
			h.set(start.Add(25*time.Hour + time.Duration(i+1)*time.Second))
			var got string
			is.NotError(t, tx.QueryRowContext(t.Context(), "update d set at = datetime('now'), day = current_time returning day").Scan(&got))
			is.Equal(t, want, got, "each statement of a transaction reads the clock again")
		}
		is.NotError(t, tx.Commit())
		want := "k INT, at TEXT, day TEXT, sec INT, jd REAL: 1 2026-12-04 13:00:02 13:00:02 1796389200 2.4613790416666665e+06"
		is.Equal(t, want, rowsText(t, db, "select * from d"))

		is.NotError(t, db.Close())
		h.set(start.Add(-time.Hour))
		is.Equal(t, want, rowsText(t, open(t, w, h, "c"), "select * from d"))
	})

	t.Run("should fail with ErrEvaluation for a time before the date and time functions of SQLite, and refuse each other form with ErrNotSupported", func(t *testing.T) {
		w := newWorld(t)
		h := &clockHost{Free: w.host}
		h.set(start)
		db := open(t, w, h, "a")
		exec(t, db, table, "insert into goqite (id) values ('m_1')")

		h.set(time.Date(-4714, 11, 24, 11, 59, 59, 999_000_000, time.UTC))
		_, err := db.ExecContext(t.Context(), "update goqite set updated = strftime(?)", goqite)
		is.Error(t, s4ql.ErrEvaluation, err)
		is.Equal(t, "s4ql: time outside the range of the date and time functions in strftime (at offset 28)", err.Error())
		_, err = rowsInOrder(t, db, "select strftime('%Y', 'now')")
		is.Error(t, s4ql.ErrEvaluation, err)
		h.set(start)
		is.Equal(t, "updated TEXT: ", rowsText(t, db, "select updated from goqite"))

		for src, want := range map[string]string{
			"select strftime('%Y', 'now', 'localtime')":      "modifier of a date and time function; compute the value in the application and pass it as a ? (at offset 29)",
			"select strftime('%Y', '2026-12-03 12:00:00')":   "time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)",
			"select strftime('%Y', 'now ')":                  "time value other than 'now'; compute the value in the application and pass it as a ? (at offset 22)",
			"select timediff('now', 'now')":                  "timediff; compute the difference in the application (at offset 7)",
			"update goqite set received = current_timestamp": "an expression of type text for the column goqite.received of type INT",
			"select strftime(received) from goqite":          "column of type INT in a call of strftime (at offset 16)",
		} {
			_, err := db.ExecContext(t.Context(), src)
			is.Equal(t, want, notSupported(t, err), src)
		}
		_, err = db.ExecContext(t.Context(), "update goqite set updated = strftime(?)", 1)
		is.Equal(t, "argument 1 in a call of strftime, which is an integer (at offset 37)", notSupported(t, err))
	})

	t.Run("should take goqite's table, give each row an id of its own and the time of its insert, directly, prepared, in a transaction, and after a replay into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		h := &clockHost{Free: w.host}
		h.set(start)
		db := open(t, w, h, "a")
		exec(t, db, `create table goqite (
			id text primary key default ('m_' || lower(hex(randomblob(16)))),
			created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
			updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
			queue text not null,
			body blob not null,
			timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
			received integer not null default 0,
			priority integer not null default 0
		) strict, without rowid`)

		// Each insert reads the clock at its own time, which goes back here.
		var id, created, updated, timeout string
		is.NotError(t, db.QueryRowContext(t.Context(), "insert into goqite (queue, body) values ('jobs', x'01') returning id, created, updated, timeout").Scan(&id, &created, &updated, &timeout))
		is.Equal(t, "2026-12-03T12:00:00.000Z 2026-12-03T12:00:00.000Z 2026-12-03T12:00:00.000Z", strings.Join([]string{created, updated, timeout}, " "))
		h.set(start.Add(-1 * ms))
		p, err := db.PrepareContext(t.Context(), "insert into goqite (queue, body, priority) values (?, ?, ?)")
		is.NotError(t, err)
		_, err = p.ExecContext(t.Context(), "jobs", []byte{2}, 1)
		is.NotError(t, err)
		h.set(start.Add(-2 * ms))
		_, err = p.ExecContext(t.Context(), "jobs", []byte{3}, 2)
		is.NotError(t, err)
		is.NotError(t, p.Close())
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		h.set(start.Add(-3 * ms))
		_, err = tx.ExecContext(t.Context(), "insert into goqite (queue, body, priority, timeout) values ('jobs', x'04', 3, ?)", "given")
		is.NotError(t, err)
		is.NotError(t, tx.Commit())

		want := "priority INTEGER, created TEXT, updated TEXT, timeout TEXT, received INTEGER: " +
			"0 2026-12-03T12:00:00.000Z 2026-12-03T12:00:00.000Z 2026-12-03T12:00:00.000Z 0; " +
			"1 2026-12-03T11:59:59.999Z 2026-12-03T11:59:59.999Z 2026-12-03T11:59:59.999Z 0; " +
			"2 2026-12-03T11:59:59.998Z 2026-12-03T11:59:59.998Z 2026-12-03T11:59:59.998Z 0; " +
			"3 2026-12-03T11:59:59.997Z 2026-12-03T11:59:59.997Z given 0"
		is.Equal(t, want, rowsText(t, db, "select priority, created, updated, timeout, received from goqite order by priority"))
		ids := func(db *sql.DB) []string {
			t.Helper()
			rows, err := db.QueryContext(t.Context(), "select id from goqite order by priority")
			is.NotError(t, err)
			var got []string
			for rows.Next() {
				var id string
				is.NotError(t, rows.Scan(&id))
				got = append(got, id)
			}
			is.NotError(t, rows.Err())
			return got
		}
		got := ids(db)
		is.Equal(t, id, got[0])
		is.Equal(t, 4, len(slices.Compact(slices.Sorted(slices.Values(got)))), fmt.Sprint(got))
		for _, id := range got {
			is.True(t, regexp.MustCompile(`^m_[0-9a-f]{32}$`).MatchString(id), id)
		}

		// The commits hold the values that the inserts computed, which another instance replays into an
		// empty cache at another time, and then computes its own.
		is.NotError(t, db.Close())
		h.set(start.Add(-time.Hour))
		again := open(t, w, h, "b")
		is.Equal(t, want, rowsText(t, again, "select priority, created, updated, timeout, received from goqite order by priority"))
		is.EqualSlice(t, got, ids(again))
		exec(t, again, "insert into goqite (queue, body, priority) values ('jobs', x'05', 4)")
		is.Equal(t, "created TEXT: 2026-12-03T11:00:00.000Z", rowsText(t, again, "select created from goqite where priority = 4"))
		is.Equal(t, 5, len(slices.Compact(slices.Sorted(slices.Values(ids(again))))))
	})
}

func TestRandomblob(t *testing.T) {
	const table = "create table goqite (id text primary key, body blob, received int not null default 0) strict, without rowid"
	// ids gives the ids of the rows of goqite in the order of the key.
	ids := func(t *testing.T, db querier) []string {
		t.Helper()
		rows, err := db.QueryContext(t.Context(), "select id from goqite order by id")
		is.NotError(t, err)
		var got []string
		for rows.Next() {
			var id string
			is.NotError(t, rows.Scan(&id))
			got = append(got, id)
		}
		is.NotError(t, rows.Err())
		return got
	}
	// distinct checks that the values vs are as many distinct ones as there are.
	distinct := func(t *testing.T, vs []string) {
		t.Helper()
		is.Equal(t, len(vs), len(slices.Compact(slices.Sorted(slices.Values(vs)))), fmt.Sprint(vs))
	}

	t.Run("should give each row and each call new bytes of the host, directly, prepared, and in a transaction, and keep them after a replay into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, "insert into goqite (id) values ('1')", "insert into goqite (id) values ('2')", "insert into goqite (id) values ('3')")

		exec(t, db, "update goqite set id = 'm_' || lower(hex(randomblob(16))), body = randomblob(4)")
		got := ids(t, db)
		is.Equal(t, 3, len(got))
		distinct(t, got)
		for _, id := range got {
			is.True(t, regexp.MustCompile(`^m_[0-9a-f]{32}$`).MatchString(id), id)
		}

		var a, b []byte
		is.NotError(t, db.QueryRowContext(t.Context(), "select randomblob(8), randomblob(?)", 8).Scan(&a, &b))
		is.Equal(t, 8, len(a))
		is.True(t, string(a) != string(b))

		p, err := db.PrepareContext(t.Context(), "update goqite set body = randomblob(?), received = received + 1 where id = ? returning body")
		is.NotError(t, err)
		var bodies []string
		for range 2 {
			var body []byte
			is.NotError(t, p.QueryRowContext(t.Context(), 16, got[0]).Scan(&body))
			is.Equal(t, 16, len(body))
			bodies = append(bodies, string(body))
		}
		is.NotError(t, p.Close())
		distinct(t, bodies)

		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), "update goqite set id = 'm_' || lower(hex(randomblob(16))) where received = 0")
		is.NotError(t, err)
		is.NotError(t, tx.Commit())
		after := ids(t, db)
		is.Equal(t, 3, len(after))
		// The row that the prepared statement received keeps its id, and the two others get new ones.
		is.True(t, slices.Contains(after, got[0]))
		distinct(t, append(slices.Clone(got), slices.DeleteFunc(slices.Clone(after), func(id string) bool { return id == got[0] })...))

		want := rowsText(t, db, "select hex(id), hex(body), received from goqite")
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select hex(id), hex(body), received from goqite"))
	})

	t.Run("should fail with ErrEvaluation for a length of NULL or below 1, and refuse each other form with ErrNotSupported", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, table, "insert into goqite (id) values ('m_1')")

		_, err := db.ExecContext(t.Context(), "update goqite set body = randomblob(received)")
		is.Error(t, s4ql.ErrEvaluation, err)
		is.Equal(t, "s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 25)", err.Error())
		_, err = rowsInOrder(t, db, "select randomblob(?)", nil)
		is.Error(t, s4ql.ErrEvaluation, err)
		is.Equal(t, "body BLOB: <nil>", rowsText(t, db, "select body from goqite"))

		for src, want := range map[string]string{
			"select randomblob(0)":                           "length of randomblob below 1 (at offset 18)",
			"select randomblob(16.0)":                        "real as the length of randomblob (at offset 18)",
			"select randomblob(id) from goqite":              "column of type TEXT as the length of randomblob (at offset 18)",
			"select random()":                                "random other than randomblob (at offset 7)",
			"select randomblob(4) || 'x'":                    "blob in a concatenation (at offset 7)",
			"insert into goqite (id) values (randomblob(4))": "an expression of type blob for the column goqite.id of type TEXT",
		} {
			_, err := db.ExecContext(t.Context(), src)
			is.Equal(t, want, notSupported(t, err), src)
		}
		_, err = db.ExecContext(t.Context(), "select randomblob(?)", "16")
		is.Equal(t, "argument 1 as the length of randomblob, which is text (at offset 18)", notSupported(t, err))
	})
}

func TestIn(t *testing.T) {
	setUp := []string{
		"create table users (id int primary key, name text not null, score real, avatar blob) strict, without rowid",
		"insert into users values (1, 'ada', 1.5, x'01')",
		"insert into users values (2, 'bob', null, x'02')",
		"insert into users values (3, 'cy', 3.5, null)",
	}

	t.Run("should run glue's IN of arguments of each kind, directly, prepared again with other arguments, and in a transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		// glue's helpers write the list of a slice as one ? for each element.
		is.Equal(t, "name TEXT: ada; cy", rowsText(t, db, "select name from users where id in (?, ?)", 1, int64(3)))
		is.Equal(t, "id INT: 2", rowsText(t, db, "select id from users where name in (?, ?, ?)", "bob", "dan", "Bob"))
		is.Equal(t, "id INT: 1", rowsText(t, db, "select id from users where score in (?)", 1.5))
		is.Equal(t, "id INT: 2", rowsText(t, db, "select id from users where avatar in (?, ?)", []byte{2}, []byte{9}))
		is.Equal(t, "id INT: ", rowsText(t, db, "select id from users where id in (?, ?)", nil, nil))
		is.Equal(t, "id INT: 3", rowsText(t, db, "select id from users where id not in (?, ?)", 1, 2))
		is.Equal(t, "id INT: ", rowsText(t, db, "select id from users where id not in (?, ?)", 1, nil))
		is.Equal(t, "id INT, id in (1, ?) , name not in ('ada', ?) : 1 1 0; 2 0 <nil>; 3 0 <nil>",
			rowsText(t, db, "select id, id in (1, ?), name not in ('ada', ?) from users", 5, nil))

		p, err := db.PrepareContext(t.Context(), "select name from users where id in (?, ?) order by id")
		is.NotError(t, err)
		for _, c := range []struct {
			args []any
			want string
		}{
			{[]any{1, 2}, "ada bob"},
			{[]any{3, 3}, "cy"},
			{[]any{nil, 2}, "bob"},
			{[]any{7, 8}, ""},
		} {
			rows, err := p.QueryContext(t.Context(), c.args...)
			is.NotError(t, err)
			var names []string
			for rows.Next() {
				var name string
				is.NotError(t, rows.Scan(&name))
				names = append(names, name)
			}
			is.NotError(t, rows.Err())
			is.Equal(t, c.want, strings.Join(names, " "), fmt.Sprint(c.args))
		}
		_, err = p.QueryContext(t.Context(), "1", 2)
		is.Equal(t, "argument 1, which is text, compared with the column users.id of type INT", notSupported(t, err))
		is.NotError(t, p.Close())

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		res, err := tx.ExecContext(t.Context(), "update users set score = 0.0 where id in (?, ?) and name not in (?)", 1, 2, "bob")
		is.Equal(t, int64(1), affected(t, res, err))
		res, err = tx.ExecContext(t.Context(), "delete from users where id in (2, 3)")
		is.Equal(t, int64(2), affected(t, res, err))
		is.Equal(t, "id INT, score REAL: 1 0", rowsText(t, tx, "select id, score from users where id in (1, 2, 3)"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "id INT, score REAL: 1 1.5; 2 <nil>; 3 3.5", rowsText(t, db, "select id, score from users where id in (1, 2, 3)"))
	})

	t.Run("should give an element's evaluation error, also after an element that is equal, and refuse the forms that are not supported", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		_, err := rowsInOrder(t, db, "select id from users where id in (1, ? + 1)", int64(math.MaxInt64))
		is.Error(t, s4ql.ErrEvaluation, err)
		is.Error(t, s4ql.ErrOverflow, err)
		is.Equal(t, "s4ql: integer overflow in + (at offset 37)", err.Error())

		for _, c := range []struct{ src, want string }{
			{"select id from users where id in ()", "empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1 (at offset 34)"},
			{"select id from users where id in users", "IN of a table; write IN (SELECT ... FROM ...) with the column of the table (at offset 27)"},
			{"select id from users where (id, name) in ((1, 'ada'))", "row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN (at offset 27)"},
			{"select id from users where id in (1) = 1", "IN as an operand (at offset 27)"},
			{"select id from users where id in (1, 'ada')", "a string literal compared with the column users.id of type INT"},
		} {
			_, err := db.ExecContext(t.Context(), c.src)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}
	})
}

func TestInSubquery(t *testing.T) {
	setUp := []string{
		"create table users (id int primary key, name text not null) strict, without rowid",
		"create table orders (id int primary key, user_id int, total int not null) strict, without rowid",
		"create index orders_user_id on orders (user_id)",
		"insert into users values (1, 'ada'), (2, 'bob'), (3, 'cy')",
		"insert into orders values (1, 1, 10), (2, 1, 20), (3, 3, 30), (4, null, 40)",
	}

	t.Run("should filter a select, an update, and a delete, directly, prepared again with other arguments, and in a transaction", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		is.Equal(t, "name TEXT: ada; cy", rowsText(t, db, "select name from users where id in (select user_id from orders)"))
		is.Equal(t, "name TEXT: ", rowsText(t, db, "select name from users where id not in (select user_id from orders)"))
		is.Equal(t, "name TEXT: bob", rowsText(t, db, "select name from users where id not in (select user_id from orders where user_id is not null)"))

		p, err := db.PrepareContext(t.Context(), "select name from users where id in (select user_id from orders where total >= ?) and id <= ?")
		is.NotError(t, err)
		for _, c := range []struct {
			total, id int
			want      string
		}{{10, 3, "ada cy"}, {25, 3, "cy"}, {25, 2, ""}} {
			rows, err := p.QueryContext(t.Context(), c.total, c.id)
			is.NotError(t, err)
			var names []string
			for rows.Next() {
				var name string
				is.NotError(t, rows.Scan(&name))
				names = append(names, name)
			}
			is.NotError(t, rows.Err())
			slices.Sort(names)
			is.Equal(t, c.want, strings.Join(names, " "))
		}
		is.NotError(t, p.Close())

		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		res, err := tx.ExecContext(t.Context(), "delete from orders where user_id in (select id from users where name = ?)", "ada")
		is.Equal(t, int64(2), affected(t, res, err))
		// The subquery sees the changes of the transaction, and the table as it is before the update.
		res, err = tx.ExecContext(t.Context(), "update users set name = 'gone' where id not in (select user_id from orders where user_id is not null) and name in (select name from users)")
		is.Equal(t, int64(2), affected(t, res, err))
		is.Equal(t, "id INT: 1; 2", rowsText(t, tx, "select id from users where name = 'gone'"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "id INT: 1; 3", rowsText(t, db, "select id from users where id in (select user_id from orders)"))

		_, err = db.QueryContext(t.Context(), "select id from users where id in (select id, user_id from orders)")
		sqliteError(t, 1, 1, "sub-select returns 2 columns - expected 1", err)
	})
}

func TestCountStar(t *testing.T) {
	setUp := []string{
		"create table empty (id int primary key, a int) strict, without rowid",
		"create table users (id int primary key, grp int, name text, score real) strict, without rowid",
		"create index users_grp on users (grp)",
		"insert into users values (1, 10, 'ada', 1.5)",
		"insert into users values (2, 20, null, null)",
		"insert into users values (3, null, null, null)",
		"insert into users values (4, 10, 'dan', 4.5)",
	}

	t.Run("should count over an empty table, no passing rows, rows with NULL, and every access, directly and prepared", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		// Column names (including case, quotes, spaces, comments, aliases) and empty declared types.
		is.Equal(t, "count(*) : 0", rowsText(t, db, "select count(*) from empty"))
		is.Equal(t, "count(*) : 4", rowsText(t, db, "select count(*) from users"))
		is.Equal(t, "COUNT( * ) , c , count( /* c */ * ) /* d */ : 4 4 4",
			rowsText(t, db, `select COUNT( * ), "count"(*) as c, count( /* c */ * ) /* d */ from users`))
		is.Equal(t, "n : 0", rowsText(t, db, "select count(*) as n from users where id > 100"))
		is.Equal(t, "count(*) : 1", rowsText(t, db, "select count(*) from users where id = ?", 2))
		is.Equal(t, "count(*) : 2", rowsText(t, db, "select count(*) from users where grp = ?", 10))
		is.Equal(t, "count(*) : 1", rowsText(t, db, "select count(*) from users where grp is null"))
		is.Equal(t, "count(*) : 2", rowsText(t, db, "select count(*) from users where name is null"))
		is.Equal(t, "count(*) : 2", rowsText(t, db, "select count(*) from users where id >= ? and id <= ?", 2, 3))

		var n int64
		is.NotError(t, db.QueryRowContext(t.Context(), "select count(*) from empty").Scan(&n))
		is.Equal(t, int64(0), n)
		is.NotError(t, db.QueryRowContext(t.Context(), "select count(*) from users").Scan(&n))
		is.Equal(t, int64(4), n)

		// Exec runs it and leaves the count of changes from the previous insert.
		res, err := db.ExecContext(t.Context(), "select count(*) from users")
		is.Equal(t, int64(1), affected(t, res, err))

		// Prepared statement reused across arguments.
		p, err := db.PrepareContext(t.Context(), "select count(*) as n from users where grp = ? and id >= ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, p.Close()) }()
		for _, c := range []struct {
			grp, id, want int64
		}{
			{10, 1, 2},
			{10, 2, 1},
			{20, 1, 1},
			{99, 1, 0},
		} {
			var got int64
			is.NotError(t, p.QueryRowContext(t.Context(), c.grp, c.id).Scan(&got))
			is.Equal(t, c.want, got, fmt.Sprint(c))
		}
	})

	t.Run("should count and number the rows beside a page of them", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		exec(t, db, setUp...)
		is.Equal(t, "id INT, total , n : 1 4 2; 2 4 1", rowsText(t, db,
			"select id, count(*) over () as total, row_number() over (partition by grp order by id desc) as n from users order by id limit ?", 2))
	})

	t.Run("should count in write and read-only transactions, after rollback, after restart on cache, and after replay into empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		// Write transaction with own writes and rollback.
		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into users values (5, 10, null, null)")
		is.NotError(t, err)
		_, err = tx.ExecContext(t.Context(), "delete from users where id = 2")
		is.NotError(t, err)
		is.Equal(t, "count(*) : 4", rowsText(t, tx, "select count(*) from users"))
		is.Equal(t, "count(*) : 3", rowsText(t, tx, "select count(*) from users where grp = 10"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "count(*) : 4", rowsText(t, db, "select count(*) from users"))
		is.Equal(t, "count(*) : 2", rowsText(t, db, "select count(*) from users where grp = 10"))

		// Read-only transaction holds snapshot while a write transaction commits.
		ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
		wt := begin(t, db, nil)
		_, err = wt.ExecContext(t.Context(), "insert into empty values (1, 1)")
		is.NotError(t, err)
		_, err = wt.ExecContext(t.Context(), "insert into users values (5, 10, 'eve', 5.5)")
		is.NotError(t, err)
		is.NotError(t, wt.Commit())

		is.Equal(t, "count(*) : 0", rowsText(t, ro, "select count(*) from empty"))
		is.Equal(t, "count(*) : 4", rowsText(t, ro, "select count(*) from users"))
		is.NotError(t, ro.Commit())

		is.Equal(t, "count(*) : 1", rowsText(t, db, "select count(*) from empty"))
		is.Equal(t, "count(*) : 5", rowsText(t, db, "select count(*) from users"))

		// Restart on the existing cache.
		is.NotError(t, db.Close())
		restarted := w.serve(t, "a")
		is.Equal(t, "count(*) : 1", rowsText(t, restarted, "select count(*) from empty"))
		is.Equal(t, "count(*) : 5", rowsText(t, restarted, "select count(*) from users"))
		is.Equal(t, "count(*) : 3", rowsText(t, restarted, "select count(*) from users where grp = 10"))
		is.Equal(t, "count(*) : 1", rowsText(t, restarted, "select count(*) from users where grp is null"))
		is.NotError(t, restarted.Close())

		// Replay the log into an empty cache.
		replayed := w.serve(t, "b")
		is.Equal(t, "count(*) : 1", rowsText(t, replayed, "select count(*) from empty"))
		is.Equal(t, "count(*) : 5", rowsText(t, replayed, "select count(*) from users"))
		is.Equal(t, "count(*) : 3", rowsText(t, replayed, "select count(*) from users where grp = 10"))
		is.Equal(t, "count(*) : 1", rowsText(t, replayed, "select count(*) from users where grp is null"))
	})

	t.Run("should report evaluation errors in WHERE before the one row, stop on canceled context, and give refusals and SQLite misuse errors", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		// Evaluation error in WHERE comes before any row.
		rows, err := db.QueryContext(t.Context(), "select count(*) from users where 10 / (id - 2) = 5")
		is.NotError(t, err)
		is.True(t, !rows.Next())
		is.Error(t, s4ql.ErrDivisionByZero, rows.Err())
		is.Error(t, s4ql.ErrEvaluation, rows.Err())
		is.NotError(t, rows.Close())
		err = db.QueryRowContext(t.Context(), "select count(*) from users where 10 / (id - 2) = 5").Scan(new(int64))
		is.Error(t, s4ql.ErrDivisionByZero, err)

		// Canceled context stops the count.
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = db.QueryContext(canceled, "select count(*) from users")
		is.Error(t, context.Canceled, err)

		// Refusals.
		for _, c := range []struct{ src, want string }{
			{"select count(*), id from users", "column beside an aggregate (at offset 17)"},
			{"select min(id), name from users", "column beside an aggregate (at offset 16)"},
			{"select min(id) + grp from users", "column beside an aggregate (at offset 17)"},
			{"select count(*), * from users", "* beside an aggregate (at offset 17)"},
			{"select count() from users", "count without * (at offset 13)"},
			{"select count(id, grp) from users", "wrong number of arguments (at offset 15)"},
			{"select sum(distinct id) from users", "DISTINCT in sum or avg; select the values with SELECT DISTINCT, beside any GROUP BY terms, and add or average those that are not NULL in the application (at offset 11)"},
			{"select count(*) filter (where id > 0) from users", "FILTER clause (at offset 16)"},
			{"select count(*) over (partition by grp) from users", "aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY (at offset 7)"},
			{"select total(id) from users", "aggregate other than count, min, max, sum, or avg (at offset 7)"},
			{"select group_concat(name) from users", "aggregate other than count, min, max, sum, or avg (at offset 7)"},
			{"select string_agg(name, ',') from users", "aggregate other than count, min, max, sum, or avg (at offset 7)"},
			{"select min(randomblob(4)), min(randomblob(4)) from users", "duplicate aggregate with randomblob (at offset 27)"},
			{"select id from users where exists (select count(*) from empty)", "aggregate in a subquery; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery (at offset 42)"},
			{"select count(*)", "aggregate without FROM (at offset 15)"},
			{"select count(*) from users order by id", "ORDER BY with an aggregate (at offset 27)"},
			{"select count(*) from users limit 1", "LIMIT with an aggregate (at offset 27)"},
			{"select count(*) as n from users where n > 0", "alias in WHERE (at offset 38)"},
			{"insert into empty values (1, count(*))", "aggregate in VALUES; select it from its table in a statement of its own, in the same transaction, and pass the value as a ? (at offset 29)"},
			{"create table w (k int primary key, v int default (count(*))) strict, without rowid", "aggregate in a DEFAULT (at offset 50)"},
		} {
			_, err := db.ExecContext(t.Context(), c.src)
			is.Equal(t, c.want, notSupported(t, err), c.src)
		}

		// SQLite misuse errors in WHERE and SET.
		for _, c := range []struct{ src, msg string }{
			{"select id from users where count(*) > 1", "misuse of aggregate function count()"},
			{"select count(*) from users where count(*) > 1", "misuse of aggregate: count()"},
			{"select count(*) from users where COUNT(*) > 1", "misuse of aggregate: COUNT()"},
			{"update users set grp = count(*)", "misuse of aggregate function count()"},
			{"update users set grp = 1 where count(*) > 0", "misuse of aggregate function count()"},
			{"delete from users where count(*) > 0", "misuse of aggregate function count()"},
			{"insert into empty values (1, 1) on conflict (id) do update set a = count(*)", "misuse of aggregate function count()"},
		} {
			_, err := db.ExecContext(t.Context(), c.src)
			sqliteError(t, 1, 1, c.msg, err)
		}
	})
}

func TestCountMinMax(t *testing.T) {
	setUp := []string{
		"create table empty (id int primary key, grp int, name text, score real, data blob) strict, without rowid",
		"create table items (id int primary key, grp int, name text, score real, data blob) strict, without rowid",
		"create index items_grp on items (grp)",
		"insert into items values (1, 10, 'Ada', 1.5, x'0102')",
		"insert into items values (2, 10, 'bob', 2.5, x'01')",
		"insert into items values (3, null, null, null, null)",
		"insert into items values (4, 20, 'Zoe', -0.5, x'ff')",
		"insert into items values (5, 20, '', 0.0, x'')",
	}

	t.Run("should scan count(x), min, max, aggregate expressions, and values beside aggregates through database/sql", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			// Empty table.
			{"select count(*), count(grp), min(grp), max(grp), min(name), max(data) from empty", nil,
				"count(*) , count(grp) , min(grp) , max(grp) , min(name) , max(data) : 0 0 <nil> <nil> <nil> <nil>"},
			{"select count(*) + 1, max(grp) - min(grp), min(grp) is null, 'x', ? from empty", []any{"hi"},
				"count(*) + 1 , max(grp) - min(grp) , min(grp) is null , 'x' , ? : 1 <nil> 1 x hi"},
			// Populated table with NULLs across all classes.
			{"select count(*), count(grp), min(grp), max(grp) from items", nil,
				"count(*) , count(grp) , min(grp) , max(grp) : 5 4 10 20"},
			{"select min(name), max(name), min(score), max(score), hex(min(data)), hex(max(data)) from items", nil,
				"min(name) , max(name) , min(score) , max(score) , hex(min(data)) , hex(max(data)) :  bob -0.5 2.5  FF"},
			{"select lower(min(name)), lower(max(name)) from items where name != ''", nil,
				"lower(min(name)) , lower(max(name)) : ada bob"},
			{"select max(grp) - min(grp) as span, min(grp) = max(grp) as eq, count(grp) in (0, 4) as ok from items", nil,
				"span , eq , ok : 10 0 1"},
			{"select count(*), 'tag', ?, 1 + 2, exists (select id from empty), exists (select id from items) from items", []any{int64(7)},
				"count(*) , 'tag' , ? , 1 + 2 , exists (select id from empty) , exists (select id from items) : 5 tag 7 3 0 1"},
			// All-NULL passing subset.
			{"select count(*), count(grp), min(grp), max(name), min(score), max(data) from items where id = 3", nil,
				"count(*) , count(grp) , min(grp) , max(name) , min(score) , max(data) : 1 0 <nil> <nil> <nil> <nil>"},
		} {
			is.Equal(t, c.want, rowsText(t, db, c.src, c.args...), c.src)
		}

		// ColumnTypes report no declared type for aggregate and aggregate-expression columns.
		rows, err := db.QueryContext(t.Context(), "select count(grp), min(name), max(grp) - min(grp) as span from items")
		is.NotError(t, err)
		defer func() { is.NotError(t, rows.Close()) }()
		cts, err := rows.ColumnTypes()
		is.NotError(t, err)
		is.Equal(t, 3, len(cts))
		for _, ct := range cts {
			is.Equal(t, "", ct.DatabaseTypeName(), ct.Name())
		}
		is.Equal(t, "count(grp)", cts[0].Name())
		is.Equal(t, "min(name)", cts[1].Name())
		is.Equal(t, "span", cts[2].Name())
	})

	t.Run("should reuse a prepared aggregate statement with no leftover state across arguments and table changes", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		p, err := db.PrepareContext(t.Context(), "select count(*), count(grp), min(grp), max(grp), min(name), max(name) from items where id >= ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, p.Close()) }()

		check := func(minID, wantAll, wantNonNull int64, wantMin, wantMax sql.NullInt64, wantMinS, wantMaxS sql.NullString) {
			t.Helper()
			var all, nonNull int64
			var mn, mx sql.NullInt64
			var mns, mxs sql.NullString
			is.NotError(t, p.QueryRowContext(t.Context(), minID).Scan(&all, &nonNull, &mn, &mx, &mns, &mxs))
			is.Equal(t, wantAll, all)
			is.Equal(t, wantNonNull, nonNull)
			is.Equal(t, wantMin, mn)
			is.Equal(t, wantMax, mx)
			is.Equal(t, wantMinS, mns)
			is.Equal(t, wantMaxS, mxs)
		}

		check(1, 5, 4, sql.NullInt64{Int64: 10, Valid: true}, sql.NullInt64{Int64: 20, Valid: true},
			sql.NullString{String: "", Valid: true}, sql.NullString{String: "bob", Valid: true})
		// Empty match after populated match must return 0 and NULLs.
		check(99, 0, 0, sql.NullInt64{}, sql.NullInt64{}, sql.NullString{}, sql.NullString{})
		// Narrower range must not retain earlier min/max.
		check(4, 2, 2, sql.NullInt64{Int64: 20, Valid: true}, sql.NullInt64{Int64: 20, Valid: true},
			sql.NullString{String: "", Valid: true}, sql.NullString{String: "Zoe", Valid: true})
		// Delete all rows and re-run on empty table.
		exec(t, db, "delete from items")
		check(1, 0, 0, sql.NullInt64{}, sql.NullInt64{}, sql.NullString{}, sql.NullString{})
		// Insert one row and re-run.
		exec(t, db, "insert into items values (10, 42, 'solo', 3.5, x'aa')")
		check(1, 1, 1, sql.NullInt64{Int64: 42, Valid: true}, sql.NullInt64{Int64: 42, Valid: true},
			sql.NullString{String: "solo", Valid: true}, sql.NullString{String: "solo", Valid: true})
	})

	t.Run("should work in transactions and report argument, outer, and misuse errors", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, setUp...)

		tx := begin(t, db, nil)
		_, err := tx.ExecContext(t.Context(), "insert into items values (6, 5, 'AAA', -9.0, x'00')")
		is.NotError(t, err)
		is.Equal(t, "count(grp) , min(grp) , max(grp) : 5 5 20",
			rowsText(t, tx, "select count(grp), min(grp), max(grp) from items"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "count(grp) , min(grp) , max(grp) : 4 10 20",
			rowsText(t, db, "select count(grp), min(grp), max(grp) from items"))

		// Argument evaluation error comes before the one row.
		err = db.QueryRowContext(t.Context(), "select min(10 / (id - 2)) from items").Scan(new(sql.NullInt64))
		is.Error(t, s4ql.ErrDivisionByZero, err)

		// Outer expression evaluation error comes after reading all rows.
		err = db.QueryRowContext(t.Context(), "select max(grp) / (min(grp) - 10) from items").Scan(new(sql.NullInt64))
		is.Error(t, s4ql.ErrDivisionByZero, err)

		// Nested aggregates and misuse in WHERE / SET give SQLite's exact error.
		for _, c := range []struct{ src, msg string }{
			{"select count(count(*)) from items", "misuse of aggregate function count()"},
			{"select min(max(grp)) from items", "misuse of aggregate function max()"},
			{"select id from items where min(grp) > 0", "misuse of aggregate function min()"},
			{"select min(grp) from items where max(grp) > 0", "misuse of aggregate: max()"},
			{"update items set grp = max(grp)", "misuse of aggregate function max()"},
			{"delete from items where count(grp) > 0", "misuse of aggregate function count()"},
		} {
			_, err := db.QueryContext(t.Context(), c.src)
			sqliteError(t, 1, 1, c.msg, err)
		}
	})
}

func TestAggregateSubquery(t *testing.T) {
	w := newWorld(t)
	db := w.serve(t, "a")
	exec(t, db, "create table t (k int primary key, i int) strict, without rowid",
		"create table u (k int primary key) strict, without rowid",
		"insert into t values (1, 0)", "insert into t values (2, 0)",
		"insert into u values (1)", "insert into u values (2)")
	p, err := db.PrepareContext(t.Context(), "select k from t where k = (select max(k) from u where k <= ?)")
	is.NotError(t, err)
	defer func() { is.NotError(t, p.Close()) }()
	var k int
	for _, limit := range []int{1, 2, 1} {
		is.NotError(t, p.QueryRowContext(t.Context(), limit).Scan(&k))
		is.Equal(t, limit, k)
	}
	is.Error(t, sql.ErrNoRows, p.QueryRowContext(t.Context(), 0).Scan(&k))
	exec(t, db, "drop table u", "create table u (i text, k integer primary key) strict, without rowid", "insert into u values ('x', 1)")
	is.NotError(t, p.QueryRowContext(t.Context(), 2).Scan(&k))
	is.Equal(t, 1, k)

	tx, err := db.BeginTx(t.Context(), nil)
	is.NotError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(t.Context(), "insert into u values ('y', 2)")
	is.NotError(t, err)
	is.NotError(t, tx.StmtContext(t.Context(), p).QueryRowContext(t.Context(), 2).Scan(&k))
	is.Equal(t, 2, k)
	res, err := tx.ExecContext(t.Context(), "update t set i = 1 where i = (select max(i) from t)")
	is.Equal(t, int64(2), affected(t, res, err))
	_, err = tx.ExecContext(t.Context(), "delete from t where k = (select min(k / (k - 2)) from t)")
	is.Error(t, s4ql.ErrDivisionByZero, err)
	res, err = tx.ExecContext(t.Context(), "delete from t where k <= (select count(*) from t)")
	is.Equal(t, int64(2), affected(t, res, err))
	is.NotError(t, tx.Rollback())
	is.Equal(t, "k INT: 1", rowsText(t, db, "select k from t where k = (select max(k) from u)"))
}

func TestSumAvg(t *testing.T) {
	w := newWorld(t)
	db := w.serve(t, "a")
	exec(t, db, "create table t (k int primary key, i int) strict, without rowid",
		"insert into t values (1, 1)", "insert into t values (2, 2)", "insert into t values (3, null)")
	is.Equal(t, "sum(i) , avg(i) : 3 1.5", rowsText(t, db, "select sum(i), avg(i) from t"))
	p, err := db.PrepareContext(t.Context(), "select sum(?), avg(?) from t")
	is.NotError(t, err)
	defer func() { is.NotError(t, p.Close()) }()
	for _, c := range []struct{ v, sum, avg any }{
		{int64(2), int64(6), 2.0}, {nil, nil, nil}, {1.5, 4.5, 1.5}, {int64(0), int64(0), 0.0},
	} {
		var total, mean any
		is.NotError(t, p.QueryRowContext(t.Context(), c.v, c.v).Scan(&total, &mean))
		is.Equal(t, c.sum, total)
		is.Equal(t, c.avg, mean)
	}
	for _, v := range []any{"1", []byte{1}} {
		err := p.QueryRowContext(t.Context(), v, v).Scan(new(any), new(any))
		is.Error(t, s4ql.ErrNotSupported, err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	is.NotError(t, err)
	_, err = tx.ExecContext(t.Context(), "insert into t values (4, 9223372036854775807)")
	is.NotError(t, err)
	err = tx.QueryRowContext(t.Context(), "select sum(i) from t").Scan(new(int64))
	sqliteError(t, 1, 1, "integer overflow", err)
	is.Equal(t, "k INT: 4", rowsText(t, tx, "select k from t where i = (select sum(i) from t where k = 4)"))
	is.NotError(t, tx.Rollback())
	is.Equal(t, "sum(i) : 3", rowsText(t, db, "select sum(i) from t"))
}

func TestGroupBy(t *testing.T) {
	w := newWorld(t)
	db := w.serve(t, "a")
	exec(t, db, "create table t (k int primary key, g int, i int) strict, without rowid",
		"insert into t values (1,1,2)", "insert into t values (2,1,3)", "insert into t values (3,2,4)")
	p, err := db.PrepareContext(t.Context(), "select g, sum(i + ?) as total from t where k >= ? group by g having sum(i) >= ? order by g desc limit ?")
	is.NotError(t, err)
	defer func() { is.NotError(t, p.Close()) }()
	for _, c := range []struct{ add, minK, minSum, g, total int64 }{{1, 1, 5, 1, 7}, {0, 2, 3, 2, 4}, {-1, 1, 5, 1, 3}} {
		var g, total int64
		is.NotError(t, p.QueryRowContext(t.Context(), c.add, c.minK, c.minSum, 1).Scan(&g, &total))
		is.Equal(t, c.g, g)
		is.Equal(t, c.total, total)
	}
	scalar, err := db.PrepareContext(t.Context(), "select k from t where k=(select ? from t group by g order by g limit 1)")
	is.NotError(t, err)
	defer func() { is.NotError(t, scalar.Close()) }()
	for _, arg := range []any{int64(1), "1", int64(2)} {
		var k int64
		err := scalar.QueryRowContext(t.Context(), arg).Scan(&k)
		if n, ok := arg.(int64); ok {
			is.NotError(t, err)
			is.Equal(t, n, k)
		} else {
			is.Error(t, s4ql.ErrNotSupported, err)
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	is.NotError(t, err)
	_, err = tx.ExecContext(t.Context(), "insert into t values (4,2,9223372036854775807)")
	is.NotError(t, err)
	rows, err := tx.QueryContext(t.Context(), "select g,sum(i) from t group by g order by g")
	is.NotError(t, err)
	is.True(t, rows.Next())
	var g, total int64
	is.NotError(t, rows.Scan(&g, &total))
	is.Equal(t, int64(1), g)
	is.Equal(t, int64(5), total)
	is.True(t, !rows.Next())
	sqliteError(t, 1, 1, "integer overflow", rows.Err())
	is.NotError(t, rows.Close())
	_, err = tx.ExecContext(t.Context(), "delete from t where k=(select count(*) from t group by g)")
	is.Error(t, s4ql.ErrSubqueryRows, err)
	is.Equal(t, "g INT, count(*) : 1 2; 2 2", rowsText(t, tx, "select g,count(*) from t group by g order by g"))
	is.NotError(t, tx.Rollback())
	is.Equal(t, "g INT, count(*) : 1 2; 2 1", rowsText(t, db, "select g,count(*) from t group by g order by g"))
}

func TestReadSpoolTransactions(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	var log lines
	o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.SpoolLimit = 40
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)", "insert into t values(3,2)")
	const all = "select g from t group by g order by count(*) desc"
	const one = "select g from t group by g having count(*) > 1 order by count(*) desc"
	tx := begin(t, db, nil)
	_, err = tx.ExecContext(t.Context(), "insert into t values(4,2)")
	is.NotError(t, err)
	ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
	for _, q := range []querier{tx, ro, db} {
		_, err = query(t.Context(), q, all)
		is.Error(t, s4ql.ErrSpoolLimit, err)
		statements := log.of("statement")
		last := statements[len(statements)-1]
		for _, attr := range []string{"statement.spool_rows=1", "statement.spool_bytes=30", "spool_limit"} {
			is.True(t, strings.Contains(last, attr), last)
		}
		is.EqualSlice(t, []int64{2}, values(t, q, one))
		want := int64(2)
		if q == tx {
			want = 3
		}
		is.EqualSlice(t, []int64{want}, values(t, q, "select count(*) from t group by g having count(*) > 1 order by count(*) desc"))
	}
	is.NotError(t, ro.Rollback())
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{4}, values(t, db, "select count(*) from t"))
	const scalar = "(select g from t group by g having count(*)>1 order by count(*) desc,g limit 1)"
	is.EqualSlice(t, []int64{2}, values(t, db, "select k from t where k="+scalar))
	_, err = query(t.Context(), db, "select g from t where k="+scalar+" group by g order by count(*)")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	_, err = db.ExecContext(t.Context(), "delete from t where k="+scalar+" and g="+scalar)
	is.Error(t, s4ql.ErrSpoolLimit, err)
	is.EqualSlice(t, []int64{4}, values(t, db, "select count(*) from t"))
}

func TestReadSpoolLimit(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 40
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(g int primary key) strict, without rowid")
	tx := begin(t, db, nil)
	for i := range 300 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?)", i)
		is.NotError(t, err)
	}
	for _, tc := range []struct {
		dir  string
		want int64
	}{{"", 0}, {" desc", 299}} {
		is.EqualSlice(t, []int64{tc.want}, values(t, tx, "select g from t group by g order by count(*) desc,g"+tc.dir+" limit 1"))
	}
	is.NotError(t, tx.Rollback())
}

func TestReadSpoolGrouping(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 40
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid", "insert into t values(1,'this payload must stay out of the grouping spool')")
	const q = "select k+1 from t group by k+1"
	is.EqualSlice(t, []int64{2}, values(t, db, q))
	_, err = query(t.Context(), db, q+" order by count(*)")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	tx := begin(t, db, nil)
	_, err = tx.ExecContext(t.Context(), "insert into t values(2,'b')")
	is.NotError(t, err)
	_, err = query(t.Context(), tx, q)
	is.Error(t, s4ql.ErrSpoolLimit, err)
	is.EqualSlice(t, []int64{2}, values(t, tx, "select count(*) from t"))
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{2}, values(t, db, "select count(*) from t"))
}

func TestReadSpoolGroupingFault(t *testing.T) {
	_, db, vfs := counted(t)
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid")
	tx := begin(t, db, nil)
	v := strings.Repeat("x", 64000)
	for i := range 32 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?,?)", i, v)
		is.NotError(t, err)
	}
	vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.Temp, Times: 1})
	_, err := query(t.Context(), tx, "select count(*) from t group by lower(v)")
	is.True(t, vfs.Failures() > 0)
	is.True(t, err != nil)
	_, err = query(t.Context(), db, "select count(*) from t")
	is.Error(t, s4ql.ErrStopped, err)
	_ = tx.Rollback()
}

func TestSorterSharedBudget(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	var log lines
	o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	spans := s3test.Trace(t)
	o.TracerProvider = spans.Provider
	o.SpoolLimit = 3000000
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,g text) strict, without rowid")
	tx := begin(t, db, nil)
	for i := range 40 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?,?)", i, fmt.Sprint(i)+strings.Repeat("x", 64000))
		is.NotError(t, err)
	}
	is.NotError(t, tx.Commit())
	// One copy of the large keys fits. Sorting them in the cache while
	// spooling the finished groups requires two live copies.
	const sort = "select k from t order by g"
	const group = "select count(*) from t group by g order by count(*),g"
	c, err := db.Conn(t.Context())
	is.NotError(t, err)
	defer func() { is.NotError(t, c.Close()) }()
	is.Equal(t, 40, len(values(t, c, sort)))
	_, err = query(t.Context(), c, group)
	is.Error(t, s4ql.ErrSpoolLimit, err)
	events := log.of("statement")
	last := events[len(events)-1]
	var attrs map[string]string
	for _, span := range spans.Ended() {
		if span.Name() == "s4ql.statement" {
			attrs = map[string]string{}
			for _, kv := range span.Attributes() {
				attrs[string(kv.Key)] = kv.Value.String()
			}
		}
	}
	is.Equal(t, "spool_limit", attrs["outcome"])
	for _, key := range []string{"statement.sort_bytes", "statement.spool_bytes"} {
		n, err := strconv.ParseInt(attrs[key], 10, 64)
		is.NotError(t, err)
		is.True(t, n > 0 && n <= o.SpoolLimit, attrs[key])
		is.True(t, strings.Contains(last, key+"="+attrs[key]), last)
	}
	is.Equal(t, 40, len(values(t, c, sort)))
	exec(t, db, "create index i on t(g)")
	is.Equal(t, 40, len(values(t, c, group)))
}

func TestSorterReaders(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 2400000
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,g text) strict, without rowid")
	tx := begin(t, db, nil)
	for i := range 40 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?,?)", i, strings.Repeat("x", 64000))
		is.NotError(t, err)
	}
	is.NotError(t, tx.Commit())
	// Hold an independent live sorter while other connections succeed
	// and exceed their budgets. Each query orders whole cache rows.
	const fits = "select k from t where k<35 order by g"
	const large = "select k from t order by g"
	rows, err := db.QueryContext(t.Context(), fits)
	is.NotError(t, err)
	defer func() { is.NotError(t, rows.Close()) }()
	is.True(t, rows.Next())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			c, err := db.Conn(t.Context())
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if err := c.Close(); err != nil {
					t.Error(err)
				}
			}()
			if i%2 == 0 {
				if _, err := query(t.Context(), c, large); !errors.Is(err, s4ql.ErrSpoolLimit) {
					t.Errorf("large sort: %v", err)
				}
			}
			if got, err := query(t.Context(), c, fits); err != nil || len(got) != 35 {
				t.Errorf("shorter sort: %d rows, %v", len(got), err)
			}
		})
	}
	wg.Wait()
	n := 1
	for rows.Next() {
		n++
	}
	is.NotError(t, rows.Err())
	is.Equal(t, 35, n)
	tx = begin(t, db, nil)
	_, err = tx.ExecContext(t.Context(), "insert into t values(40,'before')")
	is.NotError(t, err)
	for _, q := range []string{"create index i on t(g)", "delete from t where k=(select k from t order by g,k limit 1)"} {
		_, err = tx.ExecContext(t.Context(), q)
		is.Error(t, s4ql.ErrSpoolLimit, err, q)
		is.EqualSlice(t, []int64{41}, values(t, tx, "select count(*) from t"))
	}
	_, err = tx.ExecContext(t.Context(), "insert into t values(41,'after')")
	is.NotError(t, err)
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{42}, values(t, db, "select count(*) from t"))
}

func TestReturningSpoolLimit(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	spans := s3test.Trace(t)
	o.TracerProvider = spans.Provider
	// Two small integers, each a four-byte Row and an eight-byte sequence.
	o.SpoolLimit = 24
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,v int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)")
	checkSpan := func(outcome string) {
		t.Helper()
		for _, span := range slices.Backward(spans.Ended()) {
			if span.Name() == "s4ql.statement" {
				attrs := map[string]string{}
				for _, kv := range span.Attributes() {
					attrs[string(kv.Key)] = kv.Value.String()
				}
				is.Equal(t, outcome, attrs["outcome"])
				is.Equal(t, "2", attrs["statement.spool_rows"])
				is.Equal(t, "24", attrs["statement.spool_bytes"])
				return
			}
		}
		t.Fatal("missing statement span")
	}
	is.EqualSlice(t, []int64{2, 3}, values(t, db, "update t set v=v+1 returning v"))
	checkSpan("ok")
	exec(t, db, "insert into t values(3,4)")
	before := annotations(t, w)
	_, err = db.QueryContext(t.Context(), "delete from t returning k")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	checkSpan("spool_limit")
	is.EqualSlice(t, before, annotations(t, w))
	is.EqualSlice(t, []int64{2, 3, 4}, values(t, db, "select v from t"))
	tx := begin(t, db, nil)
	const first = "insert into t values(4,5)"
	const last = "delete from t where k=3"
	_, err = tx.ExecContext(t.Context(), first)
	is.NotError(t, err)
	// The second value is one byte longer than a small integer.
	_, err = tx.QueryContext(t.Context(), "update t set v=k*32 where k<=2 returning v")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	is.EqualSlice(t, []int64{2, 3, 4, 5}, values(t, tx, "select v from t"))
	_, err = tx.ExecContext(t.Context(), last)
	is.NotError(t, err)
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, append(before, first, last), annotations(t, w))
	is.EqualSlice(t, []int64{2, 3, 5}, values(t, db, "select v from t"))
	for _, src := range []string{
		"insert into t values(3,4) returning k,v,k,v,k",
		"insert into t values(1,7) on conflict(k) do update set v=excluded.v returning k,v,k,v,k",
	} {
		_, err = db.QueryContext(t.Context(), src)
		is.Error(t, s4ql.ErrSpoolLimit, err)
	}
	is.EqualSlice(t, []int64{2, 3, 5}, values(t, db, "select v from t"))
	is.EqualSlice(t, append(before, first, last), annotations(t, w))
	// Exec drops the rows before it runs.
	res, err := db.ExecContext(t.Context(), "update t set v=7 returning *")
	is.Equal(t, int64(3), affected(t, res, err))
}

func TestReturningSpoolFiles(t *testing.T) {
	_, db, vfs := counted(t)
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid")
	tx := begin(t, db, nil)
	v := strings.Repeat("x", 64000)
	for i := range 36 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?,?)", i, v)
		is.NotError(t, err)
	}
	is.NotError(t, tx.Commit())
	tx = begin(t, db, nil)
	defer func() { is.NotError(t, tx.Rollback()) }()
	before := vfs.OpenFiles()
	for _, n := range []int{1, 36} {
		for _, read := range []int{0, 1, n + 1} {
			rows, err := tx.QueryContext(t.Context(), "update t set k=k where k<? returning v", n)
			is.NotError(t, err)
			is.Equal(t, n == 36, vfs.OpenFiles() > before)
			for j := range read {
				is.Equal(t, j < n, rows.Next())
			}
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
			is.Equal(t, before, vfs.OpenFiles())
		}
	}
}

func TestReturningSpoolFault(t *testing.T) {
	_, db, vfs := counted(t)
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid")
	_, err := db.ExecContext(t.Context(), "insert into t values(1,?)", strings.Repeat("x", 64000))
	is.NotError(t, err)
	vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.Temp, Times: 1})
	// One key keeps the writer's temporary tables small. Only the repeated
	// projection exceeds the private pager's cache.
	_, err = db.QueryContext(t.Context(), "delete from t returning "+strings.Repeat("v,", 35)+"v")
	is.Error(t, s4ql.ErrStopped, err)
	is.True(t, vfs.Failures() > 0)
	_, err = db.QueryContext(t.Context(), "select * from t")
	is.Error(t, s4ql.ErrStopped, err)
}

func TestReturningSpoolTransaction(t *testing.T) {
	for _, commit := range []bool{false, true} {
		for _, partial := range []bool{false, true} {
			w := newWorld(t)
			db := w.serve(t, "a")
			exec(t, db, t1, insert1, "insert into t1 values(2)")
			tx := begin(t, db, nil)
			rows, err := tx.QueryContext(t.Context(), "delete from t1 returning v1")
			is.NotError(t, err)
			if partial {
				is.True(t, rows.Next())
			}
			_, err = tx.ExecContext(t.Context(), insert1)
			is.Error(t, s4ql.ErrNotSupported, err)
			want := []int64{1, 2}
			if commit {
				is.NotError(t, tx.Commit())
				want = []int64{}
			} else {
				is.NotError(t, tx.Rollback())
			}
			is.True(t, !rows.Next())
			is.NotError(t, rows.Close())
			is.EqualSlice(t, want, values(t, db, select1))
		}
	}
}

func TestReturningSpoolSharedBudget(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 40
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,g int) strict, without rowid", "insert into t values(1,1)")
	const scalar = "select g from t group by g order by count(*),g limit 1"
	is.EqualSlice(t, []int64{1}, values(t, db, scalar))
	_, err = db.QueryContext(t.Context(), "delete from t where k=("+scalar+") returning k")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	is.EqualSlice(t, []int64{1}, values(t, db, "delete from t returning k"))
}

func TestReturningSpoolReadFault(t *testing.T) {
	w, db, vfs := counted(t)
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid")
	_, err := db.ExecContext(t.Context(), "insert into t values(1,?)", strings.Repeat("x", 64000))
	is.NotError(t, err)
	rows, err := db.QueryContext(t.Context(), "delete from t returning "+strings.Repeat("v,", 35)+"v")
	is.NotError(t, err)
	vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.Temp, Times: 1})
	is.True(t, !rows.Next())
	is.Error(t, s4ql.ErrStopped, rows.Err())
	is.Equal(t, 1, vfs.Failures())
	is.Error(t, s4ql.ErrStopped, db.PingContext(t.Context()))
	is.NotError(t, db.Close())
	is.EqualSlice(t, []int64{0}, values(t, w.serve(t, "b"), "select count(*) from t"))
}

// returningTable makes the table t (k int primary key, v text) on db, with a text of 64,000 bytes
// for each k from 0 to 39, which is more than the rows of a RETURNING take in memory and more than
// the pager of their spool holds without a file, and has db read it.
func returningTable(t *testing.T, db *sql.DB) {
	t.Helper()
	exec(t, db, "create table t (k int primary key, v text) strict, without rowid")
	tx := begin(t, db, nil)
	for k := range 40 {
		_, err := tx.ExecContext(t.Context(), "insert into t values (?, ?)", k, strings.Repeat("x", 64000))
		is.NotError(t, err)
	}
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{40}, values(t, db, "select count(*) from t"))
}

func TestReturningStop(t *testing.T) {
	for _, returning := range []string{"k", "k, v"} {
		// The rows of the 40 that the test reads before the stop.
		for _, read := range []int{0, 1, 40} {
			for _, inTx := range []bool{true, false} {
				t.Run(fmt.Sprintf("should give the stop and no row after it in a transaction, and every row of a committed statement: %v, %v, %v", returning, read, inTx), func(t *testing.T) {
					w, db, vfs := counted(t)
					returningTable(t, db)
					var q querier = db
					var tx *sql.Tx
					if inTx {
						tx = begin(t, db, nil)
						q = tx
					}
					rows, err := q.QueryContext(t.Context(), "delete from t where k < 40 returning "+returning)
					is.NotError(t, err)
					n := 0
					for range read {
						is.True(t, rows.Next())
						n++
					}

					// A file of another statement fails, which stops the instance: that of a sort of the
					// committed rows, or the write-ahead log.
					if inTx {
						vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.Temp, Times: 1})
						_, err = query(t.Context(), db, "select count(*) from t group by v order by count(*), v")
						is.Error(t, s4ql.ErrStopped, err)
					} else {
						vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.WAL, Times: 1})
						// The insert is committed before the cache fails.
						exec(t, db, "insert into t values (100, null)")
					}
					is.Error(t, s4ql.ErrStopped, db.PingContext(t.Context()))
					is.Equal(t, 1, vfs.Failures())

					for rows.Next() {
						n++
					}
					want := int64(40)
					if inTx {
						is.Equal(t, read, n)
						is.Error(t, s4ql.ErrStopped, rows.Err())
						is.Error(t, s4ql.ErrStopped, tx.Commit())
					} else {
						is.Equal(t, 40, n)
						is.NotError(t, rows.Err())
						is.NotError(t, rows.Close())
						want = 1
					}
					is.NotError(t, db.Close())
					is.EqualSlice(t, []int64{want}, values(t, w.serve(t, "b"), "select count(*) from t"))
				})
			}
		}
	}
}

func TestReturningFiles(t *testing.T) {
	// The unique violation comes at the last row, when the spool has the 39 before it in its file.
	const late = "update t set k = k + 3 returning v, k"
	fail := func(t *testing.T, db querier, src string) {
		t.Helper()
		rows, err := db.QueryContext(t.Context(), src)
		is.True(t, err != nil && rows == nil)
		is.True(t, strings.Contains(err.Error(), "UNIQUE constraint failed: t.k"), err.Error())
	}

	t.Run("should close the file of the rows of a statement that fails at a late row, in a transaction and outside one", func(t *testing.T) {
		_, db, vfs := counted(t)
		returningTable(t, db)
		exec(t, db, "update t set k = k * 2 + 100", "insert into t values (181, null)")
		// The same statement without its rows leaves the files that the writer keeps open.
		_, err := db.ExecContext(t.Context(), late)
		is.True(t, err != nil)
		before := vfs.OpenFiles()
		fail(t, db, late)
		is.Equal(t, before, vfs.OpenFiles())

		tx := begin(t, db, nil)
		_, err = tx.ExecContext(t.Context(), late)
		is.True(t, err != nil)
		inside := vfs.OpenFiles()
		fail(t, tx, late)
		is.Equal(t, inside, vfs.OpenFiles())
		rows, err := tx.QueryContext(t.Context(), "update t set k = k + 1 where k < 181 returning v, k")
		is.NotError(t, err)
		is.True(t, vfs.OpenFiles() > inside)
		is.NotError(t, rows.Close())
		is.Equal(t, inside, vfs.OpenFiles())
		is.NotError(t, tx.Commit())
		is.Equal(t, before, vfs.OpenFiles())
		is.EqualSlice(t, []int64{41}, values(t, db, "select count(*) from t"))
	})

	t.Run("should close the file of the rows of a statement whose commit fails, in a transaction and outside one", func(t *testing.T) {
		w := newWorld(t)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		co := coreOptions()
		co.VFS = vfs.Name()
		s := &cancelAtSwap{Store: w.client()}
		db := w.openOn(t, "a", s, co)
		is.NotError(t, db.PingContext(t.Context()))
		returningTable(t, db)

		const src = "delete from t returning v, k"
		ctx, cancel := context.WithCancelCause(t.Context())
		s.arm(cancel, context.Canceled, errFault)
		_, err = db.ExecContext(ctx, src)
		is.True(t, err != nil)
		is.NotError(t, db.PingContext(t.Context()))
		is.EqualSlice(t, []int64{40}, values(t, db, "select count(*) from t"))
		before := vfs.OpenFiles()

		ctx, cancel = context.WithCancelCause(t.Context())
		s.arm(cancel, context.Canceled, errFault)
		rows, err := db.QueryContext(ctx, src)
		is.True(t, err != nil && rows == nil)
		is.NotError(t, db.PingContext(t.Context()))
		is.Equal(t, before, vfs.OpenFiles())

		ctx, cancel = context.WithCancelCause(t.Context())
		tx, err := db.BeginTx(ctx, nil)
		is.NotError(t, err)
		rows, err = tx.QueryContext(t.Context(), src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		s.arm(cancel, context.Canceled, errFault)
		is.True(t, tx.Commit() != nil)
		is.True(t, !rows.Next())
		is.NotError(t, db.PingContext(t.Context()))
		is.Equal(t, before, vfs.OpenFiles())
		is.EqualSlice(t, []int64{40}, values(t, db, "select count(*) from t"))
	})
}

func TestJoinSpoolLimit(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 40
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key) strict, without rowid", "insert into t values(1)", "insert into t values(2)", "insert into t values(3)")
	tx := begin(t, db, nil)
	const from = " from t a join t b on a.k=b.k"
	_, err = query(t.Context(), tx, "select a.k"+from+" order by b.k,a.k")
	is.Error(t, s4ql.ErrSpoolLimit, err)
	is.EqualSlice(t, []int64{1, 2, 3}, values(t, tx, "select a.k"+from+" order by a.k,b.k"))
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{3}, values(t, db, "select count(*)"+from))
}

func TestCountDistinct(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	// Three numbers fit, and the 20 of the table do not.
	o.SpoolLimit = 100
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t (k int primary key, g int) strict, without rowid")
	for k := range 20 {
		exec(t, db, fmt.Sprintf("insert into t values (%v, %v)", k, k%3))
	}
	tx := begin(t, db, nil)
	for _, r := range []querier{db, tx} {
		is.EqualSlice(t, []int64{3}, values(t, r, "select count(distinct g) from t"))
		is.EqualSlice(t, []int64{3}, values(t, r, "select count(distinct k) from t where k < 3"))
		_, err = query(t.Context(), r, "select count(distinct k) from t")
		is.Error(t, s4ql.ErrSpoolLimit, err)
	}
	// The transaction goes on after the refusal.
	res, err := tx.ExecContext(t.Context(), "delete from t where k > (select count(distinct g) from t)")
	is.NotError(t, err)
	n, err := res.RowsAffected()
	is.NotError(t, err)
	is.Equal(t, int64(16), n)
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{4}, values(t, db, "select count(*) from t"))
}

func TestKeyOfSeveralColumns(t *testing.T) {
	t.Run("should find, join, page, change, and upsert rows by a key of two columns, and replay them into an empty cache", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table members (role text not null, person int, team text, primary key (team, person)) strict, without rowid",
			"create table teams (name text primary key) strict, without rowid", "insert into teams values ('red'), ('blue')")
		const set = "insert into members (team, person, role) values (?, ?, ?) on conflict (person, team) do update set role = excluded.role returning role"
		for _, m := range [][]any{{"red", 2, "guest"}, {"blue", 1, "owner"}, {"red", 1, "owner"}, {"red", 3, "guest"}, {"red", 2, "admin"}} {
			is.Equal(t, fmt.Sprint("role TEXT: ", m[2]), rowsText(t, db, set, m...))
		}
		_, err := db.ExecContext(t.Context(), "insert into members (team, person, role) values ('red', 1, 'x')")
		is.Equal(t, "UNIQUE constraint failed: members.team, members.person", fmt.Sprint(err))
		_, err = db.ExecContext(t.Context(), "insert into members (team, role) values ('red', 'x')")
		is.Equal(t, "NOT NULL constraint failed: members.person", fmt.Sprint(err))

		is.Equal(t, "role TEXT: admin", rowsText(t, db, "select role from members where person = ? and team = ?", 2, "red"))
		is.Equal(t, "2; 3", orderedText(t, db, "select person from members where team = ? and person > ? order by team, person limit 2", "red", 1))
		is.Equal(t, "blue 1; red 1; red 2; red 3", orderedText(t, db, "select t.name, m.person from teams t join members m on m.team = t.name order by t.name, m.team, m.person"))
		res, err := db.ExecContext(t.Context(), "update members set person = person + 10 where team = 'red' and person >= 2")
		is.Equal(t, int64(2), affected(t, res, err))
		res, err = db.ExecContext(t.Context(), "delete from members where team = 'red' and person = 13")
		is.Equal(t, int64(1), affected(t, res, err))

		const want = "owner 1 blue; owner 1 red; admin 12 red"
		is.Equal(t, want, orderedText(t, db, "select * from members order by team, person"))
		is.NotError(t, db.Close())
		is.Equal(t, want, orderedText(t, w.serve(t, "b"), "select * from members order by team, person"))
	})
}

func TestForeignKeys(t *testing.T) {
	t.Run("should hold for statements that were prepared before the key, and in an instance that replays the log", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table firms (k int primary key) strict, without rowid", "create table staff (k int primary key) strict, without rowid",
			"insert into firms values (1), (2)", "insert into staff values (7)")
		remove, err := db.PrepareContext(t.Context(), "delete from firms where k = ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, remove.Close()) }()
		exec(t, db, "alter table staff add column firm int references firms (k)")
		_, err = db.ExecContext(t.Context(), "insert into staff values (8, 3)")
		sqliteError(t, 19, 787, "FOREIGN KEY constraint failed", err)
		is.Equal(t, "FOREIGN KEY constraint failed; a row with the values must be in the table that is referenced when the statement ends: staff (firm) REFERENCES firms (k)", err.Error())
		exec(t, db, "insert into staff values (8, 2)")
		_, err = remove.ExecContext(t.Context(), 2)
		sqliteError(t, 19, 787, "FOREIGN KEY constraint failed", err)
		res, err := remove.ExecContext(t.Context(), 1)
		is.Equal(t, int64(1), affected(t, res, err))
		is.NotError(t, db.Close())

		b := w.serve(t, "b")
		_, err = b.ExecContext(t.Context(), "delete from firms")
		sqliteError(t, 19, 787, "FOREIGN KEY constraint failed", err)
		is.Equal(t, "k INT, firm INT: 7 <nil>; 8 2", rowsText(t, b, "select * from staff"))
	})

	t.Run("should count the rows of the statement alone, and roll back what its actions did", func(t *testing.T) {
		db := newWorld(t).serve(t, "a")
		exec(t, db, "create table firms (k int primary key) strict, without rowid",
			"create table staff (k int primary key, firm int references firms (k) on delete cascade, second int references firms (k) on delete set null) strict, without rowid",
			"insert into firms values (1), (2)", "insert into staff values (7, 1, 2), (8, 1, 1), (9, 2, 1)")
		tx := begin(t, db, nil)
		res, err := tx.ExecContext(t.Context(), "delete from firms where k = 1")
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "k INT, firm INT, second INT: 9 2 <nil>", rowsText(t, tx, "select * from staff"))
		is.NotError(t, tx.Rollback())
		is.Equal(t, "k INT, firm INT, second INT: 7 1 2; 8 1 1; 9 2 1", rowsText(t, db, "select * from staff"))
	})
}

func TestForeignKeys_onUpdate(t *testing.T) {
	t.Run("should change the rows that reference a changed value, for statements that were prepared before the key, in an instance that replays the log too, and count the rows of the statement alone", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table firms (k int primary key, name text unique) strict, without rowid",
			"create table staff (firm int references firms (k) on update cascade, n int, primary key (firm, n)) strict, without rowid",
			"insert into firms values (1, 'a'), (2, 'b')", "insert into staff values (1, 7), (1, 8), (2, 7)")
		move, err := db.PrepareContext(t.Context(), "update firms set k = ?, name = ? where k = ?")
		is.NotError(t, err)
		defer func() { is.NotError(t, move.Close()) }()
		res, err := move.ExecContext(t.Context(), 3, "c", 1)
		is.Equal(t, int64(1), affected(t, res, err))
		exec(t, db, "alter table staff add column name text references firms (name) on delete set null on update cascade", "update staff set name = 'c' where n = 7")
		res, err = move.ExecContext(t.Context(), 4, "d", 3)
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "firm INT, n INT, name TEXT: 2 7 d; 4 7 d; 4 8 <nil>", rowsText(t, db, "select * from staff"))
		tx := begin(t, db, nil)
		res, err = tx.ExecContext(t.Context(), "update firms set k = k + 10")
		is.Equal(t, int64(2), affected(t, res, err))
		is.Equal(t, "firm INT, n INT: 12 7; 14 7; 14 8", rowsText(t, tx, "select firm, n from staff"))
		is.NotError(t, tx.Rollback())
		is.NotError(t, db.Close())

		b := w.serve(t, "b")
		is.Equal(t, "firm INT, n INT, name TEXT: 2 7 d; 4 7 d; 4 8 <nil>", rowsText(t, b, "select * from staff"))
		_, err = b.ExecContext(t.Context(), "update firms set k = 9")
		sqliteError(t, 19, 1555, "UNIQUE constraint failed: firms.k", err)
		res, err = b.ExecContext(t.Context(), "update firms set k = 9 where k = 2")
		is.Equal(t, int64(1), affected(t, res, err))
		is.Equal(t, "firm INT, n INT, name TEXT: 4 7 d; 4 8 <nil>; 9 7 d", rowsText(t, b, "select * from staff"))
	})
}

func TestReadSpoolAlias(t *testing.T) {
	w := newWorld(t)
	o := w.options("a")
	o.SpoolLimit = 48
	db, err := s4ql.OpenStore(t.Context(), w.host, w.client(), o, coreOptions())
	is.NotError(t, err)
	defer func() { is.NotError(t, db.Close()) }()
	is.NotError(t, db.PingContext(t.Context()))
	exec(t, db, "create table t(k int primary key,v int) strict, without rowid", "insert into t values(1,1)", "insert into t values(2,2)")
	tx := begin(t, db, nil)
	_, err = tx.ExecContext(t.Context(), "insert into t values(3,3)")
	is.NotError(t, err)
	ro := begin(t, db, &sql.TxOptions{ReadOnly: true})
	const q = "select v+1 as n from t order by n desc"
	const scalar = "(select count(*) as c from t group by k order by c,k limit 1)"
	for _, r := range []querier{db, ro, tx} {
		_, err = query(t.Context(), r, q)
		is.Error(t, s4ql.ErrSpoolLimit, err)
		want := int64(3)
		if r == tx {
			want = 4
		}
		is.EqualSlice(t, []int64{want}, values(t, r, q+", k limit 1"))
		// Either spool fits alone, but the statement must pay for both.
		is.EqualSlice(t, []int64{1}, values(t, r, "select k from t where k="+scalar))
		_, err = query(t.Context(), r, "select v+1 as n from t where k="+scalar+" order by n")
		is.Error(t, s4ql.ErrSpoolLimit, err)
	}
	is.NotError(t, ro.Rollback())
	is.NotError(t, tx.Commit())
	is.EqualSlice(t, []int64{3}, values(t, db, "select count(*) from t"))
}

func TestReadSpoolAliasFault(t *testing.T) {
	_, db, vfs := counted(t)
	exec(t, db, "create table t(k int primary key,v text) strict, without rowid")
	tx := begin(t, db, nil)
	v := strings.Repeat("x", 64000)
	for i := range 32 {
		_, err := tx.ExecContext(t.Context(), "insert into t values(?,?)", i, v)
		is.NotError(t, err)
	}
	vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.Temp, Times: 1})
	_, err := query(t.Context(), tx, "select lower(v) as n from t order by n")
	is.True(t, vfs.Failures() > 0)
	is.True(t, err != nil)
	_, err = query(t.Context(), db, "select count(*) from t")
	is.Error(t, s4ql.ErrStopped, err)
	_ = tx.Rollback()
}
