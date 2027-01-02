package engine

import (
	"context"
	"iter"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// The rows of an operator come in one of two forms. The push form is [rowSource.rows], a loop that
// yields each row, and stands on its stack until the yield returns. The other is a [cursor], which gives a
// row for each call and holds nothing on a stack between two of them. The rows of a query come from its
// cursor, and a sort reads those below it by their push form, inside one call.
//
// An operator has one implementation of the work on its rows for both: a [passer] in its [passing], which
// [passRows] and [passCursor] call, and every other one in its cursor, which [cursorRows] loops over, or in
// its push form, which [wholeCursor] runs to its end.

// cursor over rows. It does nothing before the first call of next. Whoever makes it closes it once
// next has been called, also after the last row, an error, or a panic.
type cursor interface {
	// next row, or nil after the last. A row beside an error does not count. It is not called again after either.
	next() ([]*s4qlpb.Value, error)
	// close the cursor, and give back everything that it holds. panicked is whether a panic ended the
	// reading of the rows. Closing a closed cursor does nothing.
	close(panicked bool)
}

// cursor gives the cursor over the rows of the source of a query, as [cursorOf] does, or nil where the hook of
// the tests asks for the push form.
func (e *Engine) cursor(ctx context.Context, src source) cursor {
	if loops := e.loops; loops != nil && (*loops)(src) {
		return nil
	}
	return e.bugs.in(cursorOf(ctx, src))
}

// cursorOf gives the cursor over the rows of the source of a query, by what its operators are when it is called: nothing
// changes their plan afterwards. From the top, a query is made of
// operators that give their rows as they read, each a [passer], down to one of these:
//
//   - a scan of a table, or the lookup of the rows that a body holds;
//   - the arms of a compound, whose cursors come one after the other;
//   - a sort, also of the rows that a GROUP BY, a DISTINCT, or a UNION groups, which reads every row of its
//     source before it gives the first: its first call of next runs the push form of its source to its end;
//   - an operator that gives one row at most, an aggregate without GROUP BY and a select without FROM,
//     whose first call of next runs its push form to its end;
//   - the rows of a RETURNING, which the statement has written.
func cursorOf(ctx context.Context, src source) cursor {
	switch s := src.(type) {
	case *named:
		return cursorOf(ctx, s.source)
	case *filter:
		if s.bugs != nil {
			// The planted bugs of [bugs.repeated] are around the push form.
			return &wholeCursor{ctx: ctx, src: s}
		}
		return passCursorOf(ctx, s)
	case *project:
		return passCursorOf(ctx, s)
	case *directRows:
		return s.cursor(ctx)
	case *resultRows:
		return passCursorOf(ctx, s)
	case *limit:
		return passCursorOf(ctx, s)
	case *openTies:
		return passCursorOf(ctx, s)
	case *shortened:
		return passCursorOf(ctx, s)
	case *nestedLoop:
		return passCursorOf(ctx, s)
	case *windowInput:
		return passCursorOf(ctx, s)
	case *windowNumbers:
		return passCursorOf(ctx, s)
	case *windowCopy:
		return passCursorOf(ctx, s)
	case *windowTotals:
		return passCursorOf(ctx, s)
	case *windowGroups:
		return s.cursor(ctx)
	case *lazy:
		return passCursorOf(ctx, s)
	case arms:
		return s.cursor(ctx)
	case *distinctRows:
		if s.sort {
			return s.spooled(ctx)
		}
		return passCursorOf(ctx, s)
	case *groupInputs:
		return s.cursor(ctx)
	case *scan:
		if s.runsThrough() {
			return passCursorOf(ctx, s)
		}
		return s.cursor(ctx)
	case *spooledRows:
		return s.cursor(ctx)
	case *spooledGroups:
		return s.cursor(ctx)
	case *shuffledRows:
		return s.cursor(ctx)
	case *aggregate:
		if len(s.group) > 0 || s.firstRow {
			return passCursorOf(ctx, s)
		}
		return &wholeCursor{ctx: ctx, src: s}
	case oneRow:
		return &wholeCursor{ctx: ctx, src: s}
	case *returned:
		return s.cursor(ctx)
	}
	// The operators of the planted bugs have a push form alone. TestCursorOf_oneImplementation finds any other.
	return &wholeCursor{ctx: ctx, src: src}
}

// cursorRows gives the push form of the rows of the cursor, once.
func cursorRows(c cursor) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		panicked := true
		defer func() { c.close(panicked) }()
		for {
			row, err := c.next()
			if err != nil {
				yield(nil, err)
			}
			if err != nil || row == nil || !yield(row, nil) {
				panicked = false
				return
			}
		}
	}
}

