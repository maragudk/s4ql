package core

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// The events that an instance logs: one for each unit of work, when the unit ends, with everything
// that is known about it as flat attributes.
//
// The level says how much an operator needs the event, so that a healthy instance that commits
// and renews logs nothing at the default level, Info, after it has started:
//
//   - Debug: a commit that succeeded, also one of nothing; a renewal of the lease that succeeded;
//     a checkpoint of the cache that did not fail, also one that read transactions held back; a
//     snapshot that the manifest names; and a call that was refused for lack of a valid lease.
//   - Info: a change of state: the lease taken, lost, or released, a write transaction ended
//     because the lease was lost, a catch-up, a snapshot that the manifest does not name because
//     the lease was lost or the instance closed meanwhile, a renewal or a release of the lease whose request
//     the close of the instance cut off, and a close.
//   - Warn: a commit that failed or whose outcome is unknown, a commit whose cache then failed, a
//     swap of unknown outcome and how it was settled, any other renewal, take, or release of the lease
//     that failed, a catch-up that failed, the roll back in the cache of a write transaction
//     ended for the lease that failed, a checkpoint that failed, a snapshot that failed or that
//     the instance gave up, a snapshot from which an empty cache cannot start because it needs a newer
//     version of s4ql, and "busy" of the cache after the busy timeout.
//   - Error: a stop for good for any cause but a close, with the cause, and any other snapshot from which an
//     empty cache cannot start.
//
// An event of the call of a caller carries the caller's context. An event of the lease task
// carries the context that [Open] was given, without its cancellation and without its span, and an
// event of [DB.Close] the context of Close. An event of a unit of work that has a span carries the
// context with that span: see [spanCommit]. The event of a write transaction that the instance
// ended for its lease carries the context of the one that ended it: the lease task, or the call of
// the transaction that ran at that moment and ended it when it left.
const (
	// eventCommit is one call of [Tx.Commit].
	eventCommit = "commit"
	// eventLease is one change of the lease as the instance knows it: see [attrTransition].
	eventLease = "lease"
	// eventCatchUp is one run of applying the commit objects that the cache lacks.
	eventCatchUp = "catch_up"
	// eventRefusal is one read or write that was refused for lack of a valid lease.
	eventRefusal = "refusal"
	// eventUnknown is one swap of the manifest whose outcome was unknown, when it is known.
	eventUnknown = "unknown_outcome"
	// eventBusy is one "busy" of the cache after the busy timeout.
	eventBusy = "busy"
	// eventStop is the stop of the instance for good.
	eventStop = "stop"
	// eventTxEnded is the end of a write transaction that the instance ended because it lost its
	// lease, when the transaction is rolled back in the cache and the writer lock is free.
	eventTxEnded = "transaction_ended"
	// eventCheckpoint is one checkpoint of the cache that the writer ran after a commit to the cache,
	// also one of a catch-up.
	eventCheckpoint = "checkpoint"
	// eventSnapshot is one snapshot that the instance began to write: see [DB.snapshot].
	eventSnapshot = "snapshot"
	// eventSnapshotUnusable is one snapshot that the manifest names and from which an empty cache cannot
	// start, so that a catch-up applies the whole log: see [snapshotStart].
	eventSnapshotUnusable = "snapshot_unusable"
)

