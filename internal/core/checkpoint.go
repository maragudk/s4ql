package core

import (
	"context"
	"fmt"
	"log/slog"

	"maragu.dev/s4ql/internal/sqlite"
)

// walState is what SQLite's pragma wal_checkpoint reports: whether the checkpoint could not start,
// because another connection checkpoints, the number of frames in the write-ahead log, and how many
// of them are in the file of the cache. SQLite reports -1 for both numbers when the checkpoint could
// not start.
type walState struct {
	busy              bool
	log, checkpointed int
}

// walCheckpoint runs pragma wal_checkpoint in the mode on the schema main. SQLite reports a
// checkpoint that could not start because another connection checkpoints as busy in its row, and
// fails the statement for any other failure.
func (c *conn) walCheckpoint(mode string) (walState, error) {
	var st walState
	err := c.query("pragma main.wal_checkpoint("+mode+")", func(s *sqlite.Stmt) error {
		st = walState{busy: s.ColumnInt64(0) != 0, log: int(s.ColumnInt64(1)), checkpointed: int(s.ColumnInt64(2))}
		return nil
	})
	return st, err
}

// checkpoint the cache if its write-ahead log holds [Options.checkpointAfter] frames or more. It
// requires the writer lock, and is for the moment after a transaction of the write connection has
// committed.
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
// again. That is why the core checkpoints itself: SQLite's automatic checkpoint drops its error. A
// checkpoint that finds the disk full copied nothing that it counts, and every frame stays in the
// log, so it runs once more if giveBack, which may be nil, reports that it made room.
func (d *DB) checkpoint(ctx context.Context, giveBack func() bool) error {
	before, err := d.w.walCheckpoint("noop")
	if err == nil && before.log < d.options.checkpointAfter {
		return nil
	}
	clock := d.stopwatch()
	// The stop after a failure is logged after the checkpoint's span has ended, so with the context
	// of the unit that checkpoints.
	unit := ctx
	ctx = clock.trace(ctx, spanCheckpoint, false)
	after := before
	if err == nil {
		after, err = d.w.walCheckpoint("passive")
		if isFull(err) && giveBack != nil && giveBack() {
			after, err = d.w.walCheckpoint("passive")
		}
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
	case after.busy:
		outcome = "busy"
	case after.checkpointed < after.log:
		outcome = "held_back"
	}
	var attrs []slog.Attr
	if clock.wanted(ctx, level) {
		attrs = []slog.Attr{slog.String(attrOutcome, outcome), clock.total(), errAttr(err)}
		if outcome == "checkpointed" || outcome == "held_back" {
			attrs = append(attrs, slog.Int(attrCheckpointLog, after.log), slog.Int(attrCheckpointMoved, max(0, after.checkpointed-before.checkpointed)))
		}
	}
	d.finish(ctx, &clock, level, eventCheckpoint, err, attrs...)
	if err != nil {
		return d.stop(unit, fmt.Errorf("%w: a checkpoint of the cache: %w", ErrLocal, err))
	}
	return nil
}
