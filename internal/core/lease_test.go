package core_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
)

// readErr is the error of starting a read transaction on a reader of d of its own, as [startErr]
// gives it.
func readErr(t *testing.T, d *core.DB) error {
	t.Helper()
	return startErr(t.Context(), d)
}

// beginErr is the error of beginning a write transaction on d, which is rolled back if it begins.
func beginErr(t *testing.T, d *core.DB) error {
	t.Helper()
	tx, err := d.Begin(t.Context())
	if err != nil {
		return err
	}
	return tx.Rollback(t.Context())
}

// serves reports whether d serves now, without waiting.
func serves(t *testing.T, d *core.DB) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return d.Wait(ctx) == nil
}

func TestLease(t *testing.T) {
	t.Run("should not wait for the lease when opening, and refuse reads and writes at once until it serves", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			s.on("get", "manifest", hang, -1)
			d := w.openOn(t, "a", s, core.Options{})

			start := time.Now()
			is.Error(t, core.ErrNoLease, readErr(t, d))
			is.Error(t, core.ErrNoLease, beginErr(t, d))
			is.Equal(t, 0, time.Since(start))

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			is.Error(t, context.DeadlineExceeded, d.Wait(ctx))
			is.Equal(t, time.Minute, time.Since(start))

			s.clear()
			is.NotError(t, d.Wait(t.Context()))
			is.NotError(t, readErr(t, d))
			is.NotError(t, beginErr(t, d))
		})
	})

	t.Run("should give every request to the store a timeout", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			// A request without a timeout would wait for ever, and the bubble would report a deadlock.
			s.on("get", "manifest", hang, 2)
			s.on("create", "manifest", hang, 2)
			d := w.openOn(t, "a", s, core.Options{StoreTimeout: 3 * time.Second})
			start := time.Now()
			is.NotError(t, d.Wait(t.Context()))
			is.True(t, time.Since(start) >= 12*time.Second, fmt.Sprint(time.Since(start)))

			s.on("swap", "manifest", hang, 2)
			s.on("create", "commits/", hang, 2)
			s.on("get", "manifest", hang, 2)
			start = time.Now()
			write(t, d, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
			})
			is.True(t, time.Since(start) >= 6*time.Second, fmt.Sprint(time.Since(start)))
		})
	})

	t.Run("should make a second instance a spare that refuses, and let it serve soon after the holder is closed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			a := w.serve(t, "a", core.Options{})
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
			})
			b := w.open(t, "b", core.Options{})

			// The spare reads the manifest every five seconds, so the moment is one between two reads.
			time.Sleep(5*time.Minute + time.Second)
			is.True(t, serves(t, a))
			is.True(t, !serves(t, b))
			is.Error(t, core.ErrNoLease, readErr(t, b))
			is.Error(t, core.ErrNoLease, beginErr(t, b))
			is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)

			is.NotError(t, a.Close(t.Context()))
			is.True(t, w.manifest(t).Lease == nil, "the manifest has a lease entry after the holder was closed")
			start := time.Now()
			is.NotError(t, b.Wait(t.Context()))
			// The spare reads the manifest every five seconds, and waits for nothing else.
			is.True(t, time.Since(start) <= 5*time.Second, fmt.Sprint(time.Since(start)))
			is.Equal(t, b.ID(), w.manifest(t).Lease.Holder)
			is.Equal(t, "t1(k*0): ", read(t, b))
		})
	})

	t.Run("should take the lease of a holder that died only after the manifest stood still for the holder's duration and the margin", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{Lease: 40 * time.Second})
			is.NotError(t, a.Wait(t.Context()))
			// The holder is cut off for good, which is what a watcher sees of a holder that died.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			// The spare has a shorter lease of its own, and must wait for the holder's.
			b := w.open(t, "b", core.Options{Lease: 10 * time.Second})
			start := time.Now()
			wait := 40*time.Second + core.Margin(40*time.Second)
			time.Sleep(wait - time.Second)
			is.True(t, !serves(t, b), "the spare took the lease before the holder's duration and the margin had passed")
			is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)

			is.NotError(t, b.Wait(t.Context()))
			is.True(t, time.Since(start) >= wait, fmt.Sprint(time.Since(start)))
			is.True(t, time.Since(start) <= wait+time.Second, fmt.Sprint(time.Since(start)))
			is.Equal(t, b.ID(), w.manifest(t).Lease.Holder)
			is.Equal(t, 10*time.Second, w.manifest(t).Lease.Duration)
		})
	})

	t.Run("should start its wait again when the holder writes the manifest", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))
			b := w.open(t, "b", core.Options{})

			// The holder renews after 20 seconds, and then dies.
			time.Sleep(25 * time.Second)
			renewed := time.Now().Add(-5 * time.Second)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			is.NotError(t, b.Wait(t.Context()))
			// The spare saw the renewal within five seconds of it, and waited from then.
			since := time.Since(renewed)
			wait := 30*time.Second + core.Margin(30*time.Second)
			is.True(t, since >= wait && since <= wait+5*time.Second+time.Second, fmt.Sprint(since))
		})
	})

	t.Run("should renew the lease after RenewAfter with a new salt and the time, and count a commit as a renewal", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			first := w.manifest(t).Lease
			is.Equal(t, d.ID(), first.Holder)
			is.Equal(t, 30*time.Second, first.Duration)
			is.True(t, first.Renewed.Equal(time.Now()), "the lease does not record the time at which it was taken")

			time.Sleep(19 * time.Second)
			is.Equal(t, first.Salt, w.manifest(t).Lease.Salt)
			time.Sleep(2 * time.Second)
			second := w.manifest(t).Lease
			is.True(t, second.Salt != first.Salt, "the renewal wrote no new salt")
			is.Equal(t, 20*time.Second, second.Renewed.Sub(first.Renewed))

			// A commit ten seconds after the renewal moves the next renewal to twenty seconds after it.
			time.Sleep(9 * time.Second)
			write(t, d, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
			})
			committed := w.manifest(t).Lease
			is.True(t, committed.Salt != second.Salt, "the commit wrote no new salt")
			is.Equal(t, 30*time.Second, committed.Renewed.Sub(first.Renewed))
			time.Sleep(19 * time.Second)
			is.Equal(t, committed.Salt, w.manifest(t).Lease.Salt)
			time.Sleep(2 * time.Second)
			is.True(t, w.manifest(t).Lease.Salt != committed.Salt, "no renewal twenty seconds after the commit")
		})
	})

	t.Run("should refuse reads and writes when the lease has run out by the clocks, and serve again when a renewal gets through", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			time.Sleep(29 * time.Second)
			is.NotError(t, readErr(t, d))
			time.Sleep(2 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, d))
			is.Error(t, core.ErrNoLease, beginErr(t, d))

			time.Sleep(time.Minute)
			s.clear()
			// The instance asks the store again every five seconds by now.
			time.Sleep(6 * time.Second)
			is.NotError(t, readErr(t, d))
			is.NotError(t, beginErr(t, d))
			is.Equal(t, d.ID(), w.manifest(t).Lease.Holder)
		})
	})

	t.Run("should count the lease from when a renewal was first sent, and not from its answer", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{StoreTimeout: time.Minute})
			is.NotError(t, d.Wait(t.Context()))
			// Every swap is applied at once, and its answer comes 25 seconds later.
			s.on("swap", "manifest", hold, -1, 25*time.Second)

			// The renewal is sent after 20 seconds and answered after 45. Until then, the lease is the
			// one that the instance took at the start.
			time.Sleep(44 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, d))
			// From the answer on, the lease is the one that the renewal gave when it was sent, which
			// lasts until 50 seconds.
			time.Sleep(2 * time.Second)
			is.NotError(t, readErr(t, d))
			// The next renewal was sent at 45 seconds and is not answered before 70.
			time.Sleep(14 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, d))
		})
	})

	t.Run("should go on renewing the lease while a write transaction is open", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			d := w.serve(t, "a", core.Options{})
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))

			for range 10 {
				time.Sleep(20 * time.Second)
				is.NotError(t, readErr(t, d))
			}
			is.NotError(t, tx.Commit(t.Context()))
			is.Equal(t, "t1(k*0): ", read(t, d))
		})
	})

	t.Run("should lose the lease to an instance that took it, refuse, and get it back after that one is closed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
			})
			tx, err := a.Begin(t.Context())
			is.NotError(t, err)
			is.NotError(t, tx.Upsert(t.Context(), "t1", row(1)))

			// The holder is cut off until the spare has taken the lease and committed.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			b := w.serve(t, "b", core.Options{})
			write(t, b, func(tx *core.Tx) {
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(2)))
			})
			s.clear()
			time.Sleep(6 * time.Second)

			// The write transaction that was open is not committed.
			is.Error(t, core.ErrNoLease, tx.Upsert(t.Context(), "t1", row(3)))
			err = tx.Commit(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.True(t, !errors.Is(err, core.ErrOutcomeUnknown))
			is.Error(t, core.ErrNoLease, readErr(t, a))

			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, a.Wait(t.Context()))
			is.Equal(t, "t1(k*0): 2", read(t, a))
		})
	})
}

