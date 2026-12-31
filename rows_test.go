package s4ql_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/ctxtest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
)

// three rows in t1 on a new instance.
func three(t *testing.T) (*world, *sql.DB) {
	t.Helper()
	w := newWorld(t)
	db := w.serve(t, "a")
	exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)", "insert into t1 (v1) values (3)")...)
	return w, db
}

// held opens [readers] queries on db, each with the context that ctx gives it, and reads one row of
// each, so that each holds a connection of the pool and the read of that connection.
func held(t *testing.T, db *sql.DB, ctx func() context.Context) []*sql.Rows {
	t.Helper()
	return heldBy(t, db, select1, ctx)
}

// joined is [select1] as a join, over [pairs], that holds two scans open between two rows: the row of t1 can have several in t2.
const joined = "select a.v1 from t1 as a join t2 as b on b.v1 = a.v1 order by a.v1, b.v1, b.n"

// pairs are the statements that give each integer of t1 in the tests a row in t2.
var pairs = []string{"create table t2 (v1 int, n int, primary key (v1, n)) strict, without rowid", "insert into t2 (v1, n) values (1, 0), (2, 0), (3, 0), (4, 0), (5, 0)"}

// heldBy is [held] with the query src.
func heldBy(t *testing.T, db *sql.DB, src string, ctx func() context.Context) []*sql.Rows {
	t.Helper()
	var all []*sql.Rows
	for range readers {
		rows, err := db.QueryContext(ctx(), src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		all = append(all, rows)
	}
	return all
}

func TestValue(t *testing.T) {
	t.Run("should give a copy of a blob, which the application owns, and not nil for the empty blob", func(t *testing.T) {
		v := s4qlpb.Value_builder{Blob: []byte{1, 2}}.Build()
		got, err := s4ql.Value(v)
		is.NotError(t, err)
		got.([]byte)[0] = 9
		is.EqualSlice(t, []byte{1, 2}, v.GetBlob())

		got, err = s4ql.Value(s4qlpb.Value_builder{Blob: []byte{}}.Build())
		is.NotError(t, err)
		is.True(t, got.([]byte) != nil)
	})

	t.Run("should give nil for NULL, and an internal error for a value of no kind", func(t *testing.T) {
		got, err := s4ql.Value(s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build())
		is.NotError(t, err)
		is.Equal(t, nil, got)
		_, err = s4ql.Value(&s4qlpb.Value{})
		is.True(t, errors.Is(err, engine.ErrInternal))
	})
}

func TestRows(t *testing.T) {
	for _, form := range []struct{ name, src string }{
		{"rows of one scan", select1},
		{"rows of a join", joined},
	} {
		t.Run(form.name, func(t *testing.T) { testRows(t, form.src) })
	}
}

// testRows checks the rows of the query src, which gives the integers of t1 in their order.
func testRows(t *testing.T, src string) {
	t.Run("should free the read when the rows are closed early", func(t *testing.T) {
		_, db := three(t)
		for _, rows := range heldBy(t, db, src, t.Context) {
			is.NotError(t, rows.Close())
			is.NotError(t, rows.Err())
			is.NotError(t, rows.Close())
		}
		readersFree(t, db)

		// Rows that are closed before their first row.
		for range readers {
			rows, err := db.QueryContext(t.Context(), src)
			is.NotError(t, err)
			is.NotError(t, rows.Close())
		}
		readersFree(t, db)
	})

	t.Run("should free the read when the rows are read to the end, without a close", func(t *testing.T) {
		_, db := three(t)
		for _, rows := range heldBy(t, db, src, t.Context) {
			n := 1
			for rows.Next() {
				n++
			}
			is.Equal(t, 3, n)
			is.NotError(t, rows.Err())
		}
		readersFree(t, db)
	})

	t.Run("should free the read when the context of the query ends, without a close", func(t *testing.T) {
		_, db := three(t)
		ctx, cancel := context.WithCancel(t.Context())
		all := heldBy(t, db, src, func() context.Context { return ctx })
		cancel()
		// database/sql closes the rows by itself, some time after the context has ended. The check
		// waits for the reads, so a slower machine cannot make it fail.
		readersFree(t, db)
		for _, rows := range all {
			for rows.Next() {
			}
			is.Error(t, context.Canceled, failed(t, rows.Err()))
		}
	})

	t.Run("should run as many reads at once as the pool has connections, and make a further statement wait until a connection is free or its context ends", func(t *testing.T) {
		_, db := three(t)
		db.SetMaxOpenConns(readers)
		all := heldBy(t, db, src, t.Context)
		is.Equal(t, readers, db.Stats().InUse)

		// A slower machine ends the context all the same.
		for _, run := range []func(ctx context.Context) error{
			func(ctx context.Context) error { _, err := db.QueryContext(ctx, src); return err },
			// A query that is run to its end by Exec needs a connection too, and so does a write, which
			// is then not run.
			func(ctx context.Context) error { _, err := db.ExecContext(ctx, select1); return err },
			func(ctx context.Context) error {
				_, err := db.ExecContext(ctx, "insert into t1 (v1) values (9)")
				return err
			},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			err := run(ctx)
			cancel()
			is.Error(t, context.DeadlineExceeded, failed(t, err))
		}
		is.Equal(t, readers, db.Stats().OpenConnections)

		// A query that waits gets the connection that is freed.
		type answer struct {
			values []int64
			err    error
		}
		got := make(chan answer, 1)
		go func() {
			var a answer
			a.values, a.err = query(t.Context(), db, select1)
			got <- a
		}()
		is.NotError(t, all[0].Close())
		a := <-got
		is.NotError(t, a.err)
		is.EqualSlice(t, []int64{1, 2, 3}, a.values)

		// A write commits on that connection, and the next query on it sees the write.
		exec(t, db, "insert into t1 (v1) values (4)")
		is.EqualSlice(t, []int64{1, 2, 3, 4}, values(t, db, src))

		// The reads that are still held see the state of their start, from the row that each is at.
		for _, rows := range all[1:] {
			is.EqualSlice(t, []int64{1, 2, 3}, from(t, rows))
		}
		readersFree(t, db)
	})

	t.Run("should read and close rows from a goroutine that is locked to its thread, and from others", func(t *testing.T) {
		_, db := three(t)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// database/sql closes the rows from a goroutine of its own when the context ends.
		ctx, cancel := context.WithCancel(t.Context())
		rows, err := db.QueryContext(ctx, src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		cancel()
		readersFree(t, db)

		// Rows that another goroutine has started to read.
		started := make(chan *sql.Rows, 1)
		go func() {
			rows, err := db.QueryContext(t.Context(), src)
			if err == nil {
				rows.Next()
			}
			started <- rows
		}()
		rows = <-started
		is.True(t, rows != nil)
		is.True(t, rows.Next())
		is.NotError(t, rows.Close())

		// Rows that the close of the database closes, from this goroutine.
		heldBy(t, db, src, t.Context)
		is.NotError(t, db.Close())
	})

	t.Run("should refuse a statement that reads on a connection whose rows are open as not supported, at once, and run it after the rows are closed", func(t *testing.T) {
		_, db := three(t)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, conn.Close()) }()
		prepared, err := conn.PrepareContext(t.Context(), select1)
		is.NotError(t, err)
		first, err := conn.QueryContext(t.Context(), src)
		is.NotError(t, err)
		// The rows are closed before the connection also when the test fails, or the close of the
		// connection would wait for them.
		defer func() { _ = first.Close() }()
		is.True(t, first.Next())

		const want = "a statement that reads on a connection whose rows of an earlier query are open"
		_, err = conn.QueryContext(t.Context(), src)
		is.Equal(t, want, notSupported(t, err))
		_, err = conn.ExecContext(t.Context(), select1)
		is.Equal(t, want, notSupported(t, err))
		_, err = prepared.QueryContext(t.Context())
		is.Equal(t, want, notSupported(t, err))
		is.Equal(t, want, notSupported(t, conn.QueryRowContext(t.Context(), select1).Scan(new(int64))))

		// A write needs no read, and the rows that are open do not see it. Another connection is not
		// refused.
		_, err = conn.ExecContext(t.Context(), "insert into t1 (v1) values (4)")
		is.NotError(t, err)
		is.EqualSlice(t, []int64{1, 2, 3, 4}, values(t, db, src))
		is.EqualSlice(t, []int64{1, 2, 3}, from(t, first))

		// The rows have ended, and the connection reads again.
		second, err := conn.QueryContext(t.Context(), src)
		is.NotError(t, err)
		var n int
		for second.Next() {
			n++
		}
		is.NotError(t, second.Err())
		is.Equal(t, 4, n)
		is.NotError(t, prepared.Close())
	})

	t.Run("should close the rows that are left open when the database is closed, and fail them", func(t *testing.T) {
		w, db := three(t)
		all := heldBy(t, db, src, t.Context)
		unread, err := db.QueryContext(t.Context(), "insert into t1 (v1) values (4)")
		is.NotError(t, err)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)

		// The instance cannot close while a read is held, so the close would fail after its timeout
		// if the rows were left.
		is.NotError(t, db.Close())
		closed := func(err error) {
			t.Helper()
			is.Error(t, s4ql.ErrStopped, failed(t, err))
			is.Equal(t, "s4ql: the instance has stopped: closed", err.Error())
		}
		for _, rows := range all {
			is.True(t, !rows.Next())
			closed(rows.Err())
			is.NotError(t, rows.Close())
		}
		// The insert is committed, and its rows, which hold nothing, do not say otherwise.
		is.True(t, !unread.Next())
		is.NotError(t, unread.Err())
		is.NotError(t, unread.Close())

		// A connection that the application holds still reaches the instance, which is closed.
		_, err = conn.ExecContext(t.Context(), insert1)
		closed(err)
		_, err = conn.QueryContext(t.Context(), src)
		closed(err)
		closed(conn.PingContext(t.Context()))
		is.NotError(t, conn.Close())

		// The lease is released, and the cache is closed, which the world checks when the test ends.
		is.EqualSlice(t, []int64{1, 2, 3, 4}, values(t, w.serve(t, "b"), src))
	})

	t.Run("should raise a panic of the engine between two rows on the goroutine that calls Next, with the read freed, and go on serving", func(t *testing.T) {
		w := newWorld(t)
		h := &rowHost{Free: w.host}
		db, err := s4ql.OpenStore(t.Context(), h, w.client(), w.options("a"), coreOptions())
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)")...)

		rows, err := db.QueryContext(t.Context(), src)
		is.NotError(t, err)
		h.at(func() { panic(errPanic) })
		// The engine yields after it has given a row, so the first row comes, and the panic comes at
		// the second.
		ok, v := next(rows)
		is.True(t, ok && v == nil, fmt.Sprint(v))
		ok, v = next(rows)
		is.True(t, !ok)
		is.Equal(t, any(errPanic), v)
		h.at(nil)

		// The rows are closed, and say so.
		ok, v = next(rows)
		is.True(t, !ok && v == nil, fmt.Sprint(v))
		is.Equal(t, "s4ql: internal error: the query panicked", failed(t, rows.Err()).Error())
		is.NotError(t, rows.Close())

		// The read is free, the instance serves, and it closes in time and releases the lease.
		readersFree(t, db)
		exec(t, db, "insert into t1 (v1) values (3)")
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, db, src))
		is.NotError(t, db.Close())
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, w.serve(t, "b"), src))
	})

	t.Run("should give a panic at the end of the reading as an internal error of Close, and log it with its stack", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)")...)

		// The engine logs the event of the query when the reading of its rows has ended, in the close.
		rows, err := db.QueryContext(t.Context(), src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		log.arm(true)
		v, err := closeRows(rows)
		log.arm(false)
		is.True(t, v == nil, fmt.Sprint(v))
		is.Equal(t, "s4ql: internal error: the query panicked: a panic of the test", failed(t, err).Error())
		panics := log.lines.of("panic")
		is.Equal(t, 1, len(panics))
		is.True(t, strings.HasPrefix(panics[0], `level=ERROR msg=panic db.prefix=db panic="a panic of the test" stack="goroutine `), panics[0])

		is.True(t, !rows.Next())
		is.NotError(t, rows.Close())
		readersFree(t, db)
		exec(t, db, "insert into t1 (v1) values (3)")
		is.NotError(t, db.Close())
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, w.serve(t, "b"), src))
	})

	t.Run("should not raise a panic at the end of the reading when database/sql closes the rows from its own goroutine, as the context of the query ends", func(t *testing.T) {
		w := newWorld(t)
		panicked := make(chan struct{})
		log := &panickyLog{panicked: panicked}
		db := openLogged(t, w, w.host, log)
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)")...)

		ctx, cancel := context.WithCancel(t.Context())
		rows, err := db.QueryContext(ctx, src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		log.arm(true)
		cancel()
		// A panic that is never logged ends in the timeout of go test.
		<-panicked
		log.arm(false)

		readersFree(t, db)
		is.Equal(t, 1, len(log.lines.of("panic")))
		is.True(t, !rows.Next())
		is.Error(t, context.Canceled, failed(t, rows.Err()))
		is.NotError(t, rows.Close())
		exec(t, db, "insert into t1 (v1) values (3)")
		is.EqualSlice(t, []int64{1, 2, 3}, values(t, db, src))
	})

	t.Run("should count rows whose close panics as closed, so that their connection can go back to the pool", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, append(pairs, t1, insert1)...)
		conn, err := db.Conn(t.Context())
		is.NotError(t, err)

		is.NotError(t, conn.Raw(func(driverConn any) error {
			// Nothing has read the rows, so their close logs the event of the query, and panics there.
			rows, err := driverConn.(driver.QueryerContext).QueryContext(t.Context(), src, nil)
			is.NotError(t, err)
			is.True(t, !driverConn.(driver.Validator).IsValid())
			log.arm(true)
			v := func() (v any) {
				defer func() { v = recover() }()
				_ = rows.Close()
				return nil
			}()
			log.arm(false)
			is.Equal(t, any(errPanic), v)
			is.True(t, driverConn.(driver.Validator).IsValid())
			return nil
		}))
		is.NotError(t, conn.Close())
		is.EqualSlice(t, []int64{1}, values(t, db, src))
	})

	t.Run("should not raise a panic at the end of the reading when the close of the database closes the rows, and log it", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)")...)

		rows, err := db.QueryContext(t.Context(), src)
		is.NotError(t, err)
		is.True(t, rows.Next())
		log.arm(true)
		is.NotError(t, db.Close())
		log.arm(false)
		is.Equal(t, 1, len(log.lines.of("panic")))
		is.EqualSlice(t, []string{"level=INFO msg=close db.prefix=db"}, log.lines.of("close"))

		// No later call gives it.
		is.True(t, !rows.Next())
		is.Error(t, s4ql.ErrStopped, failed(t, rows.Err()))
		is.NotError(t, rows.Close())
		is.EqualSlice(t, []int64{1, 2}, values(t, w.serve(t, "b"), src))
	})

	t.Run("should give an error of a row at the call after the row before it, and nothing after that", func(t *testing.T) {
		_, db := three(t)
		// The third row fails.
		from, by, _ := strings.Cut(src, " order by ")
		key, _, _ := strings.Cut(by, ",")
		rows, err := db.QueryContext(t.Context(), from+" where 10 / ("+key+" - 3) < 99 order by "+by)
		is.NotError(t, err)
		for range 2 {
			is.True(t, rows.Next())
			is.NotError(t, rows.Err())
		}
		is.True(t, !rows.Next())
		is.Error(t, s4ql.ErrEvaluation, failed(t, rows.Err()))
		is.True(t, !rows.Next())
		is.NotError(t, rows.Close())
		readersFree(t, db)
	})

	t.Run("should log the statement when the rows have been read to their end, or are closed, and not before", func(t *testing.T) {
		w := newWorld(t)
		log := &panickyLog{}
		db := openLogged(t, w, w.host, log)
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)")...)
		events := func() int { return len(log.lines.of("statement")) }
		for _, read := range []int{0, 1, 2, 3} {
			before := events()
			rows, err := db.QueryContext(t.Context(), src)
			is.NotError(t, err)
			for i := range read {
				is.Equal(t, before, events())
				is.Equal(t, i < 2, rows.Next())
			}
			is.Equal(t, before+max(0, read-2), events())
			is.NotError(t, rows.Close())
			is.Equal(t, before+1, events())
		}
	})

}

