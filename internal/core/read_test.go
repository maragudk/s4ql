package core_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
)

// onceHook is a host that calls the function that [onceHook.on] gave a site at the next yield of
// that site, and then no more.
type onceHook struct {
	host.Host
	mu sync.Mutex
	f  map[string]func()
}

// on the next yield of the site, call f.
func (h *onceHook) on(site string, f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.f == nil {
		h.f = map[string]func(){}
	}
	h.f[site] = f
}

func (h *onceHook) Yield(ctx context.Context, site string) {
	h.mu.Lock()
	f := h.f[site]
	delete(h.f, site)
	h.mu.Unlock()
	if f != nil {
		f()
	}
	h.Host.Yield(ctx, site)
}

// yieldHook is a host that calls the function in f, if there is one, at each yield of the site.
type yieldHook struct {
	host.Host
	site string
	f    atomic.Pointer[func()]
}

func (h *yieldHook) Yield(ctx context.Context, site string) {
	if f := h.f.Load(); f != nil && site == h.site {
		(*f)()
	}
	h.Host.Yield(ctx, site)
}

func TestReadTx_Scan(t *testing.T) {
	t.Run("should end a scan that is running when the instance stops", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2), upsert("t1", 3))

		r, err := startRead(t, d)
		is.NotError(t, err)
		closed := make(chan error, 1)
		var rows int
		var scanErr error
		for _, err := range r.Scan(t.Context(), "t1") {
			if err != nil {
				scanErr = err
				break
			}
			rows++
			if rows == 1 {
				// Close stops the instance at once, and then waits for the read to end.
				go func() { closed <- d.Close(t.Context()) }()
				<-d.Done()
			}
		}
		is.Equal(t, 1, rows)
		is.Error(t, core.ErrStopped, scanErr)
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, <-closed)
	})
}

func TestReadTx_Get(t *testing.T) {
	t.Run("should refuse a key that is not one of the table", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))

		r, err := startRead(t, d)
		is.NotError(t, err)
		for name, key := range map[string][]*s4qlpb.Value{
			"no values":       row(),
			"too many values": row(1, 2),
			"NULL":            row(nil),
			"text":            row("1"),
		} {
			_, err := r.Get(t.Context(), "t1", key)
			is.Error(t, core.ErrInvalid, err, name)
		}
		is.NotError(t, r.Close(t.Context()))
	})
}

// describeObjects gives each object on its own, in the order of the names.
func describeObjects(objects []core.Object) string {
	var all []string
	for _, o := range objects {
		kind := "table"
		if o.Index {
			kind = "index"
		}
		all = append(all, fmt.Sprintf("%v %v on %v", o.Name, kind, o.Table))
	}
	slices.Sort(all)
	return strings.Join(all, ", ")
}

func TestReadTx_Objects(t *testing.T) {
	t.Run("should list the tables, the indexes, and the indexes of the constraints, and none of the cache itself", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		objects := func(tx interface {
			Objects(ctx context.Context) ([]core.Object, error)
			RowsRead() int64
		}) string {
			before := tx.RowsRead()
			list, err := tx.Objects(t.Context())
			is.NotError(t, err)
			is.Equal(t, int64(len(list)), tx.RowsRead()-before)
			return describeObjects(list)
		}
		r, err := startRead(t, d)
		is.NotError(t, err)
		is.Equal(t, "", objects(r))
		is.NotError(t, r.Close(t.Context()))

		transact(t, d,
			createWith(withUnique(tableOf("T1", 1, "k", "a", "b"), 1, []uint32{1}, []uint32{2, 1})),
			createIndex("I1", "t1", 1), create("t2", 1, "k"))
		const committed = "I1 index on T1, T1 table on T1, sqlite_autoindex_T1_1 index on T1, sqlite_autoindex_T1_3 index on T1, t2 table on t2"

		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		is.Equal(t, committed, objects(tx))
		is.NotError(t, tx.DropTable(t.Context(), "t1"))
		is.NotError(t, tx.CreateIndex(t.Context(), indexOf("i2", "t2", 0)))
		is.Equal(t, "i2 index on t2, t2 table on t2", objects(tx))
		r, err = startRead(t, d)
		is.NotError(t, err)
		is.Equal(t, committed, objects(r))
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, tx.Rollback(t.Context()))

		r, err = startRead(t, w.serveNext(t, d, "b"))
		is.NotError(t, err)
		is.Equal(t, committed, objects(r))
		is.NotError(t, r.Close(t.Context()))
		_, err = r.Objects(t.Context())
		is.Error(t, core.ErrTxDone, err)
	})
}