// passer is an operator that gives its rows while its source gives them, and holds a part of them at most.
type passer interface {
	source
	// below is the source. That of a [lazy] is there once pass was called.
	below() source
	// pass starts a run of the operator, before its source starts, and gives its work on the rows, or nil
	// for a run without rows, whose source does not start.
	pass(ctx context.Context) (passing, error)
}

// passing is the work of a [passer] in one run. Each call of row and end gives one row at most, or nil,
// and whether another call comes before the next row of the source. A row with an error comes before it.
type passing interface {
	// row is the work on a row of the source.
	row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error)
	// end is the work after the last row of the source, with nil, or with the error of the source, which the
	// work then gives after the rows that it still has.
	end(err error) ([]*s4qlpb.Value, verdict, error)
	// close gives back what the work holds, once the source is closed.
	close()
}

// opener is a [passing] that opens a scan of its own for a row of the source, below which it reads until it goes on. That scan
// has started after the source, so it ends before it.
type opener interface {
	passing
	// leave ends the work on the last row of the source, if it has not ended, before the source closes. panicked is
	// whether a panic ended the reading of the rows. Leaving the work on a row that has ended does nothing.
	leave(panicked bool)
}

// verdict is what a [passing] needs after a call.
type verdict int

const (
	// goOn takes the next row of the source, or ends the run after its last.
	goOn verdict = iota
	// again takes another call with the same arguments, which can give another row.
	again
	// enough takes no more rows of the source, which closes, and then the call of end.
	enough
)

// rowWork is a [passing] that gives a row at most for each of its source, and holds nothing.
type rowWork func(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error)

func (w rowWork) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) { return w(row) }

func (w rowWork) end(err error) ([]*s4qlpb.Value, verdict, error) { return nil, goOn, err }

func (w rowWork) close() {}

// passRows is the push form of a [passer].
func passRows(ctx context.Context, p passer) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		work, err := p.pass(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		if work == nil {
			return
		}
		defer work.close()
		// call gives what one row of the source, or its end, needs, and reports whether the source goes on, and
		// whether the run does.
		call := func(f func() ([]*s4qlpb.Value, verdict, error)) (more, run bool) {
			for {
				out, then, err := f()
				if out != nil && !yield(out, nil) {
					return false, false
				}
				if err != nil {
					yield(nil, err)
					return false, false
				}
				if then != again {
					return then == goOn, true
				}
			}
		}
		take := func(row []*s4qlpb.Value) (more, run bool) {
			return call(func() ([]*s4qlpb.Value, verdict, error) { return work.row(row) })
		}
		if o, ok := work.(opener); ok {
			inside := take
			take = func(row []*s4qlpb.Value) (more, run bool) {
				panicked := true
				defer func() { o.leave(panicked) }()
				more, run = inside(row)
				panicked = false
				return more, run
			}
		}
		for row, err := range p.below().rows(ctx) {
			if err != nil {
				call(func() ([]*s4qlpb.Value, verdict, error) { return work.end(err) })
				return
			}
			more, run := take(row)
			if !run {
				return
			}
			if !more {
				break
			}
		}
		call(func() ([]*s4qlpb.Value, verdict, error) { return work.end(nil) })
	}
}