// The names of the attributes: lowercase, with dots for namespaces and underscores inside words,
// and one name for each concept in every event.
const (
	// attrPrefix is the key prefix of the database, and attrInstance the ID under which the instance
	// holds the lease. Every event has both.
	attrPrefix   = "db.prefix"
	attrInstance = "instance.id"

	// attrOutcome says how the unit of work ended, in a word.
	attrOutcome = "outcome"
	// attrError is the error of a unit of work that failed.
	attrError = "error"
	// attrOperation is what was being done: begin, read, commit, and so on.
	attrOperation = "operation"
	// attrReason is why a read or a write was refused, and why a snapshot cannot be used: "missing" or
	// "damaged" for an object that the store does not have or whose bytes are others, "broken" for one that
	// is malformed or does not fit the cache, and "newer_version". Of a snapshot that the instance has given up,
	// it is "log_grown" if it held the write-ahead log back for too long, and "upload_failed" if one of its objects
	// could not be stored.
	attrReason = "reason"
	// attrAttempts is the number of requests to the store that the unit of work sent.
	attrAttempts = "attempts"

	// attrTransition of the lease: taken, renewed, lost, or released.
	attrTransition = "lease.transition"
	// attrLeaseHolder is the holder that the manifest names, attrLeasePrevious the one that it named
	// before, and attrLeaseDuration how long the lease of this instance lasts.
	attrLeaseHolder   = "lease.holder"
	attrLeasePrevious = "lease.previous_holder"
	attrLeaseDuration = "lease.duration"

	// attrCommit is the name of a commit object, and attrParent the name of the one before it.
	attrCommit = "commit.name"
	attrParent = "commit.parent"
	// attrChanges is the number of tables and rows that changed, attrAnnotations the number of
	// annotations, and attrBytes the size of the commit object.
	attrChanges     = "commit.changes"
	attrAnnotations = "commit.annotations"
	attrBytes       = "commit.bytes"

	// attrCatchUpFrom and attrCatchUpTo are the positions of the cache before and after a catch-up,
	// and attrCatchUpCommits the number of commit objects that it applied. attrCatchUpDownloads is
	// the number of downloads of a commit object that it began, also those that failed, and
	// attrCatchUpSpooled the most bytes that its [walkSpool] held. There are as many downloads as commit
	// objects unless a download failed, the cache was busy, the log did not fit
	// [Options.CatchUpSpoolLimit], or one of these: attrCatchUpDamaged is the number of commit objects
	// that the disk gave back with other bytes than were written, and attrCatchUpDiskFull whether the
	// disk was full for the spool, which then holds nothing.
	attrCatchUpFrom      = "catch_up.from"
	attrCatchUpTo        = "catch_up.to"
	attrCatchUpCommits   = "catch_up.commits"
	attrCatchUpDownloads = "catch_up.downloads"
	attrCatchUpSpooled   = "catch_up.spooled_bytes"
	attrCatchUpDamaged   = "catch_up.damaged"
	attrCatchUpDiskFull  = "catch_up.disk_full"
	// attrCatchUpSource is what the catch-up started from: "log", or "snapshot" for an empty cache whose
	// manifest names a snapshot, unless that cannot be used. A catch-up that failed may not have loaded it.
	// The event then has the attributes of a snapshot below: attrSnapshotName, also of one that cannot be used,
	// and for one that was loaded attrSnapshotRows, attrSnapshotParts, and attrSnapshotBytes.
	// attrSnapshotDownloads is the number of downloads of its objects that began, also those that failed.
	// attrSnapshotUnusable is the [attrReason] for which it cannot be used, and attrSnapshotObject the object of
	// the snapshot, its head or a part, that says so.
	attrCatchUpSource     = "catch_up.source"
	attrSnapshotDownloads = "snapshot.downloads"
	attrSnapshotUnusable  = "snapshot.unusable"
	attrSnapshotObject    = "snapshot.object"

	// attrUnknownKind is what the swap with the unknown outcome was for: commit or renewal.
	attrUnknownKind = "unknown.kind"
	// attrUnknownOutcome, attrUnknownAttempts, and attrUnknownDuration are the outcome, the attempts,
	// and the duration of an event unknown_outcome on the span of the unit that settled it, whose own
	// keys for them have the values of that unit.
	attrUnknownOutcome  = "unknown.outcome"
	attrUnknownAttempts = "unknown.attempts"
	attrUnknownDuration = "unknown.duration_ms"

	// attrCheckpointLog is the number of frames in the write-ahead log after a checkpoint, and
	// attrCheckpointMoved the number of them that the checkpoint copied into the file of the cache.
	attrCheckpointLog   = "checkpoint.log_frames"
	attrCheckpointMoved = "checkpoint.frames_moved"

	// attrSnapshotName is the name of the head of a snapshot, which is absent until the head is stored, and
	// attrSnapshotPrevious that of the snapshot that the manifest named before, if it named one.
	// attrSnapshotCommits is the number of commit objects between the two, or from the start of the log.
	// attrSnapshotTables, attrSnapshotRows, and attrSnapshotParts are what it holds, attrSnapshotReused the
	// number of its parts that the snapshot before it has too, or that the instance stored for one that it did not
	// finish, attrSnapshotBytes the size of all of its objects, and attrSnapshotUploaded that of those that were sent.
	attrSnapshotName     = "snapshot.name"
	attrSnapshotPrevious = "snapshot.previous"
	attrSnapshotCommits  = "snapshot.commits_since"
	attrSnapshotTables   = "snapshot.tables"
	attrSnapshotRows     = "snapshot.rows"
	attrSnapshotParts    = "snapshot.parts"
	attrSnapshotReused   = "snapshot.parts_reused"
	attrSnapshotBytes    = "snapshot.bytes"
	attrSnapshotUploaded = "snapshot.uploaded_bytes"

	// attrTxWaited is whether the end of a write transaction for the lease waited for a call of the
	// transaction that ran.
	attrTxWaited = "transaction.waited_for_call"

	// The durations of the phases of a unit of work, on the monotonic clock of the host.
	attrDurationTotal    = "duration.total"
	attrDurationSpool    = "duration.spool"
	attrDurationUpload   = "duration.upload"
	attrDurationSwap     = "duration.swap"
	attrDurationCache    = "duration.cache"
	attrDurationWalk     = "duration.walk"
	attrDurationSnapshot = "duration.snapshot"
)