func TestReadTx_Close(t *testing.T) {
	t.Run("should ignore a rollback that cannot be prepared after SQLite ended the transaction", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		r, err := startRead(t, d)
		is.NotError(t, err)
		is.NotError(t, r.LoseCacheTx())
		r.FailRollback()
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, d.Err())
	})

	t.Run("should stop when the rollback cannot be prepared", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		r, err := startRead(t, d)
		is.NotError(t, err)
		r.FailRollback()
		err = r.Close(t.Context())
		is.Error(t, core.ErrLocal, err)
		is.Error(t, core.ErrStopped, d.Err())
		is.Error(t, core.ErrRollbackOpen, err)
	})

	t.Run("should refuse every call after the read transaction has ended", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))

		r, err := startRead(t, d)
		is.NotError(t, err)
		is.NotError(t, r.Close(t.Context()))

		is.Error(t, core.ErrTxDone, r.Close(t.Context()))
		_, err = r.Table(t.Context(), "t1")
		is.Error(t, core.ErrTxDone, err)
		_, err = r.Tables(t.Context())
		is.Error(t, core.ErrTxDone, err)
		_, err = r.Get(t.Context(), "t1", row(1))
		is.Error(t, core.ErrTxDone, err)
		var scanned int
		for _, err := range r.Scan(t.Context(), "t1") {
			scanned++
			is.Error(t, core.ErrTxDone, err)
		}
		is.Equal(t, 1, scanned)
		_, err = r.Indexes(t.Context(), "t1")
		is.Error(t, core.ErrTxDone, err)
		_, err = r.Index(t.Context(), "i1")
		is.Error(t, core.ErrTxDone, err)
		scanned = 0
		for _, err := range r.ScanIndex(t.Context(), "t1", core.IndexScan{Index: "i1"}) {
			scanned++
			is.Error(t, core.ErrTxDone, err)
		}
		is.Equal(t, 1, scanned)
		_, _, err = r.ScanPlan(t.Context(), "t1", core.IndexScan{})
		is.Error(t, core.ErrTxDone, err)
	})

	t.Run("should refuse the plan of a scan of a table that does not exist, by an index that does not exist, and that pins too many columns", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		r, err := startRead(t, d)
		is.NotError(t, err)
		_, _, err = r.ScanPlan(t.Context(), "t9", core.IndexScan{})
		is.Error(t, core.ErrNoTable, err)
		_, _, err = r.ScanPlan(t.Context(), "t1", core.IndexScan{Index: "i9"})
		is.Error(t, core.ErrNoIndex, err)
		_, _, err = r.ScanPlan(t.Context(), "t1", core.IndexScan{Equal: row(1, 2)})
		is.Error(t, core.ErrInvalid, err)
		sql, plan, err := r.ScanPlan(t.Context(), "t1", core.IndexScan{})
		is.NotError(t, err)
		is.True(t, sql != "" && len(plan) > 0, sql)
		is.NotError(t, r.Close(t.Context()))
	})
}