// passCursor is the cursor of a [passer], over that of its source.
type passCursor struct {
	ctx context.Context
	p   passer
	// src is that of the source, or nil before the first call of next where the pass of p makes the source.
	src  cursor
	work passing
	// planted gives src the planted bugs of the cursors, if the first call of next makes it.
	planted cursorBugs
	// started is set by the first call of next.
	started bool
	// row is that of the source which the work takes again, or nil, and enough whether the work takes no other.
	row    []*s4qlpb.Value
	enough bool
	// ending is whether the source has ended, with the error err or without one, and ended whether the work has.
	ending, ended bool
	err           error
	// failed is the error that ends the rows, which can come after a row, or nil.
	failed error
}

func passCursorOf(ctx context.Context, p passer) cursor {
	c := &passCursor{ctx: ctx, p: p}
	if below := p.below(); below != nil {
		c.src = cursorOf(ctx, below)
	}
	return c
}

func (c *passCursor) next() ([]*s4qlpb.Value, error) {
	if !c.started {
		c.started = true
		var err error
		if c.work, err = c.p.pass(c.ctx); err != nil || c.work == nil {
			c.work, c.ended = nil, true
			return nil, err
		}
		if c.src == nil {
			c.src = c.planted.below(cursorOf(c.ctx, c.p.below()))
		}
	}
	for c.failed == nil && !c.ended {
		var out []*s4qlpb.Value
		if out, c.failed = c.step(); out != nil {
			return out, nil
		}
	}
	return nil, c.failed
}

// step is one call of the work. The source closes where a loop over it ends: after its last row, and before the first
// call that follows the row at which the work has enough, but not at an error, at which the loop stands.
func (c *passCursor) step() ([]*s4qlpb.Value, error) {
	if !c.ending && c.row == nil {
		if !c.enough {
			c.row, c.err = c.src.next()
		}
		if c.ending = c.row == nil || c.err != nil; c.ending && c.err == nil {
			c.src.close(false)
		}
	}
	if c.ending {
		out, then, err := c.work.end(c.err)
		c.ended = then != again
		return out, err
	}
	out, then, err := c.work.row(c.row)
	if then != again {
		c.row, c.enough = nil, then == enough
	}
	return out, err
}

func (c *passCursor) close(panicked bool) {
	work := c.work
	c.work, c.row = nil, nil
	if work != nil {
		defer work.close()
	}
	o, opens := work.(opener)
	if c.src != nil {
		// A panic of leave reaches the source as one of the reading.
		left := !opens
		defer func() { c.src.close(panicked || !left) }()
		if opens {
			o.leave(panicked)
			left = true
		}
	}
}

// wholeCursor gives the rows of a source that gives one row at most: its first call of next runs the
// push form to its end. The operators of the planted bugs also have it, and can give more.
type wholeCursor struct {
	ctx context.Context
	src rowSource
	ran bool
	// rows and err are what the push form gave.
	rows [][]*s4qlpb.Value
	err  error
}

func (c *wholeCursor) next() ([]*s4qlpb.Value, error) {
	if !c.ran {
		c.ran = true
		for row, err := range c.src.rows(c.ctx) {
			if err != nil {
				c.err = err
				break
			}
			c.rows = append(c.rows, row)
		}
	}
	if len(c.rows) == 0 {
		return nil, c.err
	}
	row := c.rows[0]
	c.rows = c.rows[1:]
	return row, nil
}

func (c *wholeCursor) close(bool) {
	c.rows, c.err = nil, nil
}

