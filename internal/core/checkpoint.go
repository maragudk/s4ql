package core

import (
	"context"
	"fmt"
	"log/slog"

	"maragu.dev/s4ql/internal/sqlite"
)

// checkpoint the cache if its write-ahead log holds [Options.checkpointAfter] frames or more. It
// requires the writer lock, and is for the moment after a transaction of the write connection has
// committed. It first gives up a snapshot that holds the log back for too long, by [DB.boundSnapshot].
//
// The checkpoint is passive: it copies into the file of the cache every frame of the log that no
// read transaction may still need, and it never waits for a reader or the busy timeout, so a commit
// is never held up by a read. SQLite's automatic checkpoint is the same: passive, after each commit
// from the same number of frames on. A checkpoint that read transactions hold back copies what it
// can, and the next one goes on from there; once every frame is in the file, the next write
// transaction starts the log from its beginning again. Three things keep a checkpoint from running
// at all, and none of them is a failure: another connection that checkpoints, SQLite's "busy" in
// place of an error, as for every other call of the cache, and a statement that is still open on
// the write connection, for which SQLite refuses a checkpoint as "locked"; the next commit
// checkpoints then. The outcome of the event says which: "busy" for the first two, and "locked"
// for the third.
//
// Any other error of the checkpoint stops the instance for good with a local I/O failure, which it
// returns: a failed sync leaves the cache in a state that cannot be trusted until it is opened
// again. That is why the core checkpoints itself: SQLite's automatic checkpoint drops its error.
func (d *DB) checkpoint(ctx context.Context) error {
	before, err := d.w.c.Checkpoint(sqlite.CheckpointNoop)
	if err == nil {
		if stopped := d.boundSnapshot(ctx, before.Log); stopped != nil {
			return stopped
		}
	}
	if err == nil && before.Log < d.options.checkpointAfter {
		return nil
	}
	clock := d.stopwatch()
	// The stop after a failure is logged after the checkpoint's span has ended, so with the context
	// of the unit that checkpoints.
	unit := ctx
	ctx = clock.trace(ctx, spanCheckpoint, false)
	after := before
	if err == nil {
		after, err = d.w.c.Checkpoint(sqlite.CheckpointPassive)
	}
	if err != nil && d.bugs.ignoreCheckpointError {
		// The planted bug: the error is dropped, as SQLite's automatic checkpoint drops it.
		clock.endSpan(slog.LevelDebug, nil)
		return nil
	}

	outcome, level := "checkpointed", slog.LevelDebug
	switch {
	case err != nil && classify(err) == kindBusy:
		outcome, err = "busy", nil
	case err != nil && isLocked(err):
		outcome, err = "locked", nil
	case err != nil:
		outcome, level = "failed", slog.LevelWarn
	case after.Busy:
		outcome = "busy"
	case after.Copied < after.Log:
		outcome = "held_back"
	}
	// The instance stops for a failure before the logger learns of it, so that nothing is served meanwhile.
	var cause, stopped error
	var first bool
	if err != nil {
		cause = fmt.Errorf("%w: a checkpoint of the cache: %w", ErrLocal, err)
		if !d.bugs.checkpointStopsLate {
			// (With checkpointStopsLate, the planted bug.)
			d.mu.Lock()
			first, stopped = d.stopLocked(cause)
			d.mu.Unlock()
		}
	}
	var attrs []slog.Attr
	if clock.wanted(ctx, level) {
		attrs = []slog.Attr{slog.String(attrOutcome, outcome), clock.total(), errAttr(err)}
		if outcome == "checkpointed" || outcome == "held_back" {
			attrs = append(attrs, slog.Int(attrCheckpointLog, after.Log), slog.Int(attrCheckpointMoved, max(0, after.Copied-before.Copied)))
		}
	}
	d.finish(ctx, &clock, level, eventCheckpoint, err, attrs...)
	switch {
	case cause != nil && d.bugs.checkpointStopsLate:
		return d.stop(unit, cause)
	case first:
		d.stopEvent(unit, cause)
	}
	return stopped
}