func TestReader_Read(t *testing.T) {
	t.Run("should see one state, whatever is committed while it is open", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k", "v"), upsert("t1", 1, 10))

		r, err := startRead(t, d)
		is.NotError(t, err)
		transact(t, d, upsert("t1", 1, 11), upsert("t1", 2, 20))
		got, err := r.Get(t.Context(), "t1", row(1))
		is.NotError(t, err)
		is.Equal(t, "1,10", text(got))
		state, err := dump(t.Context(), r)
		is.NotError(t, err)
		is.Equal(t, "t1(k*0,v): 1,10", show(state))
		is.NotError(t, r.Close(t.Context()))
		is.Equal(t, "t1(k*0,v): 1,11 | 2,20", read(t, d))
	})

	// The adversarial review of 2026-11-26 found that such a read served the new, empty cache as
	// fresh.
	t.Run("should stop the instance, and serve nothing, when another instance has made a new cache at the path of the holder's", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			a := w.serve(t, "a", core.Options{})
			transact(t, a, create("t1", 1, "k"))

			// The cache, its write-ahead log, and its wal-index, which the VFS of a browser keeps in memory.
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(filepath.Join(w.dir, "a.db"+suffix)); suffix != "-shm" || !errors.Is(err, os.ErrNotExist) {
					is.NotError(t, err)
				}
			}
			_ = w.open(t, "a", core.Options{})

			_, err := startRead(t, a)
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			is.True(t, strings.Contains(err.Error(), "is not the one that the instance writes to"), err.Error())
			is.True(t, isDone(a))
			is.Error(t, core.ErrStopped, beginErr(t, a))
		})
	})

	for _, test := range []struct {
		commits int
		// again is whether the read fixes its state again, after the commits.
		again bool
	}{{commits: 1}, {commits: 2, again: true}} {
		t.Run(fmt.Sprint("should serve a read that fixes its state before ", test.commits, " commits and is checked after them"), func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				h := &yieldHook{Host: w.host, site: "core: a read before the check of the lease"}
				d := w.openWith(t, "a", h, w.client(), core.Options{})
				is.NotError(t, d.Wait(t.Context()))
				transact(t, d, create("t1", 1, "k"))
				before := w.manifest(t).Head

				// The commits run once, between the read of the position and the check after it.
				var once sync.Once
				commit := func() {
					once.Do(func() {
						for i := range test.commits {
							transact(t, d, upsert("t1", i))
						}
					})
				}
				h.f.Store(&commit)
				r, err := startRead(t, d)
				is.NotError(t, err)
				after := w.manifest(t).Head
				is.True(t, after != before)
				if test.again {
					is.Equal(t, after, r.Position())
				} else {
					is.Equal(t, before, r.Position())
				}
				is.NotError(t, r.Close(t.Context()))
				is.True(t, !isDone(d))
			})
		})
	}

	t.Run("should stop when the rollback before it fixes its state again cannot be prepared", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			h := &yieldHook{Host: w.host, site: "core: a read before the check of the lease"}
			d := w.openWith(t, "a", h, w.client(), core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			rd, err := d.Reader(t.Context())
			is.NotError(t, err)
			var once sync.Once
			commit := func() {
				once.Do(func() {
					transact(t, d, upsert("t1", 1))
					transact(t, d, upsert("t1", 2))
					rd.FailRollback()
				})
			}
			h.f.Store(&commit)
			_, err = rd.Read(t.Context())
			is.Error(t, core.ErrRollbackOpen, err)
			is.Error(t, core.ErrStopped, d.Err())
		})
	})

	// Instance a holds the lease, and a read on a passes its first check. a is then cut off from the
	// store for longer than its lease, b takes the lease, and commits X. a takes the lease back after
	// b has released it, and catches up. The read fixes its state between the two checks, and must be
	// served at a committed state of the log, never stop the instance. The review of 2026-11-27 found
	// the first case: a read on a cache that b shares and that b moved to X and then to Y stopped a,
	// because a's catch-up found the cache at the head and counted that as one change. The other two
	// fail if the catch-up records nothing when it is done.
	for _, test := range []struct {
		name string
		// shared is whether b runs on a's cache. With a cache of its own, b's commits reach a's
		// cache only through a's catch-up.
		shared bool
		// fixed is whether the read fixes its state at X, while a does not hold the lease. Otherwise
		// it fixes its state after a has caught up.
		fixed bool
	}{
		{name: "should serve a read whose state another instance on the same cache moved between its checks, while the instance had lost its lease", shared: true, fixed: true},
		{name: "should serve a read that fixes its state after the instance lost its lease and took it back on the same cache", shared: true},
		{name: "should serve a read that fixes its state after the instance lost its lease, took it back, and caught up"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				s := newScriptStore(w.client())
				h := &onceHook{Host: w.host}
				a := w.openWith(t, "a", h, s, core.Options{})
				is.NotError(t, a.Wait(t.Context()))
				transact(t, a, create("t1", 1, "k"))

				cache := "b"
				if test.shared {
					cache = "a"
				}
				var b *core.DB
				// takeOver cuts a off, has b take the lease, and has b commit X.
				takeOver := func() {
					s.on("swap", "", drop, -1)
					s.on("get", "", drop, -1)
					b = w.open(t, cache, core.Options{})
					is.NotError(t, b.Wait(t.Context()))
					transact(t, b, upsert("t1", 1))
				}
				// giveBack has b commit Y and release the lease, and waits until a serves again.
				giveBack := func() {
					transact(t, b, upsert("t1", 2))
					is.NotError(t, b.Close(t.Context()))
					s.clear()
					is.NotError(t, a.Wait(t.Context()))
				}
				fixing, fixed := "core: a read before the state of the cache is fixed", "core: a read before the check of the lease"
				if test.fixed {
					h.on(fixing, takeOver)
					h.on(fixed, giveBack)
				} else {
					h.on(fixing, func() { takeOver(); giveBack() })
				}

				r, err := startRead(t, a)
				is.NotError(t, err)
				head := w.manifest(t).Head
				is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)
				is.Equal(t, head, r.Position())
				state, err := dump(t.Context(), r)
				is.NotError(t, err)
				is.Equal(t, "t1(k*0): 1 | 2", show(state))
				is.NotError(t, r.Close(t.Context()))
				is.True(t, !isDone(a))
			})
		})
	}

	// again reads on the reader rd as often as n says, and holds each read to the manifest and to the state.
	again := func(t *testing.T, w *world, rd *core.Reader, n int, expected string) {
		t.Helper()
		for range n {
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			is.Equal(t, w.manifest(t).Head, r.Position())
			state, err := dump(t.Context(), r)
			is.NotError(t, err)
			is.Equal(t, expected, show(state))
			is.NotError(t, r.Close(t.Context()))
		}
	}

	t.Run("should give each read of one reader the newest state, with and without commits between them", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"))
		rd := newReader(t, d)
		again(t, w, rd, 3, "t1(k*0): ")
		var rows []string
		for i := range 20 {
			transact(t, d, upsert("t1", i))
			rows = append(rows, fmt.Sprint(i))
			again(t, w, rd, i%4, "t1(k*0): "+strings.Join(rows, " | "))
		}
		transact(t, d, dropTable("t1"), create("t2", 1, "k"))
		again(t, w, rd, 3, "t2(k*0): ")
	})

	for _, shared := range []bool{true, false} {
		t.Run(fmt.Sprint("should give a reader the newest state after another instance held the lease and committed, on the same cache: ", shared), func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				s := newScriptStore(w.client())
				a := w.openWith(t, "a", w.host, s, core.Options{})
				is.NotError(t, a.Wait(t.Context()))
				transact(t, a, create("t1", 1, "k"))
				rd := newReader(t, a)
				again(t, w, rd, 3, "t1(k*0): ")

				s.on("swap", "", drop, -1)
				s.on("get", "", drop, -1)
				cache := "b"
				if shared {
					cache = "a"
				}
				b := w.open(t, cache, core.Options{})
				is.NotError(t, b.Wait(t.Context()))
				transact(t, b, upsert("t1", 1))
				_, err := rd.Read(t.Context())
				is.Error(t, core.ErrNoLease, err)
				transact(t, b, dropTable("t1"), create("t2", 1, "k", "v"), upsert("t2", 1, 2))
				is.NotError(t, b.Close(t.Context()))
				s.clear()
				is.NotError(t, a.Wait(t.Context()))
				again(t, w, rd, 3, "t2(k*0,v): 1,2")
			})
		})
	}

	t.Run("should serve a reader of the file that the instance writes to after the files of the cache were deleted, and stop at the first read of a new one", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			a := w.serve(t, "a", core.Options{})
			transact(t, a, create("t1", 1, "k"))
			rd := newReader(t, a)
			again(t, w, rd, 2, "t1(k*0): ")
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(filepath.Join(w.dir, "a.db"+suffix)); suffix != "-shm" || !errors.Is(err, os.ErrNotExist) {
					is.NotError(t, err)
				}
			}
			again(t, w, rd, 2, "t1(k*0): ")
			transact(t, a, upsert("t1", 1))
			again(t, w, rd, 2, "t1(k*0): 1")

			_ = w.open(t, "a", core.Options{})
			other := newReader(t, a)
			for range 2 {
				_, err := other.Read(t.Context())
				is.Error(t, core.ErrStopped, err)
				is.Error(t, core.ErrLocal, err)
			}
			_, err := rd.Read(t.Context())
			is.Error(t, core.ErrStopped, err)
		})
	})

	t.Run("should give the newest state after a read that found the cache busy", func(t *testing.T) {
		w := newWorld(t)
		var o core.Options
		o.BusyPositions(3)
		d := w.serve(t, "a", o)
		transact(t, d, create("t1", 1, "k"))
		rd := newReader(t, d)
		var rows []string
		for err := error(nil); err == nil; {
			is.True(t, len(rows) < 10, "no read found the cache busy")
			transact(t, d, upsert("t1", len(rows)))
			rows = append(rows, fmt.Sprint(len(rows)))
			var r *core.ReadTx
			if r, err = rd.Read(t.Context()); err == nil {
				is.NotError(t, r.Close(t.Context()))
			} else {
				is.Error(t, core.ErrBusy, err)
			}
		}
		again(t, w, rd, 2, "t1(k*0): "+strings.Join(rows, " | "))
	})

	t.Run("should run a read transaction on each of twenty readers at once, each on the state of its start, while writes commit", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"))

		// Each reader starts its read transaction after one more commit than the reader before it.
		const n = 20
		var readers []*core.Reader
		var reads []*core.ReadTx
		var want []string
		for i := range n {
			transact(t, d, upsert("t1", i))
			want = append(want, fmt.Sprint(i))
			rd, err := d.Reader(t.Context())
			is.NotError(t, err)
			readers = append(readers, rd)
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			reads = append(reads, r)
		}
		is.Equal(t, n, d.Readers())
		transact(t, d, upsert("t1", n))

		for i, r := range reads {
			state, err := dump(t.Context(), r)
			is.NotError(t, err)
			is.Equal(t, "t1(k*0): "+strings.Join(want[:i+1], " | "), show(state))
		}
		for i, r := range reads {
			is.NotError(t, r.Close(t.Context()))
			is.NotError(t, readers[i].Close(t.Context()))
		}
		is.Equal(t, 0, d.Readers())
	})

	t.Run("should refuse a second read on a reader at once while its first is open, and start it once the first has ended", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		rd := newReader(t, d)
		first, err := rd.Read(t.Context())
		is.NotError(t, err)

		_, err = rd.Read(t.Context())
		is.Error(t, core.ErrReaderBusy, err)
		// The refusal leaves the first as it is, and another reader does not meet it.
		transact(t, d, upsert("t1", 2))
		state, err := dump(t.Context(), first)
		is.NotError(t, err)
		is.Equal(t, "t1(k*0): 1", show(state))
		is.Equal(t, "t1(k*0): 1 | 2", read(t, d))

		is.NotError(t, first.Close(t.Context()))
		second, err := rd.Read(t.Context())
		is.NotError(t, err)
		state, err = dump(t.Context(), second)
		is.NotError(t, err)
		is.Equal(t, "t1(k*0): 1 | 2", show(state))
		is.NotError(t, second.Close(t.Context()))
	})

	t.Run("should refuse a read whose context is done", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := newReader(t, d).Read(ctx)
		is.Error(t, context.Canceled, err)
	})

	t.Run("should refuse a read on an instance that does not serve, and serve it once the instance has the lease and has caught up", func(t *testing.T) {
		w := newWorld(t)
		holder := w.serve(t, "a", core.Options{})
		transact(t, holder, create("t1", 1, "k"), upsert("t1", 1))

		// A reader opens on a spare, whose cache is empty, and reads nothing there.
		spare := w.open(t, "b", core.Options{Watch: 10 * time.Millisecond})
		rd := newReader(t, spare)
		_, err := rd.Read(t.Context())
		is.Error(t, core.ErrNoLease, err)

		transact(t, holder, upsert("t1", 2))
		is.NotError(t, holder.Close(t.Context()))
		is.NotError(t, spare.Wait(t.Context()))
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		is.Equal(t, w.manifest(t).Head, r.Position())
		state, err := dump(t.Context(), r)
		is.NotError(t, err)
		is.Equal(t, "t1(k*0): 1 | 2", show(state))
		is.NotError(t, r.Close(t.Context()))
	})

	t.Run("should refuse a read whose lease ran out by the clocks after the state that it sees was fixed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			h := &yieldHook{Host: w.host, site: "core: a read before the check of the lease"}
			s := newScriptStore(w.client())
			d := w.openWith(t, "a", h, s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			is.NotError(t, readErr(t, d))

			// No renewal gets through, and the lease runs out while the read has fixed its state and
			// not yet been checked again.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			late := func() { time.Sleep(31 * time.Second) }
			h.f.Store(&late)
			is.Error(t, core.ErrNoLease, readErr(t, d))
		})
	})
}

