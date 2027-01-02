package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/store"
)

// watch is the version of the manifest that an instance without the lease waits on, and the
// reading of its monotonic clock after the read that first returned that version. When the
// manifest has stood still at that version for the duration of the holder's lease and the margin,
// the instance takes the lease with a swap from that version.
type watch struct {
	version store.Version
	since   time.Duration
}

// flight is a swap of the manifest that the instance sent as the holder of the lease, from the
// version that it knows.
type flight struct {
	// man is the manifest that the swap writes, and data its bytes.
	man  format.Manifest
	data []byte
	sum  store.Checksum
	// sent is when the swap was first sent. The lease that it gives counts from then: not from a
	// later attempt of the same swap, because the first one may be the one that the store applies,
	// and not from the answer.
	sent sentAt
	// commit is the name of the commit object that the swap makes the head of the log, if it is the
	// swap of a commit, and not a renewal.
	commit   format.Name
	isCommit bool
	// attempts counts how often the swap was sent.
	attempts int
	// unknown is whether an attempt of the swap ended without an answer.
	unknown bool
}

// newFlight is a swap that this instance sends as the holder: the manifest as it knows it, with a
// new lease entry, and with the commit object commit as the new head if isCommit. A renewal also names the
// snapshot that waits for one, if there is one and the manifest still names the snapshot that it was begun
// from, so that an older one never replaces a newer one. Every write of
// a lease entry carries a new salt, so that it changes the bytes of the manifest, and with them its
// version: an instance that watches then sees that the holder is alive, and no version of a
// manifest with a lease entry ever comes back, so a swap that is sent from one can be applied only
// while the manifest still has it. It requires the manifest lock.
func (d *DB) newFlight(commit format.Name, isCommit bool) (*flight, error) {
	sent := d.now()
	lease := format.Lease{}
	if d.man.Lease != nil {
		// The fields of the lease that this version does not know stay, while the same holder renews.
		lease = *d.man.Lease
	}
	salt := d.host.Uint64()
	if d.bugs.keepSalt && !isCommit && d.man.Lease != nil {
		// The planted bug.
		salt = d.man.Lease.Salt
	}
	lease.Holder, lease.Duration, lease.Renewed, lease.Salt = d.id, d.options.Lease, sent.wall, salt

	next := d.man
	next.Lease = &lease
	if isCommit {
		next.Head = commit
	} else {
		d.mu.Lock()
		if w := d.snapshots.waiting; w != nil && (next.Snapshot == w.base || d.bugs.namedOverOther) {
			// (With namedOverOther, the planted bug.)
			next.Snapshot = w.name
		}
		d.mu.Unlock()
	}
	data, err := next.Marshal()
	if err != nil {
		return nil, err
	}
	return &flight{man: next, data: data, sum: sha256.Sum256(data), sent: sent, commit: commit, isCommit: isCommit}, nil
}

// sendResult of one attempt of a swap.
type sendResult int

const (
	// sendApplied: the store applied the swap, and the instance has adopted its manifest.
	sendApplied sendResult = iota
	// sendRefused: the store did not apply this attempt, and never will.
	sendRefused
	// sendUnknown: the attempt ended without an answer. The store may have applied it, may not have,
	// and may still apply it.
	sendUnknown
)

// refusal reports whether err is one of the errors of the store that mean that a write of the
// manifest was not applied.
//
// It leaves out [store.ErrTooLarge], which means that too, so that a write of the manifest that the
// store refuses as too large is taken as of unknown outcome, as any other error is. A manifest is a
// few hundred bytes, so only a store that is set up wrong refuses one. Taking a write that was not
// applied as of unknown outcome is never wrong, only slower: the instance asks again, and stops
// serving when its lease runs out by its clocks.
func refusal(err error) bool {
	return errors.Is(err, store.ErrChanged) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrExists) || errors.Is(err, store.ErrChecksum)
}

