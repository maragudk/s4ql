package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/trace"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
)

// transaction that spans statements, which is open on a [Conn] from [Conn.Begin] or
// [Conn.BeginReadOnly] to [Conn.Commit] or [Conn.Rollback].
type transaction struct {
	e *Engine
	// write is the write transaction of the core, or nil for a read-only transaction, whose read
	// transaction read is then.
	write writeTx
	read  readTx
	start time.Duration
	// statements counts the statements that the connection was given while the transaction was open,
	// and writes those whose changes it kept.
	statements, writes int
	// span of the transaction, on an engine with a tracer, and wall the time on the wall clock that
	// start is. logged is set once the event of the transaction is being logged.
	span   trace.Span
	wall   time.Time
	logged bool
	// lost is the error of the loss of the lease, if the instance had lost it just before the transaction
	// was rolled back, or nil.
	lost error
}

// trace the transaction, which began in ctx, with a span that starts at its start, on an engine with
// a tracer.
func (t *transaction) trace(ctx context.Context) {
	if t.e.tracer != nil {
		_, t.span, t.wall = t.e.startSpan(ctx, spanTransaction, trace.SpanKindInternal, t.start)
	}
}

// within is ctx with the span of the transaction, if it has one, for the calls of its end.
func (t *transaction) within(ctx context.Context) context.Context {
	if t.span == nil {
		return ctx
	}
	return trace.ContextWithSpan(ctx, t.span)
}

// kind of the transaction, as its event names it.
func (t *transaction) kind() string {
	if t.write != nil {
		return "write"
	}
	return "read_only"
}

// position of the state that the transaction began from.
func (t *transaction) position() format.Name {
	if t.write != nil {
		return t.write.position()
	}
	return t.read.position()
}

// reader of the transaction, which reads its state: a write transaction reads its own writes.
func (t *transaction) reader() reader {
	if t.write != nil {
		return t.write
	}
	return t.read
}

// serving checks that the instance serves now, before a statement of the transaction.
func (t *transaction) serving(ctx context.Context) error {
	if t.write != nil {
		return t.write.serving(ctx)
	}
	return t.read.serving(ctx)
}

// end the transaction without a commit: roll a write transaction back, and end a read
// transaction.
func (t *transaction) end(ctx context.Context) error {
	if t.write != nil {
		if err := t.write.aborted(); errors.Is(err, core.ErrTxLeaseLost) {
			t.lost = err
		}
		return t.write.rollback(ctx)
	}
	return t.read.end(ctx)
}

// ended is the error of the event of a transaction that ended without a commit with err: err, or
// for a write transaction that the instance ended because it lost its lease, or was about to end,
// whose roll back returns nil, the error of that end, so that the event says how the transaction ended.
func (t *transaction) ended(err error) error {
	if err == nil && t.write != nil {
		return first(t.write.lost(), t.lost)
	}
	return err
}

// log the event of the transaction, which ended by how with err, with ctx, and end its span, as
// [Engine.emit] says.
func (t *transaction) log(ctx context.Context, how string, err error) {
	t.logged = true
	if t.span == nil {
		// The engine has no tracer: the event alone, with nothing built for a span.
		outcome, level := outcomeOf(err)
		if t.e.log.Enabled(ctx, level) {
			t.e.log.LogAttrs(ctx, level, eventTransaction, t.attrs(how, outcome, err, t.e.host.Monotonic())...)
		}
		return
	}
	t.e.emit(ctx, t.unit(how), err)
}

// panicked ends the span of the transaction, which ended by how, unless its event has been logged:
// then its end panicked, and its span ends as a transaction that failed with [errTxPanicked]. The
// transaction has no event then.
func (t *transaction) panicked(how string) {
	if t.logged || t.span == nil {
		return
	}
	t.logged = true
	u := t.unit(how)
	outcome, level := outcomeOf(errTxPanicked)
	now := t.e.host.Monotonic()
	u.endSpan(u.attrs(level, outcome, errTxPanicked, now), level, errTxPanicked, now)
}

// unit of work of the transaction, which ends by how.
func (t *transaction) unit(how string) unit {
	attrs := func(level slog.Level, outcome string, err error, now time.Duration) []slog.Attr {
		return t.attrs(how, outcome, err, now)
	}
	return unit{event: eventTransaction, attrs: attrs, span: t.span, start: t.start, wall: t.wall,
		panicked: errTxPanicked, failure: "transaction failed"}
}