func TestReadTx_Serving(t *testing.T) {
	t.Run("should refuse once the lease has run out by the clocks, while the calls of the transaction go on in the state that it fixed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))

			r, err := startRead(t, d)
			is.NotError(t, err)
			is.NotError(t, r.Serving(t.Context()))
			transact(t, d, upsert("t1", 2))
			is.NotError(t, r.Serving(t.Context()))
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			time.Sleep(31 * time.Second)

			is.Error(t, core.ErrNoLease, r.Serving(t.Context()))
			state, err := dump(t.Context(), r)
			is.NotError(t, err)
			is.Equal(t, "t1(k*0): 1", show(state))
			is.NotError(t, r.Close(t.Context()))
			is.Error(t, core.ErrTxDone, r.Serving(t.Context()))
		})
	})

	t.Run("should give the stop on an instance that has stopped", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		r, err := startRead(t, d)
		is.NotError(t, err)
		is.NotError(t, d.Close(t.Context()))
		is.Error(t, core.ErrStopped, r.Serving(t.Context()))
		is.NotError(t, r.Close(t.Context()))
	})
}

func TestDB_Reader(t *testing.T) {
	t.Run("should refuse to open a reader on an instance that is closed, with the stop and its cause", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		is.NotError(t, d.Close(t.Context()))
		_, err := d.Reader(t.Context())
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrClosed, err)
		is.Equal(t, 0, d.Readers())
	})

	t.Run("should make the close of the instance wait for a reader that is opening, which then leaves nothing open", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			// The connections to the cache are closed by the cleanups that are registered later,
			// which run first.
			vfs, err := faultvfs.New()
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, vfs.Close()) })
			h := &yieldHook{Host: w.host, site: "core: a reader before its open"}
			d := w.openWith(t, "a", h, w.client(), core.Options{VFS: vfs.Name()})
			is.NotError(t, d.Wait(t.Context()))

			// The instance is closed while the reader is about to open its connection. The close has
			// stopped the instance and closed the write connection, and waits for the reader.
			closed := make(chan error, 1)
			closing := func() {
				go func() {
					ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
					defer cancel()
					closed <- d.Close(ctx)
				}()
				time.Sleep(time.Minute)
				is.True(t, isDone(d))
				is.Equal(t, 0, vfs.OpenFiles())
				is.Equal(t, 0, len(closed))
			}
			h.f.Store(&closing)
			_, err = d.Reader(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrClosed, err)

			// The reader has woken the close, which returns without waiting for its context.
			start := time.Now()
			is.NotError(t, <-closed)
			is.Equal(t, 0, time.Since(start))
			is.Equal(t, 0, vfs.OpenFiles())
			is.Equal(t, 0, d.Readers())
		})
	})

	t.Run("should stop the instance for good when the files of the cache are deleted under it, without making an empty cache, and a start after it rebuilds the cache from the store", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		rd, err := d.Reader(t.Context())
		is.NotError(t, err)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		_, err = r.Get(t.Context(), "t1", row(1))
		is.NotError(t, err)
		is.NotError(t, r.Close(t.Context()))

		// The cache, its write-ahead log, and its wal-index, which the VFS of a browser keeps in memory.
		path := filepath.Join(w.dir, "a.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(path + suffix); suffix != "-shm" || !errors.Is(err, os.ErrNotExist) {
				is.NotError(t, err)
			}
		}

		// A new reader opens the cache that is there, and does not make one.
		_, err = d.Reader(t.Context())
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrLocal, err)
		is.True(t, strings.Contains(err.Error(), "open a reader: sqlite: unable to open database file (code 14)"), err.Error())
		is.True(t, isDone(d))
		is.Error(t, core.ErrLocal, d.Err())
		is.Equal(t, 1, d.Readers())
		_, err = rd.Read(t.Context())
		is.Error(t, core.ErrLocal, err)
		is.NotError(t, rd.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
		entries, err := os.ReadDir(w.dir)
		is.NotError(t, err)
		for _, e := range entries {
			t.Errorf("the file %v is left", e.Name())
		}

		// The start of a new instance makes a cache and replays the log into it.
		again := w.serve(t, "a", core.Options{})
		is.Equal(t, "t1(k*0): 1", read(t, again))
	})

	t.Run("should stop the instance for good when the cache cannot be opened for a reader, as for any local failure of the cache", func(t *testing.T) {
		w := newWorld(t)
		// The connections to the cache are closed by the cleanups that are registered later, which
		// run first.
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		d := w.serve(t, "a", core.Options{VFS: vfs.Name()})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		rd := newReader(t, d)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)

		// The next open of the file of the cache fails, as it does for a process that has no file
		// descriptor left.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Open, Files: faultvfs.MainDB, Times: 1})
		_, err = d.Reader(t.Context())
		is.Equal(t, 1, vfs.Failures())
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrLocal, err)
		is.True(t, isDone(d))
		is.Error(t, core.ErrLocal, d.Err())
		is.Equal(t, 1, d.Readers())

		// The stop ends the read transaction of the reader that is open, and no reader opens after it.
		_, err = r.Get(t.Context(), "t1", row(1))
		is.Error(t, core.ErrLocal, err)
		_, err = d.Reader(t.Context())
		is.Error(t, core.ErrLocal, err)
		is.Equal(t, 1, vfs.Failures())
		is.Error(t, core.ErrLocal, r.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))
	})
}