func TestLease_window(t *testing.T) {
	t.Run("should count the lease that it took from when it sent the swap, and not from its answer", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			// The write that takes the lease is applied at once, and its answer comes 15 seconds later,
			// as that of every write after it.
			s.on("create", "manifest", hold, -1, 15*time.Second)
			s.on("swap", "manifest", hold, -1, 15*time.Second)
			d := w.openOn(t, "a", s, core.Options{StoreTimeout: time.Minute})
			is.NotError(t, d.Wait(t.Context()))
			is.Equal(t, 15*time.Second, time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))

			// The lease lasts until 30 seconds, and the renewal that is sent at 20 is not answered
			// before 35.
			time.Sleep(time.Second)
			is.NotError(t, readErr(t, d))
			time.Sleep(16 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, d))
		})
	})

	t.Run("should count the lease from the first attempt of a renewal, when a later attempt finds it applied", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			// The renewal at 20 seconds is applied, and its answer is lost. The store is then out of
			// reach until 30 seconds, so that a later attempt is what finds the renewal applied.
			s.on("swap", "manifest", lose, 1)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			time.Sleep(30 * time.Second)
			s.clear()
			// From then on the instance hears nothing from the store again, once it has found out.
			s.on("swap", "manifest", pass, 1)
			s.on("get", "manifest", pass, 1)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			// The renewal gave a lease from 20 to 50 seconds, whenever the instance found out.
			time.Sleep(15 * time.Second)
			is.NotError(t, readErr(t, d))
			time.Sleep(6 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, d))
		})
	})

	t.Run("should refuse while it catches up after taking the lease again, and serve only then", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))
			transact(t, a, create("t1", 1, "k"))

			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			b := w.serve(t, "b", core.Options{})
			transact(t, b, upsert("t1", 2))
			s.clear()
			time.Sleep(6 * time.Second)
			is.Error(t, core.ErrNoLease, readErr(t, a))

			// The download of what the other instance committed takes 20 seconds each time.
			s.on("get", "commits/", hold, -1, 20*time.Second)
			is.NotError(t, b.Close(t.Context()))
			time.Sleep(10 * time.Second)
			is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)
			is.True(t, !serves(t, a), "the instance serves before it has caught up")
			is.Error(t, core.ErrNoLease, readErr(t, a))
			is.Error(t, core.ErrNoLease, beginErr(t, a))

			is.NotError(t, a.Wait(t.Context()))
			is.Equal(t, "t1(k*0): 2", read(t, a))
		})
	})

	t.Run("should keep the lease while a catch-up takes longer than the lease lasts", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			transact(t, first, create("t1", 1, "k"))
			for i := range 5 {
				transact(t, first, upsert("t1", i), upsert("t1", 10+i), upsert("t1", 20+i))
			}
			is.NotError(t, first.Close(t.Context()))

			// Each download takes 9 seconds: six to walk back through the log, and six to apply, since the
			// spool holds nothing.
			s := newScriptStore(w.client())
			s.on("get", "commits/", hold, -1, 9*time.Second)
			a := w.openOn(t, "a", s, core.Options{CatchUpSpoolLimit: 1})
			time.Sleep(time.Second)
			spare := w.open(t, "spare", core.Options{})

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()
			is.NotError(t, a.Wait(ctx))
			is.True(t, time.Since(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) > 100*time.Second)
			is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)
			is.True(t, !serves(t, spare), "the spare took the lease from an instance that was catching up")
			is.NotError(t, readErr(t, a))
		})
	})

	t.Run("should keep the lease while it tries a download again for longer than the lease lasts", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			transact(t, first, create("t1", 1, "k"))
			is.NotError(t, first.Close(t.Context()))

			// The download of the one commit object fails 40 times, and the waits between the tries
			// add up to more than the lease and its margin.
			s := newScriptStore(w.client())
			s.on("get", "commits/", drop, 40)
			start := time.Now()
			a := w.openOn(t, "a", s, core.Options{})
			time.Sleep(time.Second)
			spare := w.open(t, "spare", core.Options{})

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()
			is.NotError(t, a.Wait(ctx))
			is.True(t, time.Since(start) > 30*time.Second+core.Margin(30*time.Second), fmt.Sprint(time.Since(start)))
			is.Equal(t, a.ID(), w.manifest(t).Lease.Holder)
			is.True(t, !serves(t, spare), "the spare took the lease from an instance that was catching up")
			is.Equal(t, "t1(k*0): ", read(t, a))
		})
	})
}

func TestLease_retries(t *testing.T) {
	t.Run("should send the same renewal again while it has no answer, and a new one after it knows", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			sent := func() []string {
				s.mu.Lock()
				defer s.mu.Unlock()
				return slices.Clone(s.swaps)
			}
			s.on("swap", "", drop, -1)
			time.Sleep(40 * time.Second)
			// The renewal at 20 seconds, and its attempts after 1, 2, 4, 5, and 5 seconds more: the
			// instance asks less and less often, up to every five seconds.
			lost := sent()
			is.Equal(t, 6, len(lost))
			for _, swap := range lost {
				is.True(t, swap == lost[0], "an attempt of the renewal without an answer wrote another manifest")
			}

			s.clear()
			time.Sleep(10 * time.Second)
			all := sent()
			is.Equal(t, len(lost)+2, len(all))
			is.True(t, all[len(lost)] == lost[0], "the attempt that was answered wrote another manifest")
			is.True(t, all[len(lost)+1] != lost[0], "the next renewal wrote the same manifest")
			is.NotError(t, readErr(t, d))
		})
	})
}

// clocked runs f as a task of one instance under the scheduler, with a calm store, after the
// instance serves and has been cut off from the store for an hour, so that it can renew nothing.
func clocked(t *testing.T, f func(ctx context.Context, s *sim.Scheduler, inst *sim.Instance, d *core.DB) error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := sim.New(1, sim.Options{})
		dir := cacheDir(t)
		var taskErr, closeCtxErr, waitErr error
		is.NotError(t, s.Run(func(ctx context.Context) {
			st := simstore.New(s, simstore.Options{Latency: 10 * time.Millisecond})
			inst := s.NewInstance("a")
			waitErr = inst.Go(ctx, "test", func(ctx context.Context) {
				client := st.Client("a", inst)
				d, err := core.Open(ctx, inst, client, filepath.Join(dir, "a.db"), "db", options())
				if err != nil {
					taskErr = fmt.Errorf("open: %w", err)
					return
				}
				defer func() {
					// The client is still cut off, so the release of the lease gives up after the lease's
					// duration, and only then does Close close the cache. A Close that ends before leaves
					// the cache open. Its error is that of the release.
					cctx, cancel := inst.WithTimeout(ctx, 5*time.Minute)
					defer cancel()
					_ = d.Close(cctx)
					closeCtxErr = cctx.Err()
				}()
				if err := d.Wait(ctx); err != nil {
					taskErr = fmt.Errorf("wait: %w", err)
					return
				}
				client.CutOff(ctx, time.Hour)
				taskErr = f(ctx, s, inst, d)
			}).Wait(ctx)
		}))
		is.NotError(t, waitErr)
		is.NotError(t, taskErr)
		is.NotError(t, closeCtxErr)
	})
}