// send one attempt of the swap f, from the version that the instance knows. It requires the
// manifest lock. The locks outside are nil, except under the planted bug renewOutsideLock, which
// gives the manifest lock back around the swap.
func (d *DB) send(ctx context.Context, f *flight, outside *locks) (sendResult, error) {
	f.attempts++
	from := d.version
	if outside != nil {
		// The planted bug: the swap is sent without the lock, from the version that was read under
		// it.
		outside.releaseManifest(ctx)
	}
	rctx, cancel := d.host.WithTimeout(ctx, d.options.StoreTimeout)
	version, err := d.store.Swap(rctx, d.manifestKey, from, bytes.NewReader(f.data), &f.sum)
	if d.bugs.staleSwap && f.isCommit && errors.Is(err, store.ErrChanged) {
		// The planted bug.
		if _, newest, found, _ := d.fetchManifest(rctx); found {
			version, err = d.store.Swap(rctx, d.manifestKey, newest, bytes.NewReader(f.data), &f.sum)
		}
	}
	cancel()
	if outside != nil {
		if lockErr := outside.acquireManifest(ctx); lockErr != nil {
			return sendUnknown, lockErr
		}
	}
	switch {
	case err == nil:
		d.adopt(f, version)
		return sendApplied, nil
	case refusal(err):
		return sendRefused, err
	}
	f.unknown = true
	for _, other := range d.flights {
		if other == f {
			return sendUnknown, err
		}
	}
	d.flights = append(d.flights, f)
	return sendUnknown, err
}

// adopt the manifest of the swap f, which the store is known to have applied, with the version
// that it has there. Every other swap in flight was sent from the version that f replaced, so none
// of them can be applied any more. It requires the manifest lock.
func (d *DB) adopt(f *flight, version store.Version) {
	d.man, d.version, d.flights, d.unsure = f.man, version, nil, false
	sent := f.sent
	if d.bugs.leaseFromAnswer {
		// The planted bug.
		sent = d.now()
	}
	d.mu.Lock()
	expired := d.holder && d.serving && d.refusalLocked() != ""
	d.holder, d.sent, d.expired = true, sent, ""
	d.snapshots.named = f.man.Snapshot
	if expired && d.refusalLocked() == "" {
		// The lease had run out by a clock, and is valid again.
		d.wakeLocked()
	}
	d.mu.Unlock()
}

// readManifest of the database and its version, or found false if there is none. It stops the
// instance for a manifest that it cannot read: one that needs a newer version of s4ql, or one that
// is malformed.
func (d *DB) readManifest(ctx context.Context) (m format.Manifest, version store.Version, found bool, err error) {
	m, version, found, err = d.fetchManifest(ctx)
	if manifestUnreadable(err) {
		err = d.stop(ctx, err)
	}
	return m, version, found, err
}

// manifestUnreadable reports whether err says that this version can never read the manifest.
func manifestUnreadable(err error) bool {
	return errors.Is(err, format.ErrNewerVersion) || errors.Is(err, format.ErrMalformed)
}

// fetchManifest of the database and its version, or found false if there is none. Its error wraps
// [format.ErrNewerVersion] or [format.ErrMalformed] for a manifest that this version cannot read,
// and is the error of the store otherwise.
func (d *DB) fetchManifest(ctx context.Context) (m format.Manifest, version store.Version, found bool, err error) {
	rctx, cancel := d.host.WithTimeout(ctx, d.options.StoreTimeout)
	defer cancel()
	body, version, err := d.store.Get(rctx, d.manifestKey)
	if errors.Is(err, store.ErrNotFound) {
		return format.Manifest{}, "", false, nil
	}
	if err != nil {
		return format.Manifest{}, "", false, err
	}
	// A manifest is a few hundred bytes, so one of more than a mebibyte is none.
	data, err := io.ReadAll(io.LimitReader(body, 1<<20+1))
	_ = body.Close()
	if err != nil {
		return format.Manifest{}, "", false, err
	}
	if len(data) > 1<<20 {
		return format.Manifest{}, "", false, fmt.Errorf("manifest: %w: it is larger than a mebibyte", format.ErrMalformed)
	}
	if m, err = format.ParseManifest(data); err != nil {
		return format.Manifest{}, "", false, fmt.Errorf("manifest: %w", err)
	}
	return m, version, true, nil
}

// observed is what a read of the manifest tells a holder with swaps in flight, or one whose swap
// was refused.
type observed int

const (
	// observedNothing: the read failed.
	observedNothing observed = iota
	// observedUnchanged: the manifest has the version that the instance knows. No swap in flight has
	// been applied, and each still can be. A read alone never rules that out, because a request can
	// arrive after the read.
	observedUnchanged
	// observedLanded: the manifest is the one of a swap in flight, which the instance has adopted.
	observedLanded
	// observedLost: the manifest is another, so another instance has taken the lease, or the
	// manifest is gone. The instance no longer holds the lease, and no swap in flight can be applied
	// any more, though one may have been applied before the lease was taken.
	observedLost
)

