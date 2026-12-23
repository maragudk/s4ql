package engine

import (
	"context"
	"math"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// count(distinct x) counts a value of x that is not NULL if it is new in the group: not equal to one
// that is counted already, as DISTINCT compares two values. x is computed for every row, so that it
// fails on a duplicate too.
//
// The rows come in the order that the rest of the statement needs, and the values that are counted stay
// in a [core.ValueSet] until the group ends. All count(distinct x) of one select share the set, each
// with its values apart, so that they share the limit of what is in Go, and one database at the most. A
// subquery has a set of its own, and shares the budget alone.
// Each value takes its room in the budget of the statement once, however many rows have it, and gives
// it back when the group ends.

// seenValues are the values that the count(distinct x) of an [aggregate] have counted in the group that
// it reads. A nil one is of an aggregate without any.
type seenValues struct {
	engine *Engine
	usage  *core.SpoolUsage
	// limit is the length limit of the database.
	limit int
	set   *core.ValueSet
	// bugs planted in the engine, for the tests of this package. last and first are of those alone:
	// the values of the row before, and the counts of the first group, by the index of the term.
	bugs  *bugs
	last  map[int]*s4qlpb.Value
	first map[int]int64
}

// countingDistinct gives the aggregate a with room for the values of its count(distinct x), if it has one.
func (b build) countingDistinct(a *aggregate) *aggregate {
	if slices.ContainsFunc(a.terms, func(t aggInput) bool { return t.agg == stmt.AggCountDistinct }) {
		a.seen = &seenValues{engine: b.how.e, usage: b.how.usage, limit: b.limit, bugs: &a.bugs}
	}
	return a
}

// open the set, without a value.
func (s *seenValues) open() error {
	if s == nil {
		return nil
	}
	if s.engine == nil || s.engine.newValueSet == nil {
		return internalError("missing value set")
	}
	var err error
	s.set, err = s.engine.newValueSet(s.usage, s.engine.sortBuffer)
	return err
}

// add the value v to those of the term, the one at i of its aggregate, and report whether it counts.
func (s *seenValues) add(ctx context.Context, i int, term aggInput, v *s4qlpb.Value) (bool, error) {
	if v.HasNull() {
		if !s.bugs.countDistinctNull {
			return false, nil
		}
		// The planted bug counts NULL as one more value.
		v = s4qlpb.Value_builder{Blob: []byte("NULL")}.Build()
	}
	if sorterLength([]*s4qlpb.Value{v}, nil, nil, false, 0) > int64(s.limit) {
		// SQLite makes a record of the value to compare it, but not where a key leaves one row.
		return false, &stmt.NotSupportedError{What: "count(DISTINCT) of a value over the length limit; leave the value out with WHERE, and count it in the application", Offset: term.span.Start}
	}
	switch {
	case s.bugs.countDistinctIgnored:
		// The planted bug counts every value.
		return true, nil
	case s.bugs.countDistinctNeighbors:
		// The planted bug compares the value with that of the row before alone.
		if last := s.last[i]; last != nil {
			if c, err := compare(v, last); err != nil || c == 0 {
				return false, err
			}
		}
		if s.last == nil {
			s.last = map[int]*s4qlpb.Value{}
		}
		s.last[i] = cloneValue(v)
		return true, nil
	case s.bugs.countDistinctShared:
		// The planted bug has the values of every count(distinct x) in one.
		i = 0
	case s.bugs.countDistinctZeros && v.HasReal():
		// The planted bug compares two reals by their bits.
		v = s4qlpb.Value_builder{Integer: new(int64(math.Float64bits(v.GetReal())))}.Build()
	}
	return s.set.Add(ctx, i, v)
}

// count that the term, the one at i of its aggregate, gives for the group, of the n values that it counted.
func (s *seenValues) count(i int, n int64) int64 {
	if !s.bugs.countDistinctFirstGroup {
		return n
	}
	// The planted bug gives each group the count of the first.
	if s.first == nil {
		s.first = map[int]int64{}
	}
	if first, ok := s.first[i]; ok {
		return first
	}
	s.first[i] = n
	return n
}

// reset the set for the next group.
func (s *seenValues) reset(ctx context.Context) error {
	// The planted bug keeps the values for the next group.
	if s == nil || s.bugs.countDistinctKeepSet {
		return nil
	}
	s.last = nil
	return s.set.Reset(ctx)
}

// close the set.
func (s *seenValues) close(ctx context.Context) error {
	if s == nil || s.set == nil {
		return nil
	}
	return s.set.Close(ctx)
}
