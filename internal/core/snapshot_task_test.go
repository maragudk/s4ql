package core_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/store/simstore"
)

// storedSnapshots are the objects of the snapshots in the store.
func storedSnapshots(s *simstore.Store) coretest.SnapshotObjects {
	objects := coretest.SnapshotObjects{}
	for _, key := range s.Keys() {
		if _, name, ok := strings.Cut(key, "/snapshots/"); ok {
			data, _, _ := s.Object(key)
			if n, err := format.ParseName(name[3:]); err == nil && name[:3] == name[3:5]+"/" {
				objects[n] = data
			}
		}
	}
	return objects
}

// named is the snapshot that the manifest names and what it says, by the decoder of the tests.
func (w *world) named(t *testing.T) (*coretest.DecodedSnapshot, string) {
	t.Helper()
	name := w.manifest(t).Snapshot
	is.True(t, name != format.Name{}, "the manifest names no snapshot")
	s, state, err := decodedState(storedSnapshots(w.store), name)
	is.NotError(t, err)
	return s, state.text()
}

func TestSnapshotDue(t *testing.T) {
	const mib = 1 << 20
	tests := []struct {
		name                    string
		least                   int
		commits, logBytes, size int64
		due                     bool
	}{
		{"should not be due before the least number of commits", 3, 2, 0, 0, false},
		{"should be due at the least number of commits", 3, 3, 0, 0, true},
		{"should count a mebibyte of the log as a commit", 3, 2, mib, 0, true},
		{"should not count less than a mebibyte as a whole commit", 3, 2, mib - 1, 0, false},
		{"should be due for few huge commits", 1000, 1, 999 * mib, 0, true},
		{"should wait for as many mebibytes as the last snapshot has", 3, 5, 4*mib - 1, 9 * mib, false},
		{"should be due at as many mebibytes as the last snapshot has", 3, 5, 4 * mib, 9 * mib, true},
		{"should go by the option when the last snapshot is smaller", 3, 2, 0, 2 * mib, false},
		{"should go by the size to the byte", 3, 4, 0, 4*mib + 1, false},
		{"should never be due for the largest option", math.MaxInt, 1 << 30, 0, 0, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.due, core.SnapshotDue(test.least, test.commits, test.logBytes, test.size))
		})
	}
}