func TestLease_clocks(t *testing.T) {
	// started reports the error of starting a read on d.
	started := startErr

	t.Run("should refuse a read by the monotonic clock when the wall clock stands still or was set backward", func(t *testing.T) {
		for name, move := range map[string]func(inst *sim.Instance){
			"stands still": func(inst *sim.Instance) { inst.StopWall() },
			"set backward": func(inst *sim.Instance) { inst.ShiftWall(-time.Hour) },
		} {
			var beforeErr, afterErr error
			clocked(t, func(ctx context.Context, s *sim.Scheduler, inst *sim.Instance, d *core.DB) error {
				move(inst)
				if err := s.Sleep(ctx, 25*time.Second); err != nil {
					return err
				}
				beforeErr = started(ctx, d)
				if err := s.Sleep(ctx, 6*time.Second); err != nil {
					return err
				}
				afterErr = started(ctx, d)
				return nil
			})
			is.NotError(t, beforeErr, name)
			is.Error(t, core.ErrNoLease, afterErr, name)
			is.True(t, strings.Contains(fmt.Sprint(afterErr), "lease_expired_monotonic"), fmt.Sprint(name, ": ", afterErr))
		}
	})

	t.Run("should refuse a read by the wall clock when the monotonic clock stands still", func(t *testing.T) {
		var beforeErr, afterErr error
		clocked(t, func(ctx context.Context, s *sim.Scheduler, inst *sim.Instance, d *core.DB) error {
			inst.StopMonotonic()
			defer inst.StartMonotonic()
			if err := s.Sleep(ctx, 25*time.Second); err != nil {
				return err
			}
			beforeErr = started(ctx, d)
			if err := s.Sleep(ctx, 6*time.Second); err != nil {
				return err
			}
			afterErr = started(ctx, d)
			return nil
		})
		is.NotError(t, beforeErr)
		is.Error(t, core.ErrNoLease, afterErr)
		is.True(t, strings.Contains(fmt.Sprint(afterErr), "lease_expired_wall"), fmt.Sprint(afterErr))
	})

	t.Run("should fail a call that waits for a lock when the first of the two clocks says that the lease has run out", func(t *testing.T) {
		// The wall clock is set so that it says that the lease runs out ten seconds before the
		// monotonic clock does, or ten seconds after.
		for _, test := range []struct {
			shift  time.Duration
			after  time.Duration
			reason string
		}{
			{shift: 10 * time.Second, after: 21 * time.Second, reason: "lease_expired_wall"},
			{shift: -10 * time.Second, after: 31 * time.Second, reason: "lease_expired_monotonic"},
		} {
			var ready int
			var waiterErr, rollbackErr, waitErr error
			clocked(t, func(ctx context.Context, s *sim.Scheduler, inst *sim.Instance, d *core.DB) error {
				tx, err := d.Begin(ctx)
				if err != nil {
					return fmt.Errorf("begin: %w", err)
				}
				inst.ShiftWall(test.shift)
				done := make(chan error, 1)
				waiter := inst.Go(ctx, "waiter", func(ctx context.Context) {
					wtx, err := d.Begin(ctx)
					if err == nil {
						_ = wtx.Rollback(ctx)
					}
					done <- err
				})
				defer func() {
					_ = tx.Rollback(ctx)
					_ = waiter.Wait(ctx)
				}()
				if err := s.Sleep(ctx, test.after); err != nil {
					return err
				}
				ready = len(done)
				rollbackErr = tx.Rollback(ctx)
				waitErr = waiter.Wait(ctx)
				waiterErr = <-done
				return nil
			})
			is.Equal(t, 1, ready, test.reason)
			is.Error(t, core.ErrNoLease, waiterErr, test.reason)
			is.True(t, strings.Contains(fmt.Sprint(waiterErr), test.reason), fmt.Sprint(waiterErr))
			is.NotError(t, rollbackErr)
			is.NotError(t, waitErr)
		}
	})

	t.Run("should not refuse a read because the wall clock was set forward by less than the lease has left", func(t *testing.T) {
		var beforeErr, afterErr error
		clocked(t, func(ctx context.Context, s *sim.Scheduler, inst *sim.Instance, d *core.DB) error {
			inst.ShiftWall(10 * time.Second)
			if err := s.Sleep(ctx, 15*time.Second); err != nil {
				return err
			}
			beforeErr = started(ctx, d)
			if err := s.Sleep(ctx, 6*time.Second); err != nil {
				return err
			}
			afterErr = started(ctx, d)
			return nil
		})
		is.NotError(t, beforeErr)
		is.Error(t, core.ErrNoLease, afterErr)
	})
}

func TestLease_gone(t *testing.T) {
	t.Run("should lose the lease when a renewal finds no manifest to replace", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			// The manifest is gone, as far as the instance can tell.
			s.on("swap", "manifest", missing, -1)
			s.on("get", "manifest", missing, -1)

			time.Sleep(25 * time.Second)
			err := readErr(t, d)
			is.Error(t, core.ErrNoLease, err)
			is.True(t, strings.Contains(fmt.Sprint(err), "not_holder"), fmt.Sprint(err))
		})
	})
}

func TestLease_tooLarge(t *testing.T) {
	t.Run("should keep asking for the lease, and not stop, when the store refuses every write of the manifest as too large", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := sim.NewFree(sim.Buggify{})
			// No manifest fits.
			w := &world{host: h, store: simstore.New(h, simstore.Options{MaxSize: 16}), dir: cacheDir(t)}
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			is.Error(t, context.DeadlineExceeded, d.Wait(ctx))
			is.True(t, s.count("create", "manifest") >= 2, "the take was not sent again")
			is.NotError(t, d.Err())
			is.Error(t, core.ErrNoLease, readErr(t, d))
			is.Equal(t, 0, len(w.store.Keys()))
		})
	})
}

func TestLease_end(t *testing.T) {
	t.Run("should serve until the moment that the duration of the lease has passed since it was sent, and not at that moment", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			start := time.Now()
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			time.Sleep(time.Until(start.Add(30*time.Second - time.Nanosecond)))
			is.NotError(t, readErr(t, d))
			time.Sleep(time.Nanosecond)
			is.Error(t, core.ErrNoLease, readErr(t, d))
		})
	})
}

