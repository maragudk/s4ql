package core

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// SpoolUsage counts the rows and logical bytes retained across all
// spools sharing one budget. Eviction releases the charge for that row.
type SpoolUsage struct {
	Used        bool
	Rows, Bytes int64
	budget      *sqlite.TempBudget
	// of is the usage of the statement for one of [SpoolUsage.Repeated], or nil, and rows and bytes are the
	// most that one run has retained, which that usage counts.
	of          *SpoolUsage
	rows, bytes int64
}

// Repeated gives a usage for the spools of a part of the statement that runs again and again, one run at a
// time. They share the budget of the statement, and one that closes gives the bytes of its rows back to it.
func (u *SpoolUsage) Repeated() *SpoolUsage { return &SpoolUsage{of: u} }

// EndRun of a usage of [SpoolUsage.Repeated], whose spools are closed. The usage of the statement counts the
// run that retained the most.
func (u *SpoolUsage) EndRun() {
	u.of.Used = u.of.Used || u.Used
	if more := u.Rows - u.rows; more > 0 {
		u.rows, u.of.Rows = u.Rows, u.of.Rows+more
	}
	if more := u.Bytes - u.bytes; more > 0 {
		u.bytes, u.of.Bytes = u.Bytes, u.of.Bytes+more
	}
	u.Rows, u.Bytes = 0, 0
}

type spoolKey struct{}

// Context carries this statement's budget through scans and writes.
// Each statement gets a fresh [SpoolUsage].
func (u *SpoolUsage) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, spoolKey{}, u)
}

// SortBytes is the peak size of the statement's live SQLite sorter and
// transient files. Logical bytes of the spools are separate.
func (u *SpoolUsage) SortBytes() int64 {
	if u.budget == nil {
		return 0
	}
	return u.budget.Peak()
}

func (u *SpoolUsage) tempBudget(limit int64) *sqlite.TempBudget {
	switch {
	case u.budget != nil:
	case u.of != nil:
		u.budget = u.of.tempBudget(limit)
	default:
		u.budget = sqlite.NewTempBudget(limit - u.Bytes)
	}
	return u.budget
}

// enterBudget and leaveBudget bracket a call on an active transaction.
// A scan may yield to another call. Commit, rollback, and replay never
// install a limit. Direct calls without a statement share the connection's
// fallback budget while their files are open.
func (c *conn) enterBudget(ctx context.Context) {
	b := c.fallback
	if u, ok := ctx.Value(spoolKey{}).(*SpoolUsage); ok && !c.bugs.spoolSeparateSorter {
		b = u.tempBudget(c.spoolLimit)
	}
	c.pushBudget(b)
}

func (c *conn) pushBudget(b *sqlite.TempBudget) {
	c.budgets = append(c.budgets, c.c.SetTempBudget(b))
}

func (c *conn) leaveBudget() {
	i := len(c.budgets) - 1
	c.c.SetTempBudget(c.budgets[i])
	c.budgets[i] = nil
	c.budgets = c.budgets[:i]
}

// ReadSpool orders a statement's rows on its own connection, or in Go while they are few: see
// [DB.NewBufferedReadSpool]. Put every row
// before the first Next. The owner must close it, also on early return.
type ReadSpool struct {
	usage           *SpoolUsage
	d               *DB
	c               *sqlite.Conn
	put, next       *sqlite.Stmt
	evict, held     *sqlite.Stmt
	last            *sqlite.Stmt
	body, replace   *sqlite.Stmt
	prepareEviction func() error
	sequence        int64
	// scan reads the rows in their order, and reverse is the ORDER BY that begins with the last of them.
	scan, reverse string
	keys          int
	rows, bytes   int64
	// returning is whether the spool is one of [DB.NewReturningSpool], and sealed whether
	// [ReadSpool.SealReturning] has finished it.
	returning, sealed bool
	// buffer holds the rows in Go, and is nil once they are in the database.
	buffer *spoolBuffer
}

