package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// RowTable holds rows of a statement in the order of their arrival, and finds those that have given
// values in some of their columns. The rows are in Go while they are few, and in a temporary
// database after that, as those of [DB.NewBufferedReadSpool]. All of them, and what the table keeps to find
// them, count against the budget of the statement until [RowTable.Close]. Put every row before the
// first [RowTable.Reader]. The owner must close it.
type RowTable struct {
	d     *DB
	usage *SpoolUsage
	limit int64
	// rows are those in Go, or nil once they are in the database.
	rows    [][]*s4qlpb.Value
	lookups []*rowLookup
	// count of the rows, and bytes of them and of the lookups.
	count, bytes int64
	spilled      bool
	c            *sqlite.Conn
	put          *sqlite.Stmt
	readers      []*RowReader
	closed       bool
}

// rowLookup finds the rows of a [RowTable] by the values of the columns at the positions.
type rowLookup struct {
	columns []int
	// found holds the places of the rows by the key of their values, or is nil for a table in the database.
	found map[string][]int
}

// NewRowTable with the rows in Go while they take at most limit bytes. What finds rows in Go comes on top, with a key of at most
// 64 bytes for each row and set of columns.
func (d *DB) NewRowTable(usage *SpoolUsage, limit int64) (*RowTable, error) {
	if err := d.Err(); err != nil {
		return nil, err
	}
	if usage == nil {
		usage = &SpoolUsage{}
	}
	usage.Used = true
	usage.tempBudget(d.options.SpoolLimit)
	return &RowTable{d: d, usage: usage, limit: limit}, nil
}

// rowKey of the values, which two rows share if their values are equal as SQLite compares them: a real with
// the value of an integer is that integer, and so are both signs of zero. It is false for a NULL, which
// equals nothing. A long key is its hash.
func rowKey(values []*s4qlpb.Value) (string, bool) {
	if slices.ContainsFunc(values, (*s4qlpb.Value).HasNull) {
		return "", false
	}
	return string(shortened(appendKey(nil, values))), true
}

// appendKey appends the key of the values to key: two have the same one if they are equal as in [rowKey], and a NULL
// has that of every other.
func appendKey(key []byte, values []*s4qlpb.Value) []byte {
	for _, v := range values {
		k := setValueOf(0, v)
		key = append(key, byte(k.kind))
		switch k.kind {
		case setNull:
		case setText:
			key = binary.AppendUvarint(key, uint64(len(k.data)))
			key = append(key, k.data...)
		case setBlob:
			key = binary.AppendUvarint(key, uint64(len(v.GetBlob())))
			key = append(key, v.GetBlob()...)
		default:
			key = binary.BigEndian.AppendUint64(key, k.bits)
		}
	}
	return key
}

// shortened gives the key of [appendKey], or for one over 64 bytes its hash, in its place.
func shortened(key []byte) []byte {
	if len(key) <= 64 {
		return key
	}
	sum := sha256.Sum256(key)
	return append(append(key[:0], '#'), sum[:]...)
}

// keyOf the row in the lookup, or false if a value of it is NULL.
func (l *rowLookup) keyOf(row []*s4qlpb.Value) (string, bool) {
	values := make([]*s4qlpb.Value, len(l.columns))
	for i, position := range l.columns {
		values[i] = row[position]
	}
	return rowKey(values)
}

// Count of the rows.
func (t *RowTable) Count() int64 { return t.count }

// Bytes that the table counts against the budget. Each row takes its encoded payload and eight bytes for its
// number, and, for each set of columns that a reader finds rows by, the key of its values and eight bytes more, unless one
// of them is NULL.
func (t *RowTable) Bytes() int64 { return t.bytes }

// Spilled reports whether the rows went to a temporary database.
func (t *RowTable) Spilled() bool { return t.spilled }