// event logs one unit of work, with the context of the call that did it.
func (d *DB) event(ctx context.Context, level slog.Level, name string, attrs ...slog.Attr) {
	d.log.LogAttrs(ctx, level, name, attrs...)
}

// enabled reports whether the logger takes events at the level, so that the attributes of an event
// that it would drop are not built.
func (d *DB) enabled(ctx context.Context, level slog.Level) bool {
	return d.log.Enabled(ctx, level)
}

// errAttr is the attribute for the error of a unit of work.
func errAttr(err error) slog.Attr {
	if err == nil {
		return slog.Attr{}
	}
	return slog.String(attrError, err.Error())
}

// stopwatch measures the phases of a unit of work on the monotonic clock of the host, and holds
// the span of the unit, if it has one.
type stopwatch struct {
	d     *DB
	start time.Duration
	lap   time.Duration
	// end is the reading of the monotonic clock at which the unit ended, if ended is true: the
	// end of the duration that [stopwatch.total] gave.
	end   time.Duration
	ended bool

	// wall is the wall clock of the host at the start, which is read only while the instance traces.
	// span is the span of the unit from [stopwatch.trace] on, until [stopwatch.endSpan], and name
	// its name. done is whether the span has ended, after which the stopwatch starts no other.
	wall time.Time
	span trace.Span
	name string
	done bool
}

func (d *DB) stopwatch() stopwatch {
	now := d.host.Monotonic()
	s := stopwatch{d: d, start: now, lap: now}
	if d.tracing {
		s.wall = d.host.Wall()
	}
	return s
}

// phase that ends now, as an attribute with the given name.
func (s *stopwatch) phase(name string) slog.Attr {
	now := s.d.host.Monotonic()
	a := slog.Duration(name, now-s.lap)
	s.lap = now
	return a
}

// added is the phase a with the time of the phase b, which is one of the same kind.
func added(a, b slog.Attr) slog.Attr {
	return slog.Duration(a.Key, a.Value.Duration()+b.Value.Duration())
}

// total time since the start, which is also the moment at which the span of the unit ends.
func (s *stopwatch) total() slog.Attr {
	s.end, s.ended = s.d.host.Monotonic(), true
	return slog.Duration(attrDurationTotal, s.end-s.start)
}

// The names of the spans of an instance, all of the kind internal.
//
// A unit of work whose event has a duration has a span: a commit, a change of the lease that sends
// a request (a take, a renewal, a release), a catch-up, a checkpoint, and a snapshot. Two units of the lease
// task that have no event have a span all the same, so that each request to the store that the
// lease task sends is in one: a watch of the manifest by an instance that does not hold the lease
// and does not take it, and a read of the manifest that settles the swaps whose outcome is unknown.
// The events without a duration have no span: a refusal, "busy", a stop, the end of a write
// transaction for the lease, the loss of the lease, a snapshot that cannot be used, and the
// settling of a swap whose outcome was unknown. The last three add their facts to the span of the unit that they happen in: see
// [DB.lose], [snapshotStart.usable], and [DB.settledEvent].
//
// A span starts with the stopwatch of its unit, ends at the moment that the duration of the event
// ends, by the clocks of the host, and is a child of the span of the context of the unit, such as
// the span of the context of [Tx.Commit]. The lease task runs on a context without a span, so that
// its units are never in the trace of the span of the context of [Open], and each unit at the top
// of one of its steps is the root of a trace of its own: a watch, a take, a renewal, the settling of
// swaps, a catch-up, and the release when the instance has stopped. So is a snapshot, which has a task of
// its own on such a context, with every request that it sends as a child, and the renewals that it sends as
// units of the lease inside it. A look at the head of the last snapshot after which none is written has a
// span too, and no event. A unit of the lease task inside
// another, such as a renewal or a checkpoint during a catch-up, is a child of it. A take counts its
// time from before the read of the manifest, as its event does, so its span starts as early as the
// span of that read's watch, and is not its child.
const (
	spanCommit     = "s4ql.commit"
	spanLease      = "s4ql.lease"
	spanCatchUp    = "s4ql.catch_up"
	spanCheckpoint = "s4ql.checkpoint"
	spanWatch      = "s4ql.watch"
	spanSettle     = "s4ql.settle"
	spanSnapshot   = "s4ql.snapshot"
)