// observe the manifest. It requires the manifest lock, and that the instance holds the lease as
// far as it knows. Its error is why the manifest was not read.
func (d *DB) observe(ctx context.Context) (observed, *flight, format.Manifest, error) {
	m, version, found, err := d.readManifest(ctx)
	if err != nil {
		return observedNothing, nil, m, err
	}
	if found && version == d.version {
		return observedUnchanged, nil, m, nil
	}
	if found && m.Lease != nil && m.Lease.Holder == d.id {
		for _, f := range d.flights {
			if f.man.Lease.Salt == m.Lease.Salt && f.man.Head == m.Head {
				d.adopt(f, version)
				return observedLanded, f, m, nil
			}
		}
	}
	d.lose(ctx, m)
	return observedLost, nil, m, nil
}

// lose the lease: m is the manifest that shows that another instance has it. It requires the
// manifest lock. The loss has no span of its own: its transition and the holder go on the span of
// ctx.
func (d *DB) lose(ctx context.Context, m format.Manifest) {
	d.version, d.flights = "", nil
	d.mu.Lock()
	d.holder, d.serving, d.snapshots.waiting = false, false, nil
	d.wakeLocked()
	d.mu.Unlock()

	holder := ""
	if m.Lease != nil {
		holder = m.Lease.Holder
	}
	d.event(ctx, slog.LevelInfo, eventLease, slog.String(attrTransition, "lost"), slog.String(attrOutcome, "lost"), slog.String(attrLeaseHolder, holder))
	d.spanFacts(ctx, attribute.String(attrTransition, "lost"), attribute.String(attrLeaseHolder, holder))
}

// leaseLoop is the lease task of the instance. Until the instance stops, it takes the lease
// when the instance does not hold it, catches the cache up and settles the swaps whose outcome is
// unknown when the instance holds the lease and does not serve, and renews the lease while the
// instance serves. When the instance has stopped, it tries once to release the lease, unless
// [DB.Close] has begun, which releases it itself.
func (d *DB) leaseLoop(ctx context.Context) {
	ctx, cancelTask := context.WithCancelCause(ctx)
	defer cancelTask(nil)
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	d.mu.Lock()
	d.cancelWork, d.cancelTask = cancel, cancelTask
	if d.stopped != nil {
		cancel(endCause(d.stopped))
	}
	if d.closing {
		cancelTask(endCause(ErrClosed))
	}
	d.mu.Unlock()

	// failures counts the tries in a row that ended without an answer from the store.
	var failures int
	for {
		d.mu.Lock()
		stopped, holder, serving, changes := d.stopped != nil, d.holder, d.serving, d.changes
		d.mu.Unlock()
		if stopped {
			break
		}

		var wait time.Duration
		switch {
		case !holder:
			wait = d.acquire(work)
		case !serving:
			wait = d.resume(work)
		default:
			wait = d.renew(work)
		}
		if wait == backOff {
			// The store is asked again after a second, then after two, and so on, up to the time
			// between two looks of an instance that watches the lease.
			wait = min(retryAfter<<min(failures, 10), max(retryAfter, d.options.Watch))
			failures++
		} else {
			failures = 0
		}
		if wait > 0 {
			_ = d.pause(work, wait, changes)
		}
	}

	if d.bugs.noReleaseAfterStop {
		// The planted bug.
		return
	}
	d.releaseOnce(ctx)
}