// Put the row after those before it. The table keeps a copy. One that the budget has no room for fails with
// [ErrSpoolLimit], and leaves the transaction alone.
func (t *RowTable) Put(ctx context.Context, row []*s4qlpb.Value) error {
	if err := t.d.Err(); err != nil {
		return err
	}
	if t.closed || t.readers != nil {
		return invalidf("a row for a row table that is read or closed")
	}
	n := rowSize(nil, row)
	const header = 16
	if n > maxLength-header {
		return fmt.Errorf("%w (single record exceeds %d bytes)", ErrSpoolLimit, maxLength)
	}
	if err := t.charge(n); err != nil {
		return err
	}
	if !t.spilled && t.bytes > t.limit {
		if err := t.spill(ctx); err != nil {
			return err
		}
	}
	if t.spilled {
		if err := t.insert(ctx, t.count, row); err != nil {
			return err
		}
	} else {
		t.rows = append(t.rows, owned(row))
	}
	t.count++
	t.usage.Rows++
	return nil
}

// owned gives a copy of the row that shares nothing with it: a value can be a small part of a long text or blob.
func owned(row []*s4qlpb.Value) []*s4qlpb.Value {
	out := make([]*s4qlpb.Value, len(row))
	for i, v := range row {
		if v.HasText() {
			out[i] = s4qlpb.Value_builder{Text: new(strings.Clone(v.GetText()))}.Build()
			continue
		}
		out[i] = proto.CloneOf(v)
	}
	return out
}

// charge n bytes to the budget.
func (t *RowTable) charge(n int64) error {
	if !t.usage.budget.Reserve(n) {
		return fmt.Errorf("%w (%d bytes)", ErrSpoolLimit, t.d.options.SpoolLimit)
	}
	t.bytes += n
	t.usage.Bytes += n
	return nil
}

// spill opens the database and moves the rows there, whose counts and reservations stay as they are.
func (t *RowTable) spill(ctx context.Context) error {
	c, err := sqlite.OpenTempVFS(t.d.path, t.d.options.VFS)
	if err != nil {
		return t.d.spoolError(ctx, err)
	}
	c.SetTempBudget(t.usage.budget)
	t.c, t.spilled = c, true
	// A failed statement discards the entire file. It never needs recovery, and the transaction never commits.
	for _, q := range []string{
		"pragma journal_mode = off", "pragma synchronous = off", "pragma cache_size = -2000", "begin",
		"create table held(seq integer primary key, body blob) strict",
		"create table found(lookup integer, key blob, seq integer, primary key(lookup, key, seq)) strict, without rowid",
	} {
		if err := c.Exec(q); err != nil {
			return t.fail(ctx, err)
		}
	}
	if t.put, err = c.Prepare("insert into held values (?, ?)"); err != nil {
		return t.fail(ctx, err)
	}
	rows := t.rows
	t.rows = nil
	for at, row := range rows {
		if err := t.insert(ctx, int64(at), row); err != nil {
			return err
		}
		rows[at] = nil
	}
	return nil
}

// insert the row at the place into the database.
func (t *RowTable) insert(ctx context.Context, at int64, row []*s4qlpb.Value) error {
	data, err := proto.Marshal(s4qlpb.Row_builder{Values: row}.Build())
	if err == nil {
		err = t.put.BindInt64(1, at)
	}
	if err == nil {
		err = t.put.BindBlob(2, data)
	}
	if err == nil {
		err = run(t.put)
	}
	if err != nil {
		return t.fail(ctx, err)
	}
	return nil
}

// lookup gives the number of that by the columns, which it makes if there is none.
func (t *RowTable) lookup(ctx context.Context, columns []int) (_ int, err error) {
	if i := slices.IndexFunc(t.lookups, func(l *rowLookup) bool { return slices.Equal(l.columns, columns) }); i >= 0 {
		return i, nil
	}
	defer func() {
		if err != nil {
			// A lookup of some of the rows would miss the others.
			_ = t.Close(ctx)
		}
	}()
	l := &rowLookup{columns: slices.Clone(columns)}
	if !t.spilled {
		l.found = map[string][]int{}
		for at, row := range t.rows {
			if ctx.Err() != nil {
				return 0, endedError(ctx)
			}
			key, ok := l.keyOf(row)
			if !ok {
				continue
			}
			if err := t.charge(int64(8 + len(key))); err != nil {
				return 0, err
			}
			l.found[key] = append(l.found[key], at)
		}
	} else if err := t.index(ctx, l, len(t.lookups)); err != nil {
		return 0, err
	}
	t.lookups = append(t.lookups, l)
	return len(t.lookups) - 1, nil
}

