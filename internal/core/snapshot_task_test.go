package core_test

import (
	"bytes"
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
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/store/simstore"
)

// noise is a blob of n bytes that does not compress, and the same each time.
func noise(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{}).Read(b)
	return b
}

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
		{"should not be due below 1 << 40 mebibytes for the largest option", math.MaxInt, 1 << 31, 1 << 59, 0, false},
		{"should be due from 1 << 40 mebibytes for the largest option", math.MaxInt, 1 << 31, 1 << 60, 0, true},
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
			spans := s3test.Trace(t)
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{Tracer: spans.Tracer()})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			name, commit, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.Equal(t, 2, s.count("create", "/snapshots/"))
			for range 2 {
				again, of, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				is.Equal(t, name, again)
				is.Equal(t, commit, of)
				is.Equal[any](t, "unchanged", attrsOf(last(t, spansNamed(spans, core.SpanSnapshot)))[core.AttrOutcome])
				is.NotError(t, d.Close(t.Context()))
				d = w.openOn(t, "a", s, core.Options{Tracer: spans.Tracer()})
				is.NotError(t, d.Wait(t.Context()))
			}
			is.Equal(t, 2, s.count("create", "/snapshots/"))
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

	t.Run("should read the head of the snapshot before it once more when it comes damaged, and send no part again that it has", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			o := core.Options{}
			o.SnapshotPartSize(1)
			d := w.serve(t, "a", o)
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1), upsert("t1", 2))
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.NotError(t, d.Close(t.Context()))

			s := newScriptStore(w.client())
			s.on("get", "/snapshots/", corrupt, 1)
			d = w.openOn(t, "a", s, o)
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, upsert("t1", 3))
			_, _, err = d.Snapshot(t.Context())
			is.NotError(t, err)
			is.Equal(t, 2, s.count("get", "/snapshots/"))
			// The new part and the head.
			is.Equal(t, 2, s.count("create", "/snapshots/"))
		})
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
			events := &recorder{}
			spare := w.open(t, "b", core.Options{Logger: events.logger(), Tracer: spans.Tracer()})
			_, _, err = spare.Snapshot(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.Equal(t, 1, len(events.with(core.EventRefusal, core.AttrOperation, "snapshot")))
			is.NotError(t, d.Close(t.Context()))
			_, _, err = d.Snapshot(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Equal(t, 0, len(storedSnapshots(w.store)))
			// The refused ones began nothing.
			is.Equal(t, 1, len(spansNamed(spans, core.SpanSnapshot)))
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

func TestDB_Snapshot_waits(t *testing.T) {
	// behind gives an instance whose background snapshot of its first commit has its first upload on its way for
	// four minutes.
	behind := func(t *testing.T, w *world) (*core.DB, *scriptStore) {
		t.Helper()
		s := newScriptStore(w.client())
		s.on("create", "/snapshots/", late, 1, 4*time.Minute)
		d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 1})
		is.NotError(t, d.Wait(t.Context()))
		transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
		synctest.Wait()
		return d, s
	}

	t.Run("should wait for the snapshot that the instance is writing, and give that one when nothing was committed since", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d, s := behind(t, w)
			start := time.Now()
			name, commit, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.Equal(t, 4*time.Minute, time.Since(start))
			is.Equal(t, w.manifest(t).Snapshot, name)
			is.Equal(t, w.manifest(t).Head, commit)
			is.Equal(t, 2, s.count("create", "/snapshots/"))
		})
	})

	t.Run("should end with the context of the call while it waits, and leave the snapshot that it waits for alone", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d, s := behind(t, w)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			start := time.Now()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			is.Equal(t, time.Minute, time.Since(start))
			is.NotError(t, d.WaitSnapshot(t.Context()))
			_, state := w.named(t)
			is.Equal(t, read(t, d), state)
			is.Equal(t, 2, s.count("create", "/snapshots/"))
		})
	})

	t.Run("should return only when its work has ended, also when a request outlives the context of the call", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.openOn(t, "a", lingeringStore{w.client()}, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			start := time.Now()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			is.Equal(t, time.Minute+time.Second, time.Since(start))
			is.Equal(t, 0, d.Readers())
		})
	})
}

// lingeringStore answers the upload of an object of a snapshot a second after its context has ended, and applies none.
type lingeringStore struct{ store.Store }

func (s lingeringStore) Create(ctx context.Context, key string, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if strings.Contains(key, "/snapshots/") {
		<-ctx.Done()
		time.Sleep(time.Second)
		return "", ctx.Err()
	}
	return s.Store.Create(ctx, key, content, sum)
}

