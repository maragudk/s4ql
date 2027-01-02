package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store"
)

// snapshots is what an instance knows of the snapshots of its log and of the task that writes one. The
// mutex of the instance guards it.
type snapshots struct {
	// task writes a snapshot, and is the last one that did once running is false. At most one runs, and
	// cancel ends it, with the cause that [endCause] gives.
	task    host.Task
	running bool
	cancel  context.CancelCauseFunc
	// named is the snapshot that the manifest names, as far as the instance knows, or zero for none: that
	// of [DB.man], which the manifest lock guards.
	named format.Name
	// waiting is the snapshot that the next renewal of the lease names, or nil.
	waiting *waitingSnapshot
	// last is the snapshot whose head the instance has read, or that it has written.
	last lastSnapshot
	// weight is the [logWeight] of the log as the last commit that looked at it saw it, and notBefore the one at which the
	// next snapshot is tried, after one that failed. off is whether none is tried any more, because the store takes
	// less than a part.
	weight, notBefore int64
	off               bool
	// stored are the objects that the instance has stored for snapshots that no manifest names, since the last one
	// that it wrote, so that the next one does not send them again.
	stored map[format.Name]bool
	// reading is whether the task has its read transaction open, which keeps the write-ahead log of the cache from
	// starting again.
	reading bool
}

// ErrGivenUp is the error of a snapshot that the instance has given up, because it holds the write-ahead log of the
// cache back for too long, or because one of its objects cannot be stored. The next one is tried
// later, and sends only what is not stored yet.
var ErrGivenUp = errors.New("the snapshot is given up")

// errLogGrown is the cause with which [DB.boundSnapshot] ends the task that writes a snapshot.
var errLogGrown = fmt.Errorf("%w: the write-ahead log of the cache is over its limit, and larger than the database", ErrGivenUp)

// waitingSnapshot is a snapshot that is whole in the store, and base the one that the manifest named when
// it was begun.
type waitingSnapshot struct {
	name, base format.Name
}

// lastSnapshot is what a head says of the snapshot with its name: the commit that it is of, how many commit
// objects the log has up to that and their bytes, the bytes of its objects, and the names of its parts. The
// zero value is that of no snapshot. That of a snapshot whose head cannot be used has the name alone, so
// that the log is counted from its start and every part is sent.
type lastSnapshot struct {
	name, commit            format.Name
	commits, logBytes, size int64
	parts                   map[format.Name]bool
}

// lastSnapshotOf the head s with the given name, which [format.ReadSnapshot] or [format.WriteSnapshot] has checked.
func lastSnapshotOf(name format.Name, s *s4qlpb.Snapshot) lastSnapshot {
	h := s.GetHeader()
	last := lastSnapshot{name: name, commit: format.Name(h.GetCommit()), commits: int64(h.GetCommits()), logBytes: int64(h.GetLogBytes()), size: int64(proto.Size(s)), parts: map[format.Name]bool{}}
	for _, st := range s.GetTables() {
		for _, ref := range st.GetParts() {
			last.parts[format.Name(ref.GetName())] = true
			last.size += int64(ref.GetBytes())
		}
	}
	return last
}

// logWeight is the measure by which a snapshot is due: a mebibyte of log counts as one commit, and as
// 1 << 20 here.
func logWeight(commits, logBytes int64) int64 {
	return commits<<20 + logBytes
}

// snapshotDue reports whether a snapshot is due when the log has grown by the commits and the bytes since
// the last one, which has the size of size bytes, or 0 if there is none, and least is
// [Options.SnapshotCommits]: when the commits and the mebibytes together reach the larger of least and the
// mebibytes of the last snapshot.
func snapshotDue(least int, commits, logBytes, size int64) bool {
	return logWeight(commits, logBytes) >= max(leastWeight(least), size)
}

// leastWeight is the [logWeight] of least commits. A log never has as many as 1 << 40.
func leastWeight(least int) int64 {
	return min(int64(least), 1<<40) << 20
}

