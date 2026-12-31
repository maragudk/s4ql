package engine

import (
	"context"
	"iter"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// The rows of an operator come in one of two forms. The push form is [rowSource.rows], a loop that
// yields each row, and stands on its stack until the yield returns. The other is a [cursor], which gives a row for each call and holds nothing on a stack
// between two of them.
//
// Every operator has the push form, and [cursorOf] says which queries have a cursor. An operator with
// both forms has one implementation of the work on its rows: a [passer] in its [passing], which
// [passRows] and [passCursor] call, and every other one in its cursor, which [cursorRows] loops over, or in
// its push form, which [wholeCursor] runs to its end.

// cursor over rows. It does nothing before the first call of next. Whoever makes it closes it once
// next has been called, also after the last row, an error, or a panic.
type cursor interface {
	// next row, or nil after the last. It is not called again after that or after an error.
	next() ([]*s4qlpb.Value, error)
	// close the cursor, and give back everything that it holds. panicked is whether a panic ended the
	// reading of the rows. Closing a closed cursor does nothing.
	close(panicked bool)
}

// cursor gives the cursor over the rows of the source of a query, as [cursorOf] does, or nil also where the
// hook of the tests asks for the push form of a query that has a cursor.
func (e *Engine) cursor(ctx context.Context, src source) cursor {
	c := cursorOf(ctx, src)
	if loops := e.loops; loops != nil && (*loops)(c != nil) || c == nil {
		return nil
	}
	return e.bugs.in(c)
}

// cursorOf gives a cursor over the rows of the source of a query, or nil for a query whose rows only
// the push form gives. The operators alone decide it: a query has a cursor if, from the top, it is
// made of operators that pass each row on, down to one of these:
//
//   - a scan of a table;
//   - a sort, which reads every row of its source before it gives the first: its first call of next
//     runs the push form of its source to its end, so every operator can be below it;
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
			return nil
		}
		return passCursorOf(ctx, s)
	case *project:
		return passCursorOf(ctx, s)
	case *resultRows:
		return passCursorOf(ctx, s)
	case *limit:
		return passCursorOf(ctx, s)
	case *scan:
		if s.runsThrough() {
			return nil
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
			return nil
		}
		return &wholeCursor{ctx: ctx, src: s}
	case oneRow:
		return &wholeCursor{ctx: ctx, src: s}
	case *returned:
		return s.cursor(ctx)
	}
	return nil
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

// passer is an operator that gives its rows as its source gives them, one at a time, and holds none.
type passer interface {
	source
	// below is the source.
	below() source
	// pass starts a run of the operator, before its source starts, and gives its work on a row, or nil
	// for a run without rows, whose source does not start.
	pass(ctx context.Context) (passing, error)
}

// passing is the work of a [passer] on a row of its source: the row that it gives for it, or nil for a
// row that it leaves out, and whether it gives no row after that. A planted bug gives a row with an
// error, which then comes after the row.
type passing func(row []*s4qlpb.Value) (out []*s4qlpb.Value, last bool, err error)

// passRows is the push form of a [passer].
func passRows(ctx context.Context, p passer) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		pass, err := p.pass(ctx)
		if err != nil {
			yield(nil, err)
			return
		}
		if pass == nil {
			return
		}
		for row, err := range p.below().rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			out, last, err := pass(row)
			if out != nil && !yield(out, nil) {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			if last {
				return
			}
		}
	}
}

// passCursor is the cursor of a [passer], over that of its source.
type passCursor struct {
	ctx  context.Context
	p    passer
	src  cursor
	work passing
	// started is set by the first call of next, and last once the operator has given its last row.
	started, last bool
	// failed is the error that comes after the row that the last call gave, or nil.
	failed error
}

func passCursorOf(ctx context.Context, p passer) cursor {
	src := cursorOf(ctx, p.below())
	if src == nil {
		return nil
	}
	return &passCursor{ctx: ctx, p: p, src: src}
}

func (c *passCursor) next() ([]*s4qlpb.Value, error) {
	if !c.started {
		c.started = true
		var err error
		if c.work, err = c.p.pass(c.ctx); err != nil || c.work == nil {
			return nil, err
		}
	}
	if c.failed != nil {
		return nil, c.failed
	}
	for !c.last {
		row, err := c.src.next()
		if err != nil || row == nil {
			return nil, err
		}
		out, last, err := c.work(row)
		c.last = last
		if out == nil && err != nil {
			return nil, err
		}
		if out != nil {
			c.failed = err
			return out, nil
		}
	}
	return nil, nil
}

func (c *passCursor) close(panicked bool) {
	c.src.close(panicked)
}

// wholeCursor gives the rows of a source that gives one row at most: its first call of next runs the
// push form to its end.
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
			return c.s.r.get(c.ctx, name, a.point)
		default:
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
			c.at++
		}
		row, err := c.rows.next()
		if err == nil && row != nil {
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
	if c.spool != nil && !c.keeps {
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
		// The planted bug omits the last row in change order.
		if r.dropLast && c.n > 1 && (r.backward && i == 0 || !r.backward && i == c.n-1) {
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