func TestReader_Close(t *testing.T) {
	t.Run("should end the read transaction that is open and close the connection, and do nothing a second time", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		rd, err := d.Reader(t.Context())
		is.NotError(t, err)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)
		_, err = r.Get(t.Context(), "t1", row(1))
		is.NotError(t, err)
		is.Equal(t, 1, d.Readers())

		is.NotError(t, rd.Close(t.Context()))
		is.Equal(t, 0, d.Readers())
		_, err = r.Get(t.Context(), "t1", row(1))
		is.Error(t, core.ErrTxDone, err)
		is.Error(t, core.ErrTxDone, r.Close(t.Context()))
		_, err = rd.Read(t.Context())
		is.Error(t, core.ErrReaderClosed, err)
		is.NotError(t, rd.Close(t.Context()))

		// The instance goes on, with other readers.
		is.Equal(t, "t1(k*0): 1", read(t, d))
	})

	t.Run("should close nothing while a scan of its read transaction runs, and close the reader after it", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2))
		rd, err := d.Reader(t.Context())
		is.NotError(t, err)
		r, err := rd.Read(t.Context())
		is.NotError(t, err)

		var rows []string
		for row, err := range r.Scan(t.Context(), "t1") {
			is.NotError(t, err)
			rows = append(rows, text(row))
			is.Error(t, core.ErrReaderInUse, rd.Close(t.Context()))
			is.Equal(t, 1, d.Readers())
		}
		is.EqualSlice(t, []string{"1", "2"}, rows)
		is.NotError(t, rd.Close(t.Context()))
		is.Equal(t, 0, d.Readers())
	})

	t.Run("should have nothing left to close after the close of the instance, which closes the connection of every reader, also under a read transaction that is open", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		var readers []*core.Reader
		var reads []*core.ReadTx
		for i := range 8 {
			rd, err := d.Reader(t.Context())
			is.NotError(t, err)
			readers = append(readers, rd)
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			// Half of the readers are idle, and half have a read transaction open.
			if i%2 == 0 {
				is.NotError(t, r.Close(t.Context()))
				continue
			}
			_, err = r.Tables(t.Context())
			is.NotError(t, err)
			reads = append(reads, r)
		}

		is.NotError(t, d.Close(t.Context()))
		cacheClosed(t, w.dir)
		for _, r := range reads {
			_, err := r.Tables(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrClosed, err)
		}
		for _, rd := range readers {
			_, err := rd.Read(t.Context())
			is.Error(t, core.ErrClosed, err)
			is.NotError(t, rd.Close(t.Context()))
			is.NotError(t, rd.Close(t.Context()))
		}
		for _, r := range reads {
			is.Error(t, core.ErrTxDone, r.Close(t.Context()))
		}
		is.Equal(t, 0, d.Readers())
	})

	t.Run("should close the readers of an instance that has stopped, whose stop has ended the read transaction of each", func(t *testing.T) {
		w := newWorld(t)
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		d := w.serve(t, "a", core.Options{VFS: vfs.Name()})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		var readers []*core.Reader
		var reads []*core.ReadTx
		for range 6 {
			rd, err := d.Reader(t.Context())
			is.NotError(t, err)
			readers = append(readers, rd)
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			reads = append(reads, r)
		}

		// The cache fails after the manifest swap of a commit, which stops the instance.
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: faultvfs.WAL})
		transact(t, d, upsert("t1", 2))
		is.True(t, vfs.Failures() > 0, "no write failed")
		is.True(t, isDone(d))
		vfs.Fail(faultvfs.Fault{})

		for i, r := range reads {
			_, err := r.Get(t.Context(), "t1", row(1))
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			var scanned int
			for _, err := range r.Scan(t.Context(), "t1") {
				scanned++
				is.Error(t, core.ErrLocal, err)
			}
			is.Equal(t, 1, scanned)
			// The read transaction of every second reader is left to the close of its reader, which
			// gives no error of the stop, as the close of a connection; the close of the transaction
			// itself gives it.
			if i%2 == 0 {
				err := r.Close(t.Context())
				is.Error(t, core.ErrStopped, err)
				is.True(t, errors.Is(err, d.Err()), fmt.Sprint(err))
			}
		}
		for _, rd := range readers[:3] {
			is.NotError(t, rd.Close(t.Context()))
			_, err := rd.Read(t.Context())
			is.Error(t, core.ErrLocal, err)
		}
		is.Equal(t, 3, d.Readers())

		// The close of the instance closes the others.
		is.NotError(t, d.Close(t.Context()))
		cacheClosed(t, w.dir)
		for _, rd := range readers[3:] {
			is.NotError(t, rd.Close(t.Context()))
		}
		is.Equal(t, 0, d.Readers())
	})
}