func TestRows_task(t *testing.T) {
	t.Run("should start no task for the rows of a query, whether they are read or closed early", func(t *testing.T) {
		w := newWorld(t)
		h := &rowHost{Free: w.host}
		db, err := s4ql.OpenStore(t.Context(), h, w.client(), w.options("a"), coreOptions())
		is.NotError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		is.NotError(t, db.PingContext(t.Context()))
		exec(t, db, append(pairs, t1, insert1, "insert into t1 (v1) values (2)", "insert into t1 (v1) values (3)")...)

		tasks := func(src string, read int) int64 {
			t.Helper()
			before := h.tasks.Load()
			rows, err := db.QueryContext(t.Context(), src)
			is.NotError(t, err)
			for range read {
				is.True(t, rows.Next())
			}
			is.NotError(t, rows.Close())
			return h.tasks.Load() - before
		}
		for _, src := range []string{
			select1, "select v1 from t1 where v1 > 0 order by v1 limit 3", "select -v1 as x from t1 order by x", "select v1 from t1 order by random()",
			"select v1, count(*) as n from t1 group by v1 order by n, v1", joined,
			"select v1, count(*) over () as n from t1 order by v1", "select v1 from (select v1 from t1 union all select v1 from t1) order by v1",
		} {
			for read := range 3 {
				is.Equal(t, int64(0), tasks(src, read), src)
			}
		}
		is.Equal(t, int64(0), tasks("select count(*) from t1", 1))
		is.Equal(t, int64(0), tasks("insert into t1 (v1) values (4) returning v1", 1))
		is.Equal(t, int64(0), tasks("select n + 1 from (select count(*) as n from t1)", 1))
	})
}