func TestDB_Snapshot_begin(t *testing.T) {
	// reopened gives an instance that does not know the head of the snapshot that the manifest names, which is
	// of the commit before the newest.
	reopened := func(t *testing.T, w *world, o core.Options) (*core.DB, *scriptStore) {
		t.Helper()
		first := w.serve(t, "a", core.Options{})
		transact(t, first, create("t1", 1, "k"), upsert("t1", 1))
		transact(t, first, upsert("t1", 2))
		_, _, err := first.Snapshot(t.Context())
		is.NotError(t, err)
		transact(t, first, upsert("t1", 3))
		is.NotError(t, first.Close(t.Context()))
		s := newScriptStore(w.client())
		d := w.openOn(t, "a", s, o)
		is.NotError(t, d.Wait(t.Context()))
		return d, s
	}

	t.Run("should say why the head of the snapshot before it was not read when the context of the call ends meanwhile", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			d, s := reopened(t, w, core.Options{Tracer: spans.Tracer()})
			s.on("get", "/snapshots/", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			span := last(t, spansNamed(spans, core.SpanSnapshot, core.AttrOutcome, "failed"))
			is.Equal(t, codes.Error, span.Status().Code)
			is.True(t, strings.Contains(recordedError(span), errScripted.Error()), recordedError(span))
			// At once, and after 100, 200, and 400 milliseconds.
			is.Equal[any](t, int64(4), attrsOf(span)["attempts"])
			is.Equal(t, 4, s.count("get", "/snapshots/"))
		})
	})

	t.Run("should report a lost lease, and no failure, when the lease is lost before anything is written", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			d, s := reopened(t, w, core.Options{ObjectTimeout: time.Hour, Tracer: spans.Tracer()})
			s.on("get", "/snapshots/", hold, 1, 10*time.Minute)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			done := make(chan error, 1)
			go func() {
				_, _, err := d.Snapshot(t.Context())
				done <- err
			}()
			synctest.Wait()
			w.serve(t, "b", core.Options{})
			s.clear()
			is.Error(t, core.ErrNoLease, <-done)
			span := last(t, spansNamed(spans, core.SpanSnapshot))
			is.Equal[any](t, "lease_lost", attrsOf(span)[core.AttrOutcome])
			is.Equal(t, codes.Unset, span.Status().Code)
			is.Equal(t, 0, s.count("create", "/snapshots/"))
		})
	})

	t.Run("should stop the instance when the cache cannot be opened for the read", func(t *testing.T) {
		vfs, err := faultvfs.New()
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, vfs.Close()) })
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{VFS: vfs.Name()})
		transact(t, d, create("t1", 1, "k"))
		vfs.Fail(faultvfs.Fault{Ops: faultvfs.Open, Files: faultvfs.MainDB})
		_, _, err = d.Snapshot(t.Context())
		vfs.Fail(faultvfs.Fault{})
		is.Error(t, core.ErrLocal, err)
		is.Error(t, core.ErrLocal, d.Err())
		is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
	})

	t.Run("should name nothing and say why when the read transaction cannot be ended", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			h := &yieldHook{Host: w.host, site: "core: a snapshot before a table"}
			d := w.openWith(t, "a", h, w.client(), core.Options{Logger: events.logger()})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			h.f.Store(new(d.FailReaderRollbacks))
			_, _, err := d.Snapshot(t.Context())
			is.Error(t, core.ErrLocal, err)
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
			failed := events.with(core.EventSnapshot, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			is.True(t, strings.Contains(fmt.Sprint(failed[0]["error"]), core.ErrRollbackOpen.Error()), fmt.Sprint(failed[0]))
		})
	})

	t.Run("should count the time of the upload from after the read of the head", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			d, s := reopened(t, w, core.Options{Logger: events.logger()})
			s.on("get", "/snapshots/", hold, 1, 3*time.Second)
			s.on("create", "/snapshots/", hold, 1, 200*time.Millisecond)
			s.on("swap", "", hold, 1, 50*time.Millisecond)
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			written := events.with(core.EventSnapshot, core.AttrOutcome, "written")
			is.Equal(t, 1, len(written))
			is.Equal[any](t, 200*time.Millisecond, written[0]["duration.upload"])
			is.Equal[any](t, 50*time.Millisecond, written[0]["duration.swap"])
			is.Equal[any](t, 3250*time.Millisecond, written[0]["duration.total"])
		})
	})
}

// recordedError is the message of the first error that the span recorded, or empty.
func recordedError(span sdktrace.ReadOnlySpan) string {
	for _, e := range span.Events() {
		for _, kv := range e.Attributes {
			if kv.Key == "exception.message" {
				return kv.Value.AsString()
			}
		}
	}
	return ""
}