// acquire the lease, catch up the cache, and serve, or return how long to wait before the next
// try.
//
// If the manifest has no lease entry, or names this instance, it takes the lease at once.
// Otherwise it takes the lease only when it has watched the manifest stand still for the duration
// of the holder's lease and the margin, by its own monotonic clock, and then with a swap from the
// version that it watched. If that swap is applied, nothing replaced that version, so the holder
// sent its last write before this instance first read it, and the holder's own time for reads ran
// out before the wait ended. No clock of one machine is compared with a clock of another.
func (d *DB) acquire(ctx context.Context) time.Duration {
	held := locks{d: d}
	defer held.release(ctx)
	d.endForLease(ctx)
	if held.acquireWriter(ctx) != nil || held.acquireManifest(ctx) != nil {
		return 0
	}
	if d.stoppedError() != nil || d.use(d.w) != nil {
		return 0
	}
	defer d.unuse(d.w)

	// The read of the manifest is a watch, a unit of its own. The take that may follow is another,
	// whose event counts its time from before the read, so its span starts as of the same moment.
	clock := d.stopwatch()
	watching := clock
	wctx := watching.trace(ctx, spanWatch, true)
	m, version, found, err := d.readManifest(wctx)
	if err != nil {
		watching.endSpan(failedLevel(wctx, err), err, slog.String(attrOutcome, "failed"))
		return backOff
	}
	previous := ""
	if found && m.Lease != nil && m.Lease.Holder != d.id {
		previous = m.Lease.Holder
		if d.bugs.takeoverAfterRelease {
			// The planted bug.
			watching.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "waiting"), slog.String(attrLeaseHolder, previous))
			return d.options.Watch
		}
		// The wait counts from after the read, because the read shows the manifest as it was at
		// some moment before its answer came.
		now := d.host.Monotonic()
		switch {
		case version == d.watch.version:
		case d.bugs.lateVersion && d.watch.version != "":
			// The planted bug.
			d.watch.version = version
		default:
			d.watch = watch{version: version, since: now}
		}
		duration := m.Lease.Duration
		if d.bugs.ownDuration {
			// The planted bug.
			duration = d.options.Lease
		}
		if wait := watchWait(duration, now-d.watch.since, d.options.Watch); wait > 0 {
			watching.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "waiting"), slog.String(attrLeaseHolder, previous))
			return wait
		}
	}
	watching.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "taking"), slog.String(attrLeaseHolder, previous))
	sctx := clock.trace(ctx, spanLease, true)

	// Every attempt to take the lease draws a new salt, so that no two takes carry the same bytes.
	// A request that is stuck in the network can be applied late only if the version that it is
	// from comes back, and a version comes back only if the same bytes are written again. The only
	// manifest that is written again with the same bytes is the one without a lease entry, whenever
	// the head is the same, and the only swaps sent from it are takes. So a take that arrives late
	// can install a lease and nothing else: the manifest then names a holder that does not know it,
	// and the next instance waits for that lease to time out. Every other swap is sent from a version
	// that a holder wrote, which holds a salt, and never comes back.
	next := m
	sent := d.now()
	next.Lease = &format.Lease{Holder: d.id, Duration: d.options.Lease, Renewed: sent.wall, Salt: d.host.Uint64()}
	if d.bugs.resendTake {
		// The planted bug: a take that got no answer is sent again with its bytes, as a client sends
		// a request again, while the manifest has the version that it was sent from.
		if d.lastTake != nil && d.lastTakeFrom == version {
			next, sent = d.lastTake.man, d.lastTake.sent
		}
		d.lastTake, d.lastTakeFrom = &flight{man: next, sent: sent}, version
	}
	data, err := next.Marshal()
	if err != nil {
		d.finish(sctx, &clock, slog.LevelWarn, eventLease, err, slog.String(attrTransition, "taken"), slog.String(attrOutcome, "failed"), errAttr(err))
		return backOff
	}
	sum := sha256.Sum256(data)
	rctx, cancel := d.host.WithTimeout(sctx, d.options.StoreTimeout)
	var taken store.Version
	if found {
		taken, err = d.store.Swap(rctx, d.manifestKey, version, bytes.NewReader(data), &sum)
	} else {
		// The first instance of a new database creates the manifest, with an empty log.
		taken, err = d.store.Create(rctx, d.manifestKey, bytes.NewReader(data), &sum)
	}
	cancel()
	if d.bugs.resendTake && (err == nil || refusal(err)) {
		// The planted bug sends only a take that got no answer again.
		d.lastTake = nil
	}
	switch {
	case err == nil:
	case refusal(err):
		// The manifest changed, so its holder is alive, or another instance was faster: read it
		// again, and wait again from the new version.
		clock.endSpan(slog.LevelDebug, nil, slog.String(attrTransition, "taken"), slog.String(attrOutcome, "refused"),
			slog.String(attrLeasePrevious, previous))
		return retrySoon
	default:
		// If the request is applied after all, the manifest names this instance, and the next try
		// takes the lease at once.
		d.unsure = true
		clock.endSpan(failedLevel(sctx, err), err, slog.String(attrTransition, "taken"), slog.String(attrOutcome, "unknown"),
			slog.String(attrLeasePrevious, previous))
		return backOff
	}

	d.adopt(&flight{man: next, sent: sent}, taken)
	d.watch = watch{}
	d.finish(sctx, &clock, slog.LevelInfo, eventLease, nil, slog.String(attrTransition, "taken"), slog.String(attrOutcome, "taken"),
		slog.String(attrLeaseHolder, d.id), slog.String(attrLeasePrevious, previous), slog.Duration(attrLeaseDuration, d.options.Lease),
		slog.String(attrCommit, next.Head.String()), clock.total())
	// What follows the take is in traces of its own.
	return d.resumeLocked(ctx)
}