// attrs of the event of the transaction, which ended by how with err at the time now, with the
// outcome.
func (t *transaction) attrs(how, outcome string, err error, now time.Duration) []slog.Attr {
	position := t.position().String()
	attrs := []slog.Attr{slog.String(attrTxKind, t.kind()), slog.String(attrTxEnd, how),
		slog.Int(attrTxStatements, t.statements), slog.Int(attrTxWrites, t.writes), slog.String(attrTxPosition, position)}
	if t.write != nil {
		attrs = append(attrs, slog.String(attrParent, position))
	}
	attrs = append(attrs, slog.String(attrOutcome, outcome))
	if err != nil {
		attrs = append(attrs, slog.String(attrError, err.Error()))
	}
	return append(attrs, slog.Duration(attrDuration, now-t.start))
}

// Begin a write transaction on the connection, which spans the statements of the connection until
// [Conn.Commit] or [Conn.Rollback]. It takes the place of the single writer of the database, as
// SQLite's `begin immediate` does, and holds it until it ends: it waits while another write
// transaction is open, as long as ctx allows, and gives the error of ctx if ctx ends first. It also
// fails as a statement that writes would: with an error that matches [core.ErrNoLease] or
// [core.ErrStopped] on an instance that does not serve. It fails with [ErrTxOpen] while a
// transaction is open on the connection, and with [ErrRowsOpen] while the rows of a query of the
// connection have not ended. When it fails, nothing has begun.
//
// The transaction sees the newest state that is committed, and its own writes, which nothing
// outside sees before its commit. See [Conn.Exec] for how a statement runs in it.
func (c *Conn) Begin(ctx context.Context) error {
	if err := c.canBegin(); err != nil {
		return err
	}
	start := c.e.host.Monotonic()
	w, err := c.begin(ctx)
	if err != nil {
		return err
	}
	c.tx = &transaction{e: c.e, write: w, start: start}
	c.tx.trace(ctx)
	return nil
}

// BeginReadOnly begins a read-only transaction on the connection, which spans the statements of the
// connection until [Conn.Commit] or [Conn.Rollback]. It is a read transaction of the reader of the
// connection: every statement in it sees the state of its beginning, whatever commits meanwhile, and
// it takes no place of a writer, so it waits for nothing and blocks no one. It fails as a query
// would: at once, with an error that matches [core.ErrNoLease] or [core.ErrStopped] on an instance
// that does not serve. It fails as [Conn.Begin] does on a connection with a transaction or rows
// open. When it fails, nothing has begun.
func (c *Conn) BeginReadOnly(ctx context.Context) error {
	if err := c.canBegin(); err != nil {
		return err
	}
	start := c.e.host.Monotonic()
	rt, err := c.read(ctx)
	if err != nil {
		return err
	}
	c.tx = &transaction{e: c.e, read: rt, start: start}
	c.tx.trace(ctx)
	return nil
}

// canBegin a transaction on the connection, or the reason why not.
func (c *Conn) canBegin() error {
	switch {
	case c.closed:
		return internalError("a transaction on a connection that is closed")
	case c.tx != nil:
		return ErrTxOpen
	case c.rowsOpen():
		return ErrRowsOpen
	}
	return nil
}

// rowsOpen reports whether the rows of the last query of the connection have not ended.
func (c *Conn) rowsOpen() bool {
	return c.rows != nil && !c.rows.done
}

// ready checks that a statement can run in the transaction of the connection, after its text and
// its arguments are checked: ctx has not ended, the instance serves now, as for a statement of its
// own, and no rows of an earlier query of the connection are open.
func (c *Conn) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.tx.serving(ctx); err != nil {
		return err
	}
	if c.rowsOpen() {
		return ErrRowsOpen
	}
	if c.e.bugs.readNewest && c.tx.write == nil {
		// The planted bug: the read-only transaction moves on to the newest state.
		if err := c.tx.read.end(ctx); err != nil {
			return err
		}
		rt, err := c.read(ctx)
		if err != nil {
			return err
		}
		c.tx.read = rt
	}
	return nil
}