func TestRows_sort(t *testing.T) {
	t.Run("should end a query with the error of the context when the context ends while the cache sorts its rows, and run the next query", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		// 10,000 rows, which the cache sorts in about ten periods of SQLite's progress handler, each of
		// which looks at the context once. 7919 is a prime that does not divide 10,000, so v orders the
		// rows otherwise than k, and no index has the order.
		const n = 10_000
		// readersFree reads t1.
		exec(t, db, t1, insert1, "create table big (k int primary key, v int not null) strict, without rowid")
		tx, err := db.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		for k := range n {
			_, err := tx.ExecContext(t.Context(), "insert into big (k, v) values (?, ?)", k, (k*7919)%n)
			is.NotError(t, err)
		}
		is.NotError(t, tx.Commit())
		// The row with the largest v: 2321 * 7919 is 18,379,999.
		const sorted, point = "select k from big order by v desc, k limit 1", "select k from big where k = 2321"

		// first runs the query src with ctx and gives the key of its first row, and the number of
		// calls of the context's Err by then, or the error of the query.
		first := func(ctx *ctxtest.Context, src string) (int64, int, error) {
			rows, err := db.QueryContext(ctx, src)
			if err != nil {
				return 0, ctx.Calls(), err
			}
			defer func() { _ = rows.Close() }()
			var k int64
			if !rows.Next() {
				return 0, ctx.Calls(), rows.Err()
			}
			calls := ctx.Calls()
			is.NotError(t, rows.Scan(&k))
			return k, calls, nil
		}
		k, calls, err := first(ctxtest.EndAtErr(t.Context(), math.MaxInt), sorted)
		is.NotError(t, err)
		is.Equal(t, int64(2321), k)
		// The driver and the engine look at the context as often for a query that reads one row by
		// its key, and SQLite's progress handler looks at it in the sort.
		_, pointCalls, err := first(ctxtest.EndAtErr(t.Context(), math.MaxInt), point)
		is.NotError(t, err)
		is.True(t, calls-pointCalls >= 5, fmt.Sprint("the context's Err was called ", calls, " times before the first row of the sort, and ", pointCalls, " before that of the key"))

		// A context that ends at any of those calls, also those of the sort, ends the query with its
		// error, and the next query on the same database gives the row.
		for at := 1; at <= calls; at++ {
			_, _, err := first(ctxtest.EndAtErr(t.Context(), at), sorted)
			is.Error(t, context.Canceled, failed(t, err), fmt.Sprint("ended at the call ", at))
			k, _, err := first(ctxtest.EndAtErr(t.Context(), math.MaxInt), sorted)
			is.NotError(t, err)
			is.Equal(t, int64(2321), k)
		}
		readersFree(t, db)
	})
}

