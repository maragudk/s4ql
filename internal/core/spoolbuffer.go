package core

import (
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// spoolBuffer holds the rows of a [ReadSpool] in Go until their bytes pass its limit.
type spoolBuffer struct {
	limit      int64
	descending []bool
	compare    func(a, b *s4qlpb.Value) (int, error)
	rows       []bufferedRow
	// encoded holds the rows of a spool of [DB.NewReturningSpool] in place of rows, in the order of
	// their arrival until the seal.
	encoded [][]byte
	// heaped is whether rows is a heap with the last row of the order at its root, for
	// [ReadSpool.Candidate]. Until then the rows are in the order of their arrival.
	heaped bool
	// sorted is whether rows or encoded are the rows still to give, in order.
	sorted bool
	// index holds the place in rows of the first row of each key, by [spoolBuffer.id]. It is nil until the first
	// [ReadSpool.Held] or [ReadSpool.Replace], and again once the rows are sorted.
	index map[string]int
	// scratch is for the next key of index.
	scratch []byte
	// err is the first error of compare.
	err error
	// bugs of the planted faults of the order, which the database has too.
	bugs *bugs
}

// bufferedRow is a row with its key, its number in the order of arrival, and the bytes that it is
// charged at.
type bufferedRow struct {
	key, body       []*s4qlpb.Value
	sequence, bytes int64
	// id of the key in the index of the buffer, or empty without one.
	id string
}

// NewBufferedReadSpool is [DB.NewReadSpool] with the rows in Go while they take at most limit bytes,
// as [ReadSpool.Bytes] counts them. The first row that passes the limit moves them all to the
// temporary database, which the spool opens then. The budget, the counts, and the order of the rows
// are the same on both sides of the limit. The spool keeps the slices that Put is given. What finds the row of a key in Go
// comes on top of the limit, with at most 64 bytes of a key for each row.
//
// The spool compares two values of a term in Go with compare, ascending and with NULL first. The
// order is that of the database if compare agrees with SQLite, or fails where it cannot tell: an error
// of compare fails the spool.
func (d *DB) NewBufferedReadSpool(ctx context.Context, descending []bool, usage *SpoolUsage, limit int64, compare func(a, b *s4qlpb.Value) (int, error)) (*ReadSpool, error) {
	if limit <= 0 {
		return d.NewReadSpool(ctx, descending, usage)
	}
	s, err := d.newReadSpool(descending, usage)
	if err != nil {
		return nil, err
	}
	s.buffer = &spoolBuffer{limit: limit, descending: slices.Clone(descending), compare: compare, bugs: &d.bugs}
	return s, nil
}

// NewReturningSpool is a keyless [DB.NewBufferedReadSpool] for rows that can stay for long before they
// are read: it keeps them encoded, which takes a fraction of the memory of their values.
// It opens the database at the first row that passes limit, also for a limit of 0.
// [ReadSpool.SealReturning] comes between the last Put and the first Next.
func (d *DB) NewReturningSpool(usage *SpoolUsage, limit int64) (*ReadSpool, error) {
	s, err := d.newReadSpool(nil, usage)
	if err != nil {
		return nil, err
	}
	s.returning, s.buffer = true, &spoolBuffer{limit: limit, bugs: &d.bugs}
	return s, nil
}

// putBuffered adds a row of n bytes to the buffer, and reports whether it did. A row that passes the
// limit moves the rows before it to the database, where the caller inserts it too.
func (s *ReadSpool) putBuffered(ctx context.Context, key, body []*s4qlpb.Value, n int64) (bool, error) {
	b := s.buffer
	if b == nil {
		return false, nil
	}
	if s.bytes+n > b.limit {
		return false, s.spill(ctx)
	}
	if s.returning {
		data, err := proto.Marshal(s4qlpb.Row_builder{Values: body}.Build())
		if err != nil {
			return false, s.fail(ctx, err)
		}
		b.encoded = append(b.encoded, data)
		return true, nil
	}
	row := bufferedRow{key: key, body: body, sequence: s.sequence, bytes: n}
	s.sequence++
	if b.index != nil {
		row.id = string(b.id(key))
	}
	if b.heaped {
		heap.Push(b, row)
	} else {
		b.push(row)
	}
	if b.err != nil {
		_ = s.Close(ctx)
	}
	return true, b.err
}

// spill opens the database and moves the rows of the buffer there, in the order of their arrival,
// which breaks ties. Their counts and reservations stay as they are.
func (s *ReadSpool) spill(ctx context.Context) error {
	b := s.buffer
	s.buffer = nil
	// The planted bugs charge the rows only now.
	if s.uncharged() && !s.usage.budget.Reserve(s.bytes) {
		return ErrSpoolLimit
	}
	if err := s.open(ctx, b.descending); err != nil {
		return err
	}
	if b.heaped {
		slices.SortFunc(b.rows, func(x, y bufferedRow) int { return cmp.Compare(x.sequence, y.sequence) })
	}
	for i, row := range b.rows {
		times := 1
		switch {
		case i == 0 && b.bugs.spoolSpillLoses:
			// The planted bug forgets the first row.
			times = 0
		case i == 0 && b.bugs.spoolSpillTwice:
			// The planted bug moves it twice.
			times = 2
		}
		for range times {
			if err := s.insert(ctx, row.key, row.body); err != nil {
				return err
			}
		}
		b.rows[i] = bufferedRow{}
	}
	for i, data := range b.encoded {
		if err := s.insertEncoded(ctx, nil, data); err != nil {
			return err
		}
		b.encoded[i] = nil
	}
	return nil
}

// id of the key in the index, which two keys share if the database finds the one by the other. It is valid until the next
// call.
func (b *spoolBuffer) id(key []*s4qlpb.Value) []byte {
	if cap(b.scratch) > 4<<10 {
		// One long value is not worth its bytes until the spool closes.
		b.scratch = nil
	}
	b.scratch = appendKey(b.scratch[:0], key)
	switch {
	case b.bugs.spoolHeldBits:
		// The planted bug tells equal numbers apart by their bits.
		for _, v := range key {
			b.scratch = append(b.scratch, byte(v.WhichKind()))
			b.scratch = binary.BigEndian.AppendUint64(b.scratch, math.Float64bits(v.GetReal()))
		}
	case b.bugs.spoolHeldHash:
		// The planted bug takes two keys for equal by a short hash alone.
		sum := sha256.Sum256(b.scratch)
		b.scratch = append(b.scratch[:0], sum[0]%16)
	}
	b.scratch = shortened(b.scratch)
	return b.scratch
}

// find the place in rows of the first row of the key.
func (b *spoolBuffer) find(key []*s4qlpb.Value) (int, bool) {
	if b.index == nil {
		b.index = map[string]int{}
		for i := range b.rows {
			b.rows[i].id = string(b.id(b.rows[i].key))
			if first, ok := b.index[b.rows[i].id]; !ok || b.rows[i].sequence < b.rows[first].sequence {
				b.index[b.rows[i].id] = i
			}
		}
	}
	i, ok := b.index[string(b.id(key))]
	return i, ok
}

// replaceBuffered is [ReadSpool.Replace] for the rows in Go.
func (s *ReadSpool) replaceBuffered(ctx context.Context, key []*s4qlpb.Value, by func(held []*s4qlpb.Value) []*s4qlpb.Value) error {
	b := s.buffer
	i, ok := b.find(key)
	if !ok {
		return invalidf("no row of the read spool to replace")
	}
	before := s.bytes
	// The row can be the slice of its key too, which stays as it is.
	row, err := s.replacement(ctx, slices.Clone(b.rows[i].body), by)
	if err != nil || row == nil {
		return err
	}
	b.rows[i].body = row
	b.rows[i].bytes += s.bytes - before
	if s.bytes > b.limit {
		return s.spill(ctx)
	}
	return nil
}

// seal the encoded rows, in the order in which [ReadSpool.Next] gives them from then on.
func (b *spoolBuffer) seal() {
	b.sorted = true
	// The planted bug gives the rows, which all tie, in reverse insertion order.
	if b.bugs.spoolReverseTies {
		slices.Reverse(b.encoded)
	}
}

// init makes the rows a heap, whose root is the last of them.
func (b *spoolBuffer) init() {
	if !b.heaped {
		heap.Init(b)
		b.heaped = true
	}
}

// candidateBuffered is [ReadSpool.Candidate] for a buffer that is full.
func (s *ReadSpool) candidateBuffered(ctx context.Context, key []*s4qlpb.Value) (bool, error) {
	b := s.buffer
	b.init()
	// A tie keeps the earlier row, since the candidate would come after it.
	candidate, terms := bufferedRow{key: key, sequence: s.sequence}, len(b.descending)
	if b.bugs.spoolFirstTerm {
		// The planted bug keeps the last row at a tie on the first term.
		terms = 1
	}
	keep := b.orderBy(terms, candidate, b.rows[0]) < 0
	if keep && b.err == nil {
		s.release(heap.Pop(b).(bufferedRow).bytes)
	}
	if b.err != nil {
		_ = s.Close(ctx)
		return false, b.err
	}
	return keep, nil
}

// nextBuffered is [ReadSpool.Next] for a spool without a scan of the database.
func (s *ReadSpool) nextBuffered(ctx context.Context) ([]*s4qlpb.Value, error) {
	b := s.buffer
	if b == nil {
		return nil, nil
	}
	if s.returning {
		if len(b.encoded) == 0 {
			return nil, s.Close(ctx)
		}
		data := b.encoded[0]
		b.encoded[0] = nil
		b.encoded = b.encoded[1:]
		return s.decode(ctx, data)
	}
	if !b.sorted {
		b.sorted, b.index = true, nil
		slices.SortFunc(b.rows, b.order)
		if b.err != nil {
			_ = s.Close(ctx)
			return nil, b.err
		}
	}
	if len(b.rows) == 0 {
		return nil, s.Close(ctx)
	}
	row := b.rows[0].body
	b.rows[0] = bufferedRow{}
	b.rows = b.rows[1:]
	if row == nil {
		return []*s4qlpb.Value{}, nil
	}
	return row, nil
}

// order of two rows by their keys, and then by their arrival.
func (b *spoolBuffer) order(x, y bufferedRow) int {
	return b.orderBy(len(b.descending), x, y)
}

// orderBy is [spoolBuffer.order] by the first terms of the keys.
func (b *spoolBuffer) orderBy(terms int, x, y bufferedRow) int {
	for i, desc := range b.descending[:terms] {
		c, err := b.compare(x.key[i], y.key[i])
		if err != nil {
			b.err = cmp.Or(b.err, err)
			return 0
		}
		// The planted bug discards directions after the first term.
		if desc && (i == 0 || !b.bugs.spoolFirstDirection) {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	if b.sorted && b.bugs.spoolReverseTies {
		// The planted bug gives full ties in reverse insertion order.
		return cmp.Compare(y.sequence, x.sequence)
	}
	return cmp.Compare(x.sequence, y.sequence)
}

// Len of the heap of rows.
func (b *spoolBuffer) Len() int { return len(b.rows) }

// Less puts the last row of the order at the root of the heap.
func (b *spoolBuffer) Less(i, j int) bool {
	if b.bugs.spoolEvictBest {
		// The planted bug selects the first retained row for eviction.
		return b.order(b.rows[i], b.rows[j]) < 0
	}
	return b.order(b.rows[i], b.rows[j]) > 0
}

// Swap two rows of the heap.
func (b *spoolBuffer) Swap(i, j int) {
	if b.index != nil {
		// The index has the first row of a key alone.
		first, second := b.index[b.rows[i].id] == i, b.index[b.rows[j].id] == j
		if first {
			b.index[b.rows[i].id] = j
		}
		if second {
			b.index[b.rows[j].id] = i
		}
	}
	b.rows[i], b.rows[j] = b.rows[j], b.rows[i]
}

// Push a row to the end of the rows.
func (b *spoolBuffer) Push(row any) { b.push(row.(bufferedRow)) }

func (b *spoolBuffer) push(row bufferedRow) {
	if b.index != nil {
		if _, ok := b.index[row.id]; !ok {
			b.index[row.id] = len(b.rows)
		}
	}
	b.rows = append(b.rows, row)
}

// Pop the last row of the heap.
func (b *spoolBuffer) Pop() any {
	last := len(b.rows) - 1
	row := b.rows[last]
	if b.index != nil && b.index[row.id] == last {
		delete(b.index, row.id)
	}
	b.rows[last] = bufferedRow{}
	b.rows = b.rows[:last]
	return row
}