// Commit the transaction of the connection. The transaction is over when Commit returns, also with
// an error.
//
// A write transaction commits as a statement of its own does: all its changes are one commit
// object, and every read that starts after Commit has returned nil sees them. A transaction that
// changed nothing writes no commit object. Commit fails with an error that matches [ErrTooLarge] for
// a commit object that is too large for the store, with one that matches [core.ErrOutcomeUnknown] if
// ctx ended before the instance knew whether the transaction is committed, and otherwise with the
// errors of a commit of the core, each of which means that nothing is committed. A read-only
// transaction just ends, and writes nothing; its Commit fails with the error of the stop, which
// matches [core.ErrStopped] and carries the cause, on an instance that has stopped for a cause other
// than its close.
//
// Rows of a query of the transaction that are not being read are closed first. Rows that are being
// read, by [Rows.All] or [Rows.Next], end at their next row with [ErrTxDone], and the transaction ends then; a write transaction
// is not committed in that case, but rolled back, and Commit fails with an error that matches
// [ErrRowsOpen]. A read-only transaction whose rows are being read gives the error of the stop then,
// on an instance that has stopped for a cause other than its close. Commit fails with [ErrNoTx] on a
// connection without a transaction.
func (c *Conn) Commit(ctx context.Context) error {
	t := c.tx
	if t == nil {
		return ErrNoTx
	}
	c.tx = nil
	returned := false
	defer func() {
		if !returned {
			t.panicked("commit")
		}
	}()
	err := c.commit(t.within(ctx), t)
	returned = true
	return err
}

// commit the transaction t of the connection, which has left it, as [Conn.Commit] says.
func (c *Conn) commit(ctx context.Context, t *transaction) error {
	var err error
	switch {
	case t.write != nil && c.rowsRead():
		err = fmt.Errorf("%w, so the transaction is rolled back and not committed", ErrRowsOpen)
		c.leaveEnd(t, "commit", err)
		return err
	case c.leaveEnd(t, "commit", nil):
		return c.e.failed()
	case t.write != nil:
		err = commitError(t.write.commit(ctx))
		if c.e.bugs.schemaRolledBack || c.e.bugs.schemaStale {
			c.e.kept.Clear()
		}
	default:
		err = t.read.end(ctx)
	}
	t.log(ctx, "commit", err)
	return err
}

// Rollback the transaction of the connection: nothing that it did is kept. It ends the transaction
// and frees the place of the writer whatever it returns. It returns nil on an instance that has lost
// its lease or has been closed, and the error of the stop, which matches [core.ErrStopped] and
// carries the cause, on an instance that has stopped for another cause, whether the stop or the loss
// of the lease came first. It treats rows of the transaction as [Conn.Commit] does, and a transaction
// whose rows are being read ends at their next row, with [ErrTxDone]: Rollback then returns
// the error of the stop if the instance has stopped for a cause other than its close, and nil
// otherwise, and [Rows.Close] gives the error of the end, which those rows make. It fails with
// [ErrNoTx] on a connection without a transaction.
func (c *Conn) Rollback(ctx context.Context) error {
	t := c.tx
	if t == nil {
		return ErrNoTx
	}
	c.tx = nil
	returned := false
	defer func() {
		if !returned {
			t.panicked("rollback")
		}
	}()
	err := c.rollback(t.within(ctx), t)
	returned = true
	return err
}

// rollback the transaction t of the connection, which has left it, as [Conn.Rollback] says.
func (c *Conn) rollback(ctx context.Context, t *transaction) error {
	if c.leaveEnd(t, "rollback", nil) {
		return c.e.failed()
	}
	if c.e.bugs.rollbackKeeps && t.write != nil && t.writes == 1 {
		// The planted bug: the roll back commits, whatever the commit gives.
		t.log(ctx, "rollback", commitError(t.write.commit(ctx)))
		return nil
	}
	if c.e.bugs.schemaRolledBack && t.write != nil {
		// The planted bug: a listing that fails, as of an instance that lost its lease, is not kept.
		if objects, err := listing(ctx, t.reader()); err == nil {
			c.e.kept.Store(keptListing, objects)
		}
	}
	err := t.end(ctx)
	t.log(ctx, "rollback", t.ended(err))
	return err
}

// rowsRead reports whether the rows of the last query of the connection are being read.
func (c *Conn) rowsRead() bool {
	return c.rowsOpen() && c.rows.reading
}

// leaveEnd ends the rows of the transaction t, which ends by how, and reports whether it left the
// end of t to them. Rows that are not being read end now. Rows that are hold the scan of a
// statement of t until their reading ends, so the end of t is theirs: they end at their next row
// with [ErrTxDone], and end t after the scan has ended, and log its event then, with err, or
// with the error of that end.
func (c *Conn) leaveEnd(t *transaction, how string, err error) bool {
	r := c.rows
	if r == nil || r.done {
		return false
	}
	if !r.reading {
		_ = r.end(nil)
		return false
	}
	r.closing, r.cut, r.tx = true, ErrTxDone, ending{t: t, how: how, err: err, prev: r.tx}
	return true
}