// watchWait is how long an instance that has watched the manifest stand still for elapsed waits
// before it reads the manifest again, which is at most interval, or zero once it has watched for the
// duration of the holder's lease and the margin, and may take the lease.
//
// The duration is what the manifest says, so it can be any positive duration up to the largest,
// and the wait is computed without a sum or a difference that can leave the range of a duration:
// the time left of the lease is compared with the interval before the margin is added to it. An elapsed time below
// zero, of a monotonic clock that went back, counts as none.
func watchWait(duration, elapsed, interval time.Duration) time.Duration {
	m := margin(duration)
	// Neither difference leaves the range: duration is above zero and elapsed is not below it, and
	// the margin is at most a tenth of the largest duration, or two seconds.
	left := duration - max(elapsed, 0)
	if left >= interval-m {
		return interval
	}
	// left is below interval - m here, so the sum is below interval.
	return max(left+m, 0)
}

// endForLease ends the write transaction that is open, unless it is committing or rolling back,
// so that the lease task can take the writer lock, which the transaction holds until its end, to take
// the lease and to catch up. It is for an instance that does not serve because it has lost its lease
// or does not know whether a commit of it is in the log, which is when the lease task needs that
// lock. Such a transaction can never commit: its commit is refused while the instance does not hold
// the lease or does not serve, and the instance does not get either back while the transaction holds
// the lock. A transaction that is committing goes on, and its manifest swap decides.
//
// The end rolls back the transaction of the cache and gives back the writer lock, and every later
// call of the transaction fails with an error that wraps [ErrTxLeaseLost], except [Tx.Rollback],
// which returns nil, until the instance stops, whose error they give from then on. Nothing of the
// transaction is in the log.
//
// A call of the transaction that runs at that moment is not cut: it runs to its end, and the end of
// the transaction comes when the last call that runs leaves the connection ([Tx.leave]), so no two
// goroutines use the connection at once. A call that starts after that moment fails, and a scan
// fails at its next row, so that rows of a scan that the caller reads slowly do not hold the lock for
// long. Rows of a scan that the caller does not read at all hold it until the caller reads the next
// row or stops the scan: the scan holds a statement of SQLite on the connection, which cannot be
// ended from another goroutine. The lease task then waits for the writer lock meanwhile, as it waits
// for a transaction that commits.
//
// A transaction that begins after this has looked is refused, because [DB.Begin] checks under mu
// that the instance serves when it records its transaction, and the instance does not serve when
// the lease task calls this.
func (d *DB) endForLease(ctx context.Context) {
	d.mu.Lock()
	tx := d.writing
	if tx == nil || tx.ending || tx.lease != nil || d.stopped != nil || d.bugs.keepIdleTx {
		// (With keepIdleTx, the planted bug.)
		d.mu.Unlock()
		return
	}
	reason := d.refusalLocked()
	tx.lease = &leaseEnd{err: fmt.Errorf("%w: %v", ErrTxLeaseLost, reason), reason: reason, at: d.host.Monotonic()}
	idle := tx.c.users == 0
	if idle {
		// The lease task uses the connection for the roll back.
		tx.lease.done = true
		tx.c.users++
	} else {
		tx.lease.waited = true
	}
	d.mu.Unlock()
	if idle {
		tx.endForLease(ctx)
	}
}

// resume is what an instance does that holds the lease and does not serve: see
// [DB.resumeLocked]. It returns how long to wait before the next try.
func (d *DB) resume(ctx context.Context) time.Duration {
	held := locks{d: d}
	defer held.release(ctx)
	d.endForLease(ctx)
	if held.acquireWriter(ctx) != nil || held.acquireManifest(ctx) != nil {
		return 0
	}
	d.mu.Lock()
	ok := d.stopped == nil && d.holder && !d.serving
	d.mu.Unlock()
	if !ok || d.use(d.w) != nil {
		return 0
	}
	defer d.unuse(d.w)
	return d.resumeLocked(ctx)
}