func TestLease_unsure(t *testing.T) {
	t.Run("should take at once a lease that names it, after the answer to its taking was lost", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			is.NotError(t, first.Close(t.Context()))

			s := newScriptStore(w.client())
			s.on("swap", "manifest", lose, 1)
			d := w.openOn(t, "a", s, core.Options{})
			start := time.Now()
			is.NotError(t, d.Wait(t.Context()))
			is.True(t, time.Since(start) < 5*time.Second, fmt.Sprint(time.Since(start)))
			is.Equal(t, d.ID(), w.manifest(t).Lease.Holder)

			// Each of the two writes that took the lease carries a salt of its own.
			s.mu.Lock()
			swaps := slices.Clone(s.swaps)
			s.mu.Unlock()
			is.Equal(t, 2, len(swaps))
			lost, err := format.ParseManifest([]byte(swaps[0]))
			is.NotError(t, err)
			answered, err := format.ParseManifest([]byte(swaps[1]))
			is.NotError(t, err)
			is.True(t, lost.Lease.Salt != answered.Lease.Salt, "two writes of the manifest carry the same salt")
		})
	})

	t.Run("should draw a new salt for every attempt to take the lease, also when each is sent from the same version", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			is.NotError(t, first.Close(t.Context()))

			// The first two takes are lost on their way, so all three are swaps from the version of the
			// manifest without a lease entry.
			s := newScriptStore(w.client())
			s.on("swap", "manifest", drop, 2)
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))

			s.mu.Lock()
			swaps := slices.Clone(s.swaps)
			s.mu.Unlock()
			is.Equal(t, 3, len(swaps))
			salts := map[uint64]bool{}
			for _, data := range swaps {
				m, err := format.ParseManifest([]byte(data))
				is.NotError(t, err)
				is.Equal(t, d.ID(), m.Lease.Holder)
				salts[m.Lease.Salt] = true
			}
			is.Equal(t, 3, len(salts), "two attempts to take the lease carry the same salt")
		})
	})

	t.Run("should let a take that arrives after a release install a lease and nothing else, which the next instance waits out", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			transact(t, first, create("t1", 1, "k"))
			is.NotError(t, first.Close(t.Context()))
			free, version, _ := w.store.Object("db/manifest.json")

			// The first take of the lease is stuck in the network, and the second one is applied.
			s := newScriptStore(w.client())
			s.on("swap", "manifest", stick, 1)
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))

			// A commit of the holder is stuck too, and every later attempt of it is lost until the caller
			// gives up. A renewal then rules it out.
			tx, err := a.Begin(t.Context())
			is.NotError(t, err)
			upsert("t1", 1)(t, tx)
			s.on("swap", "manifest", stick, 1)
			s.on("swap", "manifest", drop, -1)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			is.Error(t, core.ErrOutcomeUnknown, tx.Commit(ctx))
			cancel()
			s.clear()
			is.NotError(t, a.Wait(t.Context()))
			is.Equal(t, "t1(k*0): ", read(t, a))

			// The release writes the manifest without a lease entry as it was, so its version comes back.
			is.NotError(t, a.Close(t.Context()))
			released, again, _ := w.store.Object("db/manifest.json")
			is.Equal(t, string(free), string(released))
			is.Equal(t, version, again)

			// The stuck take is applied now, and the stuck commit, which was sent from a version that the
			// holder wrote, is not.
			errs := s.deliver()
			is.Equal(t, 2, len(errs))
			is.NotError(t, errs[0])
			is.Error(t, store.ErrChanged, errs[1])
			m := w.manifest(t)
			is.Equal(t, a.ID(), m.Lease.Holder)
			parsed, err := format.ParseManifest(free)
			is.NotError(t, err)
			is.Equal(t, parsed.Head, m.Head)

			// The manifest names a holder that does not know it, so the next instance waits for that
			// lease to time out, and then serves the log as it was.
			b := w.open(t, "b", core.Options{})
			start := time.Now()
			is.NotError(t, b.Wait(t.Context()))
			is.True(t, time.Since(start) >= 30*time.Second+core.Margin(30*time.Second), fmt.Sprint(time.Since(start)))
			is.Equal(t, "t1(k*0): ", read(t, b))
			is.Equal(t, parsed.Head, w.manifest(t).Head)
		})
	})

	t.Run("should release at its close a lease that it holds without knowing it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			is.NotError(t, first.Close(t.Context()))

			// The swap that takes the lease is applied, its answer is lost, and the instance hears
			// nothing from the store until it is closed.
			s := newScriptStore(w.client())
			s.on("swap", "manifest", lose, 1)
			s.on("get", "manifest", pass, 1)
			s.on("get", "", drop, -1)
			d := w.openOn(t, "a", s, core.Options{})
			time.Sleep(3 * time.Second)
			is.True(t, !serves(t, d))
			is.Equal(t, d.ID(), w.manifest(t).Lease.Holder)

			s.clear()
			is.NotError(t, d.Close(t.Context()))
			is.True(t, w.manifest(t).Lease == nil, "the lease is not released")
		})
	})

	t.Run("should not release at its close the lease of another instance, when it was unsure whether it held it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			first := w.serve(t, "first", core.Options{})
			is.NotError(t, first.Close(t.Context()))

			// The swap that would take the lease is lost on its way, and the instance hears nothing
			// from the store while another instance takes the lease.
			s := newScriptStore(w.client())
			s.on("get", "manifest", pass, 1)
			s.on("swap", "manifest", drop, 1)
			s.on("get", "", drop, -1)
			d := w.openOn(t, "a", s, core.Options{})
			time.Sleep(2500 * time.Millisecond)
			b := w.serve(t, "b", core.Options{})

			s.clear()
			is.NotError(t, d.Close(t.Context()))
			lease := w.manifest(t).Lease
			is.True(t, lease != nil && lease.Holder == b.ID(), "the lease of the other instance was released")
			is.True(t, serves(t, b))
		})
	})
}

func TestLease_releaseUnsure(t *testing.T) {
	t.Run("should release after a stop a lease that it holds without knowing it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			// The create of the manifest that takes the lease is applied, and its answer is lost.
			s := newScriptStore(w.client())
			s.on("create", "manifest", lose, 1)
			vfs, options := checkpointFaults(t, 1000)
			d := w.openOn(t, "a", s, options)
			synctest.Wait()
			is.Equal(t, d.ID(), w.manifest(t).Lease.Holder)
			stopLocally(t, vfs, d)
			is.NotError(t, d.WaitLeaseTask(t.Context()))
			is.True(t, w.manifest(t).Lease == nil, "the lease is not released")
			// It reads the manifest once, and swaps it once.
			is.Equal(t, 1, s.count("swap", "manifest"))
		})
	})

	t.Run("should release after a stop the lease from the manifest of a renewal whose answer was lost", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			vfs, options := checkpointFaults(t, 1000)
			options.RenewAfter = 10 * time.Second
			d := w.openOn(t, "a", s, options)
			is.NotError(t, d.Wait(t.Context()))
			s.on("swap", "manifest", lose, 1)
			time.Sleep(10*time.Second + time.Millisecond)
			is.Equal(t, 1, s.count("swap", "manifest"))
			stopLocally(t, vfs, d)
			is.NotError(t, d.WaitLeaseTask(t.Context()))
			is.True(t, w.manifest(t).Lease == nil, "the lease is not released")
		})
	})

	t.Run("should not release after a stop the lease of another instance, when it was unsure whether it held it", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			s.on("create", "manifest", drop, 1)
			s.on("get", "manifest", pass, 1)
			s.on("get", "manifest", drop, -1)
			vfs, options := checkpointFaults(t, 1000)
			d := w.openOn(t, "a", s, options)
			synctest.Wait()
			b := w.serve(t, "b", core.Options{})
			s.clear()
			stopLocally(t, vfs, d)
			is.NotError(t, d.WaitLeaseTask(t.Context()))
			is.Equal(t, b.ID(), w.manifest(t).Lease.Holder)
			is.Equal(t, 0, s.count("swap", "manifest"))
		})
	})
}

// stopLocally stops d with a local failure: the open of a reader's connection through vfs fails.
func stopLocally(t *testing.T, vfs *faultvfs.VFS, d *core.DB) {
	t.Helper()
	vfs.Fail(faultvfs.Fault{Ops: faultvfs.Open, Files: faultvfs.MainDB, Times: 1})
	_, err := d.Reader(t.Context())
	is.Error(t, core.ErrLocal, err)
	is.Error(t, core.ErrLocal, d.Err())
}