// MaxSpoolKeys allows two columns per term, a sequence number, and the
// result row, under SQLite's limit of 2000 columns.
const MaxSpoolKeys = 999

// NewReadSpool opens a private temporary database beside the cache. Each true entry
// orders the corresponding key descending. Equal keys keep insertion order.
func (d *DB) NewReadSpool(ctx context.Context, descending []bool, usage *SpoolUsage) (*ReadSpool, error) {
	s, err := d.newReadSpool(descending, usage)
	if err != nil {
		return nil, err
	}
	if err := s.open(ctx, descending); err != nil {
		return nil, err
	}
	return s, nil
}

func (d *DB) newReadSpool(descending []bool, usage *SpoolUsage) (*ReadSpool, error) {
	if len(descending) > MaxSpoolKeys {
		return nil, invalidf("too many sort keys")
	}
	if err := d.Err(); err != nil {
		return nil, err
	}
	// The planted bug gives a second spool a budget of its own.
	if usage == nil || d.bugs.spoolSeparate && usage.Used {
		usage = &SpoolUsage{}
	}
	usage.Used = true
	usage.tempBudget(d.options.SpoolLimit)
	return &ReadSpool{usage: usage, d: d, keys: len(descending)}, nil
}

// open the database of the spool, and prepare it for its rows.
func (s *ReadSpool) open(ctx context.Context, descending []bool) error {
	c, err := sqlite.OpenTempVFS(s.d.path, s.d.options.VFS)
	if err != nil {
		return s.d.spoolError(ctx, err)
	}
	c.SetTempBudget(s.usage.budget)
	s.c = c
	if err := s.setup(descending); err != nil {
		return s.fail(ctx, err)
	}
	return nil
}

func (s *ReadSpool) setup(descending []bool) error {
	// A failed statement discards the entire file. It never needs recovery.
	for _, q := range []string{"pragma journal_mode = off", "pragma synchronous = off", "pragma cache_size = -2000", "begin"} {
		if err := s.c.Exec(q); err != nil {
			return err
		}
	}
	// The planted bug discards directions after the first term.
	descending = slices.Clone(descending)
	if s.d.bugs.spoolFirstDirection && len(descending) > 1 {
		clear(descending[1:])
	}
	var cols, order, names, reverse []string
	for i, desc := range descending {
		// A WITHOUT ROWID key cannot hold NULL. A presence bit puts NULL
		// before every other class, and ANY preserves the storage class.
		dir := ""
		if desc {
			dir = " desc"
		}
		names = append(names, fmt.Sprintf("p%d,k%d", i, i))
		rev := " desc"
		if desc {
			rev = ""
		}
		reverse = append(reverse, fmt.Sprintf("p%d%s,k%d%s", i, rev, i, rev))
		cols = append(cols, fmt.Sprintf("p%d integer,k%d any", i, i))
		order = append(order, fmt.Sprintf("p%d%s,k%d%s", i, dir, i, dir))
	}

	cols = append(cols, "seq integer,body blob")
	seq := "seq"
	if s.d.bugs.spoolReverseTies {
		// The planted bug breaks full ties in reverse insertion order.
		seq = "seq desc"
	}
	by := strings.Join(append(order, seq), ",")
	if err := s.c.Exec("create table spool(" + strings.Join(cols, ",") + ",primary key(" + by + ")) strict, without rowid"); err != nil {
		return err
	}
	if s.reverse = strings.Join(append(reverse, "seq desc"), ","); len(reverse) > 31 {
		s.reverse = strings.Join(reverse[:31], ",")
	}
	if s.d.bugs.spoolEvictBest {
		// The planted bug selects the first retained row for eviction.
		s.reverse = by
	}
	// Compare with the last key in the same B-tree. A tie keeps the
	// earlier row. Return the sizes of the evicted fields so the budget
	// need not store another copy of a key or read its payload into Go.
	s.prepareEviction = func() error {
		var compare strings.Builder
		sizes := []string{"length(body)"}
		compare.WriteString("case")
		for i, desc := range descending {
			op := ">"
			if desc {
				op = "<"
			}
			args := fmt.Sprintf("(?%d,?%d)", 2*i+1, 2*i+2)
			pair := "(" + names[i] + ")"
			evict := fmt.Sprintf("%s %s %s", pair, op, args)
			if i > 0 && s.d.bugs.spoolFirstTerm {
				// The planted bug keeps the last row at a tie on the first term.
				evict = "0"
			}
			fmt.Fprintf(&compare, " when %s != %s then %s", pair, args, evict)
			sizes = append(sizes, fmt.Sprintf("case when typeof(k%d) in ('text','blob') then octet_length(k%d) else 8 end", i, i))
		}
		compare.WriteString(" else 0 end")
		// SQLite plans the equality lookup recursively, one frame per
		// primary key column. A wide key overflows the WebAssembly stack.
		// There, seek by the same prefix as the scan and check seq, which
		// is unique even among rows that tie on every sort key.
		lookup := names
		if runtime.GOARCH == "wasm" && len(lookup) > 31 {
			lookup = lookup[:31:31]
		}
		fields := strings.Join(append(lookup, "seq"), ",")
		var err error
		s.evict, err = s.c.Prepare("delete from spool where (" + fields + ")=(select " + fields + " from spool order by " + s.reverse + " limit 1) and " + compare.String() + " returning " + strings.Join(sizes, ","))
		return err
	}
	// SQLite cannot match more than 63 ORDER BY terms against an
	// index. The only possible scan of this private WITHOUT ROWID
	// table is its primary B-tree. Request its forward direction
	// with a prefix for wide keys so the sorter never runs.
	if len(order) > 31 {
		by = strings.Join(order[:31], ",")
	}
	s.scan = "select body from spool order by " + by
	var err error
	s.put, err = s.c.Prepare("insert into spool values (" + strings.Repeat("?,", 2*s.keys+1) + "?)")
	return err
}

