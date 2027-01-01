package core

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// ValueSet tells the values that it has not seen from those that it has, for each of several terms, which
// the owner numbers. The values are in Go while they are few, and in
// a temporary database after that, as those of [DB.NewBufferedReadSpool]. All of them count
// against the budget of the statement, until [ValueSet.Reset] or [ValueSet.Close]. The owner must
// close it.
type ValueSet struct {
	limit int64
	// values holds the values in Go, and is nil once they are in the database of the spool.
	values map[setValue]struct{}
	// spool has the counts of the values, and their database once they do not fit in Go.
	spool *ReadSpool
	// rows and bytes are the most that the set has held at once, which the usage counts.
	rows, bytes int64
}

// setValue is a value of a term, so that two are the same if SQLite takes them for equal: a real with
// the value of an integer is that integer, and so are both signs of zero. One of a blob needs its data
// for that, which [setValueOf] leaves out.
type setValue struct {
	term int
	kind setKind
	bits uint64
	data string
}

type setKind int

const (
	setInteger setKind = iota
	setReal
	setText
	setBlob
	setNull
)

// NewValueSet with the values in Go while they take at most limit bytes, as [ReadSpool.Bytes] counts
// them for a key of the term and the value.
func (d *DB) NewValueSet(usage *SpoolUsage, limit int64) (*ValueSet, error) {
	spool, err := d.newReadSpool([]bool{false, false}, usage)
	if err != nil {
		return nil, err
	}
	return &ValueSet{limit: limit, values: map[setValue]struct{}{}, spool: spool}, nil
}

// setValueOf the value v of the term. A text shares the storage of v, and the data of a blob are left out.
func setValueOf(term int, v *s4qlpb.Value) setValue {
	k := setValue{term: term}
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		k.kind, k.bits = setInteger, uint64(v.GetInteger())
	case s4qlpb.Value_Real_case:
		f := v.GetReal()
		if f >= -0x1p63 && f < 0x1p63 && f == math.Trunc(f) {
			k.kind, k.bits = setInteger, uint64(int64(f))
		} else {
			k.kind, k.bits = setReal, math.Float64bits(f)
		}
	case s4qlpb.Value_Text_case:
		k.kind, k.data = setText, v.GetText()
	case s4qlpb.Value_Blob_case:
		k.kind = setBlob
	case s4qlpb.Value_Null_case:
		k.kind = setNull
	}
	return k
}

// key of the value in the database of the spool, with the data blob if it is a blob.
func (k setValue) key(blob []byte) []*s4qlpb.Value {
	return []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(k.term))}.Build(), k.value(blob)}
}

// value that is equal to k, with the data blob if it is a blob.
func (k setValue) value(blob []byte) *s4qlpb.Value {
	b := s4qlpb.Value_builder{}
	switch k.kind {
	case setInteger:
		b.Integer = new(int64(k.bits))
	case setReal:
		b.Real = new(math.Float64frombits(k.bits))
	case setText:
		b.Text = &k.data
	case setBlob:
		b.Blob = blob
	case setNull:
		b.Null = &s4qlpb.Null{}
	}
	return b.Build()
}