func TestLease_clockSetBack(t *testing.T) {
	// ahead sets the wall clock of h a minute ahead, which is longer than the lease lasts.
	ahead := func(h *hookHost) { h.ahead.Store(int64(time.Minute)) }

	t.Run("should refuse after it has found that the lease ran out by the clocks, also once the clock is set back, until the lease is renewed", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s, h := newScriptStore(w.client()), &hookHost{Host: w.host}
			d := w.openWith(t, "a", h, s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			time.Sleep(time.Second)
			ahead(h)
			is.Error(t, core.ErrNoLease, tx.Serving(t.Context()))
			h.ahead.Store(0)
			err = tx.Serving(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.True(t, strings.Contains(fmt.Sprint(err), "lease_expired_wall"), fmt.Sprint(err))
			is.Error(t, core.ErrNoLease, readErr(t, d))

			s.clear()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			is.NotError(t, d.Wait(ctx))
			is.NotError(t, tx.Serving(t.Context()))
			is.NotError(t, tx.Rollback(t.Context()))
		})
	})

	t.Run("should let Wait return soon after a clock that jumped ahead is set back", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			h := &hookHost{Host: w.host}
			d := w.openWith(t, "a", h, w.client(), core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			time.Sleep(time.Second)
			ahead(h)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			waited := make(chan error, 1)
			go func() { waited <- d.Wait(ctx) }()
			synctest.Wait()
			h.ahead.Store(0)
			is.NotError(t, <-waited)
		})
	})

	t.Run("should fail a begin that waits as soon as another call finds that the lease ran out by the wall clock", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s, h := newScriptStore(w.client()), &hookHost{Host: w.host}
			d := w.openWith(t, "a", h, s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			waiter := make(chan error, 1)
			go func() { waiter <- beginErr(t, d) }()
			synctest.Wait()
			ahead(h)
			is.Equal(t, 0, len(waiter))
			is.Error(t, core.ErrNoLease, readErr(t, d))
			synctest.Wait()
			is.Equal(t, 1, len(waiter))
			is.Error(t, core.ErrNoLease, <-waiter)
			is.NotError(t, tx.Rollback(t.Context()))
		})
	})
}

func TestLease_waiting(t *testing.T) {
	// waiting starts a write transaction on d and a call that waits for it.
	waiting := func(t *testing.T, d *core.DB) (*core.Tx, chan error) {
		t.Helper()
		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		waiter := make(chan error, 1)
		go func() { waiter <- beginErr(t, d) }()
		time.Sleep(time.Second)
		is.Equal(t, 0, len(waiter))
		return tx, waiter
	}

	t.Run("should fail a call that waits when the lease runs out by the clocks, and not let Wait return until it is valid again", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			tx, waiter := waiting(t, d)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			time.Sleep(28 * time.Second)
			is.Equal(t, 0, len(waiter))
			time.Sleep(2 * time.Second)
			is.Error(t, core.ErrNoLease, <-waiter)

			// The instance still holds the lease, as far as it knows, and does not serve.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			is.Error(t, context.DeadlineExceeded, d.Wait(ctx))
			cancel()
			waited := make(chan error, 1)
			go func() { waited <- d.Wait(t.Context()) }()
			time.Sleep(time.Second)
			is.Equal(t, 0, len(waited))
			s.clear()
			is.NotError(t, <-waited)
			is.NotError(t, readErr(t, d))
			is.NotError(t, tx.Rollback(t.Context()))
		})
	})

	t.Run("should fail a call whose lock comes free after the lease ran out by the clocks, before its wait ended", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			start := time.Now()
			d := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, d.Wait(t.Context()))
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)

			// The call starts to wait for the lock when the lease has 50 milliseconds left, and the
			// lock comes free 25 milliseconds after the lease has run out: whether the call still
			// waits then or has given up, it must fail.
			time.Sleep(time.Until(start.Add(30*time.Second - 50*time.Millisecond)))
			is.True(t, serves(t, d))
			waiter := make(chan error, 1)
			go func() { waiter <- beginErr(t, d) }()
			time.Sleep(75 * time.Millisecond)
			is.True(t, !serves(t, d))
			is.NotError(t, tx.Rollback(t.Context()))
			err = <-waiter
			is.Error(t, core.ErrNoLease, err)
			is.True(t, strings.Contains(fmt.Sprint(err), "lease_expired"), fmt.Sprint(err))
		})
	})

	t.Run("should fail a call that waits when the instance finds that it has lost the lease", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			// The planted bug keepIdleTx leaves the idle transaction open when the instance loses the
			// lease. Without it, the end of the transaction would give the writer lock to the waiter,
			// which would then fail anyway, and the test would pass also if the news of the loss did
			// not wake the waiter.
			options := core.Options{Lease: 10 * time.Minute, RenewAfter: 10 * time.Second}
			options.Plant("keepIdleTx")
			a := w.openOn(t, "a", s, options)
			is.NotError(t, a.Wait(t.Context()))
			// The lease lasts ten minutes by the clocks, so only the news of its loss ends the wait.
			tx, waiter := waiting(t, a)

			// Another instance writes the manifest, as one does that has taken the lease.
			l := newHandLog(t, w)
			l.publish()
			time.Sleep(15 * time.Second)
			is.Equal(t, 1, len(waiter))
			is.Error(t, core.ErrNoLease, <-waiter)
			is.Error(t, core.ErrNoLease, tx.Commit(t.Context()))
		})
	})
}

// idleWhileLost has instance a, which serves the table t1 with the row 1, lose its lease to
// instance b, which commits the row 2: a is cut off from the store until b serves and has committed.
// The function during runs on a's side while a is cut off, before b begins. It returns a and b,
// with the store of a cleared, and ends after a has had the time to find that it lost the lease.
func idleWhileLost(t *testing.T, w *world, options core.Options, during func(a *core.DB)) (a, b *core.DB) {
	t.Helper()
	s := newScriptStore(w.client())
	a = w.openOn(t, "a", s, options)
	is.NotError(t, a.Wait(t.Context()))
	write(t, a, func(tx *core.Tx) {
		is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
		is.NotError(t, tx.Upsert(t.Context(), "t1", row(1)))
	})

	s.on("swap", "", drop, -1)
	s.on("get", "", drop, -1)
	if during != nil {
		during(a)
	}
	b = w.serve(t, "b", core.Options{})
	write(t, b, func(tx *core.Tx) {
		is.NotError(t, tx.Upsert(t.Context(), "t1", row(2)))
	})
	s.clear()
	// a renews within a second of the end of its back-off, finds the manifest of b, and loses the
	// lease.
	time.Sleep(6 * time.Second)
	return a, b
}

// waitServes waits until d serves, for a while that is long beside a takeover, and fails the test
// if d does not serve by then.
func waitServes(t *testing.T, d *core.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	start := time.Now()
	is.NotError(t, d.Wait(ctx), "the instance does not serve again")
	// The instance reads the manifest every five seconds while another holds it.
	is.True(t, time.Since(start) <= 5*time.Second, fmt.Sprint(time.Since(start)))
}

// isLeaseEnded checks that err is the error of a write transaction that the instance ended because
// it lost its lease.
func isLeaseEnded(t *testing.T, err error) {
	t.Helper()
	is.Error(t, core.ErrNoLease, err)
	is.Error(t, core.ErrTxLeaseLost, err)
	is.True(t, strings.Contains(fmt.Sprint(err), "the transaction was ended because the instance lost its lease"), fmt.Sprint(err))
}

// leaveHost is a host on which a call of a write transaction that leaves in two critical sections,
// under the planted bug leaveInTwoLooks, stands still between them until resume is closed.
type leaveHost struct {
	host.Host
	resume chan struct{}
	// held is closed once such a call stands still.
	held chan struct{}
}