func TestRows_blob(t *testing.T) {
	t.Run("should give each blob of the rows as bytes of the caller's own, which no later row, close, or statement changes, and whose change changes nothing stored, from a select and a RETURNING, in a transaction and outside one", func(t *testing.T) {
		w := newWorld(t)
		db := w.serve(t, "a")
		exec(t, db, "create table r (k int primary key, b blob, v int) strict, without rowid", "insert into r values (1, x'01', 0)", "insert into r values (2, x'02', 0)")
		const want = "k INT, b BLOB: 1 [1]; 2 [2]"
		selectBlobs := func(q querier) (*sql.Rows, error) {
			return q.QueryContext(t.Context(), "select b, b, b, b from r order by k")
		}
		returnBlobs := func(q querier) (*sql.Rows, error) {
			return q.QueryContext(t.Context(), "update r set v = v + 1 returning b, b, b, b")
		}

		for _, how := range []struct {
			name string
			inTx bool
			run  func(q querier) (*sql.Rows, error)
		}{
			{"a select", false, selectBlobs},
			{"a select in a transaction", true, selectBlobs},
			{"a RETURNING", false, returnBlobs},
			{"a RETURNING in a transaction", true, returnBlobs},
		} {
			var q querier = db
			var tx *sql.Tx
			if how.inTx {
				tx = begin(t, db, nil)
				q = tx
			}
			rows, err := how.run(q)
			is.NotError(t, err, how.name)
			var saved [][]byte
			for rows.Next() {
				var b []byte
				// database/sql hands a sql.RawBytes the driver's own slice without a copy. That is the only way to see through
				// database/sql that the driver's blob is a copy the application owns, so the test keeps a RawBytes past Next on purpose.
				var raw1, raw2 sql.RawBytes
				var a any
				is.NotError(t, rows.Scan(&b, &raw1, &raw2, &a), how.name)
				is.True(t, len(b) == 1 && len(raw1) == 1 && len(raw2) == 1 && len(a.([]byte)) == 1, how.name)
				is.EqualSlice(t, b, raw1, how.name)
				is.EqualSlice(t, b, raw2, how.name)
				is.EqualSlice(t, b, a.([]byte), how.name)
				// Mutate one uncloned driver slice and check that the other column of the same row is untouched.
				raw1[0] = 9
				is.EqualSlice(t, b, raw2, how.name)
				a.([]byte)[0] = 9
				is.EqualSlice(t, b, raw2, how.name)
				// Keep the uncloned driver slice across later rows, close, and subsequent statements.
				saved = append(saved, raw2)
			}
			is.NotError(t, rows.Err(), how.name)
			is.Equal(t, 2, len(saved), how.name)
			is.NotError(t, rows.Close(), how.name)
			if tx != nil {
				is.NotError(t, tx.Commit(), how.name)
			}
			// Check the stored rows before the updates below overwrite them.
			is.Equal(t, want, rowsText(t, db, "select k, b from r order by k"), how.name)
			exec(t, db, "update r set b = x'07'", "update r set b = x'01' where k = 1", "update r set b = x'02' where k = 2")

			// The bytes of a row that is behind, after the next row, the close, and other statements.
			// An update gives its rows in the order in which it draws them.
			slices.SortFunc(saved, bytes.Compare)
			is.EqualSlice(t, []byte{1}, saved[0], how.name)
			is.EqualSlice(t, []byte{2}, saved[1], how.name)
			is.Equal(t, want, rowsText(t, db, "select k, b from r order by k"), how.name)
		}
		is.NotError(t, db.Close())
		is.Equal(t, want, rowsText(t, w.serve(t, "b"), "select k, b from r order by k"))
	})
}