func TestReader_Read_replaced(t *testing.T) {
	t.Run("should stop with a local failure when an empty file has taken the place of the cache", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		path := filepath.Join(w.dir, "a.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(path + suffix); !errors.Is(err, os.ErrNotExist) {
				is.NotError(t, err)
			}
		}
		is.NotError(t, os.WriteFile(path, nil, 0o600))
		err := readErr(t, d)
		is.Error(t, core.ErrStopped, err)
		is.Error(t, core.ErrLocal, err)
		is.Error(t, core.ErrLocal, beginErr(t, d))
	})
}

func TestReadTx_GetColumns(t *testing.T) {
	w := newWorld(t)
	d := w.serve(t, "a", core.Options{})
	ct := nullableTable(typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_INT), 4)
	transact(t, d, createWith(ct), upsert("t", 1, "one", []byte{1}, 1.5, nil), upsert("t", 2, "two", []byte{2}, 2.5, 9))
	r, err := startRead(t, d)
	is.NotError(t, err)
	defer func() { is.NotError(t, r.Close(t.Context())) }()
	for _, positions := range [][]int{{-1}, {5}, {2, 1}, {2, 2}} {
		_, err := r.GetColumns(t.Context(), "t", row(1), positions)
		is.Error(t, core.ErrInvalid, err)
	}
	for _, positions := range [][]int{{}, {0, 1, 2, 4}, {1, 3}} {
		got, err := r.GetColumns(t.Context(), "t", row(1), positions)
		is.NotError(t, err)
		_, err = r.GetColumns(t.Context(), "t", row(2), positions)
		is.NotError(t, err)
		is.Equal(t, 5, len(got))
		for i, v := range got {
			is.Equal(t, slices.Contains(positions, i), v != nil)
		}
		if len(positions) == 4 {
			is.Equal(t, int64(1), got[0].GetInteger())
			is.Equal(t, "one", got[1].GetText())
			is.EqualSlice(t, []byte{1}, got[2].GetBlob())
			is.True(t, got[4].HasNull())
		}
	}
	is.Equal(t, int64(6), r.RowsRead())
}