func TestDB_Snapshot(t *testing.T) {
	t.Run("should write the state of the instance and name it in the manifest", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			transact(t, d, create("t2", 1, "k"), upsert("t2", 5))
			before := w.manifest(t)

			name, commit, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			after := w.manifest(t)
			is.Equal(t, name, after.Snapshot)
			is.Equal(t, before.Head, commit)
			is.Equal(t, before.Head, after.Head)
			s, state := w.named(t)
			is.Equal(t, commit, s.Commit)
			is.Equal(t, uint64(2), s.Commits)
			is.Equal(t, read(t, d), state)
		})
	})

	t.Run("should write nothing when the manifest names a snapshot of the same commit, also after a reopen", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			name, commit, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			keys := len(w.store.Keys())
			for range 2 {
				s := newScriptStore(w.client())
				again, of, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				is.Equal(t, name, again)
				is.Equal(t, commit, of)
				is.Equal(t, keys, len(w.store.Keys()))
				is.NotError(t, d.Close(t.Context()))
				d = w.openOn(t, "a", s, core.Options{})
				is.NotError(t, d.Wait(t.Context()))
			}
		})
	})

	t.Run("should send no part again that the snapshot before it has", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			o := core.Options{}
			o.SnapshotPartSize(1)
			d := w.openOn(t, "a", s, o)
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2), upsert("t1", 3))
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.Equal(t, 4, s.count("create", "/snapshots/"))
			transact(t, d, upsert("t1", 4))
			_, _, err = d.Snapshot(t.Context())
			is.NotError(t, err)
			// The new part and the head.
			is.Equal(t, 6, s.count("create", "/snapshots/"))
			_, state := w.named(t)
			is.Equal(t, read(t, d), state)
		})
	})

	t.Run("should send every part when the snapshot before it cannot be used", func(t *testing.T) {
		for _, what := range []what{missing, corrupt} {
			bubble(t, func(t *testing.T, w *world) {
				o := core.Options{}
				o.SnapshotPartSize(1)
				d := w.serve(t, "a", o)
				transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2))
				_, _, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				is.NotError(t, d.Close(t.Context()))

				s := newScriptStore(w.client())
				s.on("get", "/snapshots/", what, 2)
				d = w.openOn(t, "a", s, o)
				is.NotError(t, d.Wait(t.Context()))
				transact(t, d, upsert("t1", 3))
				_, _, err = d.Snapshot(t.Context())
				is.NotError(t, err)
				is.Equal(t, 4, s.count("create", "/snapshots/"))
				_, state := w.named(t)
				is.Equal(t, read(t, d), state)
			})
		}
	})

	t.Run("should refuse a log without a commit, an instance without the lease, and one that is closed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			d := w.serve(t, "a", core.Options{Tracer: spans.Tracer()})
			_, _, err := d.Snapshot(t.Context())
			is.Error(t, core.ErrInvalid, err)
			// The span does not blame the lease, which the instance has.
			span := last(t, spansNamed(spans, core.SpanSnapshot))
			is.Equal[any](t, "failed", attrsOf(span)[core.AttrOutcome])
			is.True(t, failedWith(span, "snapshot failed"))
			spare := w.open(t, "b", core.Options{})
			_, _, err = spare.Snapshot(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.NotError(t, d.Close(t.Context()))
			_, _, err = d.Snapshot(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Equal(t, 0, len(storedSnapshots(w.store)))
		})
	})

	t.Run("should not start with a context that is done", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			d := w.serve(t, "a", core.Options{Tracer: spans.Tracer()})
			transact(t, d, create("t1", 1, "k"))
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.Canceled, err)
			is.Equal(t, 0, len(spansNamed(spans, core.SpanSnapshot)))
		})
	})

	t.Run("should end with the context of the call, and name nothing after that", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			s.on("swap", "manifest", drop, 3)
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			elapse(2 * time.Minute)
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, 0, d.Readers())
			// A renewal that was sent with it, and whose outcome is unknown, is sent again as it is.
			if name := w.manifest(t).Snapshot; name != (format.Name{}) {
				_, state := w.named(t)
				is.Equal(t, read(t, d), state)
			}
		})
	})
}