// closeRows is [sql.Rows.Close] of rows, with the value of a panic in it, if it panicked.
func closeRows(rows *sql.Rows) (v any, err error) {
	defer func() { v = recover() }()
	return nil, rows.Close()
}

// panickyLog is a log in the text format of log/slog, whose handler panics with [errPanic] at the
// event of a statement while it is armed, and else calls a function of the test there while one is
// set. If panicked is non-nil, it is closed once after the first "panic" event is written.
type panickyLog struct {
	lines     lines
	armed     atomic.Bool
	on        atomic.Pointer[func()]
	panicked  chan struct{}
	panicOnce sync.Once
}

// arm the log, or disarm it.
func (p *panickyLog) arm(armed bool) {
	p.armed.Store(armed)
}

// at the event of a statement, call f from now on, or nothing if f is nil. f can set the next.
func (p *panickyLog) at(f func()) {
	if f == nil {
		p.on.Store(nil)
		return
	}
	p.on.Store(&f)
}

func (p *panickyLog) handler() slog.Handler {
	return &panickyHandler{log: p, Handler: slog.NewTextHandler(&p.lines, &slog.HandlerOptions{Level: slog.LevelDebug})}
}

type panickyHandler struct {
	log *panickyLog
	slog.Handler
}

func (h *panickyHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "statement" {
		if h.log.armed.Load() {
			panic(errPanic)
		}
		if f := h.log.on.Load(); f != nil {
			(*f)()
		}
	}
	err := h.Handler.Handle(ctx, r)
	if r.Message == "panic" && h.log.panicked != nil {
		h.log.panicOnce.Do(func() { close(h.log.panicked) })
	}
	return err
}