// resumeLocked settles the swaps whose outcome is unknown, catches the cache up with the log,
// and then serves. It returns how long to wait before the next try, if it did not get that far. It
// requires the writer lock and the manifest lock, and that the instance holds the lease.
//
// A commit whose outcome is unknown is settled without pushing it: the instance reads the
// manifest. If the manifest is the one of the commit, the commit is in the log, and catching up
// applies it to the cache. If the manifest is unchanged, the instance renews the lease without the
// commit. When that renewal is applied, the manifest has a new version, the request of the commit
// is refused whenever it arrives, and the transaction is not committed. If another instance has
// taken the lease, this one takes it again in time, and catching up then applies whatever the log
// holds.
func (d *DB) resumeLocked(ctx context.Context) time.Duration {
	if len(d.flights) > 0 {
		settled := d.settling()
		clock := d.stopwatch()
		sctx := clock.trace(ctx, spanSettle, true)
		o, landed, _, err := d.observe(sctx)
		switch o {
		case observedNothing:
			clock.endSpan(failedLevel(sctx, err), err, slog.String(attrOutcome, "failed"))
			return backOff
		case observedLost:
			d.settledEvent(sctx, settled, nil, true)
			clock.endSpan(slog.LevelInfo, nil, slog.String(attrOutcome, "lost"))
			return 0
		case observedLanded:
			d.settledEvent(sctx, settled, landed, false)
			clock.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "landed"))
		case observedUnchanged:
			if d.bugs.settleByRead {
				// The planted bug.
				d.flights = nil
				clock.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "unchanged"))
				break
			}
			// The renewal that rules out the swaps in flight is a child of the settling.
			wait := d.renewLocked(sctx, nil)
			clock.endSpan(slog.LevelDebug, nil, slog.String(attrOutcome, "unchanged"))
			if len(d.flights) > 0 || !d.holds() {
				if wait == 0 {
					wait = retrySoon
				}
				return wait
			}
		}
	}
	if d.renewalDue() <= d.host.Monotonic() {
		d.renewLocked(ctx, nil)
	}
	if d.stillHolds() != nil {
		return retrySoon
	}
	if err := d.catchUp(ctx); errors.Is(err, errCacheMoved) {
		// The store answered every request, and the cache is where another instance committed it.
		return retrySoon
	} else if err != nil {
		return backOff
	}

	// This is read before the instance serves, so that a cache that fails here stops an instance that has not said
	// that it serves. The stop then ends the task.
	size, err := d.countLog(ctx)
	if err != nil {
		return 0
	}
	d.mu.Lock()
	if d.stopped == nil {
		d.serving, d.unresolved = true, false
		d.wakeLocked()
	}
	d.mu.Unlock()
	d.considerSnapshot(size)
	return 0
}

// holds reports whether the instance holds the lease, as far as it knows.
func (d *DB) holds() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.holder
}

// settling describes the swaps in flight for the event that says how they were settled. It
// requires the manifest lock.
type settling struct {
	kind     string
	commit   format.Name
	attempts int
	since    time.Duration
}

func (d *DB) settling() settling {
	s := settling{kind: "renewal", since: d.host.Monotonic()}
	for _, f := range d.flights {
		s.attempts += f.attempts
		s.since = min(s.since, f.sent.monotonic)
		if f.isCommit {
			s.kind, s.commit = "commit", f.commit
		}
	}
	return s
}

// settledEvent logs how the swaps that s describes were settled: by the swap landed, which is
// known to have been applied, or by the loss of the lease.
func (d *DB) settledEvent(ctx context.Context, s settling, landed *flight, lost bool) {
	outcome := "renewed"
	switch {
	case lost:
		outcome = "lease_lost"
	case s.kind == "commit" && landed.isCommit:
		outcome = "committed"
	case s.kind == "commit":
		// A renewal was applied, which rules the swap of the commit out.
		outcome = "not_committed"
	}
	took := d.host.Monotonic() - s.since
	attrs := []slog.Attr{
		slog.String(attrUnknownKind, s.kind), slog.String(attrOutcome, outcome), slog.Int(attrAttempts, s.attempts),
		slog.Duration(attrDurationTotal, took),
	}
	if s.kind == "commit" {
		attrs = append(attrs, slog.String(attrCommit, s.commit.String()))
	}
	d.event(ctx, slog.LevelWarn, eventUnknown, attrs...)
	if d.tracing {
		// The settling has no span of its own. Its facts go on the span of ctx, under keys of their
		// own where that span has the same.
		facts := []attribute.KeyValue{
			attribute.String(attrUnknownKind, s.kind), attribute.String(attrUnknownOutcome, outcome),
			attribute.Int(attrUnknownAttempts, s.attempts), attribute.Float64(attrUnknownDuration, milliseconds(took)),
		}
		if s.kind == "commit" {
			facts = append(facts, attribute.String(attrCommit, s.commit.String()))
		}
		d.spanFacts(ctx, facts...)
	}
}

// renewalDue is the reading of the monotonic clock at which the lease is renewed.
func (d *DB) renewalDue() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sent.monotonic + d.options.RenewAfter
}

