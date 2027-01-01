package core

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// NumberSpool gives the numbers of a statement in the order of their keys, for one group of them after the other. It is a
// keyed [ReadSpool] of rows of one number, whose rows take a fraction of the memory and the time while they are in Go. The
// counts, the budget, the limit, and the order are the same. The owner must close it.
type NumberSpool struct {
	limit      int64
	descending []bool
	// spool has the counts of the group, and its database once the numbers do not fit in Go.
	spool *ReadSpool
	// numbers and keys are those in Go, where each number has as many keys as there are terms. Both stay for the next group.
	numbers []spooledNumber
	keys    []setValue
	// sorted is whether numbers are those still to give, from next on.
	sorted bool
	next   int
}

// spooledNumber is an integer, or the bits of a real, whose keys are those of the number at in the order of arrival.
type spooledNumber struct {
	bits uint64
	at   int
	real bool
}

// keptNumbers is the number of numbers, and of keys, whose room in Go stays for the next group.
const keptNumbers = 1 << 12

// NewNumberSpool with the numbers in Go while they take at most limit bytes, as [ReadSpool.Bytes] counts them. Each true entry
// orders the corresponding key descending, and equal keys keep the order of arrival.
func (d *DB) NewNumberSpool(descending []bool, usage *SpoolUsage, limit int64) (*NumberSpool, error) {
	spool, err := d.newReadSpool(descending, usage)
	if err != nil {
		return nil, err
	}
	return &NumberSpool{limit: limit, descending: slices.Clone(descending), spool: spool}, nil
}

// Put the number v, an integer or a real, with its key. The spool keeps neither. One over the limit fails with [ErrSpoolLimit]
// and leaves the transaction alone.
func (s *NumberSpool) Put(ctx context.Context, key []*s4qlpb.Value, v *s4qlpb.Value) error {
	if err := s.spool.d.Err(); err != nil {
		return err
	}
	if len(key) != len(s.descending) || s.sorted || !v.HasInteger() && !v.HasReal() {
		return invalidf("invalid number spool insert")
	}
	n := rowSize(key, []*s4qlpb.Value{v})
	if err := s.spool.checkSize(ctx, n); err != nil {
		return err
	}
	var err error
	if s.spool.c == nil && s.spool.bytes+n > s.limit {
		err = s.move(ctx)
	}
	if err == nil && s.spool.c != nil {
		err = s.spool.insert(ctx, key, []*s4qlpb.Value{v})
	}
	if err != nil {
		s.spool.usage.budget.Reserve(-n)
		return err
	}
	if s.spool.c == nil {
		number := spooledNumber{bits: uint64(v.GetInteger()), at: len(s.numbers)}
		if v.HasReal() {
			number.bits, number.real = math.Float64bits(v.GetReal()), true
		}
		s.numbers = append(s.numbers, number)
		for _, v := range key {
			k := setValueOf(0, v)
			if k.kind == setBlob {
				k.data = string(v.GetBlob())
			} else {
				k.data = strings.Clone(k.data)
			}
			s.keys = append(s.keys, k)
		}
	}
	s.spool.rows++
	s.spool.bytes += n
	s.spool.usage.Rows++
	s.spool.usage.Bytes += n
	return nil
}

// keysOf the number in Go.
func (s *NumberSpool) keysOf(n spooledNumber) []setValue {
	terms := len(s.descending)
	return s.keys[n.at*terms : (n.at+1)*terms]
}

// value of the number.
func (n spooledNumber) value() *s4qlpb.Value {
	if n.real {
		return s4qlpb.Value_builder{Real: new(math.Float64frombits(n.bits))}.Build()
	}
	return s4qlpb.Value_builder{Integer: new(int64(n.bits))}.Build()
}

// move the numbers to the database, which it opens, in the order of their arrival.
func (s *NumberSpool) move(ctx context.Context) error {
	if err := s.spool.open(ctx, s.descending); err != nil {
		return err
	}
	if s.spool.d.bugs.numbersSpillLoses && len(s.numbers) > 0 {
		// The planted bug.
		s.numbers = s.numbers[:len(s.numbers)-1]
	}
	key := make([]*s4qlpb.Value, len(s.descending))
	for _, n := range s.numbers {
		for i, k := range s.keysOf(n) {
			key[i] = k.value([]byte(k.data))
		}
		if err := s.spool.insert(ctx, key, []*s4qlpb.Value{n.value()}); err != nil {
			return err
		}
	}
	s.empty()
	return nil
}