func TestOptions_SnapshotCommits(t *testing.T) {
	t.Run("should write a snapshot in the background each time as many commits were made", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{SnapshotCommits: 3})
			transact(t, d, create("t1", 1, "k"))
			for i := range 9 {
				transact(t, d, upsert("t1", i))
				is.NotError(t, d.WaitSnapshot(t.Context()))
				synctest.Wait()
				if commits := i + 2; commits < 3 {
					is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
				} else {
					s, _ := w.named(t)
					is.Equal(t, uint64(commits/3*3), s.Commits)
				}
			}
			is.Equal(t, 0, d.Readers())
		})
	})

	t.Run("should write none without the option, and none for a negative number", func(t *testing.T) {
		for _, commits := range []int{0, -1} {
			bubble(t, func(t *testing.T, w *world) {
				d := w.serve(t, "a", core.Options{SnapshotCommits: commits})
				transact(t, d, create("t1", 1, "k"))
				for i := range 5 {
					transact(t, d, upsert("t1", i))
				}
				elapse(time.Hour)
				is.Equal(t, 0, len(storedSnapshots(w.store)))
				is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
			})
		}
	})

	t.Run("should count from the last snapshot of the log when another instance has written it, and write one when it starts to serve", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{SnapshotCommits: 4})
			transact(t, d, create("t1", 1, "k"))
			for i := range 4 {
				transact(t, d, upsert("t1", i))
				is.NotError(t, d.WaitSnapshot(t.Context()))
			}
			is.NotError(t, d.Close(t.Context()))
			first := w.manifest(t).Snapshot
			named, _ := w.named(t)
			is.Equal(t, uint64(4), named.Commits)

			b := w.serve(t, "b", core.Options{SnapshotCommits: 4})
			// The lease task looks for a snapshot that is due after it has said that the instance serves.
			synctest.Wait()
			is.NotError(t, b.WaitSnapshot(t.Context()))
			is.Equal(t, first, w.manifest(t).Snapshot)
			is.NotError(t, b.Close(t.Context()))

			c := w.serve(t, "b", core.Options{SnapshotCommits: 1})
			synctest.Wait()
			is.NotError(t, c.WaitSnapshot(t.Context()))
			s, _ := w.named(t)
			is.Equal(t, uint64(5), s.Commits)
			is.Equal(t, w.manifest(t).Head, s.Commit)
		})
	})

	t.Run("should count the bytes of the log since the last snapshot, and write one after a single commit that is long enough", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			d := w.serve(t, "a", core.Options{SnapshotCommits: 3, Tracer: spans.Tracer()})
			ct := tableOf("t1", 1, "k", "v")
			ct.GetColumns()[1].SetType(s4qlpb.Type_TYPE_BLOB)
			transact(t, d, createWith(ct))
			for i := range 2 {
				transact(t, d, upsert("t1", i, []byte("small")))
			}
			is.NotError(t, d.WaitSnapshot(t.Context()))
			first, _ := w.named(t)
			is.Equal(t, uint64(3), first.Commits)

			large := make([]byte, 700<<10)
			_, _ = rand.NewChaCha8([32]byte{}).Read(large)
			transact(t, d, upsert("t1", 2, large), upsert("t1", 3, large), upsert("t1", 4, large), upsert("t1", 5, large))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			second, _ := w.named(t)
			is.Equal(t, uint64(4), second.Commits)

			// The bytes before the last snapshot count no more.
			began := len(spansNamed(spans, core.SpanSnapshot))
			transact(t, d, upsert("t1", 6, []byte("small")))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			is.Equal(t, began, len(spansNamed(spans, core.SpanSnapshot)))
		})
	})

	t.Run("should start none for a commit during which the instance loses the lease", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			s := newScriptStore(w.client())
			h := &onceHook{Host: w.host}
			a := w.openWith(t, "a", h, s, core.Options{SnapshotCommits: 2, Tracer: spans.Tracer()})
			is.NotError(t, a.Wait(t.Context()))
			transact(t, a, create("t1", 1, "k"))
			h.on("core: a commit between the manifest swap and the cache", func() {
				s.on("swap", "", drop, -1)
				s.on("get", "", drop, -1)
				b := w.serve(t, "b", core.Options{})
				s.clear()
				elapse(10 * time.Second)
				is.True(t, !a.Holder(), "the instance still holds the lease")
				is.NotError(t, b.Err())
			})
			transact(t, a, upsert("t1", 1))
			synctest.Wait()
			is.NotError(t, a.WaitSnapshot(t.Context()))
			is.Equal(t, 0, len(spansNamed(spans, core.SpanSnapshot)))
			is.Equal(t, 0, len(storedSnapshots(w.store)))
		})
	})

	t.Run("should let commits and reads go on while an object is on its way", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			s.on("create", "/snapshots/", late, 1, 4*time.Minute)
			d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 1})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			synctest.Wait()
			start := time.Now()
			for i := range 5 {
				transact(t, d, upsert("t1", i+2))
			}
			is.Equal(t, time.Duration(0), time.Since(start))
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
			is.NotError(t, d.WaitSnapshot(t.Context()))
			named, state := w.named(t)
			is.Equal(t, uint64(1), named.Commits)
			is.Equal(t, "t1(k*0): 1", state)
		})
	})
}