// Rows retained in the spool.
func (s *ReadSpool) Rows() int64 { return s.rows }

// Bytes retained in the spool. Each key takes one presence byte and
// its text or blob length, or eight bytes for numbers and NULL. Each
// row adds its eight-byte sequence number and its encoded payload.
func (s *ReadSpool) Bytes() int64 { return s.bytes }

// rowSize is what [ReadSpool.Bytes] counts for a row.
func rowSize(key, row []*s4qlpb.Value) int64 {
	n := 8 + encodedSize(row)
	for _, v := range key {
		n++
		switch {
		case v.HasText():
			n += int64(len(v.GetText()))
		case v.HasBlob():
			n += int64(len(v.GetBlob()))
		default:
			n += 8
		}
	}
	return n
}

// encodedSize is the size of the encoded [s4qlpb.Row] of the values. It reads them alone, since the size that the
// message computes of itself takes longer than to keep a row of numbers.
func encodedSize(row []*s4qlpb.Value) int64 {
	var n int64
	for _, v := range row {
		size := 0
		// The number of each field takes one byte.
		switch v.WhichKind() {
		case s4qlpb.Value_Integer_case:
			size = 1 + protowire.SizeVarint(protowire.EncodeZigZag(v.GetInteger()))
		case s4qlpb.Value_Real_case:
			if size = 9; v.GetReal() == 0 {
				// The encoding keeps the fields that the message does not know, which no value but a zero may have.
				size += len(v.ProtoReflect().GetUnknown())
			}
		case s4qlpb.Value_Text_case:
			size = 1 + protowire.SizeBytes(len(v.GetText()))
		case s4qlpb.Value_Blob_case:
			size = 1 + protowire.SizeBytes(len(v.GetBlob()))
		case s4qlpb.Value_Null_case:
			size = 2
		}
		n += int64(1 + protowire.SizeBytes(size))
	}
	return n
}