// considerSnapshot starts the task that writes a snapshot, if one is due or can be, by the commits that
// the cache counts. It is for the moments after a commit to the cache and when the instance starts to
// serve. It does nothing without [Options.SnapshotCommits], and requires the writer lock, and that the
// caller uses the write connection. It fails with the error of the stop if a failure of the cache stops the
// instance.
func (d *DB) considerSnapshot(ctx context.Context) error {
	least := d.options.SnapshotCommits
	if least <= 0 {
		return nil
	}
	commits, logBytes, err := d.w.logSize()
	if err != nil {
		_ = d.cacheError(ctx, "snapshot", err)
		return d.stoppedError()
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.snapshots
	s.weight = logWeight(commits, logBytes)
	if d.stopped != nil || !d.serving || s.running || s.off || s.weight < s.notBefore {
		return nil
	}
	// The head of a snapshot that the instance does not know yet says what the log has grown by since, and
	// is read by the task, once the whole log reaches the option.
	since := lastSnapshot{}
	if s.last.name == s.named {
		since = s.last
	}
	if !snapshotDue(least, commits-since.commits, logBytes-since.logBytes, since.size) {
		return nil
	}
	d.startSnapshotLocked(func(ctx context.Context) {
		_, _ = d.snapshot(ctx, &logSize{commits: commits, bytes: logBytes})
	})
	return nil
}

// boundSnapshot gives up the snapshot that the instance is writing, if its read transaction holds back the write-ahead
// log of the cache, and the log has more than [Options.snapshotLog] frames, and more than the database has pages.
// frames is how many it has now, whether or not they came while the snapshot was written: where a reader, or the
// snapshot before, has held the log back too, the limit is on all of it. Without a limit, a snapshot that takes long
// enough, such as over a slow link, would fill the disk, and a full disk stops the instance. An empty cache that loads a
// snapshot needs room for the database twice, so the writing of one asks for no more disk than that.
//
// It is for the moment after a transaction of the write connection has committed, and requires what [DB.checkpoint]
// does. The task ends soon after, and the next checkpoint then copies the whole log. It fails with the error of the
// stop if a failure of the cache stops the instance.
func (d *DB) boundSnapshot(ctx context.Context, frames int) error {
	d.mu.Lock()
	reading := d.snapshots.reading
	d.mu.Unlock()
	if !reading || frames <= d.options.snapshotLog || d.bugs.snapshotKept {
		// (With snapshotKept, the planted bug.)
		return nil
	}
	var pages int64
	err := d.w.query("pragma page_count", func(s *sqlite.Stmt) error {
		pages = s.ColumnInt64(0)
		return nil
	})
	var commits, logBytes int64
	if err == nil {
		commits, logBytes, err = d.w.logSize()
	}
	if err != nil {
		_ = d.cacheError(ctx, "snapshot", err)
		return d.stoppedError()
	}
	if int64(frames) <= pages {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := &d.snapshots; s.reading {
		// The task ends from here on, and the next snapshot counts from this commit.
		s.weight = logWeight(commits, logBytes)
		s.cancel(errLogGrown)
	}
	return nil
}

// logSize is what the cache counts at its position: the commit objects of the log, and their bytes.
type logSize struct {
	commits, bytes int64
}

// startSnapshotLocked runs f in the task that writes a snapshot. It requires mu, that no such task runs, and
// that the instance has not stopped. The task is started under mu, so that [DB.Close] always finds it.
func (d *DB) startSnapshotLocked(f func(ctx context.Context)) {
	ctx, cancel := context.WithCancelCause(d.background)
	s := &d.snapshots
	s.running, s.cancel = true, cancel
	s.task = d.host.Go(ctx, "snapshot of "+d.id, func(ctx context.Context) {
		defer func() {
			cancel(nil)
			d.mu.Lock()
			s.running, s.waiting = false, nil
			d.mu.Unlock()
		}()
		f(ctx)
	})
}

// Snapshot writes a snapshot of the state that the instance serves now, names it in the manifest, and
// returns its name and the commit that it is of. If the snapshot that the manifest names is of that commit
// already, it returns that one and writes nothing. It waits for a snapshot that the instance is writing. It
// fails with an error that wraps [ErrNoLease] on an instance that does not serve, or that loses the lease
// meanwhile, with [ErrSuperseded] if the manifest came to name another snapshot meanwhile, with one that
// wraps [ErrGivenUp] if the instance gives the snapshot up, with one that wraps [ErrInvalid] on a log without a
// commit, and with the error of the wait if ctx is done first, which ends the snapshot.
func (d *DB) Snapshot(ctx context.Context) (name, commit format.Name, _ error) {
	for {
		d.mu.Lock()
		if err := d.servingLocked(); err != nil {
			d.mu.Unlock()
			return format.Name{}, format.Name{}, d.refused(ctx, "snapshot", err)
		}
		if running := d.snapshots.task; d.snapshots.running {
			d.mu.Unlock()
			if err := running.Wait(ctx); err != nil {
				return format.Name{}, format.Name{}, err
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return format.Name{}, format.Name{}, err
		}
		var last lastSnapshot
		var err error
		d.startSnapshotLocked(func(ctx context.Context) { last, err = d.snapshot(ctx, nil) })
		task, cancel := d.snapshots.task, d.snapshots.cancel
		d.mu.Unlock()
		if waitErr := task.Wait(ctx); waitErr != nil {
			// The task ends soon, and must not go on after this has returned.
			cancel(nil)
			_ = task.Wait(context.WithoutCancel(ctx))
			return format.Name{}, format.Name{}, waitErr
		}
		if err != nil {
			// A stop ends what the task does, whose error then says only that.
			if stopped := d.stoppedError(); stopped != nil {
				err = stopped
			}
			return format.Name{}, format.Name{}, err
		}
		return last.name, last.commit, nil
	}
}

// ErrSuperseded is the error of a snapshot that is whole and that the manifest will not name, because it
// names another one than when the snapshot began.
var ErrSuperseded = errors.New("the manifest names another snapshot meanwhile")

// snapshotWork is a snapshot that is being written, and what its event says of it.
type snapshotWork struct {
	d *DB
	// base is the snapshot that the manifest named at the start.
	base lastSnapshot
	// commit that the snapshot is of, and since how many commit objects the log has between that and base.
	commit format.Name
	since  int64
	// written is the snapshot once its head is stored, and tables and rows are what it holds.
	written      lastSnapshot
	tables, rows int
	// parts counts the parts that were made, reused those of them that were not sent, bytes the size of
	// every object, and uploaded the size of those that were sent, which sent names.
	parts, reused   int
	sent            map[format.Name]bool
	bytes, uploaded int64
	// attempts counts the requests to the store, where a renewal of the lease counts as one.
	attempts int
	// held is the last part, which the planted bug namedEarly keeps back.
	held *upload
}

// snapshot writes a snapshot of the state that the instance serves, names it in the manifest, and returns
// it. With size, which is what the log held when it was due, it writes one only if it is due by the head of the
// snapshot that the manifest names, which it reads if the instance does not know it. Without size it writes
// one unless the manifest names one of the same commit, which it then returns.
//
// It holds no lock but while it sends a renewal, so commits and renewals go on. Its read transaction is open
// until the last object is stored, and keeps the write-ahead log of the cache from starting again from its
// beginning for that long, which [DB.boundSnapshot] bounds. It fails with [ErrGivenUp] if that, or the store, ends it.
func (d *DB) snapshot(ctx context.Context, size *logSize) (lastSnapshot, error) {
	clock := d.stopwatch()
	ctx = clock.trace(ctx, spanSnapshot, true)
	w := &snapshotWork{d: d, sent: map[format.Name]bool{}}

	// The base is known before the read transaction starts, so the snapshot is never older than it: a
	// snapshot is of a commit that the instance that named it had in its cache.
	reader, r, outcome, err := w.begin(ctx, size)
	if reader == nil {
		level := slog.LevelDebug
		if err != nil {
			level = failedLevel(ctx, err)
			outcome = "failed"
			if errors.Is(err, ErrNoLease) {
				outcome, level = "lease_lost", slog.LevelInfo
			}
		}
		clock.endSpan(level, err, slog.String(attrOutcome, outcome), slog.Int(attrAttempts, w.attempts))
		return w.base, err
	}

	_ = clock.phase(attrDurationUpload)
	err = w.write(ctx, r)
	d.mu.Lock()
	d.snapshots.reading = false
	d.mu.Unlock()
	if closeErr := reader.Close(ctx); err == nil {
		err = closeErr
	}
	phases := []slog.Attr{clock.phase(attrDurationUpload)}
	if err == nil {
		err = w.publish(ctx, w.written.name)
		phases = append(phases, clock.phase(attrDurationSwap))
	}
	if cause := context.Cause(ctx); errors.Is(err, context.Canceled) && errors.Is(cause, ErrGivenUp) {
		err = cause
	}
	w.finish(ctx, &clock, size, phases, err)
	return w.written, err
}

// begin finds out what the manifest names and starts the read transaction whose state is written, on a
// reader that the caller closes. The reader is nil if nothing is written, for the error, or for the
// outcome: "not_due", or "unchanged" if there is a snapshot of the commit already.
func (w *snapshotWork) begin(ctx context.Context, size *logSize) (_ *Reader, _ *ReadTx, outcome string, err error) {
	d := w.d
	d.mu.Lock()
	err = d.usableLocked()
	named, last := d.snapshots.named, d.snapshots.last
	d.mu.Unlock()
	if err != nil {
		return nil, nil, "", err
	}
	if last.name != named {
		if last, err = w.readHead(ctx, named); err != nil {
			return nil, nil, "", err
		}
		d.mu.Lock()
		d.snapshots.last = last
		d.mu.Unlock()
	}
	w.base = last
	if size != nil && !snapshotDue(d.options.SnapshotCommits, size.commits-last.commits, size.bytes-last.logBytes, last.size) {
		return nil, nil, "not_due", nil
	}

	reader, err := d.Reader(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	r, err := reader.Read(ctx)
	switch {
	case err != nil:
	case r.position == format.EmptyLog:
		err = invalidf("a snapshot of a log without a commit")
	case r.position == last.commit:
		outcome = "unchanged"
	default:
		w.commit = r.position
		d.mu.Lock()
		d.snapshots.reading = true
		d.mu.Unlock()
		return reader, r, "", nil
	}
	return nil, nil, outcome, errors.Join(err, reader.Close(ctx))
}

// readHead of the snapshot with the given name, as [DB.fetchObject] fetches it. A head that cannot be used gives its
// name alone.
func (w *snapshotWork) readHead(ctx context.Context, name format.Name) (last lastSnapshot, err error) {
	err = w.d.fetchObject(ctx, name, &w.attempts, func(body io.Reader) error {
		s, err := format.ReadSnapshot(body, name)
		if err == nil {
			last = lastSnapshotOf(name, s)
		}
		return err
	})
	if unusable(err) {
		return lastSnapshot{name: name}, nil
	}
	return last, err
}

// write the snapshot of the state that r sees: every part that the base does not have, and then the head.
// It ends when the instance has lost the lease at the start of an upload, and with [ErrGivenUp] when 40 requests in a row for one object have
// failed. The pauses between them add up to 36.5 seconds, in which an instance that reaches nothing of the store loses
// a lease of the default duration first. So the limit is for a store that takes everything but the object.
func (w *snapshotWork) write(ctx context.Context, r *ReadTx) error {
	d := w.d
	failures := 40
	if d.bugs.snapshotKept {
		// The planted bug.
		failures = 0
	}
	name, s, err := r.writeSnapshot(ctx, d.options.snapshotPart, func(name format.Name, size int64, body io.ReadSeeker) error {
		return w.put(ctx, upload{
			kind: "object of a snapshot", key: d.snapshotKey(name), name: name,
			size: size, content: body, allowed: d.stillHolds, failures: failures,
		})
	})
	if errors.Is(err, errUploadFailed) {
		err = fmt.Errorf("%w: %w", ErrGivenUp, err)
	}
	if s != nil {
		w.tables, w.since = len(s.GetTables()), int64(s.GetHeader().GetCommits())-w.base.commits
		for _, st := range s.GetTables() {
			w.rows += int(st.GetRows())
			w.parts += len(st.GetParts())
			for _, ref := range st.GetParts() {
				if !w.sent[format.Name(ref.GetName())] {
					w.reused++
				}
			}
		}
	}
	if err != nil {
		return err
	}
	w.written = lastSnapshotOf(name, s)
	return nil
}

// put the object in the store, unless it is a part of the base, or the instance has stored it already.
func (w *snapshotWork) put(ctx context.Context, u upload) error {
	d := w.d
	w.bytes += u.size
	d.mu.Lock()
	stored := d.snapshots.stored[u.name]
	d.mu.Unlock()
	if stored || w.base.parts[u.name] {
		return nil
	}
	w.sent[u.name] = true
	if d.bugs.namedEarly {
		return w.putNamedEarly(ctx, u)
	}
	if err := d.upload(ctx, u, &w.attempts); err != nil {
		return err
	}
	w.uploaded += u.size
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.snapshots.stored == nil {
		d.snapshots.stored = map[format.Name]bool{}
	}
	d.snapshots.stored[u.name] = true
	return nil
}

// publish the snapshot with the given name, whose every object is stored: have the manifest name it, with a
// renewal of the lease that is sent at once. A commit never names one, so nothing waits for a snapshot.
//
// The next renewal that is made while the snapshot waits names it, whoever sends that: this, or the lease
// task. An earlier renewal whose outcome is unknown is sent again first, as it is. So this sends a renewal,
// looks at what the manifest then names, and goes on until it is the snapshot. Two things end that, both
// looked at under the manifest lock: the instance has lost the lease meanwhile, also if it has it again, or
// the manifest names another snapshot than the base. That one is of another holder and newer, or of an earlier
// call here whose renewal had no answer and is found only now, and the next snapshot that is due replaces it.
func (w *snapshotWork) publish(ctx context.Context, name format.Name) error {
	d := w.d
	wait := retrySoon
	for first := true; ; first = false {
		pause, err := w.renew(ctx, name, first)
		if err != nil || pause == 0 {
			return err
		}
		if pause == backOff {
			pause = wait
			wait = min(2*wait, max(retryAfter, d.options.Watch))
		}
		if err := d.host.Sleep(ctx, pause); err != nil {
			return err
		}
	}
}

// renew the lease with a manifest that names the snapshot, and return how long to wait before the next
// try, or 0 once the manifest names it.
func (w *snapshotWork) renew(ctx context.Context, name format.Name, first bool) (time.Duration, error) {
	d := w.d
	held := locks{d: d}
	defer held.release(ctx)
	if err := held.acquireManifest(ctx); err != nil {
		return 0, err
	}
	d.mu.Lock()
	if first && d.holder {
		d.snapshots.waiting = &waitingSnapshot{name: name, base: w.base.name}
	}
	d.mu.Unlock()
	for {
		d.mu.Lock()
		stopped, serving, named, waits := d.stopped, d.serving, d.snapshots.named, d.snapshots.waiting != nil
		d.mu.Unlock()
		switch {
		case named == name:
			return 0, nil
		case stopped != nil:
			// The release of the lease at a stop leaves serving as it was, so this comes before it is asked.
			return 0, stopped
		case !waits:
			return 0, errLeaseLost
		case named != w.base.name && !d.bugs.namedOverOther:
			// (With namedOverOther, the planted bug.)
			return 0, ErrSuperseded
		case !serving:
			// The lease task finds out first whether a commit is in the log, and its renewal names the
			// snapshot too.
			return backOff, nil
		}
		w.attempts++
		if pause := d.renewLocked(ctx, nil); pause != 0 {
			return pause, nil
		}
	}
}

// finish the snapshot with its event, and remember what the next one needs to know.
func (w *snapshotWork) finish(ctx context.Context, clock *stopwatch, size *logSize, phases []slog.Attr, err error) {
	d := w.d
	outcome, reason, level := "written", "", slog.LevelDebug
	d.mu.Lock()
	switch {
	case err == nil:
		d.snapshots.last, d.snapshots.stored = w.written, nil
	case errors.Is(err, ErrSuperseded):
		outcome, level = "superseded", slog.LevelInfo
	case errors.Is(err, ErrNoLease):
		outcome, level = "lease_lost", slog.LevelInfo
	case cutOff(ctx, err):
		// The close is no failure of the snapshot.
		outcome, level = "failed", slog.LevelInfo
	default:
		outcome, level = "failed", slog.LevelWarn
		switch {
		case errors.Is(err, errLogGrown):
			outcome, reason = "given_up", "log_grown"
		case errors.Is(err, ErrGivenUp):
			outcome, reason = "given_up", "upload_failed"
		}
		// The same objects can fail again at the next commit, and every try reads the cache from its start. The
		// write-ahead log starts again in the meantime.
		if size != nil {
			d.snapshots.notBefore = d.snapshots.weight + leastWeight(d.options.SnapshotCommits)/10
		}
		// Every part has the size of this one, so the next snapshot fails as this one did.
		d.snapshots.off = d.snapshots.off || errors.Is(err, store.ErrTooLarge)
	}
	d.mu.Unlock()

	if !clock.wanted(ctx, level) {
		clock.endSpan(level, err)
		return
	}
	attrs := []slog.Attr{slog.String(attrOutcome, outcome), slog.String(attrCommit, w.commit.String())}
	if reason != "" {
		attrs = append(attrs, slog.String(attrReason, reason))
	}
	if w.written.name != (format.Name{}) {
		attrs = append(attrs, slog.String(attrSnapshotName, w.written.name.String()))
	}
	if w.base.name != (format.Name{}) {
		attrs = append(attrs, slog.String(attrSnapshotPrevious, w.base.name.String()))
	}
	attrs = append(attrs, slog.Int64(attrSnapshotCommits, w.since), slog.Int(attrSnapshotTables, w.tables), slog.Int(attrSnapshotRows, w.rows),
		slog.Int(attrSnapshotParts, w.parts), slog.Int(attrSnapshotReused, w.reused), slog.Int64(attrSnapshotBytes, w.bytes),
		slog.Int64(attrSnapshotUploaded, w.uploaded), slog.Int(attrAttempts, w.attempts))
	attrs = append(attrs, phases...)
	d.finish(ctx, clock, level, eventSnapshot, err, append(attrs, clock.total(), errAttr(err))...)
}

// snapshotKey is the [SnapshotKey] of the instance.
func (d *DB) snapshotKey(name format.Name) string {
	return SnapshotKey(d.prefix, name)
}

// logSize that the cache counts at its position.
func (c *conn) logSize() (commits, bytes int64, err error) {
	err = c.query("select commits, log_bytes from main.s4ql_cache", func(s *sqlite.Stmt) error {
		commits, bytes = s.ColumnInt64(0), s.ColumnInt64(1)
		return nil
	})
	return commits, bytes, err
}