func TestSnapshot_faults(t *testing.T) {
	// ready gives an instance whose next snapshot reads the head of the one before it, sends three parts and
	// a head, and leaves out a part that the one before it has. It is the one of the state want.
	ready := func(t *testing.T, w *world) (d *core.DB, s *scriptStore, want string) {
		t.Helper()
		o := core.Options{}
		o.SnapshotPartSize(1)
		d = w.serve(t, "a", o)
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1), create("t2", 1, "k", "v"), upsert("t2", 1, 1))
		_, _, err := d.Snapshot(t.Context())
		is.NotError(t, err)
		transact(t, d, upsert("t1", 2), upsert("t2", 1, 2), upsert("t2", 2, 1))
		want = read(t, d)
		is.NotError(t, d.Close(t.Context()))
		s = newScriptStore(w.client())
		d = w.openOn(t, "a", s, o)
		is.NotError(t, d.Wait(t.Context()))
		return d, s, want
	}

	// whole checks that the manifest names a snapshot that is whole, of the newest commit.
	whole := func(t *testing.T, w *world, got format.Name, want string) {
		t.Helper()
		m := w.manifest(t)
		is.Equal(t, m.Snapshot, got)
		s, state := w.named(t)
		is.Equal(t, m.Head, s.Commit)
		is.Equal(t, uint64(2), s.Commits)
		is.Equal(t, want, state)
	}

	// The requests of a snapshot that meets no fault.
	var requests int
	bubble(t, func(t *testing.T, w *world) {
		d, s, want := ready(t, w)
		before := s.total()
		name, _, err := d.Snapshot(t.Context())
		is.NotError(t, err)
		requests = s.total() - before
		is.Equal(t, "get create create create create swap", strings.Join(operations(s.seen[before:]), " "))
		whole(t, w, name, want)
	})

	faults := []struct {
		name  string
		what  what
		times int
	}{
		{"refused once as changed", conflict, 1},
		{"lost once on its way", drop, 1},
		{"lost three times on its way", drop, 3},
		{"applied with its answer lost", lose, 1},
		{"without an answer until its timeout", hang, 1},
		{"broken off", breakOff, 1},
		{"damaged once", corrupt, 1},
		{"damaged twice", corrupt, 2},
		{"refused once for its checksum", mismatch, 1},
		{"refused twice for its checksum", mismatch, 2},
		{"answered as missing", missing, 1},
	}
	for _, fault := range faults {
		t.Run("should name a whole snapshot or none, and go on, when a request is "+fault.name, func(t *testing.T) {
			for n := range requests {
				bubble(t, func(t *testing.T, w *world) {
					d, s, want := ready(t, w)
					base := w.manifest(t).Snapshot
					s.after(n, fault.what, fault.times)
					got, _, err := d.Snapshot(t.Context())
					// Two refusals for the checksum in a row are the fault of the file that is read, as for a commit.
					if fault.what == mismatch && fault.times == 2 && err != nil {
						is.Error(t, core.ErrLocal, err)
						is.Error(t, core.ErrLocal, d.Err())
						is.Equal(t, base, w.manifest(t).Snapshot)
						return
					}
					is.NotError(t, err)
					whole(t, w, got, want)
					transact(t, d, upsert("t1", 3))
				})
			}
		})
	}

	for _, applied := range []struct {
		name string
		what what
	}{{"before it is applied", hang}, {"after it is applied", hold}} {
		t.Run("should name a whole snapshot or none when the instance is closed at a request, "+applied.name, func(t *testing.T) {
			for n := range requests {
				bubble(t, func(t *testing.T, w *world) {
					d, s, want := ready(t, w)
					base := w.manifest(t).Snapshot
					s.after(n, applied.what, 1)
					var err error
					done := make(chan struct{})
					go func() {
						defer close(done)
						_, _, err = d.Snapshot(t.Context())
					}()
					synctest.Wait()
					start := time.Now()
					is.NotError(t, d.Close(t.Context()))
					is.True(t, time.Since(start) < time.Second, "the close waited for the store")
					<-done
					is.Error(t, core.ErrStopped, err)
					m := w.manifest(t)
					is.True(t, m.Lease == nil, "the lease is not released")
					if m.Snapshot != base {
						whole(t, w, m.Snapshot, want)
					}
					sent := s.total()
					elapse(time.Hour)
					is.Equal(t, sent, s.total())

					o := core.Options{}
					o.SnapshotPartSize(1)
					d = w.serve(t, "a", o)
					got, _, err := d.Snapshot(t.Context())
					is.NotError(t, err)
					whole(t, w, got, want)
				})
			}
		})
	}
}

// operations of the requests that a [scriptStore] saw.
func operations(seen []string) []string {
	var ops []string
	for _, s := range seen {
		op, _, _ := strings.Cut(s, " ")
		ops = append(ops, op)
	}
	return ops
}