func (h *leaveHost) Yield(ctx context.Context, site string) {
	if site == "core: a call of a write transaction between its two looks" {
		close(h.held)
		<-h.resume
	}
	h.Host.Yield(ctx, site)
}

func TestLease_openTx(t *testing.T) {
	t.Run("should stop when the rollback of an idle writer cannot be prepared after losing the lease", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			var tx *core.Tx
			a, _ := idleWhileLost(t, w, core.Options{}, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				a.FailWriterRollback()
			})
			is.Error(t, core.ErrLocal, a.Err())
			is.Error(t, core.ErrRollbackOpen, a.Err())
			is.Error(t, a.Err(), tx.Rollback(t.Context()))
		})
	})

	t.Run("should end a write transaction that is open and idle when it loses the lease, and serve again when the other instance is closed, without the application", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			var tx *core.Tx
			var rtx *core.ReadTx
			a, b := idleWhileLost(t, w, core.Options{Logger: events.logger()}, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
				is.NotError(t, tx.Annotate(t.Context(), "insert"))
				is.NotError(t, tx.Savepoint(t.Context()))
				// A read transaction holds no place of the writer, and stays as it was.
				rtx, err = startRead(t, a)
				is.NotError(t, err)
			})

			ended := events.named(core.EventTxEnded)
			is.Equal(t, 1, len(ended))
			is.Equal(t, slog.LevelInfo, levelOf(ended[0]))
			is.Equal(t, "rolled_back", at(ended[0], core.AttrOutcome))
			is.Equal(t, "not_holder", at(ended[0], core.AttrReason))
			is.Equal(t, tx.Position().String(), at(ended[0], core.AttrParent))

			is.NotError(t, b.Close(t.Context()))
			waitServes(t, a)
			is.Equal(t, "t1(k*0): 1 | 2", read(t, a))

			// Every later call of the transaction gives the error, also once the instance serves.
			isLeaseEnded(t, tx.Upsert(t.Context(), "t1", row(4)))
			_, err := tx.Get(t.Context(), "t1", row(1))
			isLeaseEnded(t, err)
			isLeaseEnded(t, onlyErr(t, tx.Scan(t.Context(), "t1")))
			_, err = tx.Tables(t.Context())
			isLeaseEnded(t, err)
			_, err = tx.Indexes(t.Context(), "t1")
			isLeaseEnded(t, err)
			_, err = tx.Index(t.Context(), "i1")
			isLeaseEnded(t, err)
			isLeaseEnded(t, tx.CreateIndex(t.Context(), indexOf("i1", "t1", 0)))
			isLeaseEnded(t, tx.DropIndex(t.Context(), "i1"))
			isLeaseEnded(t, onlyErr(t, tx.ScanIndex(t.Context(), "t1", core.IndexScan{})))
			isLeaseEnded(t, tx.Annotate(t.Context(), "insert"))
			isLeaseEnded(t, tx.Serving(t.Context()))
			isLeaseEnded(t, tx.Release(t.Context()))
			isLeaseEnded(t, tx.RollbackTo(t.Context()))
			isLeaseEnded(t, tx.Savepoint(t.Context()))
			err = tx.Commit(t.Context())
			isLeaseEnded(t, err)
			is.True(t, !errors.Is(err, core.ErrOutcomeUnknown))
			is.Error(t, core.ErrTxDone, tx.Rollback(t.Context()))

			// The read transaction reads the state of its start, as before.
			state, err := dump(t.Context(), rtx)
			is.NotError(t, err)
			is.Equal(t, "t1(k*0): 1", show(state))
			is.NotError(t, rtx.Close(t.Context()))

			// The next write transaction of the instance begins at once and commits.
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(5)))
			})
			is.Equal(t, "t1(k*0): 1 | 2 | 5", read(t, a))
			// The log holds the create, b's row, and a's last row, and nothing of the transaction that
			// was ended.
			is.Equal(t, "[[create t1(k*0) upsert t1 [0] 1] [upsert t1 [0] 2] [upsert t1 [0] 5]]", fmt.Sprint(w.commits(t)))
		})
	})

	t.Run("should return nil from the rollback of a transaction that it ended", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			var tx *core.Tx
			a, b := idleWhileLost(t, w, core.Options{}, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
			})
			isLeaseEnded(t, tx.Serving(t.Context()))
			is.NotError(t, tx.Rollback(t.Context()))
			is.Error(t, core.ErrTxDone, tx.Rollback(t.Context()))
			is.Error(t, core.ErrTxDone, tx.Commit(t.Context()))

			is.NotError(t, b.Close(t.Context()))
			waitServes(t, a)
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(4)))
			})
			is.Equal(t, "t1(k*0): 1 | 2 | 4", read(t, a))
		})
	})

	// The stop wins over the end for the lease: a transaction that the instance ended for its lease
	// gives the error of the stop once the instance has stopped, from its calls, its commit, and its
	// rollback.
	for _, end := range []string{"rollback", "commit"} {
		t.Run(fmt.Sprint("should give the error of the stop, and not that of the end for the lease, once the instance has stopped, from a transaction that it ended, ended by ", end), func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				vfs, err := faultvfs.New()
				is.NotError(t, err)
				o := core.Options{}
				o.VFS = vfs.Name()
				var tx *core.Tx
				var rtx *core.ReadTx
				a, b := idleWhileLost(t, w, o, func(a *core.DB) {
					var err error
					tx, err = a.Begin(t.Context())
					is.NotError(t, err)
					is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
					rtx, err = startRead(t, a)
					is.NotError(t, err)
				})
				isLeaseEnded(t, tx.Serving(t.Context()))

				// The read transaction is still open, and its read of the table, the first from the file
				// on its connection, fails and stops the instance.
				vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, Times: 1})
				_, err = rtx.Get(t.Context(), "t1", row(1))
				vfs.Fail(faultvfs.Fault{})
				is.Equal(t, 1, vfs.Failures(), "no read failed")
				is.Error(t, core.ErrLocal, err)
				is.True(t, isDone(a), "the instance did not stop")

				isStopOf := func(err error) {
					t.Helper()
					is.Error(t, core.ErrStopped, err)
					is.Error(t, core.ErrLocal, err)
					is.True(t, !errors.Is(err, core.ErrTxLeaseLost), fmt.Sprint(err))
				}
				isStopOf(tx.Upsert(t.Context(), "t1", row(4)))
				isStopOf(onlyErr(t, tx.Scan(t.Context(), "t1")))
				isStopOf(tx.Release(t.Context()))
				if end == "rollback" {
					isStopOf(tx.Rollback(t.Context()))
					is.Error(t, core.ErrTxDone, tx.Commit(t.Context()))
				} else {
					isStopOf(tx.Commit(t.Context()))
					is.Error(t, core.ErrTxDone, tx.Rollback(t.Context()))
				}
				isStopOf(rtx.Close(t.Context()))
				is.NotError(t, b.Close(t.Context()))
				is.NotError(t, a.Close(t.Context()))
				is.NotError(t, vfs.Close())
			})
		})
	}

	// Found by the reviews of 2026-12-01: SQLite rolls the whole transaction of the cache back for an
	// I/O error of a statement that writes, and the end for the lease then logged SQLite's "no
	// transaction is active" as a rollback that failed. LoseCacheTx stands in for that error here.
	t.Run("should log the end of a transaction whose transaction of the cache SQLite rolled back under a call that ran when the lease was lost as rolled back, and roll back with the error of the stop", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			events := &recorder{}
			var tx *core.Tx
			var errs []error
			resume := make(chan struct{})
			scanned := make(chan struct{})
			// A rollback of SQLite ends a scan only where it takes back a change of the schema, here the temporary
			// tables of the key that the transaction touched, which has no room in memory.
			a, b := idleWhileLost(t, w, coretest.SpoolMemoryOf(core.Options{Logger: events.logger()}, 1), func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
				started := make(chan struct{})
				go func() {
					defer close(scanned)
					first := true
					for _, err := range tx.Scan(t.Context(), "t1") {
						if err != nil {
							errs = append(errs, err)
							continue
						}
						if first {
							first = false
							close(started)
							<-resume
							errs = append(errs, tx.LoseCacheTx())
						}
					}
				}()
				<-started
			})
			close(resume)
			<-scanned
			// The scan's next step meets the transaction that SQLite ended, which stops the instance.
			is.Equal(t, 2, len(errs))
			is.NotError(t, errs[0])
			is.Error(t, core.ErrStopped, errs[1])

			ended := events.named(core.EventTxEnded)
			is.Equal(t, 1, len(ended))
			is.Equal(t, "rolled_back", at(ended[0], core.AttrOutcome))
			is.Equal(t, slog.LevelInfo, levelOf(ended[0]))
			is.True(t, isDone(a), "the instance did not stop")
			err := tx.Rollback(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			is.True(t, errors.Is(err, a.Err()), fmt.Sprint(err))
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, a.Close(t.Context()))
		})
	})

	t.Run("should let a call of the transaction that runs when the lease is lost end first, and end the transaction when it leaves", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			var tx *core.Tx
			var rows []string
			var errs []error
			resume := make(chan struct{})
			scanned := make(chan struct{})
			a, b := idleWhileLost(t, w, core.Options{}, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
				started := make(chan struct{})
				go func() {
					defer close(scanned)
					first := true
					// The body of the loop runs while the lease is lost: the scan is a call that runs.
					for r, err := range tx.Scan(t.Context(), "t1") {
						if err != nil {
							errs = append(errs, err)
							continue
						}
						rows = append(rows, text(r))
						if first {
							first = false
							close(started)
							<-resume
							// A call inside the call that runs is refused.
							_, err := tx.Get(t.Context(), "t1", row(1))
							errs = append(errs, err)
						}
					}
				}()
				<-started
			})

			// The instance waits for the call, so it does not serve while the loop body runs.
			is.NotError(t, b.Close(t.Context()))
			time.Sleep(time.Minute)
			is.True(t, !serves(t, a), "the instance serves while a call of the transaction that it ended runs")
			close(resume)
			<-scanned
			// The scan gave its first row, and ended at its next one with the error.
			is.EqualSlice(t, []string{"1"}, rows)
			is.Equal(t, 2, len(errs))
			isLeaseEnded(t, errs[0])
			isLeaseEnded(t, errs[1])

			waitServes(t, a)
			isLeaseEnded(t, tx.Commit(t.Context()))
			is.Equal(t, "t1(k*0): 1 | 2", read(t, a))
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(4)))
			})
			is.Equal(t, "t1(k*0): 1 | 2 | 4", read(t, a))
		})
	})

	t.Run("should end the transaction when rows of its scan that are open at the loss of the lease are read or stopped, and not before", func(t *testing.T) {
		for _, how := range []string{"next", "stop", "next of a scan by a key"} {
			t.Run(how, func(t *testing.T) {
				bubble(t, func(t *testing.T, w *world) {
					var tx *core.Tx
					var next func() ([]*s4qlpb.Value, error, bool)
					var stop func()
					a, b := idleWhileLost(t, w, core.Options{}, func(a *core.DB) {
						var err error
						tx, err = a.Begin(t.Context())
						is.NotError(t, err)
						is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
						scan := tx.Scan(t.Context(), "t1")
						if how == "next of a scan by a key" {
							scan = tx.ScanIndex(t.Context(), "t1", core.IndexScan{Lower: core.Bound{Value: row(1)[0]}})
						}
						next, stop = iter.Pull2(scan)
						r, err, ok := next()
						is.True(t, ok)
						is.NotError(t, err)
						is.Equal(t, "1", text(r))
					})
					defer stop()

					is.NotError(t, b.Close(t.Context()))
					time.Sleep(time.Minute)
					is.True(t, !serves(t, a), "the instance serves while rows of a scan of the transaction that it ended are open")
					switch how {
					case "next", "next of a scan by a key":
						_, err, ok := next()
						is.True(t, ok)
						isLeaseEnded(t, err)
						_, _, ok = next()
						is.True(t, !ok)
					case "stop":
						stop()
					}

					waitServes(t, a)
					is.NotError(t, tx.Rollback(t.Context()))
					write(t, a, func(tx *core.Tx) {
						is.NotError(t, tx.Upsert(t.Context(), "t1", row(4)))
					})
					is.Equal(t, "t1(k*0): 1 | 2 | 4", read(t, a))
				})
			})
		}
	})

	// Found by the review of 2026-12-01: the stop wins over the mark of the lease task at each row of
	// a scan, and nothing checked that order.
	t.Run("should give the error of the stop, and not that of the end for the lease, at the next row of a scan that is open at the loss of the lease when the instance stops", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			vfs, err := faultvfs.New()
			is.NotError(t, err)
			o := core.Options{}
			o.VFS = vfs.Name()
			var tx *core.Tx
			var rtx *core.ReadTx
			var next func() ([]*s4qlpb.Value, error, bool)
			var stop func()
			a, b := idleWhileLost(t, w, o, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
				is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
				rtx, err = startRead(t, a)
				is.NotError(t, err)
				next, stop = iter.Pull2(tx.Scan(t.Context(), "t1"))
				r, err, ok := next()
				is.True(t, ok)
				is.NotError(t, err)
				is.Equal(t, "1", text(r))
			})
			defer stop()
			is.True(t, !serves(t, a), "the instance serves while rows of a scan of the transaction that it ended are open")

			// The read of the table by the read transaction, the first from the file on its connection,
			// fails and stops the instance while the scan is suspended.
			vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, Times: 1})
			_, err = rtx.Get(t.Context(), "t1", row(1))
			vfs.Fail(faultvfs.Fault{})
			is.Equal(t, 1, vfs.Failures(), "no read failed")
			is.Error(t, core.ErrLocal, err)
			is.True(t, isDone(a), "the instance did not stop")

			_, err, ok := next()
			is.True(t, ok)
			is.Error(t, core.ErrStopped, err)
			is.Error(t, core.ErrLocal, err)
			is.True(t, errors.Is(err, a.Err()), fmt.Sprint(err))
			is.True(t, !errors.Is(err, core.ErrTxLeaseLost), fmt.Sprint(err))
			_, _, ok = next()
			is.True(t, !ok)

			err = tx.Rollback(t.Context())
			is.Error(t, core.ErrStopped, err)
			is.True(t, !errors.Is(err, core.ErrTxLeaseLost), fmt.Sprint(err))
			is.Error(t, core.ErrStopped, rtx.Close(t.Context()))
			is.NotError(t, b.Close(t.Context()))
			is.NotError(t, a.Close(t.Context()))
			is.NotError(t, vfs.Close())
		})
	})

	t.Run("should keep an open write transaction when the lease only runs out by the clocks, and commit it after the renewal", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			s := newScriptStore(w.client())
			start := time.Now()
			a := w.openOn(t, "a", s, core.Options{})
			is.NotError(t, a.Wait(t.Context()))
			write(t, a, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), tableOf("t1", 1, "k")))
			})
			tx, err := a.Begin(t.Context())
			is.NotError(t, err)
			is.NotError(t, tx.Upsert(t.Context(), "t1", row(1)))

			// The store hears nothing of the instance for 45 seconds, and no other instance takes the
			// lease, which lasts 30 seconds.
			s.on("swap", "", drop, -1)
			s.on("get", "", drop, -1)
			time.Sleep(time.Until(start.Add(35 * time.Second)))
			is.True(t, !serves(t, a))
			err = tx.Serving(t.Context())
			is.Error(t, core.ErrNoLease, err)
			is.True(t, strings.Contains(fmt.Sprint(err), "lease_expired"), fmt.Sprint(err))
			// The calls that change the transaction leave the judgment to the manifest swap of the
			// commit, so they still work.
			is.NotError(t, tx.Upsert(t.Context(), "t1", row(2)))
			time.Sleep(time.Until(start.Add(45 * time.Second)))
			is.True(t, tx.Lost() == nil, "the transaction was ended")

			// The store comes back, and the instance renews the lease without the writer lock.
			s.clear()
			waitServes(t, a)
			is.True(t, tx.Lost() == nil, "the transaction was ended")
			is.NotError(t, tx.Serving(t.Context()))
			is.NotError(t, tx.Upsert(t.Context(), "t1", row(3)))
			is.NotError(t, tx.Commit(t.Context()))

			is.Equal(t, "t1(k*0): 1 | 2 | 3", read(t, a))
			commits := w.commits(t)
			is.Equal(t, 2, len(commits))
			is.Equal(t, "upsert t1 [0] 1, upsert t1 [0] 2, upsert t1 [0] 3", strings.Join(commits[1], ", "))
		})
	})

	// Found by the review of 2026-12-25: an instance that lost its lease while a call of a write
	// transaction returned never served again. Only the planted bug has a place at which the call can
	// stand still as the lease goes, so it alone shows the fault, and the other subtest is its control.
	for _, planted := range []bool{false, true} {
		name := "should serve again after it lost the lease with a write transaction open whose call has returned, as the control of the planted bug"
		if planted {
			name = "should never serve again after a call that returns as the lease goes, under the planted bug"
		}
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, w *world) {
				var o core.Options
				if planted {
					o.Plant("leaveInTwoLooks")
				}
				h := &leaveHost{Host: w.host, resume: make(chan struct{}), held: make(chan struct{})}
				s := newScriptStore(w.client())
				a := w.openWith(t, "a", h, s, o)
				is.NotError(t, a.Wait(t.Context()))
				tx, err := a.Begin(t.Context())
				is.NotError(t, err)
				left := make(chan error, 1)
				go func() {
					left <- tx.CreateTable(t.Context(), tableOf("t1", 1, "k"))
				}()
				if planted {
					<-h.held
				}
				synctest.Wait()

				s.on("swap", "", drop, -1)
				s.on("get", "", drop, -1)
				b := w.serve(t, "b", core.Options{})
				s.clear()
				time.Sleep(6 * time.Second)
				isLeaseEnded(t, tx.Lost())
				close(h.resume)
				is.NotError(t, <-left)
				is.NotError(t, tx.Rollback(t.Context()))
				is.NotError(t, b.Close(t.Context()))
				time.Sleep(time.Hour)
				is.Equal(t, !planted, serves(t, a))
			})
		})
	}

	t.Run("should keep the transaction open under the planted bug, so that the instance does not serve again", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			var options core.Options
			options.Plant("keepIdleTx")
			var tx *core.Tx
			a, b := idleWhileLost(t, w, options, func(a *core.DB) {
				var err error
				tx, err = a.Begin(t.Context())
				is.NotError(t, err)
			})
			is.NotError(t, b.Close(t.Context()))
			time.Sleep(time.Hour)
			is.True(t, !serves(t, a))
			is.NotError(t, tx.Rollback(t.Context()))
			waitServes(t, a)
		})
	})
}