// index the rows in the database for the lookup l of the number.
func (t *RowTable) index(ctx context.Context, l *rowLookup, number int) error {
	all, err := t.c.Prepare("select body, seq from held order by seq")
	if err != nil {
		return t.fail(ctx, err)
	}
	put, err := t.c.Prepare("insert into found values (?, ?, ?)")
	if err != nil {
		return t.fail(ctx, errors.Join(err, all.Finalize()))
	}
	for err == nil {
		if ctx.Err() != nil {
			_, _ = all.Finalize(), put.Finalize()
			return endedError(ctx)
		}
		var ok bool
		if ok, err = all.Step(); err != nil || !ok {
			break
		}
		var row s4qlpb.Row
		if err = proto.Unmarshal(all.ColumnBlob(0), &row); err != nil {
			break
		}
		key, ok := l.keyOf(row.GetValues())
		if !ok {
			continue
		}
		if err := t.charge(int64(8 + len(key))); err != nil {
			_, _ = all.Finalize(), put.Finalize()
			return err
		}
		if err = put.BindInt64(1, int64(number)); err == nil {
			err = put.BindBlob(2, []byte(key))
		}
		if err == nil {
			err = put.BindInt64(3, all.ColumnInt64(1))
		}
		if err == nil {
			err = run(put)
		}
	}
	// A statement that failed gives its error again.
	if err = cmp.Or(err, errors.Join(all.Finalize(), put.Finalize())); err != nil {
		return t.fail(ctx, err)
	}
	return nil
}

// run the statement, which gives no row.
func run(s *sqlite.Stmt) error {
	if _, err := s.Step(); err != nil {
		return err
	}
	return s.Reset()
}

// fail closes the table and gives the error of its database.
func (t *RowTable) fail(ctx context.Context, err error) error {
	err = t.d.spoolError(ctx, err)
	_ = t.Close(ctx)
	return err
}

// RowReader reads the rows of a [RowTable], one loop or [RowCursor] at a time. Those of several readers can be open at once.
type RowReader struct {
	t *RowTable
	// lookup is the number of the lookup by which the reader finds rows, or -1 for one that gives all of them.
	lookup int
	next   *sqlite.Stmt
}

// Reader of the table, which finds rows by the values of the columns at the positions, or gives every row without
// one. The table takes no more rows after that.
func (t *RowTable) Reader(ctx context.Context, columns []int) (*RowReader, error) {
	if err := t.d.Err(); err != nil {
		return nil, err
	}
	if t.closed {
		return nil, invalidf("a reader of a closed row table")
	}
	r := &RowReader{t: t, lookup: -1}
	if len(columns) > 0 {
		var err error
		if r.lookup, err = t.lookup(ctx, columns); err != nil {
			return nil, err
		}
	}
	if t.spilled {
		q := "select body from held order by seq"
		if r.lookup >= 0 {
			q = "select body from found cross join held using(seq) where lookup = ? and key = ? order by found.seq"
		}
		var err error
		if r.next, err = t.c.Prepare(q); err != nil {
			return nil, t.fail(ctx, err)
		}
	}
	t.readers = append(t.readers, r)
	return r, nil
}