func TestDB_Snapshot_lease(t *testing.T) {
	// begin a snapshot of the instance a whose first upload has its answer after ten minutes, and have the
	// instance b take the lease meanwhile. The result comes on done.
	begin := func(t *testing.T, w *world) (a, b *core.DB, s *scriptStore, events *recorder, done chan error) {
		t.Helper()
		events = &recorder{}
		o := core.Options{ObjectTimeout: time.Hour, Logger: events.logger()}
		o.SnapshotPartSize(1)
		s = newScriptStore(w.client())
		a = w.openOn(t, "a", s, o)
		is.NotError(t, a.Wait(t.Context()))
		transact(t, a, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2))
		s.on("create", "/snapshots/", hold, 1, 10*time.Minute)
		s.on("swap", "", drop, -1)
		s.on("get", "", drop, -1)
		done = make(chan error, 1)
		go func() {
			_, _, err := a.Snapshot(t.Context())
			done <- err
		}()
		synctest.Wait()
		b = w.serve(t, "b", core.Options{})
		return a, b, s, events, done
	}
	outcome := func(t *testing.T, events *recorder, want string) {
		t.Helper()
		snapshots := events.named(core.EventSnapshot)
		is.Equal(t, 1, len(snapshots))
		is.Equal[any](t, want, snapshots[0][core.AttrOutcome])
	}

	t.Run("should give up at the next upload when the instance has lost the lease", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			_, _, s, events, done := begin(t, w)
			s.clear()
			is.Error(t, core.ErrNoLease, <-done)
			outcome(t, events, "lease_lost")
			is.Equal(t, 1, s.count("create", "/snapshots/"))
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
		})
	})

	t.Run("should name the snapshot when the lease was lost and won back while its parts were written", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			a, b, s, events, done := begin(t, w)
			transact(t, b, upsert("t1", 3))
			is.NotError(t, b.Close(t.Context()))
			s.clear()
			is.NotError(t, a.Wait(t.Context()))
			is.NotError(t, <-done)
			outcome(t, events, "written")
			named, state := w.named(t)
			is.Equal(t, uint64(1), named.Commits)
			is.Equal(t, "t1(k*0): 1 | 2", state)
		})
	})

	t.Run("should drop the snapshot when another instance has named a newer one", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			a, b, s, events, done := begin(t, w)
			transact(t, b, upsert("t1", 3))
			newer, _, err := b.Snapshot(t.Context())
			is.NotError(t, err)
			is.NotError(t, b.Close(t.Context()))
			s.clear()
			is.NotError(t, a.Wait(t.Context()))
			is.Error(t, core.ErrSuperseded, <-done)
			outcome(t, events, "superseded")
			elapse(time.Minute)
			is.Equal(t, newer, w.manifest(t).Snapshot)
		})
	})
}

func TestDB_snapshots_failures(t *testing.T) {
	// commits of one row each to t1, with the snapshot of each awaited.
	commits := func(t *testing.T, d *core.DB, from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			transact(t, d, upsert("t1", i))
			is.NotError(t, d.WaitSnapshot(t.Context()))
		}
	}

	t.Run("should try no other snapshot when the store takes less than a part, until the instance is opened again", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			small := simstore.New(w.host, simstore.Options{MaxSize: 2000})
			w.store = small
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 10, Logger: events.logger()})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			commits(t, d, 0, 400)
			snapshots := events.with(core.EventSnapshot, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(snapshots))
			is.Equal(t, slog.LevelWarn, snapshots[0]["level"].(slog.Level))
			is.NotError(t, d.Err())
			is.NotError(t, d.Close(t.Context()))
			sent := s.count("create", "/snapshots/")
			d = w.openOn(t, "a", s, core.Options{SnapshotCommits: 10})
			is.NotError(t, d.Wait(t.Context()))
			// The lease task looks for a snapshot that is due after it has said that the instance serves.
			synctest.Wait()
			is.NotError(t, d.WaitSnapshot(t.Context()))
			is.True(t, s.count("create", "/snapshots/") > sent, "no snapshot is tried after the reopen")
		})
	})

	t.Run("should go on without a snapshot when the disk is full, and try again after another tenth of the option", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			full := true
			o := core.Options{SnapshotCommits: 20, Logger: events.logger()}
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind == "snapshot" && full {
					return &brokenFile{SpoolFile: f, failing: "write", err: syscall.ENOSPC}
				}
				return f
			})
			d := w.serve(t, "a", o)
			transact(t, d, create("t1", 1, "k"))
			commits(t, d, 1, 20)
			is.Equal(t, 1, len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")))
			commits(t, d, 20, 21)
			is.Equal(t, 1, len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")))
			commits(t, d, 21, 22)
			is.Equal(t, 2, len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")))
			full = false
			commits(t, d, 22, 24)
			s, _ := w.named(t)
			is.Equal(t, uint64(24), s.Commits)
			is.NotError(t, d.Err())
		})
	})

	t.Run("should stop the instance when the spool file or the cache fails otherwise", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			o := core.Options{SnapshotCommits: 1}
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind == "snapshot" {
					return &brokenFile{SpoolFile: f, failing: "read", err: errScripted}
				}
				return f
			})
			d := w.serve(t, "a", o)
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			is.Error(t, core.ErrLocal, d.Err())
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
		})
	})

	t.Run("should give up with the key when another object is there", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			// The part that the first snapshot stores is damaged at every read, and its first upload has
			// no answer.
			s := newScriptStore(w.client())
			events := &recorder{}
			d := w.openOn(t, "a", s, core.Options{Logger: events.logger()})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			s.on("create", "/snapshots/", lose, 1)
			s.on("get", "/snapshots/", corrupt, -1)
			_, _, err := d.Snapshot(t.Context())
			is.True(t, err != nil && strings.Contains(err.Error(), "the object at the key db/snapshots/"), fmt.Sprint(err))
			failed := events.with(core.EventSnapshot, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			is.True(t, strings.Contains(fmt.Sprint(failed[0]["error"]), "db/snapshots/"), "the event does not name the key")
			is.Equal(t, 10, s.count("get", "/snapshots/"))
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
			is.NotError(t, d.Err())
		})
	})
}