// ending is the end of the transaction t, which ended by how with err while its rows were
// being read, and which those rows run when their reading ends. prev, if non-nil, is an earlier end action on
// those rows (such as [outsideRead]) that runs before t ends.
type ending struct {
	t    *transaction
	how  string
	err  error
	prev interface{ end(context.Context) error }
}

func (e ending) end(ctx context.Context) error {
	if e.prev != nil {
		_ = e.prev.end(ctx)
	}
	returned := false
	defer func() {
		if !returned {
			e.t.panicked(e.how)
		}
	}()
	ctx = e.t.within(ctx)
	err := e.t.end(ctx)
	e.t.log(ctx, e.how, first(e.err, e.t.ended(err)))
	returned = true
	return err
}

// commitError is the error of a commit, with [ErrTooLarge] for a commit object that the store
// cannot take.
func commitError(err error) error {
	if errors.Is(err, core.ErrTooLarge) {
		return fmt.Errorf("%w: %w", ErrTooLarge, err)
	}
	return err
}

// writeIn runs the plan p of a statement that changes the database, whose text is sql, with the
// arguments args, in the transaction of the connection. In a write transaction, the statement runs
// between a savepoint and its release, and is annotated before the release; if it fails, the
// transaction rolls back to the savepoint, so that the statement has no effect and what the
// statements before it did is kept, as in SQLite. In a read-only transaction, it fails with the
// error that SQLite gives under `pragma query_only = 1`, after SQLite's errors of its names. A
// statement of IF NOT EXISTS or IF EXISTS that does nothing succeeds in either, and is not
// annotated. An insert, an update, or a delete with RETURNING that succeeds in a write transaction
// also gives the rows of its RETURNING at once, as [Conn.write] orders them; the change belongs to
// the transaction, and a roll back takes it back also when its rows were read. If returns is false,
// it gives and holds none, as in [Conn.write].
func (c *Conn) writeIn(ctx context.Context, r *report, p Plan, sql string, args []*s4qlpb.Value, returns bool) (Result, *returned, error) {
	t := c.tx
	r.at(t.position(), t.write != nil)
	if err := c.ready(ctx); err != nil {
		return Result{}, nil, err
	}
	if t.write == nil {
		// SQLite looks the names up when it prepares the statement, and refuses the write when it
		// steps it.
		how := c.e.reading()
		how.names = r.planned.names()
		s, err := buildSink(ctx, readOnly{t.read}, p, args, bugs{}, c.e.db.lengthLimit(), r.moment.env(), how)
		if _, stepped := errors.AsType[*stepError](err); stepped {
			// SQLite refuses the write before it finds the error.
			return Result{SetsChanges: setsChanges(p)}, nil, readOnlyDatabase()
		}
		if err != nil {
			return Result{}, nil, err
		}
		r.reads(t.read, s)
		if r.doesNothing(s) {
			// SQLite only reads the schema for a statement that does nothing, which a read-only
			// transaction allows.
			return Result{}, nil, nil
		}
		return Result{SetsChanges: setsChanges(p)}, nil, readOnlyDatabase()
	}

	w := t.write
	if err := w.savepoint(ctx); err != nil {
		return Result{}, nil, err
	}
	kept, tooBig := false, false
	var run sink
	defer func() {
		// Also when an operator panics. A rollback to the savepoint that fails leaves a transaction
		// that the core lets only roll back.
		switch {
		case kept:
		case c.e.bugs.keepFailed:
			// The planted bug: the statement is kept as if it had succeeded.
			_ = w.annotate(ctx, sql)
			_ = w.release(ctx)
		case c.e.bugs.updateKept && cascadedOf(run) > 0:
			// The planted bug.
			_ = w.release(ctx)
		case tooBig:
			// The planted bug: the rows before the one that failed stay changed.
			_ = w.release(ctx)
		default:
			_ = w.rollbackTo(ctx)
		}
	}()
	planted := bugs{skipUnique: c.e.bugs.skipUnique, convertReal: c.e.bugs.convertReal, changeNothing: c.e.bugs.changeNothing, keepOldKey: c.e.bugs.keepOldKey}
	planted.defaultKept = c.e.bugs.defaultKept
	planted.replaceExisting = c.e.bugs.replaceExisting
	planted.nullDefault = c.e.bugs.nullDefault
	planted.oldValues, planted.deleteNone, planted.starKeyFirst = c.e.bugs.oldValues, c.e.bugs.deleteNone, c.e.bugs.starKeyFirst
	planted.setFromNew, planted.evalStops, planted.copyAcross, planted.copySelf = c.e.bugs.setFromNew, c.e.bugs.evalStops, c.e.bugs.copyAcross, c.e.bugs.copySelf
	planted.nothingWrites, planted.whereIgnored, planted.excludedOld, planted.countNoInsert = c.e.bugs.nothingWrites, c.e.bugs.whereIgnored, c.e.bugs.excludedOld, c.e.bugs.countNoInsert
	planted.returnProposed, planted.partsOnConflict, planted.anyTarget = c.e.bugs.returnProposed, c.e.bugs.partsOnConflict, c.e.bugs.anyTarget
	planted.nullTakesDefault, planted.uniqueFirst, planted.defaultErrorNull = c.e.bugs.nullTakesDefault, c.e.bugs.uniqueFirst, c.e.bugs.defaultErrorNull
	planted.operandsReversed, planted.excludedNoDefault, planted.randomOnce = c.e.bugs.operandsReversed, c.e.bugs.excludedNoDefault, c.e.bugs.randomOnce
	planted.timePerRow, planted.timeDefaultFrozen, planted.timePerDefault = c.e.bugs.timePerRow, c.e.bugs.timeDefaultFrozen, c.e.bugs.timePerDefault
	planted.timeWithDate, planted.timeYearUnsigned = c.e.bugs.timeWithDate, c.e.bugs.timeYearUnsigned
	planted.rowBugs, planted.nameBugs, planted.valueBugs, planted.returningBugs, planted.columnBugs = c.e.bugs.rowBugs, c.e.bugs.nameBugs, c.e.bugs.valueBugs, c.e.bugs.returningBugs, c.e.bugs.columnBugs
	planted.foreignKeyBugs, planted.insertBugs = c.e.bugs.foreignKeyBugs, c.e.bugs.insertBugs
	planted.selectedBugs = c.e.bugs.selectedBugs
	planted.renameBugs = c.e.bugs.renameBugs
	how := c.e.reading()
	how.usage, how.sets, how.ordered = &r.spool, &r.sets, &r.ordered
	how.kept, how.names = c.e.keptRunOf(ctx, r.planned, w, args), r.planned.names()
	r.kept = how.kept
	ctx = r.spool.Context(ctx)
	if c.e.bugs.outsideTx || c.e.bugs.aggSubqueryOutsideTx || c.e.bugs.groupScalarOutside {
		// The planted bug: subqueries (or aggregate subqueries) read the newest committed state on a
		// reader of their own, without the changes of the transaction.
		rd, err := c.e.db.reader(ctx)
		if err != nil {
			return Result{}, nil, err
		}
		defer func() { _ = rd.close(ctx) }()
		rt, err := rd.read(ctx)
		if err != nil {
			return Result{}, nil, err
		}
		defer func() { _ = rt.end(ctx) }()
		if c.e.bugs.outsideTx {
			how.outside = rt
		}
		if c.e.bugs.aggSubqueryOutsideTx || c.e.bugs.groupScalarOutside {
			how.aggSubOutside = rt
		}
	}
	c.plantTime(r)
	s, err := buildSink(ctx, w, p, args, planted, c.e.db.lengthLimit(), r.moment.env(), how)
	if err != nil {
		return built(p, err), nil, err
	}
	run = s
	r.reads(w, s)
	defer func() { r.wrote(s) }()
	if returns {
		if ret := returnsOf(s); ret != nil {
			ret.report = r
			defer ret.discard(ctx)
			if err := ret.plant(ctx, c.e.bugs.orderedBugs, p, w); err != nil {
				return Result{}, nil, err
			}
		}
	} else {
		dropReturns(s)
	}
	if r.doesNothing(s) {
		// The statement does nothing, and is not annotated, so that the commit object of the
		// transaction, if it has one, does not hold it. Its savepoint holds nothing to keep.
		kept = true
		return Result{}, nil, w.release(ctx)
	}
	failed := Result{SetsChanges: setsChanges(p)}
	if err := s.check(ctx); err != nil {
		return checked(failed, err), nil, err
	}
	n, err := runSink(ctx, r, w, s)
	if err == nil {
		err = checkForeignKeys(ctx, w, s, planted.foreignKeyBugs)
	}
	if err != nil {
		if c.e.bugs.keepTooBig {
			se, ok := errors.AsType[*sqlerr.Error](err)
			tooBig = ok && se.Code == sqlerr.CodeTooBig
		}
		return ran(failed, err), nil, err
	}
	if err := returnsOf(s).seal(ctx); err != nil {
		return failed, nil, err
	}
	// The planted bug annotateText annotates with the whole text.
	if err := w.annotate(ctx, c.e.bugs.annotation(ctx, sql)); err != nil {
		return failed, nil, err
	}
	// The release ends the savepoint whatever it gives, and a release that fails leaves a
	// transaction that the core lets only roll back.
	kept = true
	if err := w.release(ctx); err != nil {
		return failed, nil, err
	}
	t.writes++
	r.rows = n
	c.e.changed(p)
	return Result{Changes: n, SetsChanges: setsChanges(p)}, c.e.returnedOf(s), nil
}