// trace the unit of work with a span of the given name, from the start of the stopwatch on, and
// return ctx with the span. The span is a child of the span of ctx, or the root of a trace of its
// own with root. It returns ctx as it is if the instance does not trace, or if the span has
// started already, or ended.
func (s *stopwatch) trace(ctx context.Context, name string, root bool) context.Context {
	if !s.d.tracing || s.span != nil || s.done {
		return ctx
	}
	options := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithTimestamp(s.wall),
		trace.WithAttributes(attribute.String(attrPrefix, s.d.prefix), attribute.String(attrInstance, s.d.id)),
	}
	if root {
		options = append(options, trace.WithNewRoot())
	}
	ctx, s.span = s.d.options.Tracer.Start(ctx, name, options...)
	s.name = name
	return ctx
}

// recording reports whether the unit has a span that records.
func (s *stopwatch) recording() bool {
	return s.span != nil && s.span.IsRecording()
}

// wanted reports whether the attributes of the unit's event at the level are needed: by the logger
// or by the span.
func (s *stopwatch) wanted(ctx context.Context, level slog.Level) bool {
	return s.recording() || s.d.enabled(ctx, level)
}

// finish the unit of work: log its event with the context of its span, and end the span with the
// same attributes, at the moment that the duration of the event ends. A unit that did not build
// its attributes, because [stopwatch.wanted] said that nothing needs them, passes none, and its
// event is then not logged, also if the logger has come to take the level since.
func (d *DB) finish(ctx context.Context, s *stopwatch, level slog.Level, name string, err error, attrs ...slog.Attr) {
	if len(attrs) > 0 {
		d.event(ctx, level, name, attrs...)
	}
	s.endSpan(level, err, attrs...)
}

// failedLevel is the level at which a unit of a task of the instance with the context ctx, whose request
// failed with err, ends: Warn, for a failure, and Info if the close of the instance cut the request off,
// which is none.
func failedLevel(ctx context.Context, err error) slog.Level {
	if cutOff(ctx, err) {
		return slog.LevelInfo
	}
	return slog.LevelWarn
}

// endSpan ends the span of the unit, if it has one, with the attributes of its event, at the
// moment that [stopwatch.total] read, or now if it has read none. A unit whose event is at Warn or
// above has failed: its span records err, if there is one, and has the status Error with the text
// "<unit> failed". Any other leaves the status unset, and carries err, if there is one, as the
// attribute error.
//
// The attributes keep the keys of the event, with two exceptions: duration.total is left out,
// since the span has the duration, and any other duration is a float64 of milliseconds under the
// key of the event with the suffix _ms.
func (s *stopwatch) endSpan(level slog.Level, err error, attrs ...slog.Attr) {
	span := s.span
	if span == nil {
		return
	}
	s.span, s.done = nil, true
	if !span.IsRecording() {
		span.End()
		return
	}
	end := s.end
	if !s.ended {
		end = s.d.host.Monotonic()
	}
	at := s.wall.Add(end - s.start)
	span.SetAttributes(spanAttrs(attrs)...)
	if level >= slog.LevelWarn {
		if err != nil {
			span.RecordError(err, trace.WithTimestamp(at))
		}
		span.SetStatus(codes.Error, strings.TrimPrefix(s.name, "s4ql.")+" failed")
	} else if err != nil {
		span.SetAttributes(attribute.String(attrError, err.Error()))
	}
	span.End(trace.WithTimestamp(at))
}

// spanAttrs are the attributes of a span for those of an event: see [stopwatch.endSpan]. The
// error is left out, which the span records in its own way.
func spanAttrs(attrs []slog.Attr) []attribute.KeyValue {
	kvs := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		if a.Key == "" || a.Key == attrError || a.Key == attrDurationTotal {
			continue
		}
		switch v := a.Value; v.Kind() {
		case slog.KindString:
			kvs = append(kvs, attribute.String(a.Key, v.String()))
		case slog.KindInt64:
			kvs = append(kvs, attribute.Int64(a.Key, v.Int64()))
		case slog.KindFloat64:
			kvs = append(kvs, attribute.Float64(a.Key, v.Float64()))
		case slog.KindBool:
			kvs = append(kvs, attribute.Bool(a.Key, v.Bool()))
		case slog.KindDuration:
			kvs = append(kvs, attribute.Float64(a.Key+"_ms", milliseconds(v.Duration())))
		default:
			kvs = append(kvs, attribute.String(a.Key, v.String()))
		}
	}
	return kvs
}

// milliseconds of the duration, with their fraction.
func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// spanFacts adds attributes to the span of the unit of work that ctx carries, for an event without
// a span of its own that happens in that unit, if the instance traces and the span records.
func (d *DB) spanFacts(ctx context.Context, kvs ...attribute.KeyValue) {
	if !d.tracing {
		return
	}
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(kvs...)
	}
}