// gatedStore holds back each object of a snapshot until the gate is closed.
type gatedStore struct {
	store.Store
	gate chan struct{}
}

func (s gatedStore) Create(ctx context.Context, key string, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if strings.Contains(key, "/snapshots/") {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.Store.Create(ctx, key, content, sum)
}

// BenchmarkDB_Snapshot measures commits of an update of one row, spread over a table of 100,000 rows of about
// 200 bytes, with syncs on, as an instance has them by default: alone, beside snapshots that are written one
// after another, and beside one that is open until the end, as over a network that is slower than the
// commits. It reports the most frames that the write-ahead log had, and with -benchtime 5000x those are the same
// in each run but for the second.
func BenchmarkDB_Snapshot(b *testing.B) {
	const rows = 100_000
	for _, beside := range []string{"no snapshot", "snapshots", "an open snapshot"} {
		b.Run(beside, func(b *testing.B) {
			h := sim.NewFree(sim.Buggify{})
			gate := make(chan struct{})
			if beside == "snapshots" {
				close(gate)
			}
			path := filepath.Join(b.TempDir(), "a.db")
			d, err := core.Open(b.Context(), h, gatedStore{Store: simstore.New(h, simstore.Options{}).Client("bench", nil), gate: gate}, path, "db", core.Options{})
			is.NotError(b, err)
			defer func() { is.NotError(b, d.Close(b.Context())) }()
			is.NotError(b, d.Wait(b.Context()))
			commit := func(f func(tx *core.Tx)) {
				tx, err := d.Begin(b.Context())
				is.NotError(b, err)
				f(tx)
				is.NotError(b, tx.Commit(b.Context()))
			}
			filler := strings.Repeat("s4ql", 50)
			commit(func(tx *core.Tx) {
				is.NotError(b, tx.CreateTable(b.Context(), typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT)))
			})
			for from := 0; from < rows; from += 1000 {
				commit(func(tx *core.Tx) {
					for k := from; k < from+1000; k++ {
						is.NotError(b, tx.Upsert(b.Context(), "t1", row(k, filler)))
					}
				})
			}

			ctx, cancel := context.WithCancel(b.Context())
			var snapshots int
			done := make(chan struct{})
			go func() {
				defer close(done)
				for beside != "no snapshot" && ctx.Err() == nil {
					if _, _, err := d.Snapshot(ctx); err == nil {
						snapshots++
					}
				}
			}()
			if beside == "an open snapshot" {
				for d.Readers() == 0 {
					runtime.Gosched()
				}
			}
			var frames int64
			k := 0
			for b.Loop() {
				k++
				commit(func(tx *core.Tx) {
					is.NotError(b, tx.Upsert(b.Context(), "t1", row(k*7919%rows, fmt.Sprint(k, filler))))
				})
				if k%100 == 0 {
					b.StopTimer()
					info, err := os.Stat(path + "-wal")
					is.NotError(b, err)
					frames = max(frames, info.Size()/(4096+24))
					b.StartTimer()
				}
			}
			b.StopTimer()
			cancel()
			if beside == "an open snapshot" {
				close(gate)
			}
			<-done
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "commits/s")
			b.ReportMetric(float64(frames), "wal-frames")
			b.ReportMetric(float64(snapshots), "snapshots")
		})
	}
}