// renew the lease if a renewal is due, and return how long to wait before the next look. It takes
// the manifest lock only, so it runs while a write transaction is open.
func (d *DB) renew(ctx context.Context) time.Duration {
	early := d.host.Buggify(ctx, "core: the lease is renewed early")
	d.mu.Lock()
	if d.expired != "" {
		// Nothing is served until a renewal, whatever the clocks say meanwhile.
		early = true
	}
	d.mu.Unlock()
	if wait := d.renewalDue() - d.host.Monotonic(); wait > 0 && !early {
		return wait
	}

	held := locks{d: d}
	defer held.release(ctx)
	if d.bugs.renewWaitsForWriter {
		// The planted bug.
		if held.acquireWriter(ctx) != nil {
			return 0
		}
	}
	if held.acquireManifest(ctx) != nil {
		return 0
	}
	d.mu.Lock()
	ok := d.stopped == nil && d.holder && d.serving
	d.mu.Unlock()
	if !ok {
		return 0
	}
	// A commit may have renewed the lease while this waited for the lock.
	if d.renewalDue() > d.host.Monotonic() && !early {
		return 0
	}

	if d.bugs.renewOutsideLock {
		// The planted bug.
		return d.renewLocked(ctx, &held)
	}
	return d.renewLocked(ctx, nil)
}

// stillHolds returns nil while the instance has not stopped and holds the lease, as far as it knows, for a
// holder that is busy with something long.
func (d *DB) stillHolds() error {
	if err := d.stoppedError(); err != nil {
		return err
	}
	if !d.holds() {
		return errLeaseLost
	}
	return nil
}

// renewLocked sends a renewal: a swap of the manifest for the same manifest with a new lease
// entry. If an earlier renewal had an outcome that is unknown, it sends that same swap again. It
// returns how long to wait before the next try, which is zero after a renewal that is known to
// have happened and after the loss of the lease. It requires the manifest lock, and passes the
// locks outside on to [DB.send].
//
// A renewal that ends without an answer leaves the lease as the last renewal that is known to
// have happened gave it, so reads go on for as long as the clocks say that it holds. After a
// refusal, the instance reads the manifest, because a refusal does not say whether an earlier
// attempt was applied, and the store may refuse a swap from the right version while another
// write to the manifest is on its way.
func (d *DB) renewLocked(ctx context.Context, outside *locks) time.Duration {
	clock := d.stopwatch()
	ctx = clock.trace(ctx, spanLease, false)
	var f *flight
	for _, other := range d.flights {
		if !other.isCommit {
			f = other
		}
	}
	settled := d.settling()
	pending := len(d.flights) > 0
	if f == nil {
		var err error
		if f, err = d.newFlight(format.Name{}, false); err != nil {
			d.finish(ctx, &clock, slog.LevelWarn, eventLease, err, slog.String(attrTransition, "renewed"), slog.String(attrOutcome, "failed"), errAttr(err))
			return backOff
		}
	}

	result, err := d.send(ctx, f, outside)
	settled.attempts++
	outcome := "renewed"
	wait := time.Duration(0)
	switch result {
	case sendApplied:
		if pending {
			d.settledEvent(ctx, settled, f, false)
		}
	case sendUnknown:
		outcome, wait = "unknown", backOff
	case sendRefused:
		o, landed, _, observeErr := d.observe(ctx)
		switch o {
		case observedNothing:
			outcome, wait, err = "unknown", backOff, observeErr
		case observedUnchanged:
			outcome, wait = "conflict", retrySoon
		case observedLanded:
			if pending {
				d.settledEvent(ctx, settled, landed, false)
			}
			err = nil
		case observedLost:
			if pending {
				d.settledEvent(ctx, settled, nil, true)
			}
			// The loss has its own event, whose facts are on the span.
			clock.endSpan(slog.LevelInfo, nil, slog.String(attrOutcome, "lost"))
			return 0
		}
	}
	level := failedLevel(ctx, err)
	if outcome == "renewed" {
		// A routine renewal is logged only when the level of debugging is on.
		err, level = nil, slog.LevelDebug
	}
	if !clock.wanted(ctx, level) {
		clock.endSpan(level, err)
		return wait
	}
	d.finish(ctx, &clock, level, eventLease, err, slog.String(attrTransition, "renewed"), slog.String(attrOutcome, outcome),
		slog.String(attrLeaseHolder, d.id), slog.Int(attrAttempts, f.attempts), clock.total(), errAttr(err))
	return wait
}