func TestDB_Snapshot_publish(t *testing.T) {
	// start a snapshot of d, whose result comes on done.
	start := func(t *testing.T, d *core.DB) chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			_, _, err := d.Snapshot(t.Context())
			done <- err
		}()
		synctest.Wait()
		return done
	}

	// The renewals of the lease task come long after.
	for _, test := range []struct {
		name  string
		watch time.Duration
		err   error
		waits []time.Duration
	}{
		{name: "twice as long after each time without an answer, and at most as long as between two looks at the lease", watch: 3 * time.Second, err: errScripted,
			waits: []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond, 3 * time.Second, 3 * time.Second}},
		{name: "twice as long after each time without an answer, and at most a second when the lease is looked at more often", watch: 500 * time.Millisecond, err: errScripted,
			waits: []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second}},
		{name: "soon after each refusal that leaves the manifest as it was", watch: 3 * time.Second, err: store.ErrChanged,
			waits: []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond}},
	} {
		t.Run("should send the renewal that names the snapshot again "+test.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				s := &swapStore{Store: w.client()}
				d := w.openOn(t, "a", s, core.Options{Lease: time.Hour, Watch: test.watch})
				is.NotError(t, d.Wait(t.Context()))
				transact(t, d, create("t1", 1, "k"))
				var waits []time.Duration
				before, sent := time.Time{}, 0
				s.swap.Store(new(func(apply func() (store.Version, error)) (store.Version, error) {
					if sent > 0 {
						waits = append(waits, time.Since(before))
					}
					before = time.Now()
					if sent++; sent <= len(test.waits) {
						return "", test.err
					}
					return apply()
				}))
				name, _, err := d.Snapshot(t.Context())
				is.NotError(t, err)
				is.EqualSlice(t, test.waits, waits)
				is.Equal(t, name, w.manifest(t).Snapshot)
			})
		})
	}

	t.Run("should settle an earlier renewal whose outcome is unknown first, and then name the snapshot", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{Lease: 30 * time.Second, RenewAfter: 20 * time.Second})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			s.on("swap", "", drop, 1)
			before := s.count("swap", "")
			elapse(20 * time.Second)
			is.Equal(t, before+1, s.count("swap", ""))
			name, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			is.Equal(t, name, w.manifest(t).Snapshot)
			is.Equal(t, before+3, s.count("swap", ""))
		})
	})

	t.Run("should send no other renewal when the instance is closed while it settles an earlier one", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := &swapStore{Store: w.client()}
			d := w.openOn(t, "a", s, core.Options{Lease: 30 * time.Second, RenewAfter: 20 * time.Second})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			closed := make(chan error, 1)
			var swaps int
			s.swap.Store(new(func(apply func() (store.Version, error)) (store.Version, error) {
				switch swaps++; swaps {
				case 1:
					return "", errScripted
				case 2:
					version, err := apply()
					go func() { closed <- d.Close(t.Context()) }()
					synctest.Wait()
					return version, err
				}
				return apply()
			}))
			elapse(20 * time.Second)
			_, _, err := d.Snapshot(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.NotError(t, <-closed)
			// The third is the release of the lease.
			is.Equal(t, 3, swaps)
			m := w.manifest(t)
			is.True(t, m.Lease == nil, "the lease is not released")
			is.Equal(t, format.Name{}, m.Snapshot)
		})
	})

	t.Run("should end with the context of the call while a commit holds the manifest, and send nothing", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{Lease: time.Hour, StoreTimeout: time.Hour})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			s.on("swap", "", late, 1, time.Minute)
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 1)(t, tx)
			committed := make(chan error, 1)
			go func() { committed <- tx.Commit(t.Context()) }()
			synctest.Wait()
			swaps := s.count("swap", "")

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			began := time.Now()
			_, _, err = d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			is.Equal(t, 5*time.Second, time.Since(began))
			is.Equal(t, 1, s.count("create", "/snapshots/"))
			is.Equal(t, swaps, s.count("swap", ""))
			is.NotError(t, <-committed)
			elapse(time.Hour)
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
		})
	})

	t.Run("should send no renewal while the outcome of a commit is unknown, and be named by the one that settles it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{Lease: time.Hour})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			s.on("create", "/snapshots/", hold, 1, time.Minute)
			done := start(t, d)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			tx, err := d.Begin(ctx)
			is.NotError(t, err)
			upsert("t1", 1)(t, tx)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			swaps := s.count("swap", "")

			// The answer that the head is stored comes half a minute later. The snapshot then looks again after 100 milliseconds, 200,
			// and so on up to 5 seconds: 6.3, 11.3, and 16.3 seconds after that. The lease task settles the commit 12
			// seconds after it, at its first look after the store answers again.
			elapse(40 * time.Second)
			is.Equal(t, 1, s.count("create", "/snapshots/"))
			is.Equal(t, swaps, s.count("swap", ""))
			s.clear()
			began := time.Now()
			is.NotError(t, <-done)
			is.Equal(t, 6300*time.Millisecond, time.Since(began))
			is.Equal(t, swaps+1, s.count("swap", ""))
			named, state := w.named(t)
			is.Equal(t, uint64(1), named.Commits)
			is.Equal(t, "t1(k*0):", strings.TrimSpace(state))
		})
	})

	t.Run("should give up when the lease was lost while its renewal had no answer, also when it was won back since", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{Watch: time.Hour, Logger: events.logger()})
			is.NotError(t, a.Wait(t.Context()))
			transact(t, a, create("t1", 1, "k"))
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			done := start(t, a)
			b := w.serve(t, "b", core.Options{})
			is.NotError(t, b.Close(t.Context()))
			s.clear()
			// The refusal by the clocks makes the lease task look at once, and it finds the loss and takes the lease
			// back before the snapshot tries again.
			is.Error(t, core.ErrNoLease, beginErr(t, a))
			synctest.Wait()
			is.True(t, a.Holder(), "the instance has not won the lease back")
			is.Error(t, core.ErrNoLease, <-done)
			lost := events.with(core.EventSnapshot, core.AttrOutcome, "lease_lost")
			is.Equal(t, 1, len(lost))
			elapse(time.Hour)
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
		})
	})

	t.Run("should give up at once when the lease was lost during the last upload", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{ObjectTimeout: time.Hour})
			is.NotError(t, a.Wait(t.Context()))
			// The head is the one object of a snapshot of a table without rows.
			transact(t, a, create("t1", 1, "k"))
			s.on("create", "/snapshots/", hold, 1, 10*time.Minute)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			done := start(t, a)
			b := w.serve(t, "b", core.Options{})
			s.clear()
			elapse(10 * time.Minute)
			select {
			case err := <-done:
				is.Error(t, core.ErrNoLease, err)
			default:
				t.Error("the snapshot waits for the lease to come back")
			}
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, a.Wait(t.Context()))
			elapse(time.Hour)
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
		})
	})
}