func TestReadTx_columnSets(t *testing.T) {
	w := newWorld(t)
	d := w.serve(t, "a", core.Options{})
	var types []s4qlpb.Type
	var values []any
	for i := range 12 {
		types = append(types, s4qlpb.Type_TYPE_INT)
		values = append(values, i)
	}
	transact(t, d, createWith(typedTable("t", types...)), func(t *testing.T, tx *core.Tx) { is.NotError(t, tx.CreateIndex(t.Context(), indexOf("i", "t", 1, 2))) }, upsert("t", values...))
	// sets are the first n sets of columns of the table, each with its key.
	sets := func(n int) [][]int {
		var all [][]int
		for bits := range n {
			columns := []int{0}
			for i := range 11 {
				if bits&(1<<i) != 0 {
					columns = append(columns, i+1)
				}
			}
			if bits == 500 {
				columns = []int{}
			}
			all = append(all, columns)
		}
		return all
	}
	check := func(t *testing.T, columns []int, got []*s4qlpb.Value) {
		t.Helper()
		is.Equal(t, len(types), len(got))
		for i, v := range got {
			is.Equal(t, slices.Contains(columns, i), v != nil, fmt.Sprint(columns, i))
			if v != nil {
				is.Equal(t, int64(i), v.GetInteger())
			}
		}
	}
	for _, read := range []struct {
		name string
		row  func(t *testing.T, r *core.ReadTx, columns []int) []*s4qlpb.Value
	}{
		{"a row by its key", func(t *testing.T, r *core.ReadTx, columns []int) []*s4qlpb.Value {
			got, err := r.GetColumns(t.Context(), "t", row(0), columns)
			is.NotError(t, err)
			return got
		}},
		{"a scan", func(t *testing.T, r *core.ReadTx, columns []int) (got []*s4qlpb.Value) {
			for one, err := range r.ScanIndex(t.Context(), "t", core.IndexScan{Columns: columns}) {
				is.NotError(t, err)
				got = one
			}
			return got
		}},
		{"a scan by an index", func(t *testing.T, r *core.ReadTx, columns []int) (got []*s4qlpb.Value) {
			for one, err := range r.ScanIndex(t.Context(), "t", core.IndexScan{Index: "i", Columns: columns}) {
				is.NotError(t, err)
				got = one
			}
			return got
		}},
		{"a sorted scan", func(t *testing.T, r *core.ReadTx, columns []int) (got []*s4qlpb.Value) {
			for one, err := range r.ScanIndex(t.Context(), "t", core.IndexScan{Columns: columns, Order: []core.KeyColumn{{Position: 3}}}) {
				is.NotError(t, err)
				got = one
			}
			return got
		}},
	} {
		t.Run("should give the same values and keep few statements for 1,000 sets of columns in one transaction: "+read.name, func(t *testing.T) {
			r, err := startRead(t, d)
			is.NotError(t, err)
			defer func() { is.NotError(t, r.Close(t.Context())) }()
			prepared := r.Prepared()
			for range 2 {
				for _, columns := range sets(1000) {
					check(t, columns, read.row(t, r, columns))
				}
			}
			if read.name == "a sorted scan" {
				// It keeps those that it used last.
				is.True(t, r.Resting() < 256, fmt.Sprint(r.Resting(), " statements at rest"))
				return
			}
			// The sets, the columns of the index, the whole rows, and what finds the table.
			is.True(t, r.Prepared()-prepared <= 16+2+4, fmt.Sprint(r.Prepared()-prepared, " statements"))
		})
	}

	t.Run("should answer from an index alone that holds the columns, after many sets", func(t *testing.T) {
		r, err := startRead(t, d)
		is.NotError(t, err)
		defer func() { is.NotError(t, r.Close(t.Context())) }()
		for _, columns := range sets(100)[8:] {
			_, err := r.GetColumns(t.Context(), "t", row(0), columns)
			is.NotError(t, err)
		}
		_, plan, err := r.ScanPlan(t.Context(), "t", core.IndexScan{Index: "i", Columns: []int{0, 2}})
		is.NotError(t, err)
		is.EqualSlice(t, []string{"SCAN main.t USING COVERING INDEX i"}, plan)
	})

	t.Run("should take new sets in the next transaction of a connection", func(t *testing.T) {
		rd := newReader(t, d)
		for _, part := range [][][]int{sets(16), sets(32)[16:]} {
			r, err := rd.Read(t.Context())
			is.NotError(t, err)
			for i, columns := range part {
				before := r.Prepared()
				for range 2 {
					_, err := r.GetColumns(t.Context(), "t", row(0), columns)
					is.NotError(t, err)
				}
				if i > 0 {
					is.Equal(t, before+1, r.Prepared())
				}
			}
			is.NotError(t, r.Close(t.Context()))
		}
	})

	t.Run("should keep few statements when the caller changes the columns that it asked for", func(t *testing.T) {
		r, err := startRead(t, d)
		is.NotError(t, err)
		defer func() { is.NotError(t, r.Close(t.Context())) }()
		before := r.Prepared()
		columns := make([]int, 3)
		for _, set := range sets(1000) {
			if len(set) != 3 {
				continue
			}
			copy(columns, set)
			got, err := r.GetColumns(t.Context(), "t", row(0), columns)
			is.NotError(t, err)
			check(t, columns, got)
		}
		is.True(t, r.Prepared()-before <= 16+1+4, fmt.Sprint(r.Prepared()-before, " statements"))
	})

	t.Run("should sort the columns that a scan asked for alone, after many sets", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 4096})
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), typedTable("wide", append(slices.Clone(types), s4qlpb.Type_TYPE_BLOB)...)))
			for i := range 40 {
				is.NotError(t, tx.Upsert(t.Context(), "wide", row(append(append([]any{i}, values[1:]...), make([]byte, 64000))...)))
			}
		})
		r, err := startRead(t, d)
		is.NotError(t, err)
		defer func() { is.NotError(t, r.Close(t.Context())) }()
		for _, columns := range sets(100) {
			for range 2 {
				rows := 0
				for _, err := range r.ScanIndex(t.Context(), "wide", core.IndexScan{Columns: columns, Order: []core.KeyColumn{{Position: 3}, {Position: 0}}}) {
					is.NotError(t, err)
					rows++
				}
				is.Equal(t, 40, rows)
			}
		}
	})

	t.Run("should sort the columns that a scan by a key of more than 63 columns asked for alone, after many sets", func(t *testing.T) {
		d := newWorld(t).serve(t, "a", core.Options{SpoolLimit: 4096})
		wide := tableOf("wide", 6, manyColumns(72)...)
		wide.GetColumns()[70].SetType(s4qlpb.Type_TYPE_BLOB)
		positions := make([]any, 64)
		for i := range positions {
			positions[i] = 6 + i
		}
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), wide))
			is.NotError(t, tx.CreateIndex(t.Context(), indexOf("wide_i", "wide", positions...)))
			for i := range 40 {
				values := make([]any, 72)
				for at := range values {
					values[at] = i
				}
				values[70] = make([]byte, 64000)
				is.NotError(t, tx.Upsert(t.Context(), "wide", row(values...)))
			}
		})
		r, err := startRead(t, d)
		is.NotError(t, err)
		defer func() { is.NotError(t, r.Close(t.Context())) }()
		for position := range 40 {
			rows := 0
			for _, err := range r.ScanIndex(t.Context(), "wide", core.IndexScan{Index: "wide_i", Columns: []int{position, 71}}) {
				is.NotError(t, err)
				rows++
			}
			is.Equal(t, 40, rows)
		}
	})
}