// releaseOnce tries once to release the lease, if the instance holds it or may hold it: it swaps the
// manifest for one without a lease entry. After a request with an unknown outcome, which can have made
// the manifest another than the one that the instance knows, it reads the manifest first. If the try
// fails, the lease times out, as after a crash.
func (d *DB) releaseOnce(ctx context.Context) {
	held := locks{d: d}
	defer held.release(ctx)
	if held.acquireManifest(ctx) != nil || (d.version == "" && (!d.unsure || d.bugs.releaseUnaware)) {
		// (With releaseUnaware, the planted bug.)
		return
	}
	clock := d.stopwatch()
	sctx := clock.trace(ctx, spanLease, true)
	var err error
	if (d.unsure || len(d.flights) > 0) && !d.bugs.releaseUnaware {
		var named bool
		if named, err = d.releaseRead(sctx); err == nil && !named {
			// Nothing to release, which has no event.
			clock.endSpan(slog.LevelInfo, nil, slog.String(attrTransition, "released"), slog.String(attrOutcome, "not_holder"), slog.Int(attrAttempts, 1))
			return
		}
	} else {
		err = d.releaseFrom(sctx, d.man, d.version)
	}
	outcome, level := "released", slog.LevelInfo
	if err != nil {
		// The manifest may have no lease entry all the same, and may still name this instance.
		// A close that cut the try off releases the lease itself.
		outcome, level, d.unsure = "failed", failedLevel(sctx, err), true
	}
	d.finish(sctx, &clock, level, eventLease, err, slog.String(attrTransition, "released"), slog.String(attrOutcome, outcome), slog.Int(attrAttempts, 1), clock.total(), errAttr(err))
}

// releaseFrom swaps the manifest m, which names this instance as the holder and has the given
// version, for the same manifest without a lease entry. It requires the manifest lock.
func (d *DB) releaseFrom(ctx context.Context, m format.Manifest, version store.Version) error {
	m.Lease = nil
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	rctx, cancel := d.host.WithTimeout(ctx, d.options.StoreTimeout)
	defer cancel()
	if _, err := d.store.Swap(rctx, d.manifestKey, version, bytes.NewReader(data), &sum); err != nil {
		return err
	}
	d.version, d.flights, d.unsure = "", nil, false
	d.mu.Lock()
	d.holder = false
	d.mu.Unlock()
	return nil
}

// releaseRead reads the manifest and releases the lease, as [DB.releaseFrom] does, if the manifest names
// this instance as the holder, which it reports. It requires the manifest lock.
func (d *DB) releaseRead(ctx context.Context) (named bool, err error) {
	m, version, found, err := d.fetchManifest(ctx)
	if err != nil {
		return false, err
	}
	if found && m.Lease != nil && m.Lease.Holder == d.id {
		return true, d.releaseFrom(ctx, m, version)
	}
	d.version, d.flights, d.unsure = "", nil, false
	d.mu.Lock()
	d.holder = false
	d.mu.Unlock()
	return false, nil
}

// release the lease when the instance is closed, until the manifest does not name this instance,
// ctx is done, or it has tried for as long as the lease lasts. Unlike [DB.releaseOnce], it reads
// the manifest first, so it also releases a lease that the instance holds without knowing it.
//
// Its span is a child of the span of ctx. It starts as of the start of the release, but only with
// the first request, or with the event of a release that failed before it sent one, so that a
// release that sends nothing and does not fail has none.
func (d *DB) release(ctx context.Context) (err error) {
	clock := d.stopwatch()
	sctx := ctx
	attempts := 0
	defer func() {
		if err != nil {
			sctx = clock.trace(sctx, spanLease, false)
			d.finish(sctx, &clock, slog.LevelWarn, eventLease, err, slog.String(attrTransition, "released"), slog.String(attrOutcome, "failed"),
				slog.Int(attrAttempts, attempts), clock.total(), errAttr(err))
		}
	}()
	held := locks{d: d}
	defer held.release(ctx)
	if err := held.acquireManifest(ctx); err != nil {
		return err
	}
	for d.version != "" || d.unsure {
		sctx = clock.trace(sctx, spanLease, false)
		attempts++
		named, err := d.releaseRead(sctx)
		if manifestUnreadable(err) {
			// The manifest cannot be read, so the lease cannot be released.
			return err
		}
		if err == nil && !named {
			// Nothing to release, which has no event.
			clock.endSpan(slog.LevelInfo, nil, slog.String(attrTransition, "released"), slog.String(attrOutcome, "not_holder"),
				slog.Int(attrAttempts, attempts))
			return nil
		}
		if err == nil {
			d.finish(sctx, &clock, slog.LevelInfo, eventLease, nil, slog.String(attrTransition, "released"), slog.String(attrOutcome, "released"), slog.Int(attrAttempts, attempts), clock.total())
			return nil
		}
		if d.host.Monotonic()-clock.start > d.options.Lease {
			return fmt.Errorf("gave up after %v attempts: %w", attempts, err)
		}
		if sleepErr := d.host.Sleep(sctx, retrySoon); sleepErr != nil {
			return after(sleepErr, err)
		}
	}
	return nil
}
