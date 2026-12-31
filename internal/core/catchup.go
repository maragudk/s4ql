package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/store"
)

// catchUp the cache with the log: apply the commit objects between the position that the cache
// records and the head of the manifest, oldest first, each in one transaction of the cache. An empty cache
// starts from the snapshot that the manifest names, if it names one, and gets the commit objects after that
// alone: see [snapshotStart]. The log takes the place of a snapshot that cannot be used, from its first commit
// object on. It finds the commit objects by walking the log back from the head, because a commit object names only the one
// before it. The walk keeps what it downloads in a [walkSpool], from which the commit objects are
// applied, so that each is downloaded once; one that does not fit is downloaded again. It renews the
// lease on the way whenever a renewal is due, also during a download, as [DB.keepRenewing] says. It
// requires the writer lock and the manifest lock, and that the instance holds the lease. After each
// commit object, and after the load of a snapshot, the writer checkpoints the cache when the write-ahead log
// has grown large enough, as after a commit.
//
// It stops the instance for what can never be right by trying again: a cache whose position is not
// in the log, with [ErrCacheNotInLog], once another read of the manifest has shown that the log still
// ends where the walk began; a commit object that needs a newer version of s4ql, is
// malformed, or whose bytes do not match its name after a second download, with the error of the
// reader; a commit object that is not in the store or does not fit the cache, with [ErrLogBroken]; a log that
// does not hold the commit of the snapshot that the same manifest names, with [ErrLogBroken] too, because
// commits may then be missing from the log;
// and a failure of the cache or of the file of the spool, with [ErrLocal], but for a full disk, on
// which the spool holds nothing. It never skips a commit object and never rebuilds the cache. A
// download that fails for another reason, such as one of the store, is tried again where it failed,
// so that a long log is caught up also when not every download of it succeeds in a row. It fails
// only when the instance stops, loses the lease, or ctx is done, or with an error
// that wraps [errCacheMoved] when another instance on the same cache commits to it meanwhile, such
// as a holder that lost its lease while it committed a transaction whose manifest swap was applied:
// the next catch-up, which can start soon, starts from the position that the cache then records,
// and trusts it as it trusts any position it starts from, only if the walk from the head finds it.
//
// When it has caught up, it records the position for [Reader.Read] with [DB.caughtUp].
func (d *DB) catchUp(ctx context.Context) (err error) {
	clock := d.stopwatch()
	from, err := d.w.position()
	if err != nil {
		return d.cacheError(ctx, "catch up", err)
	}
	head, named := d.man.Head, d.man.Snapshot
	if from == head {
		d.caughtUp(from)
		return nil
	}
	ctx = clock.trace(ctx, spanCatchUp, false)

	// damaged counts the commit objects whose bytes in the spool did not match their name.
	var applied, downloads, damaged int
	var bytes int64
	// walk is how long the walk took, and load how long the snapshot, once they are over.
	var walk, load slog.Attr
	// start is the snapshot that the cache starts from, or nil.
	var start *snapshotStart
	spool := d.newWalkSpool()
	defer func() {
		if !d.bugs.spoolLeaked || err == nil {
			spool.close()
		}
		outcome, level := "caught_up", slog.LevelInfo
		if err != nil {
			outcome, level = "failed", slog.LevelWarn
			if errors.Is(d.stoppedError(), ErrClosed) || errors.Is(err, errCacheMoved) {
				// A close ended it, or another instance on the same cache committed to it, which is
				// no failure.
				level = slog.LevelInfo
			}
		}
		attrs := append([]slog.Attr{slog.String(attrOutcome, outcome), slog.String(attrCatchUpFrom, from.String()),
			slog.String(attrCatchUpTo, head.String()), slog.Int(attrCatchUpCommits, applied), slog.Int(attrCatchUpDownloads, downloads),
			slog.Int64(attrCatchUpSpooled, spool.most), slog.Int(attrCatchUpDamaged, damaged), slog.Bool(attrCatchUpDiskFull, spool.full), slog.Int64(attrBytes, bytes)}, start.attrs()...)
		d.finish(ctx, &clock, level, eventCatchUp, err, append(attrs, load, walk, clock.total(), errAttr(err))...)
	}()
	fetch := func(name format.Name, use func(body io.Reader) error) error {
		return d.fetchAgain(ctx, name, &downloads, use)
	}

	// From here until the end of the catch-up, the renewals have what the manifest lock guards.
	endRenewals := d.keepRenewing(ctx)
	defer endRenewals()

	// Each commit object is read to its end here, so that its parent is known to be what its
	// writer wrote. The whole chain from the head to the position of the cache is known before the
	// first commit object is applied: one that has the position as its parent can also be left over
	// from a commit that failed, and a cache that applied it would be outside the log.
	missing, stale := d.keptWalk(from)
	// walkBack appends the commit objects from name back to the one after until, newest first. The log must hold
	// until.
	walkBack := func(name, until format.Name) error {
		for name != until {
			if name == format.EmptyLog && until != from {
				return d.stop(ctx, fmt.Errorf("%w: the manifest names the snapshot %v of the commit %v, and its log that ends at %v does not hold that commit", ErrLogBroken, named, until, head))
			}
			if name == format.EmptyLog {
				// The head can be an old one: where no renewal got an answer for a while, another instance
				// can have taken the lease and committed to the log, and to this cache if both share it.
				endRenewals()
				if err := d.stillHolds(); err != nil {
					return err
				}
				if !d.bugs.staleHead {
					switch o, _, _, err := d.observe(ctx); o {
					case observedNothing:
						return err
					case observedLost:
						return errLeaseLost
					}
				}
				return d.stop(ctx, fmt.Errorf("%w: the cache is at %v, and the log that ends at %v does not hold it", ErrCacheNotInLog, from, head))
			}
			if err := d.stillHolds(); err != nil {
				return err
			}
			var parent format.Name
			var w walked
			if err := fetch(name, func(body io.Reader) error {
				var err error
				w, err = spool.hold(name, body, func(body io.Reader) error {
					var err error
					parent, err = parentOf(name, body, d.bugs.walkUnchecked)
					return err
				})
				return err
			}); errors.Is(err, format.ErrNameMismatch) && d.bugs.skipUnreadable {
				// Under the planted bug, a commit object is skipped only when it is applied.
				continue
			} else if err != nil {
				return err
			}
			missing = append(missing, w)
			name = parent
		}
		return nil
	}
	until := from
	if from == format.EmptyLog && named != (format.Name{}) && !stale {
		start = &snapshotStart{d: d, name: named}
		ok, err := start.fetchHead(ctx)
		load = clock.phase(attrDurationSnapshot)
		if err != nil {
			return err
		}
		if ok && !d.bugs.loadThenAll {
			// (With loadThenAll, the planted bug.)
			until = start.last.commit
		}
	}
	if !stale {
		err := walkBack(head, until)
		walk = clock.phase(attrDurationWalk)
		if err != nil {
			return err
		}
	}
	if start != nil && start.unusable == "" {
		ok, err := start.load(ctx)
		load = added(load, clock.phase(attrDurationSnapshot))
		if err != nil {
			return err
		}
		if ok {
			if err := d.checkpoint(ctx); err != nil {
				return err
			}
		} else if !d.bugs.fallbackFromCommit {
			// (With fallbackFromCommit, the planted bug.)
			err := walkBack(until, from)
			walk = added(walk, clock.phase(attrDurationWalk))
			if err != nil {
				return err
			}
		}
	}
	d.keepWalk(missing, stale)

	var wrapRollback func(rollback func() error)
	if wrap := d.options.hooks.replayRollback; wrap != nil {
		wrapRollback = func(rollback func() error) { (*wrap)(ctx, d, rollback) }
	}
	// The walk hands replay each commit object after the one before it, the first after from or after the
	// commit of the loaded snapshot, so an error of replay that wraps errCacheMoved means that another
	// instance has committed to the cache since its position was read.
	// A renewal can run between two changes of a commit object.
	tick := func() error {
		d.host.Yield(ctx, "core: a replay between two changes")
		return d.stillHolds()
	}
	for i := len(missing) - 1; i >= 0; i-- {
		name := missing[i].name
		apply := func(body io.Reader, bugs bugs) error {
			done, err := replay(d.w, name, body, tick, bugs, wrapRollback)
			bytes += done.bytes
			return err
		}
		done, err := d.applyWalked(ctx, spool, missing[i], &damaged, func(body io.Reader) error { return apply(body, d.bugs.trustingSpool()) })
		if !done {
			err = fetch(name, func(body io.Reader) error { return apply(body, d.bugs) })
		}
		if d.bugs.skipUnreadable && errors.Is(err, format.ErrNameMismatch) {
			// The planted bug: the commit object counts as applied.
			err = d.w.setPosition(name, 0)
		}
		if err != nil {
			return err
		}
		applied++
		if err := d.checkpoint(ctx); err != nil {
			return err
		}
	}
	// The last renewal can have lost the lease after the last look at it.
	endRenewals()
	if err := d.stillHolds(); err != nil && !d.bugs.lostWhileCaughtUp {
		// (With lostWhileCaughtUp, the planted bug.)
		return err
	}
	d.caughtUp(head)
	return nil
}