// queryIn runs the plan q, with args for its parameters, in the transaction of the connection, and
// gives its rows, which read the state of the transaction. Their end does not end the transaction.
func (c *Conn) queryIn(ctx context.Context, r *report, q *Query, args []*s4qlpb.Value) (*Rows, error) {
	t := c.tx
	r.at(t.position(), t.write != nil)
	if err := c.ready(ctx); err != nil {
		r.end(ctx, err)
		return nil, err
	}
	rd := t.reader()
	how := c.e.reading()
	how.returns = true
	how.kept, how.names = c.e.keptRunOf(ctx, r.planned, rd, args), r.planned.names()
	r.kept = how.kept
	if res := how.kept.taken(); res.query != nil {
		q = res.query
	} else if res.sel == nil {
		var err error
		if q, err = q.resolved(ctx, rd, c.e.bugs.nameBugs); err != nil {
			r.end(ctx, err)
			return nil, err
		}
	}
	how.usage, how.sets, how.ordered = &r.spool, &r.sets, &r.ordered
	ctx = r.spool.Context(ctx)
	var endTx interface{ end(context.Context) error } = inTx{}
	if a, _ := q.aggregate(); c.e.bugs.countOutsideTx && a != nil && t.write != nil {
		// The planted bug: an aggregate query in a write transaction reads committed state on a
		// fresh reader, missing the transaction's own writes.
		or, err := c.e.db.reader(ctx)
		if err != nil {
			r.end(ctx, err)
			return nil, err
		}
		rt, err := or.read(ctx)
		if err != nil {
			_ = or.close(ctx)
			r.end(ctx, err)
			return nil, err
		}
		rd = rt
		endTx = outsideRead{r: or, rt: rt}
	}
	if (c.e.bugs.aggSubqueryOutsideTx || c.e.bugs.groupScalarOutside) && t.write != nil {
		// The planted bug: aggregate scalar subqueries in a write transaction read committed state
		// on a fresh reader, missing the transaction's own writes.
		or, err := c.e.db.reader(ctx)
		if err != nil {
			r.end(ctx, err)
			return nil, err
		}
		defer func() { _ = or.close(ctx) }()
		rt, err := or.read(ctx)
		if err != nil {
			r.end(ctx, err)
			return nil, err
		}
		defer func() { _ = rt.end(ctx) }()
		how.aggSubOutside = rt
	}
	built := false
	defer func() {
		if !built {
			_ = endTx.end(ctx)
		}
	}()
	c.plantTime(r)
	src, err := buildQuery(ctx, c.e.bugs.schemaReader(c.e, c.e.bugs.reader(rd), t.write != nil), q, args, c.e.db.lengthLimit(), r.moment.env(), how)
	if err = c.e.refused(r.planned, err); err != nil {
		err = ofNames(err, r.names)
		r.end(ctx, err)
		return nil, err
	}
	r.reads(rd, src)
	r.planned = nil
	rows := &Rows{ctx: ctx, tx: endTx, src: src, cursor: c.e.cursor(ctx, src), columns: src.columns(), report: r, write: t.write, unsigned: c.e.bugs.zeroSignLost}
	built = true
	c.rows = rows
	return rows, nil
}

// outsideRead ends the separate read transaction and reader opened for the planted bug
// countOutsideTx.
type outsideRead struct {
	r  readConn
	rt readTx
}

func (o outsideRead) end(ctx context.Context) error {
	return first(o.rt.end(ctx), o.r.close(ctx))
}

// inTx is the end of the rows of a query in a transaction that spans statements, which ends nothing:
// the transaction ends with its commit or roll back.
type inTx struct{}

func (inTx) end(context.Context) error { return nil }