// release the counts and the reservation of a row of n bytes.
func (s *ReadSpool) release(n int64) {
	s.rows--
	s.bytes -= n
	s.usage.Rows--
	s.usage.Bytes -= n
	if s.buffer != nil && s.uncharged() {
		return
	}
	switch {
	case s.d.bugs.spoolKeepCharge:
		// The planted bug keeps the charge of an evicted row.
		n = 0
	case s.d.bugs.spoolDoubleRelease:
		// The planted bug frees it twice.
		n *= 2
	}
	s.usage.budget.Reserve(-n)
}

// uncharged is whether a planted bug keeps the rows out of the budget while they are in Go. The move
// to the database charges them.
func (s *ReadSpool) uncharged() bool {
	if s.returning {
		return s.d.bugs.returningUncharged
	}
	return s.d.bugs.sortUncharged
}

func (s *ReadSpool) key(key []*s4qlpb.Value) []any {
	args := make([]any, 0, len(key)*2+1)
	for _, v := range key {
		if v.HasNull() {
			args = append(args, int64(0), int64(0))
		} else {
			args = append(args, int64(1), v)
		}
	}
	return append(args, s.sequence)
}

// checkSize reserves room under SQLite's hard record limit too. Each
// key type and the payload type need at most five header bytes, the
// sequence type one, and the header length two. The presence flags
// already count one byte each (SQLite stores 0 and 1 in the header).
func (s *ReadSpool) checkSize(ctx context.Context, n int64) error {
	limit := s.d.options.SpoolLimit
	free := s.uncharged() && s.buffer != nil && s.bytes+n <= s.buffer.limit
	if n <= maxLength-int64(5*s.keys+8) && (free || s.usage.budget.Reserve(n)) {
		return nil
	}
	if err := s.Close(ctx); err != nil {
		return err
	}
	if n <= maxLength-int64(5*s.keys+8) {
		return fmt.Errorf("%w (%d bytes)", ErrSpoolLimit, limit)
	}
	return fmt.Errorf("%w (single record exceeds %d bytes)", ErrSpoolLimit, maxLength)
}

// KeyLimit bounds the bytes of a text or blob as the key of the next row: [ReadSpool.Put] refuses one
// of that many bytes, and may refuse a shorter one, since the row takes more than its key. n is that of [ReadSpool.Candidate], or
// 0 without it. A full spool counts the bytes that it holds as room, since it can evict a row, so its
// limit is also longer than every key that it holds.
func (s *ReadSpool) KeyLimit(n int64) int64 {
	left := s.usage.budget.Remaining()
	if n > 0 && s.rows >= n {
		left += s.bytes
	}
	return min(left, maxLength)
}

// Candidate makes room for key among the first n rows seen so far,
// evicting the last row if necessary. Call [ReadSpool.Put] only on true.
func (s *ReadSpool) Candidate(ctx context.Context, key []*s4qlpb.Value, n int64) (bool, error) {
	if err := s.d.Err(); err != nil {
		return false, err
	}
	if n <= 0 || len(key) != s.keys || !s.writable() {
		return false, invalidf("invalid read spool candidate")
	}
	if s.rows < n {
		return true, nil
	}
	if s.keys == 0 {
		return false, nil
	}
	if s.buffer != nil {
		return s.candidateBuffered(ctx, key)
	}
	if s.evict == nil {
		if err := s.prepareEviction(); err != nil {
			return false, s.fail(ctx, err)
		}
	}
	args := s.key(key)
	if err := bind(s.evict, args[:len(args)-1]...); err != nil {
		return false, s.fail(ctx, err)
	}
	keep, err := s.evict.Step()
	if err != nil {
		return false, s.fail(ctx, err)
	}
	if keep {
		size := int64(8+s.keys) + s.evict.ColumnInt64(0)
		for i := range s.keys {
			size += s.evict.ColumnInt64(i + 1)
		}
		s.release(size)
	}
	if err := s.evict.Reset(); err != nil {
		return false, s.fail(ctx, err)
	}
	return keep, nil
}