// Add the value v to those of the term, and report whether it is new: not equal to one of them. NULL
// is no value. One that the budget of the statement has no room for fails with [ErrSpoolLimit], and
// leaves the transaction alone.
func (s *ValueSet) Add(ctx context.Context, term int, v *s4qlpb.Value) (bool, error) {
	if err := s.spool.d.Err(); err != nil {
		return false, err
	}
	if term < 0 || !v.HasKind() || v.HasNull() {
		return false, invalidf("invalid value of a set")
	}
	k := setValueOf(term, v)
	held, err := s.held(ctx, k, v.GetBlob())
	if err != nil || held {
		return false, err
	}
	key := k.key(v.GetBlob())
	n := rowSize(key, nil)
	charge := n
	if s.spool.d.bugs.valueSetUncharged {
		// The planted bug keeps the value out of the budget.
		charge = 0
	}
	if err := s.spool.checkSize(ctx, charge); err != nil {
		return false, err
	}
	if s.values != nil && s.spool.bytes+n > s.limit {
		err = s.move(ctx)
	}
	switch {
	case err != nil:
	case s.values != nil:
		if k.kind == setBlob {
			k.data = string(v.GetBlob())
		} else {
			k.data = strings.Clone(k.data)
		}
		s.values[k] = struct{}{}
	default:
		err = s.spool.insert(ctx, key, nil)
	}
	if err != nil {
		s.spool.usage.budget.Reserve(-charge)
		return false, err
	}
	s.spool.rows++
	s.spool.bytes += n
	s.count()
	return true, nil
}

// Has reports whether v is equal to one of the values of the term. NULL is no value.
func (s *ValueSet) Has(ctx context.Context, term int, v *s4qlpb.Value) (bool, error) {
	if err := s.spool.d.Err(); err != nil {
		return false, err
	}
	if term < 0 || !v.HasKind() || v.HasNull() {
		return false, invalidf("invalid value of a set")
	}
	return s.held(ctx, setValueOf(term, v), v.GetBlob())
}

// held reports whether the set has the value k, with the data blob if it is a blob.
func (s *ValueSet) held(ctx context.Context, k setValue, blob []byte) (bool, error) {
	if s.values == nil {
		return s.spool.Held(ctx, k.key(blob))
	}
	if k.kind == setBlob {
		// A conversion in the index of a map copies nothing.
		_, ok := s.values[setValue{term: k.term, kind: setBlob, data: string(blob)}]
		return ok, nil
	}
	_, ok := s.values[k]
	return ok, nil
}

// count what the set holds in the usage, if it is more than before.
func (s *ValueSet) count() {
	usage := s.spool.usage
	if more := s.spool.rows - s.rows; more > 0 {
		s.rows += more
		usage.Rows += more
	}
	if more := s.spool.bytes - s.bytes; more > 0 {
		s.bytes += more
		usage.Bytes += more
	}
}

// move the values to the database, which it opens, in an order of their own, so that the same values
// always make the same database.
func (s *ValueSet) move(ctx context.Context) error {
	if err := s.spool.open(ctx, []bool{false, false}); err != nil {
		return err
	}
	values := slices.SortedFunc(maps.Keys(s.values), func(a, b setValue) int {
		return cmp.Or(cmp.Compare(a.term, b.term), cmp.Compare(a.kind, b.kind), cmp.Compare(a.bits, b.bits), cmp.Compare(a.data, b.data))
	})
	s.values = nil
	if s.spool.d.bugs.valueSetForgotten {
		// The planted bug starts the database without them.
		values = nil
	}
	for _, k := range values {
		var blob []byte
		if k.kind == setBlob {
			blob = []byte(k.data)
		}
		if err := s.spool.insert(ctx, k.key(blob), nil); err != nil {
			return err
		}
	}
	return nil
}

// Reset the set to one without values, and give their bytes back to the budget of the statement.
func (s *ValueSet) Reset(ctx context.Context) error {
	if d := s.spool.d; !d.bugs.valueSetKept && !d.bugs.valueSetUncharged {
		// The planted bugs keep the charge, or never made one.
		s.spool.usage.budget.Reserve(-s.spool.bytes)
	}
	s.spool.rows, s.spool.bytes, s.spool.sequence = 0, 0, 0
	if s.values != nil && len(s.values) <= 64 {
		clear(s.values)
		return nil
	}
	// To clear a map takes as long as it once was large.
	s.values = map[setValue]struct{}{}
	return s.spool.Close(ctx)
}

// Close the set, and give the bytes of its values back.
func (s *ValueSet) Close(ctx context.Context) error {
	return s.Reset(ctx)
}