func TestLease_duration(t *testing.T) {
	t.Run("should wait for a holder whose lease lasts longer than a duration can be added to", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			l := newHandLog(t, w)
			data, err := format.Manifest{Lease: &format.Lease{Holder: "another", Duration: 1<<63 - 1, Renewed: time.Now(), Salt: 1}}.Marshal()
			is.NotError(t, err)
			l.publishBytes(data)

			d := w.open(t, "a", core.Options{})
			time.Sleep(24 * time.Hour)
			is.True(t, !serves(t, d), "the instance took a lease that lasts for ever")
			is.Equal(t, "another", w.manifest(t).Lease.Holder)
		})
	})

	t.Run("should refuse a lease of more than a year", func(t *testing.T) {
		w := newWorld(t)
		_, err := core.Open(t.Context(), w.host, w.client(), filepath.Join(w.dir, "a.db"), "db", core.Options{Lease: 366 * 24 * time.Hour, RenewAfter: time.Hour})
		is.True(t, err != nil)
	})

	// The adversarial review of 2026-11-26 (docs/research/adversarial-core-2026-11-26.md) found that
	// a Watch longer than a holder's lease of centuries made the wait overflow, and the instance took
	// the lease at once. Open now refuses such a Watch, and the table of WatchWait below has the
	// overflow; the scenario with the longest Watch that Open takes passed before the fix too.
	t.Run("should refuse to watch the manifest less often than once a year", func(t *testing.T) {
		w := newWorld(t)
		_, err := core.Open(t.Context(), w.host, w.client(), filepath.Join(w.dir, "a.db"), "db", core.Options{Watch: 1<<63 - 1})
		is.True(t, err != nil)
	})

	t.Run("should not take at once the lease of a holder that renewed a moment ago and whose lease lasts for centuries", func(t *testing.T) {
		bubble(t, func(t *testing.T, w *world) {
			l := newHandLog(t, w)
			data, err := format.Manifest{Lease: &format.Lease{Holder: "another", Duration: 9_000_000_000_000_000_000, Renewed: time.Now(), Salt: 1}}.Marshal()
			is.NotError(t, err)
			l.publishBytes(data)

			d := w.open(t, "a", core.Options{Watch: 365 * 24 * time.Hour})
			time.Sleep(time.Minute)
			is.True(t, !serves(t, d), "the instance took a lease that lasts for centuries a minute after its renewal")
			is.Equal(t, "another", w.manifest(t).Lease.Holder)
		})
	})

	t.Run("should compute the wait for any duration of the holder's lease and any watch without an overflow", func(t *testing.T) {
		const largest = time.Duration(1<<63 - 1)
		tests := []struct {
			name                     string
			duration, elapsed, watch time.Duration
			expected                 time.Duration
		}{
			{name: "the largest lease, watched for a minute, with the largest watch", duration: largest, elapsed: time.Minute, watch: largest, expected: largest},
			{name: "a lease of centuries, watched for a minute, with the largest watch", duration: 9_000_000_000_000_000_000, elapsed: time.Minute, watch: largest, expected: largest},
			{name: "a lease of centuries, watched for a minute, with a watch of a year", duration: 9_000_000_000_000_000_000, elapsed: time.Minute, watch: 365 * 24 * time.Hour, expected: 365 * 24 * time.Hour},
			{name: "the largest lease, watched for its whole length less a second", duration: largest, elapsed: largest - time.Second, watch: largest, expected: time.Second + largest/10},
			{name: "the largest lease, watched for its whole length", duration: largest, elapsed: largest, watch: 5 * time.Second, expected: 5 * time.Second},
			{name: "a lease of 30 seconds, watched for 20", duration: 30 * time.Second, elapsed: 20 * time.Second, watch: 5 * time.Second, expected: 5 * time.Second},
			{name: "a lease of 30 seconds, watched for 30", duration: 30 * time.Second, elapsed: 30 * time.Second, watch: 5 * time.Second, expected: 3 * time.Second},
			{name: "a lease of 30 seconds, watched for 33", duration: 30 * time.Second, elapsed: 33 * time.Second, watch: 5 * time.Second, expected: 0},
			{name: "a lease of 30 seconds, watched for the largest time", duration: 30 * time.Second, elapsed: largest, watch: 5 * time.Second, expected: 0},
			{name: "a lease of 30 seconds, by a monotonic clock that went back", duration: 30 * time.Second, elapsed: -largest, watch: 5 * time.Second, expected: 5 * time.Second},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				is.Equal(t, test.expected, core.WatchWait(test.duration, test.elapsed, test.watch))
			})
		}
	})
}