// scanCursor is the cursor of a [scan] of a table.
type scanCursor struct {
	ctx     context.Context
	s       *scan
	started bool
	// cancellable is false for a context whose Done is nil. Otherwise check Err at
	// every row, including when a context detects cancellation in Err itself.
	cancellable bool
	// n is the number of the lookups of the access that are left, which lookup gives by their place at.
	lookup func(i int) core.IndexScan
	at, n  int
	// rows of the lookup that is read, or nil between two, and between is whether they can be in no range of the
	// access, as [access.between] says.
	rows    cursor
	between bool
}

func (c *scanCursor) next() ([]*s4qlpb.Value, error) {
	name := c.s.table.GetTable()
	if !c.started {
		c.started = true
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		switch a := c.s.access; {
		case a.none:
			return nil, c.s.begin(c.ctx)
		case a.point != nil:
			return c.s.r.get(c.ctx, name, a.point, a.columns)
		default:
			c.cancellable = c.ctx.Done() != nil
			c.n, c.lookup = a.scanCount()
		}
	}
	for {
		if c.rows == nil {
			if c.at >= c.n {
				return nil, nil
			}
			if err := c.ctx.Err(); err != nil {
				return nil, err
			}
			lookup := c.lookup(c.at)
			c.between = c.s.access.between(lookup)
			c.rows = c.s.r.scan(c.ctx, name, lookup)
			if l, ok := c.rows.(lender); ok && c.s.reuse {
				ahead := c.s.ahead
				if c.s.access.end != nil {
					// It reads the first row alone, mostly.
					ahead = 0
				}
				l.lend(ahead)
			}
			c.at++
		}
		row, err := c.rows.next()
		if c.cancellable && err == nil && row != nil {
			err = c.ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		if row != nil && c.between {
			in, err := c.s.access.inRanges(row)
			if err != nil {
				return nil, err
			}
			if !in {
				continue
			}
		}
		if row != nil {
			return row, nil
		}
		c.rows.close(false)
		c.rows = nil
	}
}

func (c *scanCursor) close(panicked bool) {
	if c.rows != nil {
		c.rows.close(panicked)
	}
}

// armsCursor gives the rows of each arm of a compound after those of the one before it.
type armsCursor struct {
	ctx context.Context
	// arms are those that have not started, and arm the cursor of the one that is read, or nil between two.
	arms arms
	arm  cursor
	// planted are the planted bugs of the cursors, and last is the arm that is read, for one of them.
	planted cursorBugs
	last    *lazy
}

func (c *armsCursor) next() ([]*s4qlpb.Value, error) {
	for {
		if c.arm == nil {
			if len(c.arms) == 0 {
				return nil, nil
			}
			c.arm = c.planted.below(cursorOf(c.ctx, c.arms[0]))
			c.last, c.arms = c.arms[0], c.arms[1:]
		}
		if row, err := c.arm.next(); row != nil || err != nil {
			return row, err
		}
		c.arm.close(false)
		c.arm = nil
		if c.planted.cursorArmTwice {
			// The planted bug.
			c.arms, c.planted.cursorArmTwice = append(arms{c.last}, c.arms...), false
		}
	}
}

func (c *armsCursor) close(panicked bool) {
	if c.arm != nil {
		c.arm.close(panicked)
	}
	c.arms, c.arm = nil, nil
}

// spoolCursor gives the rows that a [core.ReadSpool] holds, in its order. Its first call of next puts
// every row of its source into the spool, by the push form of the source.
type spoolCursor struct {
	ctx  context.Context
	src  rowSource
	open func() (*core.ReadSpool, error)
	put  func(context.Context, *core.ReadSpool, []*s4qlpb.Value, int64) error
	// spool from the first call of next to the close.
	spool  *core.ReadSpool
	filled bool
	// late is the error of a planted bug, which comes after the rows.
	late error
	// stops and keeps are set for the planted bugs cursorSortStops and cursorKeepsSpool.
	stops, keeps bool
}

func (c *spoolCursor) next() ([]*s4qlpb.Value, error) {
	if !c.filled {
		c.filled = true
		if err := c.fill(); err != nil {
			return nil, err
		}
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	row, err := c.spool.Next(c.ctx)
	if err == nil && row == nil {
		err = c.late
	}
	return row, err
}

// fill the spool.
func (c *spoolCursor) fill() error {
	var err error
	if c.spool, err = c.open(); err != nil {
		return err
	}
	var sequence int64
	for row, err := range c.src.rows(c.ctx) {
		if err == nil {
			err = c.put(c.ctx, c.spool, row, sequence)
			if e, ok := err.(lateKeyError); ok {
				// The planted bug reads the partial spool before failing.
				c.late = e.error
				break
			}
			sequence++
		}
		if err != nil {
			return first(c.spool.Close(c.ctx), err)
		}
		if c.stops && sequence == 2 {
			// The planted bug.
			break
		}
	}
	return nil
}

func (c *spoolCursor) close(bool) {
	if c.keeps {
		return
	}
	if c.spool != nil {
		_ = c.spool.Close(c.ctx)
		c.spool = nil
	}
}

// returnedCursor is the cursor of [returned].
type returnedCursor struct {
	ctx context.Context
	r   *returned
	// i is the number of the rows that it has passed, of n, once it has started.
	i, n    int64
	started bool
}

func (c *returnedCursor) next() ([]*s4qlpb.Value, error) {
	r := c.r
	if !c.started {
		c.started = true
		c.n = int64(len(r.data))
		if r.spool != nil {
			c.n = r.spool.Rows()
		}
	}
	for {
		if err := r.ended(); err != nil {
			return nil, err
		}
		if c.i == c.n {
			return nil, nil
		}
		i := c.i
		c.i++
		var row []*s4qlpb.Value
		if r.spool != nil {
			var err error
			if row, err = r.spool.Next(c.ctx); err != nil {
				return nil, err
			}
		} else {
			row = r.data[i]
		}
		if r.dropLast && c.n > 1 && i == c.n-1 {
			continue
		}
		return row, nil
	}
}

// close does nothing: the rows hold the spool until they end.
func (c *returnedCursor) close(bool) {}

// coreCursor is the cursor of a scan of the storage core, with its errors as [fromCore] gives them.
type coreCursor struct {
	c *core.Cursor
}

func (c coreCursor) lend(ahead int) {
	c.c.ReuseRow()
	c.c.ReadAhead(ahead)
}

func (c coreCursor) again(s core.IndexScan) { c.c.Again(s) }

// lender is a cursor that can overwrite the row that it gave last with the next one, and read so many rows ahead, once lend says
// so, before the first row.
type lender interface {
	cursor
	lend(ahead int)
}

// lookups is a [lender] that starts over as the cursor of another scan of its table, once again gives it. It holds what it needs for
// that until it is closed.
type lookups interface {
	lender
	again(s core.IndexScan)
}

func (c coreCursor) next() ([]*s4qlpb.Value, error) {
	row, err := c.c.Next()
	return row, fromCore(err)
}

func (c coreCursor) close(panicked bool) {
	if panicked {
		c.c.Abandon()
		return
	}
	c.c.Close()
}

// heldCursor gives the rows that load gives at the first call of next, each after a look at aborted, if
// it is not nil.
type heldCursor struct {
	load    func() ([][]*s4qlpb.Value, error)
	aborted func() error
	rows    [][]*s4qlpb.Value
	loaded  bool
}

func (c *heldCursor) next() ([]*s4qlpb.Value, error) {
	if !c.loaded {
		c.loaded = true
		var err error
		if c.rows, err = c.load(); err != nil {
			return nil, err
		}
	}
	if len(c.rows) == 0 {
		return nil, nil
	}
	if c.aborted != nil {
		if err := c.aborted(); err != nil {
			return nil, err
		}
	}
	row := c.rows[0]
	c.rows = c.rows[1:]
	return row, nil
}

func (c *heldCursor) close(bool) {
	c.rows = nil
}