// swapFunc does a swap in place of the store of a [swapStore], which apply does.
type swapFunc = func(apply func() (store.Version, error)) (store.Version, error)

// swapStore hands each swap to the function in swap, if there is one.
type swapStore struct {
	store.Store
	swap atomic.Pointer[swapFunc]
}

func (s *swapStore) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	apply := func() (store.Version, error) { return s.Store.Swap(ctx, key, from, content, sum) }
	if f := s.swap.Load(); f != nil {
		return (*f)(apply)
	}
	return apply()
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

			large := noise(700 << 10)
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

	t.Run("should start none for a commit during which the instance is closed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			spans := s3test.Trace(t)
			h := &onceHook{Host: w.host}
			d := w.openWith(t, "a", h, w.client(), core.Options{SnapshotCommits: 2, Tracer: spans.Tracer()})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"))
			closed := make(chan error, 1)
			h.on("core: a commit between the manifest swap and the cache", func() {
				go func() { closed <- d.Close(t.Context()) }()
				synctest.Wait()
			})
			transact(t, d, upsert("t1", 1))
			is.NotError(t, <-closed)
			synctest.Wait()
			is.Equal(t, 0, len(spansNamed(spans, core.SpanSnapshot)))
			is.Equal(t, 0, len(storedSnapshots(w.store)))
		})
	})

	t.Run("should count the bytes of the log since a snapshot of an instance before it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB)))
			transact(t, d, upsert("t1", 1, noise(3<<20)))
			transact(t, d, upsert("t1", 1, []byte("small")))
			first, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
			transact(t, d, upsert("t1", 2, []byte("small")))
			is.NotError(t, d.Close(t.Context()))

			// The whole log has 4 commits and 3 MiB, and 1 commit of some bytes since the snapshot.
			spans := s3test.Trace(t)
			d = w.serve(t, "a", core.Options{SnapshotCommits: 3, Tracer: spans.Tracer()})
			synctest.Wait()
			is.NotError(t, d.WaitSnapshot(t.Context()))
			is.Equal(t, 1, len(spansNamed(spans, core.SpanSnapshot, core.AttrOutcome, "not_due")))
			is.Equal(t, first, w.manifest(t).Snapshot)
		})
	})

	t.Run("should count from the snapshot that the manifest names when that is not the last one of the instance", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{SnapshotCommits: 1})
			is.NotError(t, a.Wait(t.Context()))
			transact(t, a, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB)), upsert("t1", 1, noise(4<<20)))
			is.NotError(t, a.WaitSnapshot(t.Context()))
			synctest.Wait()
			large, _ := w.named(t)
			is.Equal(t, uint64(1), large.Commits)

			// The next holder makes the database small, and has a snapshot of that.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			b := w.serve(t, "b", core.Options{})
			transact(t, b, upsert("t1", 1, []byte("small")))
			_, _, err := b.Snapshot(t.Context())
			is.NotError(t, err)
			is.NotError(t, b.Close(t.Context()))
			s.clear()
			elapse(time.Minute)
			is.NotError(t, a.Wait(t.Context()))

			// One commit is enough after the small snapshot. After the large one it would take 4 MiB of log.
			transact(t, a, upsert("t1", 2, []byte("small")))
			is.NotError(t, a.WaitSnapshot(t.Context()))
			synctest.Wait()
			named, _ := w.named(t)
			is.Equal(t, uint64(3), named.Commits)
		})
	})

	t.Run("should stop the instance, and say so in the event of the commit, when a read of the cache fails after a commit", func(t *testing.T) {
		// Each round fails another read of the cache during a commit, until the commit makes no more reads. One of them
		// at least is the read that says whether a snapshot is due, when the commit is in the log already.
		due := 0
		for n := 0; ; n++ {
			w := newWorld(t)
			vfs, err := faultvfs.New()
			is.NotError(t, err)
			t.Cleanup(func() { is.NotError(t, vfs.Close()) })
			events := &recorder{}
			d := w.serve(t, "a", core.Options{SnapshotCommits: 1000, VFS: vfs.Name(), Logger: events.logger()})
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 2)(t, tx)
			is.NotError(t, d.ForgetPages())
			vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, After: n, Times: 1})
			err = tx.Commit(t.Context())
			vfs.Fail(faultvfs.Fault{})
			if vfs.Failures() == 0 {
				is.NotError(t, err)
				is.True(t, n > 0, "the commit reads nothing of the cache")
				is.True(t, due > 0, "no read failed that says whether a snapshot is due")
				is.NotError(t, d.Close(t.Context()))
				break
			}
			is.Error(t, core.ErrLocal, d.Err(), fmt.Sprint("read ", n))
			if strings.Contains(d.Err().Error(), ": snapshot: ") {
				due++
				is.NotError(t, err, fmt.Sprint("read ", n))
			}
			if err == nil {
				is.Equal(t, 1, len(events.with(core.EventCommit, core.AttrOutcome, "committed_and_stopped")), fmt.Sprint("read ", n))
			}
			_ = d.Close(t.Context())
		}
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
			// A snapshot that went on renewing instead would do so without a pause, and never end.
			s.after(100, hang, -1)
			is.NotError(t, a.Wait(t.Context()))
			select {
			case err := <-done:
				is.Error(t, core.ErrSuperseded, err)
			case <-time.After(time.Hour):
				t.Fatal("the snapshot goes on after the manifest named another")
			}
			outcome(t, events, "superseded")
			elapse(time.Minute)
			is.Equal(t, newer, w.manifest(t).Snapshot)
		})
	})
}