// Last gives the row that [ReadSpool.Candidate] would evict, the last of those in the spool, or nil for an empty one.
// It must not be changed.
func (s *ReadSpool) Last(ctx context.Context) ([]*s4qlpb.Value, error) {
	if err := s.d.Err(); err != nil {
		return nil, err
	}
	if s.returning || !s.writable() {
		return nil, invalidf("invalid read of the last row of a read spool")
	}
	if s.rows == 0 {
		return nil, nil
	}
	if b := s.buffer; b != nil {
		b.init()
		if b.err != nil {
			_ = s.Close(ctx)
			return nil, b.err
		}
		return b.rows[0].body, nil
	}
	if s.last == nil {
		var err error
		if s.last, err = s.c.Prepare("select body from spool order by " + s.reverse + " limit 1"); err != nil {
			return nil, s.fail(ctx, err)
		}
	}
	if _, err := s.last.Step(); err != nil {
		return nil, s.fail(ctx, err)
	}
	row, err := s.decode(ctx, s.last.ColumnBlob(0))
	if err != nil {
		return nil, err
	}
	if err := s.last.Reset(); err != nil {
		return nil, s.fail(ctx, err)
	}
	return row, nil
}

// Held reports whether the spool holds a row of the key. Two NULLs are equal, and so are an integer and
// a real of one value and the two zeros.
func (s *ReadSpool) Held(ctx context.Context, key []*s4qlpb.Value) (bool, error) {
	if err := s.d.Err(); err != nil {
		return false, err
	}
	if s.returning || len(key) != s.keys || !s.writable() {
		return false, invalidf("invalid read spool lookup")
	}
	if s.keys == 0 || s.rows == 0 {
		return s.rows > 0, nil
	}
	if s.buffer != nil {
		_, ok := s.buffer.find(key)
		return ok, nil
	}
	if s.held == nil {
		var err error
		if s.held, err = s.c.Prepare("select 1 from spool where " + s.lookup() + " limit 1"); err != nil {
			return false, s.fail(ctx, err)
		}
	}
	args := s.key(key)
	err := bind(s.held, args[:len(args)-1]...)
	var ok bool
	if err == nil {
		ok, err = s.held.Step()
	}
	if err == nil {
		err = s.held.Reset()
	}
	if err != nil {
		return false, s.fail(ctx, err)
	}
	return ok, nil
}

// lookup is the condition for the rows of a key, whose values are the first parameters.
func (s *ReadSpool) lookup() string {
	// Seek by a prefix of a wide key where the stack is small, as the
	// eviction does, and compare the terms after it without the index.
	seek := s.keys
	if runtime.GOARCH == "wasm" && seek > 31 {
		seek = 31
	}
	var names, args, rest, restArgs []string
	for i := range s.keys {
		value := fmt.Sprintf("?%d,?%d", 2*i+1, 2*i+2)
		if i < seek {
			names, args = append(names, fmt.Sprintf("p%d,k%d", i, i)), append(args, value)
		} else {
			rest, restArgs = append(rest, fmt.Sprintf("+p%d,+k%d", i, i)), append(restArgs, value)
		}
	}
	where := "(" + strings.Join(names, ",") + ")=(" + strings.Join(args, ",") + ")"
	if rest != nil {
		where += " and (" + strings.Join(rest, ",") + ")=(" + strings.Join(restArgs, ",") + ")"
	}
	return where
}