// keepRenewing renews the lease in a task of its own whenever a renewal is due, until the returned
// function is called, the instance loses the lease, or ctx is done. So the lease is kept however long
// the caller waits for the store or for the cache in between. The returned function returns once the
// task has ended, after the answer to a renewal that is on its way, and does nothing when it is called
// again.
//
// It requires the manifest lock, and that the instance holds the lease. The task has the fields that the
// lock guards until the returned function has returned: the caller reads and changes none of them
// meanwhile, and looks with [DB.stillHolds] whether the instance still holds the lease.
func (d *DB) keepRenewing(ctx context.Context) (end func()) {
	if d.bugs.walkWithoutRenewal {
		// The planted bug.
		return func() {}
	}
	var mu sync.Mutex
	var ended bool
	var endSleep context.CancelFunc
	task := d.host.Go(ctx, "renewals during a catch-up of "+d.id, func(ctx context.Context) {
		// Only the sleep ends when the caller ends the task, so that no renewal is cut off and left with an
		// unknown outcome.
		sctx, cancel := context.WithCancel(ctx)
		defer cancel()
		mu.Lock()
		endSleep = cancel
		if ended {
			cancel()
		}
		mu.Unlock()
		var wait time.Duration
		for d.stillHolds() == nil {
			if d.host.Sleep(sctx, max(wait, d.renewalDue()-d.host.Monotonic())) != nil {
				return
			}
			if wait = d.renewLocked(ctx, nil); wait == backOff {
				wait = retryAfter
			}
		}
	})
	return func() {
		mu.Lock()
		ended = true
		if endSleep != nil {
			endSleep()
		}
		mu.Unlock()
		// The task ends soon when ctx is done, and the caller must not go on before it has.
		_ = task.Wait(context.WithoutCancel(ctx))
	}
}