// Rows whose columns of the reader equal the values, as SQLite compares them, in the order of their arrival: none for
// values with a NULL. A reader without columns takes no values, and gives every row. The rows are read-only. It is a loop
// over a [RowCursor].
func (r *RowReader) Rows(ctx context.Context, values []*s4qlpb.Value) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		c := r.Cursor(ctx, values)
		defer c.Close()
		for {
			row, err := c.Next()
			if row == nil && err == nil || !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// Cursor over the rows of [RowReader.Rows], one for each call of [RowCursor.Next].
func (r *RowReader) Cursor(ctx context.Context, values []*s4qlpb.Value) *RowCursor {
	return &RowCursor{ctx: ctx, r: r, values: values}
}

// RowCursor gives the rows of a [RowReader] that have given values. The reader has one that is not closed at most. It is
// not safe for concurrent use.
type RowCursor struct {
	ctx    context.Context
	r      *RowReader
	values []*s4qlpb.Value
	// started is set by the first call of Next, and stepping while the statement of a table in the database is in use.
	started, stepping bool
	// rows of a table in Go that are left: those at the places, or all of them if places is nil.
	rows   [][]*s4qlpb.Value
	places []int
}

// Next row, or nil after the last. It is not called again after that or after an error.
func (c *RowCursor) Next() ([]*s4qlpb.Value, error) {
	if !c.started {
		c.started = true
		if err := c.start(); err != nil {
			return nil, err
		}
	}
	if c.stepping {
		return c.stored()
	}
	switch {
	case len(c.rows) == 0 || c.places != nil && len(c.places) == 0:
		return nil, nil
	case c.r.t.closed:
		return nil, invalidf("a read of a closed row table")
	case c.places != nil:
		row := c.rows[c.places[0]]
		c.places = c.places[1:]
		return row, nil
	}
	row := c.rows[0]
	c.rows = c.rows[1:]
	return row, nil
}

// start the read: find the places of the rows in Go, or bind the statement of the database.
func (c *RowCursor) start() error {
	r, t := c.r, c.r.t
	if err := t.d.Err(); err != nil {
		return err
	}
	if t.closed || r.lookup < 0 && c.values != nil || r.lookup >= 0 && len(c.values) != len(t.lookups[r.lookup].columns) {
		return invalidf("invalid read of a row table")
	}
	var key string
	if r.lookup >= 0 {
		var ok bool
		if key, ok = rowKey(c.values); !ok {
			return nil
		}
	}
	if r.next == nil {
		c.rows = t.rows
		if r.lookup >= 0 {
			if c.places = t.lookups[r.lookup].found[key]; c.places == nil {
				c.rows = nil
			}
		}
		return nil
	}
	c.stepping = true
	if r.lookup < 0 {
		return nil
	}
	err := r.next.BindInt64(1, int64(r.lookup))
	if err == nil {
		err = r.next.BindBlob(2, []byte(key))
	}
	if err != nil {
		return t.fail(c.ctx, err)
	}
	return nil
}

// stored gives the next row of the database.
func (c *RowCursor) stored() ([]*s4qlpb.Value, error) {
	r, t := c.r, c.r.t
	if err := t.d.Err(); err != nil {
		return nil, err
	}
	if r.next == nil {
		return nil, invalidf("a read of a closed row table")
	}
	ok, err := r.next.Step()
	if err != nil {
		return nil, t.fail(c.ctx, err)
	}
	if !ok {
		c.Close()
		return nil, nil
	}
	var row s4qlpb.Row
	if err := proto.Unmarshal(r.next.ColumnBlob(0), &row); err != nil {
		return nil, t.fail(c.ctx, err)
	}
	return row.GetValues(), nil
}

// Close the cursor, which frees its reader for the next one. Closing a closed cursor does nothing.
func (c *RowCursor) Close() {
	c.started, c.rows, c.places = true, nil, nil
	if c.stepping && c.r.next != nil {
		// A step before gave the error that this repeats.
		_ = c.r.next.Reset()
	}
	c.stepping = false
}

// Close the table, and give the bytes of its rows back to the budget of the statement.
func (t *RowTable) Close(ctx context.Context) error {
	if t.closed {
		return nil
	}
	t.closed, t.rows, t.lookups = true, nil, nil
	t.usage.budget.Reserve(-t.bytes)
	if t.c == nil {
		return nil
	}
	var err error
	if t.put != nil {
		err = t.put.Finalize()
		t.put = nil
	}
	for _, r := range t.readers {
		if r.next != nil {
			err = errors.Join(err, r.next.Finalize())
			r.next = nil
		}
	}
	err = errors.Join(err, t.c.Close())
	t.c = nil
	if err != nil {
		return t.d.spoolError(ctx, err)
	}
	return nil
}