// Replace the first row that the spool holds for the key, as [ReadSpool.Held] finds it, by the one that by gives for
// it, unless that is nil. It takes no fewer bytes, and the counts get those that it has more. The row keeps its key and its place.
func (s *ReadSpool) Replace(ctx context.Context, key []*s4qlpb.Value, by func(held []*s4qlpb.Value) []*s4qlpb.Value) error {
	if err := s.d.Err(); err != nil {
		return err
	}
	if s.returning || len(key) != s.keys || s.keys == 0 || !s.writable() {
		return invalidf("invalid read spool lookup")
	}
	if s.buffer != nil {
		return s.replaceBuffered(ctx, key, by)
	}
	if s.body == nil {
		var err error
		if s.body, err = s.c.Prepare("select seq, body from spool where " + s.lookup() + " order by seq limit 1"); err != nil {
			return s.fail(ctx, err)
		}
		update := fmt.Sprintf("update spool set body = ?%d where %s and seq = ?%d", 2*s.keys+2, s.lookup(), 2*s.keys+1)
		if s.replace, err = s.c.Prepare(update); err != nil {
			return s.fail(ctx, err)
		}
	}
	args := s.key(key)
	sequence := len(args) - 1
	err := bind(s.body, args[:sequence]...)
	found := false
	if err == nil {
		found, err = s.body.Step()
	}
	if err != nil {
		return s.fail(ctx, err)
	}
	var held []*s4qlpb.Value
	if found {
		args[sequence] = s.body.ColumnInt64(0)
		if held, err = s.decode(ctx, s.body.ColumnBlob(1)); err != nil {
			return err
		}
	}
	if err := s.body.Reset(); err != nil {
		return s.fail(ctx, err)
	}
	if !found {
		return invalidf("no row of the read spool to replace")
	}
	row, err := s.replacement(ctx, held, by)
	if err != nil || row == nil {
		return err
	}
	data, err := proto.Marshal(s4qlpb.Row_builder{Values: row}.Build())
	if err != nil {
		return s.fail(ctx, err)
	}
	if err = bind(s.replace, args...); err == nil {
		err = s.replace.BindBlob(len(args)+1, data)
	}
	if err == nil {
		_, err = s.replace.Step()
	}
	if err == nil {
		err = s.replace.Reset()
	}
	if err != nil {
		return s.fail(ctx, err)
	}
	return nil
}

// replacement gives the row that by gives for the row held, or nil, and counts the bytes that it has more.
func (s *ReadSpool) replacement(ctx context.Context, held []*s4qlpb.Value, by func(held []*s4qlpb.Value) []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	size := rowSize(nil, held)
	row := by(held)
	if row == nil {
		return nil, nil
	}
	more := rowSize(nil, row) - size
	if more < 0 {
		return nil, invalidf("a row of %v bytes for one of %v in the read spool", size+more, size)
	}
	if err := s.checkSize(ctx, more); err != nil {
		return nil, err
	}
	s.bytes += more
	s.usage.Bytes += more
	return row, nil
}

// writable reports whether the spool takes rows: until the first Next or [ReadSpool.SealReturning],
// and until it is closed.
func (s *ReadSpool) writable() bool {
	return s.put != nil || s.buffer != nil && !s.buffer.sorted
}

// Put a row in the spool. A row over the limit fails with [ErrSpoolLimit]
// and leaves the transaction alone.
func (s *ReadSpool) Put(ctx context.Context, key, row []*s4qlpb.Value) error {
	if err := s.d.Err(); err != nil {
		return err
	}
	if len(key) != s.keys || !s.writable() {
		return invalidf("invalid read spool insert")
	}
	n := rowSize(key, row)
	if err := s.checkSize(ctx, n); err != nil {
		return err
	}
	buffered, err := s.putBuffered(ctx, key, row, n)
	if err == nil && !buffered {
		err = s.insert(ctx, key, row)
	}
	if err != nil {
		s.usage.budget.Reserve(-n)
		return err
	}
	s.rows++
	s.bytes += n
	s.usage.Rows++
	s.usage.Bytes += n
	return nil
}

// insert a row into the database, after every row before it.
func (s *ReadSpool) insert(ctx context.Context, key, row []*s4qlpb.Value) error {
	data, err := proto.Marshal(s4qlpb.Row_builder{Values: row}.Build())
	if err != nil {
		return s.fail(ctx, err)
	}
	return s.insertEncoded(ctx, key, data)
}

// insertEncoded is [ReadSpool.insert] with the row encoded.
func (s *ReadSpool) insertEncoded(ctx context.Context, key []*s4qlpb.Value, data []byte) error {
	err := bind(s.put, s.key(key)...)
	if err == nil {
		err = s.put.BindBlob(2*s.keys+2, data)
	}
	if err == nil {
		_, err = s.put.Step()
	}
	if err == nil {
		err = s.put.Reset()
	}
	if err != nil {
		return s.fail(ctx, err)
	}
	s.sequence++
	return nil
}