// applyWalked applies the commit object w from the spool through apply, and reports whether that
// settles it, applied or with an error that no other try can cure. If it does not, nothing of the
// commit object is applied, and its bytes have to be downloaded: the spool does not hold them; the
// disk gave back others than were written, which damaged counts; or the cache failed in a way that
// another try can cure.
func (d *DB) applyWalked(ctx context.Context, spool *walkSpool, w walked, damaged *int, apply func(body io.Reader) error) (bool, error) {
	if err := d.stillHolds(); err != nil {
		return true, err
	}
	body, ok, err := spool.read(w)
	if ok {
		err = apply(body)
	}
	switch {
	case !ok && err == nil && d.bugs.spoolSkipped:
		// The planted bug.
		return true, d.w.setPosition(w.name, 0)
	case !ok && err == nil:
		return false, nil
	case errors.Is(err, format.ErrNameMismatch):
		*damaged++
		return false, nil
	case d.bugs.spoolFailureHidden && isWalkSpoolError(err):
		// The planted bug.
		return false, nil
	}
	err = d.fetchError(ctx, err)
	return settled(err), err
}

// parentOf the commit object with the given name, read from body to its end, so that the bytes
// are known to match the name, unless unchecked, a planted bug, is set.
func parentOf(name format.Name, body io.Reader, unchecked bool) (format.Name, error) {
	r := format.NewCommitReader(body, name)
	header, err := r.Header()
	if err != nil {
		return format.Name{}, err
	}
	if unchecked {
		// The planted bug.
		for err == nil {
			_, _, err = r.Next()
		}
		if !errors.Is(err, io.EOF) && !errors.Is(err, format.ErrNameMismatch) {
			return format.Name{}, err
		}
		return format.NameFromBytes(header.GetParent())
	}
	for {
		if _, _, err := r.Next(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return format.Name{}, err
		}
	}
	return format.NameFromBytes(header.GetParent())
}