// Number of a [NumberSpool]: the integer, or the real if IsReal.
type Number struct {
	Integer int64
	Real    float64
	IsReal  bool
}

// Next number in the order of the keys, or false after the last. The spool takes no more numbers until [NumberSpool.Reset].
func (s *NumberSpool) Next(ctx context.Context) (Number, bool, error) {
	if s.spool.c != nil {
		s.sorted = true
		row, err := s.spool.Next(ctx)
		if err != nil || row == nil {
			return Number{}, false, err
		}
		return Number{Integer: row[0].GetInteger(), Real: row[0].GetReal(), IsReal: row[0].HasReal()}, true, nil
	}
	if err := s.spool.d.Err(); err != nil {
		return Number{}, false, err
	}
	if !s.sorted {
		s.sorted = true
		slices.SortFunc(s.numbers, s.order)
	}
	if s.next == len(s.numbers) {
		return Number{}, false, nil
	}
	n := s.numbers[s.next]
	s.next++
	if n.real {
		return Number{Real: math.Float64frombits(n.bits), IsReal: true}, true, nil
	}
	return Number{Integer: int64(n.bits)}, true, nil
}

// order of two numbers in Go by their keys, and then by their arrival.
func (s *NumberSpool) order(x, y spooledNumber) int {
	a, b := s.keysOf(x), s.keysOf(y)
	for i, desc := range s.descending {
		c := a[i].compare(b[i])
		// The planted bug discards directions after the first term.
		if desc && (i == 0 || !s.spool.d.bugs.spoolFirstDirection) {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(x.at, y.at)
}

// compare two values as SQLite orders those of a column without a type: NULL, the numbers, the texts, and the blobs.
func (k setValue) compare(l setValue) int {
	rank := func(kind setKind) int {
		switch kind {
		case setNull:
			return 0
		case setInteger, setReal:
			return 1
		case setText:
			return 2
		}
		return 3
	}
	switch {
	case k.kind != l.kind && rank(k.kind) != rank(l.kind):
		return cmp.Compare(rank(k.kind), rank(l.kind))
	case k.kind == setInteger && l.kind == setInteger:
		return cmp.Compare(int64(k.bits), int64(l.bits))
	case k.kind == setReal && l.kind == setReal:
		return cmp.Compare(math.Float64frombits(k.bits), math.Float64frombits(l.bits))
	case k.kind == setInteger:
		return compareToReal(int64(k.bits), math.Float64frombits(l.bits))
	case k.kind == setReal:
		return -compareToReal(int64(l.bits), math.Float64frombits(k.bits))
	}
	return cmp.Compare(k.data, l.data)
}

// compareToReal compares the integer i with the real r of a [setValue], which has the value of no integer of 64 bits.
func compareToReal(i int64, r float64) int {
	switch {
	case r >= 0x1p63:
		return -1
	case r < -0x1p63:
		return 1
	}
	// The integer below r is another number than r, so i is above r if it is above that one.
	if i > int64(math.Floor(r)) {
		return 1
	}
	return -1
}

// empty the numbers in Go.
func (s *NumberSpool) empty() {
	// The texts of the keys go.
	clear(s.keys)
	s.numbers, s.keys = s.numbers[:0], s.keys[:0]
	if cap(s.numbers) > keptNumbers || cap(s.keys) > keptNumbers {
		s.numbers, s.keys = nil, nil
	}
}

// Reset the spool to one without numbers, for the next group. One of [SpoolUsage.Repeated] gives the bytes of its numbers back.
func (s *NumberSpool) Reset(ctx context.Context) error {
	s.empty()
	s.sorted, s.next = false, 0
	err := s.spool.Close(ctx)
	s.spool.rows, s.spool.bytes, s.spool.sequence = 0, 0, 0
	return err
}

// Close the spool.
func (s *NumberSpool) Close(ctx context.Context) error { return s.Reset(ctx) }