// SealReturning finishes the spool of [DB.NewReturningSpool], which takes no more rows. From then
// on [ReadSpool.Next] gives them in the order of their Puts, also once the instance has stopped or closed.
func (s *ReadSpool) SealReturning(ctx context.Context) error {
	if !s.returning || !s.writable() {
		return invalidf("invalid returning spool")
	}
	if s.buffer != nil {
		s.buffer.seal()
	} else if err := s.prepareScan(ctx); err != nil {
		return err
	}
	s.sealed = true
	return nil
}

func (s *ReadSpool) prepareScan(ctx context.Context) error {
	err := s.finalizeWriters()
	if err == nil {
		err = s.c.Exec("commit")
	}
	if err == nil {
		err = s.c.Exec("pragma shrink_memory")
	}
	if err == nil {
		s.next, err = s.c.Prepare(s.scan)
	}
	if err != nil {
		return s.fail(ctx, err)
	}
	return nil
}

// Next gives one row, or nil at the end.
func (s *ReadSpool) Next(ctx context.Context) ([]*s4qlpb.Value, error) {
	if !s.sealed {
		if err := s.d.Err(); err != nil {
			return nil, err
		}
		if s.returning && s.writable() {
			return nil, invalidf("a read of a returning spool that is not sealed")
		}
	}
	if s.put != nil {
		if err := s.prepareScan(ctx); err != nil {
			return nil, err
		}
	}
	if s.next == nil {
		return s.nextBuffered(ctx)
	}
	ok, err := s.next.Step()
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	if !ok {
		return nil, s.Close(ctx)
	}
	return s.decode(ctx, s.next.ColumnBlob(0))
}

func (s *ReadSpool) decode(ctx context.Context, data []byte) ([]*s4qlpb.Value, error) {
	var row s4qlpb.Row
	if err := proto.Unmarshal(data, &row); err != nil {
		return nil, s.fail(ctx, err)
	}
	if row.GetValues() == nil {
		return []*s4qlpb.Value{}, nil
	}
	return row.GetValues(), nil
}

func (s *ReadSpool) fail(ctx context.Context, err error) error {
	err = s.d.spoolError(ctx, err)
	_ = s.Close(ctx)
	return err
}

// finalizeWriters releases the statements of the writes and their bound values before
// the scan or on an early close.
func (s *ReadSpool) finalizeWriters() error {
	var err error
	if s.put != nil {
		err = s.put.Finalize()
		s.put = nil
	}
	if s.evict != nil {
		err = errors.Join(err, s.evict.Finalize())
		s.evict = nil
	}
	if s.last != nil {
		err = errors.Join(err, s.last.Finalize())
		s.last = nil
	}
	if s.held != nil {
		err = errors.Join(err, s.held.Finalize())
		s.held = nil
	}
	if s.body != nil {
		err = errors.Join(err, s.body.Finalize())
		s.body = nil
	}
	if s.replace != nil {
		err = errors.Join(err, s.replace.Finalize())
		s.replace = nil
	}
	s.prepareEviction = nil
	return err
}

// Close the connection, also after a partial scan. A spool of [SpoolUsage.Repeated] gives its bytes back.
func (s *ReadSpool) Close(ctx context.Context) error {
	if s.usage.of != nil {
		if s.buffer == nil || !s.uncharged() {
			s.usage.budget.Reserve(-s.bytes)
		}
		s.bytes = 0
	}
	s.buffer = nil
	if s.c == nil {
		return nil
	}
	err := s.finalizeWriters()
	if s.next != nil {
		err = errors.Join(err, s.next.Finalize())
		s.next = nil
	}
	err = errors.Join(err, s.c.Close())
	s.c = nil
	if err != nil {
		return s.d.spoolError(ctx, err)
	}
	return nil
}