// fetchAgain fetches the commit object with the given name as [DB.fetch] does, and again for as
// long as it fails for a reason that another try can cure, with a longer wait after each failure,
// while the instance holds the lease. An error that wraps [errCacheMoved] it returns at once, since
// another try would apply the commit object to a cache that is elsewhere. It counts the downloads in
// downloads. It requires the manifest lock.
func (d *DB) fetchAgain(ctx context.Context, name format.Name, downloads *int, use func(body io.Reader) error) error {
	return d.again(ctx, func() error { return d.fetch(ctx, name, downloads, use) }, func(err error) bool {
		return errors.Is(err, format.ErrNameMismatch) && d.bugs.skipUnreadable
	})
}

// again runs try, and again with a longer wait after each failure, while the instance holds the lease. It returns
// nil once try succeeds, and an error that no other try can cure, as [settled] or final reports it.
func (d *DB) again(ctx context.Context, try func() error, final func(err error) bool) error {
	wait := retrySoon
	for {
		err := try()
		if settled(err) || final(err) {
			return err
		}
		if sleepErr := d.host.Sleep(ctx, wait); sleepErr != nil {
			return after(sleepErr, err)
		}
		wait = min(2*wait, max(retryAfter, d.options.Watch))
		if err := d.stillHolds(); err != nil {
			return err
		}
	}
}

// settled reports whether err, of a try to walk over a commit object or to apply it, is one that no
// other try can cure, or nil.
func settled(err error) bool {
	return err == nil || errors.Is(err, ErrStopped) || errors.Is(err, ErrNoLease) || errors.Is(err, errCacheMoved)
}

// fetch the commit object with the given name from the store and hand its content to use, as
// [DB.download] does. Its error is that of [DB.fetchError].
func (d *DB) fetch(ctx context.Context, name format.Name, downloads *int, use func(body io.Reader) error) error {
	return d.fetchError(ctx, d.download(ctx, name, downloads, use))
}

// fetchError stops the instance for a commit object that can never be read, by [unreadable], for a
// failure of the cache, and for one of the [walkSpool]. It passes on any other error.
func (d *DB) fetchError(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, format.ErrNameMismatch) && d.bugs.skipUnreadable:
		return err
	case unreadable(err):
		return d.stop(ctx, err)
	case isWalkSpoolError(err):
		return d.spoolError(ctx, err)
	}
	return d.cacheError(ctx, "catch up", err)
}

// unreadable reports whether err says that a commit object can never be read, or never be applied:
// it needs a newer version of s4ql, it is malformed, its bytes do not match its name, the store
// does not have it, or it does not fit the cache.
func unreadable(err error) bool {
	return errors.Is(err, format.ErrNameMismatch) || errors.Is(err, format.ErrNewerVersion) || errors.Is(err, format.ErrMalformed) || errors.Is(err, ErrLogBroken)
}

// download the commit object with the given name from the store and hand its content to use. If
// use reports that the bytes do not match the name, it downloads the commit object once more,
// because the bytes may have been damaged on their way. A commit object that the store does not
// have is an error that wraps [ErrLogBroken].
func (d *DB) download(ctx context.Context, name format.Name, downloads *int, use func(body io.Reader) error) error {
	*downloads++
	err := d.fetchOnce(ctx, d.commitKey(name), use)
	if errors.Is(err, format.ErrNameMismatch) && !d.bugs.skipUnreadable {
		*downloads++
		err = d.fetchOnce(ctx, d.commitKey(name), use)
	}
	if errors.Is(err, store.ErrNotFound) {
		return brokenf("the commit object %v is not in the store", name)
	}
	return err
}

// fetchOnce downloads the object at the key, a commit object or one of a snapshot, and hands its content to use. The store has
// [Options.ObjectTimeout] to answer, and as long again for each part of the content. How long use takes
// has no limit but that of ctx: a commit object that takes long to apply would otherwise be downloaded
// and applied from its start again, for ever.
func (d *DB) fetchOnce(ctx context.Context, key string, use func(body io.Reader) error) error {
	rctx, timer, cancel := d.host.WithIdleTimeout(ctx, d.options.ObjectTimeout)
	defer cancel()
	body, _, err := d.store.Get(rctx, key)
	if err != nil {
		return err
	}
	timer.Stop()
	err = use(&timedReader{r: body, timer: timer})
	_ = body.Close()
	return err
}

// timedReader reads from r with the timer running during each read, and stopped between them.
type timedReader struct {
	r     io.Reader
	timer host.Timer
}

func (t *timedReader) Read(p []byte) (int, error) {
	t.timer.Start()
	defer t.timer.Stop()
	return t.r.Read(p)
}