func (h *panickyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &panickyHandler{log: h.log, Handler: h.Handler.WithAttrs(attrs)}
}

func (h *panickyHandler) WithGroup(name string) slog.Handler {
	return &panickyHandler{log: h.log, Handler: h.Handler.WithGroup(name)}
}

// errPanic is the value of the panics that the tests plant.
var errPanic = errors.New("a panic of the test")

// rowHost is the host of the world, which calls a function of the test at the yield between two
// rows of a query, while one is set.
type rowHost struct {
	*sim.Free
	between atomic.Pointer[func()]
	// tasks counts those that are not of the lease, a snapshot, or a catch-up, which the instance starts by its own clock.
	tasks atomic.Int64
}

func (h *rowHost) Go(ctx context.Context, name string, f func(ctx context.Context)) host.Task {
	if !slices.ContainsFunc([]string{"lease of ", "snapshot of ", "renewals during a catch-up of "}, func(own string) bool { return strings.HasPrefix(name, own) }) {
		h.tasks.Add(1)
	}
	return h.Free.Go(ctx, name, f)
}

// at the yield between two rows, call f from now on, or nothing if f is nil.
func (h *rowHost) at(f func()) {
	if f == nil {
		h.between.Store(nil)
		return
	}
	h.between.Store(&f)
}

func (h *rowHost) Yield(ctx context.Context, site string) {
	if f := h.between.Load(); f != nil && site == "engine: between two rows of a query" {
		(*f)()
	}
	h.Free.Yield(ctx, site)
}

// next is [sql.Rows.Next] of rows, and the value of a panic in it, if it panicked, as an application
// that recovers panics sees it.
func next(rows *sql.Rows) (ok bool, v any) {
	defer func() { v = recover() }()
	return rows.Next(), nil
}