// slowLink is a store whose uploads of the objects with key in their key go over a slow link: it reads their content in
// pieces of a kibibyte, as fast as the link takes them, and applies them at the end.
type slowLink struct {
	store.Store
	key string
	// perSecond is the number of bytes that the link takes in a second, and 0 while it stalls.
	perSecond atomic.Int64
	// begun counts the uploads, cut those of them that their context ended, and stored those that were applied.
	begun, cut, stored atomic.Int64
}

func (s *slowLink) Create(ctx context.Context, key string, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if !strings.Contains(key, s.key) {
		return s.Store.Create(ctx, key, content, sum)
	}
	s.begun.Add(1)
	var data bytes.Buffer
	for {
		n, err := io.CopyN(&data, content, 1<<10)
		for sent := false; n > 0 && !sent; {
			wait := time.Second
			if rate := s.perSecond.Load(); rate > 0 {
				wait, sent = time.Duration(n)*time.Second/time.Duration(rate), true
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				s.cut.Add(1)
				return "", ctx.Err()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	version, err := s.Store.Create(ctx, key, bytes.NewReader(data.Bytes()), sum)
	if err == nil {
		s.stored.Add(1)
	}
	return version, err
}

func TestDB_snapshots_slowLink(t *testing.T) {
	// begin gives an instance whose first snapshot has just begun, over a link that takes perSecond bytes a second, and the
	// path of its cache. The snapshot has a row of 100 KiB and one of a mebibyte, which go into two parts if
	// these are small, and a small row for each other commit that it took until it was due.
	begin := func(t *testing.T, w *world, perSecond int64, o core.Options) (*core.DB, *slowLink, string) {
		t.Helper()
		s := &slowLink{Store: w.client(), key: "/snapshots/"}
		s.perSecond.Store(perSecond)
		o.SnapshotCommits = max(o.SnapshotCommits, 1)
		d := w.openOn(t, "a", s, o)
		is.NotError(t, d.Wait(t.Context()))
		transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB)), upsert("t1", -100, noise(100<<10)), upsert("t1", 0, noise(1<<20)))
		synctest.Wait()
		for k := 1; s.begun.Load() == 0; k++ {
			is.True(t, k <= o.SnapshotCommits, "no snapshot has begun")
			transact(t, d, upsert("t1", -k, []byte("small")))
			synctest.Wait()
		}
		return d, s, filepath.Join(w.dir, "a.db")
	}
	// commitUntil commits a small row a minute until done, and at most n of them, and gives the number that it took.
	commitUntil := func(t *testing.T, d *core.DB, n int, done func() bool) int {
		t.Helper()
		for k := 1; k <= n; k++ {
			elapse(time.Minute)
			start := time.Now()
			transact(t, d, upsert("t1", k, []byte("small")))
			is.Equal(t, time.Duration(0), time.Since(start))
			synctest.Wait()
			if done() {
				return k
			}
		}
		t.Fatalf("not done after %v commits", n)
		return 0
	}
	// ended waits until the instance writes no snapshot, and up to ten hours.
	ended := func(t *testing.T, d *core.DB) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Hour)
		defer cancel()
		is.NotError(t, d.WaitSnapshot(ctx))
	}
	named := func(t *testing.T, w *world) func() bool {
		return func() bool { return w.manifest(t).Snapshot != (format.Name{}) }
	}
	givenUp := func(events *recorder) []map[string]any {
		return events.with(core.EventSnapshot, core.AttrOutcome, "given_up")
	}
	// frames in the write-ahead log at the last checkpoint.
	frames := func(events *recorder) int64 {
		checkpoints := events.named(core.EventCheckpoint)
		return checkpoints[len(checkpoints)-1]["checkpoint.log_frames"].(int64)
	}

	for _, test := range []struct {
		name      string
		perSecond int64
		minutes   int
	}{
		{"a little less than the timeout for an object", 4000, 5},
		{"longer than the timeout for an object", 1 << 10, 20},
		{"many times the timeout for an object", 64, 24 * 60},
	} {
		t.Run("should write a snapshot, in one upload for each object, over a link that takes "+test.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				events := &recorder{}
				d, s, _ := begin(t, w, test.perSecond, core.Options{Logger: events.logger()})
				commitUntil(t, d, test.minutes, named(t, w))
				head, _ := w.named(t)
				is.Equal(t, uint64(1), head.Commits)
				is.Equal(t, int64(0), s.cut.Load())
				is.Equal(t, 0, len(givenUp(events)))
			})
		})
	}

	t.Run("should go on with an upload that stalls for less than the timeout, and send one that stalls for longer again", func(t *testing.T) {
		for _, test := range []struct {
			stall time.Duration
			cut   int64
		}{{4 * time.Minute, 0}, {6 * time.Minute, 1}} {
			bubble(t, func(t *testing.T, w *world) {
				events := &recorder{}
				d, s, _ := begin(t, w, 1<<10, core.Options{Logger: events.logger()})
				elapse(8 * time.Minute)
				s.perSecond.Store(0)
				elapse(test.stall)
				s.perSecond.Store(1 << 10)
				commitUntil(t, d, 30, named(t, w))
				is.Equal(t, test.cut, s.cut.Load())
				is.Equal(t, 0, len(givenUp(events)))
			})
		}
	})

	t.Run("should give up a snapshot that holds the write-ahead log back for too long, and go on with the next one, which sends nothing twice", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			spans := s3test.Trace(t)
			// The database has about 290 pages, and a commit adds two or three frames. A tenth of the option is two commits.
			o := core.Options{SnapshotCommits: 20, Logger: events.logger(), Tracer: spans.Tracer()}
			o.SnapshotLog(300)
			o.SnapshotPartSize(64 << 10)
			o.CheckpointAfter(10)
			d, s, path := begin(t, w, 1<<10, o)
			commitUntil(t, d, 3, func() bool { return s.stored.Load() == 1 })
			// The second part, of a mebibyte, would take a day.
			s.perSecond.Store(12)
			commitUntil(t, d, 400, func() bool { return len(givenUp(events)) == 1 })
			event := givenUp(events)[0]
			is.Equal(t, slog.LevelWarn, event["level"].(slog.Level))
			is.Equal[any](t, "log_grown", event[core.AttrReason])
			is.True(t, strings.Contains(fmt.Sprint(event["error"]), core.ErrGivenUp.Error()), fmt.Sprint(event["error"]))
			agree(t, event, last(t, spansNamed(spans, core.SpanSnapshot)))
			is.Equal(t, 0, d.Readers())
			is.Equal(t, int64(1), s.cut.Load())
			most, file := frames(events), logPages(t, path)
			is.True(t, most > 300 && most < 305, fmt.Sprint("the log had ", most, " frames"))

			// The next one comes a tenth of the option later, and sends the second part, a third one with the rows since,
			// and the head.
			s.perSecond.Store(1 << 30)
			begun := s.begun.Load()
			is.Equal(t, 2, commitUntil(t, d, 10, func() bool { return s.begun.Load() > begun }))
			ended(t, d)
			synctest.Wait()
			is.True(t, named(t, w)(), "the next snapshot is not named")
			is.Equal(t, begun+3, s.begun.Load())
			written := events.with(core.EventSnapshot, core.AttrOutcome, "written")
			is.Equal(t, 1, len(written))
			is.Equal[any](t, int64(1), written[0]["snapshot.parts_reused"])
			head, state := w.named(t)
			is.Equal(t, w.manifest(t).Head, head.Commit)
			is.Equal(t, read(t, d), state)

			// The log has started again in its file.
			commitUntil(t, d, 20, func() bool { return frames(events) < 20 })
			is.True(t, logPages(t, path) < file+10, fmt.Sprint("the file had ", file, " frames and has ", logPages(t, path)))
			is.Equal(t, 1, len(givenUp(events)))
			is.NotError(t, d.Err())
		})
	})

	t.Run("should give back the disk that the write-ahead log took until the snapshot was given up", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			const mib = 1 << 20
			events := &recorder{}
			d, _, path := begin(t, w, 12, core.Options{SnapshotCommits: 200, Logger: events.logger()})
			size := func() int64 {
				info, err := os.Stat(path + "-wal")
				is.NotError(t, err)
				return info.Size()
			}
			// The database stays at some mebibytes, so the limit is 64 MiB.
			var largest int64
			for k := 0; len(givenUp(events)) == 0; k++ {
				is.True(t, k < 100, "the snapshot is not given up")
				transact(t, d, upsert("t1", 0, noise(mib+k)))
				synctest.Wait()
				largest = size()
			}
			is.True(t, largest > 64*mib && largest < 68*mib, fmt.Sprint("the log had ", largest, " bytes"))
			transact(t, d, upsert("t1", 1, []byte("small")))
			transact(t, d, upsert("t1", 2, []byte("small")))
			is.Equal(t, int64(64*mib), size())
		})
	})

	t.Run("should let the write-ahead log grow as large as the database", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			o := core.Options{Logger: events.logger()}
			o.SnapshotLog(1)
			o.CheckpointAfter(1)
			d, _, _ := begin(t, w, 12, o)
			commitUntil(t, d, 400, func() bool { return len(givenUp(events)) == 1 })
			is.True(t, frames(events) > 280 && frames(events) < 310, fmt.Sprint("the log had ", frames(events), " frames"))
		})
	})

	for _, test := range []struct {
		name string
		what what
		// within is how long the 40 uploads and the 39 pauses between them take, of 100, 200, 400, and 800
		// milliseconds and then of a second each.
		within time.Duration
	}{
		{"get no answer until the timeout", hang, 200*time.Minute + 36500*time.Millisecond},
		{"fail at once", drop, 36500 * time.Millisecond},
	} {
		t.Run("should give up a snapshot when 40 uploads of an object in a row "+test.name+", and try again after another tenth of the option", func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				events := &recorder{}
				s := newScriptStore(w.client())
				d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 20, Logger: events.logger()})
				is.NotError(t, d.Wait(t.Context()))
				s.on("create", "/snapshots/", test.what, -1)
				transact(t, d, create("t1", 1, "k"))
				for k := range 19 {
					transact(t, d, upsert("t1", k))
				}
				start := time.Now()
				ended(t, d)
				is.Equal(t, test.within, time.Since(start))
				is.Equal(t, 40, s.count("create", "/snapshots/"))
				is.Equal(t, 1, len(givenUp(events)))
				event := givenUp(events)[0]
				is.Equal(t, slog.LevelWarn, event["level"].(slog.Level))
				is.Equal[any](t, "upload_failed", event[core.AttrReason])
				is.Equal[any](t, int64(40), event["attempts"])
				is.Equal(t, 0, d.Readers())

				transact(t, d, upsert("t1", 19))
				ended(t, d)
				is.Equal(t, 1, len(givenUp(events)))
				s.clear()
				transact(t, d, upsert("t1", 20))
				ended(t, d)
				head, _ := w.named(t)
				is.Equal(t, uint64(22), head.Commits)
			})
		})
	}

	t.Run("should count only the failures in a row", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			// The 39th is applied, and its answer lost, so the 40th finds the object.
			s.on("create", "/snapshots/", drop, 38)
			s.on("create", "/snapshots/", lose, 1)
			s.on("get", "/snapshots/", drop, 39)
			_, _, err := d.Snapshot(t.Context())
			is.NotError(t, err)
		})
	})

	t.Run("should give the error to a caller that asked for the snapshot", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			transact(t, d, create("t1", 1, "k"), upsert("t1", 1))
			s.on("create", "/snapshots/", drop, -1)
			_, _, err := d.Snapshot(t.Context())
			is.Error(t, core.ErrGivenUp, err)
			is.True(t, strings.Contains(err.Error(), errScripted.Error()), fmt.Sprint(err))
			is.NotError(t, d.Err())
		})
	})

	t.Run("should try again a tenth of the option after the commits that came while a snapshot failed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{SnapshotCommits: 20, Logger: events.logger()})
			is.NotError(t, d.Wait(t.Context()))
			s.on("create", "/snapshots/", hang, -1)
			transact(t, d, create("t1", 1, "k"))
			for k := range 50 {
				transact(t, d, upsert("t1", k))
			}
			ended(t, d)
			is.Equal(t, 1, len(givenUp(events)))
			s.clear()
			transact(t, d, upsert("t1", 50))
			ended(t, d)
			is.Equal(t, format.Name{}, w.manifest(t).Snapshot)
			transact(t, d, upsert("t1", 51))
			ended(t, d)
			head, _ := w.named(t)
			is.Equal(t, uint64(53), head.Commits)
		})
	})

	for _, cache := range []string{"a", "b"} {
		t.Run("should end within the timeout when the instance has lost the lease, however long the upload would take, with the holder on the cache "+cache, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				events, holder := &recorder{}, &recorder{}
				script := newScriptStore(w.client())
				link := &slowLink{Store: script, key: "/snapshots/"}
				link.perSecond.Store(1 << 10)
				o := core.Options{SnapshotCommits: 1, Logger: events.logger()}
				o.SnapshotPartSize(64 << 10)
				a := w.openOn(t, "a", link, o)
				is.NotError(t, a.Wait(t.Context()))
				transact(t, a, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB)), upsert("t1", 0, noise(1<<20)), upsert("t1", 1, noise(1<<20)))
				synctest.Wait()
				link.perSecond.Store(12)
				script.on("swap", "", drop, -1)
				script.on("get", "", drop, -1)
				bo := core.Options{Logger: holder.logger()}
				bo.CheckpointAfter(1)
				b := w.serve(t, cache, bo)
				// The lease has run out by the clocks, and the instance does not know yet that another has it.
				elapse(5 * time.Minute)
				is.Equal(t, int64(1), link.cut.Load())
				is.Equal(t, int64(2), link.begun.Load())
				script.clear()
				elapse(6 * time.Minute)
				is.Equal(t, 1, len(events.with(core.EventSnapshot, core.AttrOutcome, "lease_lost")))
				is.Equal(t, int64(2), link.cut.Load())
				is.Equal(t, int64(2), link.begun.Load())
				is.Equal(t, 0, a.Readers())
				is.Equal(t, 0, len(givenUp(events)))
				// Nothing of the snapshot holds back the log of the holder.
				for k := range 3 {
					transact(t, b, upsert("t1", 2+k, []byte("small")))
				}
				is.True(t, frames(holder) < 10, fmt.Sprint("the log of the holder has ", frames(holder), " frames"))

				// The instance writes its snapshot when it has the lease again.
				is.NotError(t, b.Close(t.Context()))
				link.perSecond.Store(1 << 30)
				elapse(time.Minute)
				is.NotError(t, a.Wait(t.Context()))
				ended(t, a)
				synctest.Wait()
				head, _ := w.named(t)
				is.Equal(t, uint64(4), head.Commits)
			})
		})
	}

	t.Run("should end at once when the instance is closed while an upload is on its way", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			d, s, _ := begin(t, w, 12, core.Options{Logger: events.logger()})
			elapse(10 * time.Minute)
			start := time.Now()
			is.NotError(t, d.Close(t.Context()))
			is.Equal(t, time.Duration(0), time.Since(start))
			is.Equal(t, int64(1), s.cut.Load())
			failed := events.with(core.EventSnapshot, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			is.Equal(t, slog.LevelInfo, failed[0]["level"].(slog.Level))
			elapse(time.Hour)
			is.Equal(t, int64(1), s.begun.Load())
		})
	})

	t.Run("should keep what is stored when the disk is full for the next part, and send the rest after another tenth of the option", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			o := core.Options{SnapshotCommits: 20, Logger: events.logger()}
			o.SnapshotPartSize(64 << 10)
			var parts atomic.Int64
			var full atomic.Bool
			full.Store(true)
			o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
				if kind == "snapshot" && parts.Add(1) > 1 && full.Load() {
					return &brokenFile{SpoolFile: f, failing: "write", err: syscall.ENOSPC}
				}
				return f
			})
			d, s, _ := begin(t, w, 100, o)
			failed := func() bool { return len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")) == 1 }
			commitUntil(t, d, 30, failed)
			is.Equal(t, int64(1), s.stored.Load())
			is.Equal(t, 0, d.Readers())
			full.Store(false)
			s.perSecond.Store(1 << 30)
			// One commit has come since the failure.
			is.Equal(t, 1, commitUntil(t, d, 10, func() bool { return s.begun.Load() > 1 }))
			ended(t, d)
			synctest.Wait()
			is.True(t, named(t, w)(), "the next snapshot is not named")
			is.Equal(t, int64(4), s.begun.Load())
			is.Equal(t, 0, len(givenUp(events)))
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

			// Another failure, of a snapshot by [core.DB.Snapshot], changes nothing in that.
			s.on("create", "/snapshots/", hang, 1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, _, err := d.Snapshot(ctx)
			is.Error(t, context.DeadlineExceeded, err)
			commits(t, d, 400, 420)
			is.Equal(t, 2, len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")))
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

	t.Run("should try again at a tenth of the option to the byte", func(t *testing.T) {
		// after gives how many snapshots have failed after one that did and then one more commit, with a blob of the
		// given size, and the size of the object of that commit.
		after := func(t *testing.T, blob int) (failed, size int) {
			t.Helper()
			bubble(t, func(t *testing.T, w *world) {
				events := &recorder{}
				o := core.Options{SnapshotCommits: 20, Logger: events.logger()}
				o.WrapSpools(func(kind string, f *os.File) core.SpoolFile {
					if kind == "snapshot" {
						return &brokenFile{SpoolFile: f, failing: "write", err: syscall.ENOSPC}
					}
					return f
				})
				d := w.serve(t, "a", o)
				transact(t, d, createWith(typedTable("t1", s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB)))
				for i := range 19 {
					transact(t, d, upsert("t1", i, []byte("small")))
					is.NotError(t, d.WaitSnapshot(t.Context()))
				}
				is.Equal(t, 1, len(events.with(core.EventSnapshot, core.AttrOutcome, "failed")))
				transact(t, d, upsert("t1", 19, noise(blob)))
				is.NotError(t, d.WaitSnapshot(t.Context()))
				failed = len(events.with(core.EventSnapshot, core.AttrOutcome, "failed"))
				object, _, ok := w.store.Object(core.CommitKey("db", w.manifest(t).Head))
				is.True(t, ok, "the commit object is not in the store")
				size = len(object)
			})
			return failed, size
		}

		// A tenth of 20 commits is the commit itself and a mebibyte of its object.
		const mib = 1 << 20
		_, size := after(t, mib-1000)
		blob := mib - 1000 + mib - size
		failed, size := after(t, blob-1)
		is.Equal(t, mib-1, size)
		is.Equal(t, 1, failed)
		failed, size = after(t, blob)
		is.Equal(t, mib, size)
		is.Equal(t, 2, failed)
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
			is.True(t, strings.Contains(err.Error(), " is not the object of a snapshot: "), fmt.Sprint(err))
			failed := events.with(core.EventSnapshot, core.AttrOutcome, "failed")
			is.Equal(t, 1, len(failed))
			is.True(t, strings.Contains(fmt.Sprint(failed[0]["error"]), "db/snapshots/"), "the event does not name the key")
			_, named := failed[0]["snapshot.name"]
			is.True(t, !named, "the event names a snapshot without a head")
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
