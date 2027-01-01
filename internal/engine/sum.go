package engine

import (
	"math"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// sum follows SQLite's sumStep, also for integers and reals in one scan,
// which only a CASE or a function that gives one of several values has.
type sum struct {
	count, integer    int64
	total, correction float64
	approx, overflow  bool
	// rise and fall are the sums of the positive and of the negative integers, and unsafe is whether one of them left the
	// range of an integer: see [sum.addInAnyOrder].
	rise, fall int64
	unsafe     bool
}

func (s *sum) add(v *s4qlpb.Value) {
	switch {
	case v.HasNull():
	case v.HasReal():
		s.addRealValue(v.GetReal())
	default:
		s.addInteger(v.GetInteger())
	}
}

// addRealValue is [sum.add] of the real r.
func (s *sum) addRealValue(r float64) {
	s.count++
	if s.approx {
		// SQLite forgets an integer overflow at a real after it.
		s.overflow = false
	} else {
		s.approx = true
		s.total, s.correction = splitInteger(s.integer)
	}
	s.addReal(r)
}

// addInteger is [sum.add] of the integer x.
func (s *sum) addInteger(x int64) {
	s.count++
	if !s.approx {
		next := s.integer + x
		if (s.integer^next)&(x^next) >= 0 {
			s.integer = next
			return
		}
		// Record overflow for sum, but keep adding for avg. Both finalize
		// after all arguments have been evaluated, even on later rows.
		s.overflow, s.approx = true, true
		s.total, s.correction = splitInteger(s.integer)
	}
	hi, lo := splitInteger(x)
	s.addReal(hi)
	if lo != 0 {
		s.addReal(lo)
	}
}

// addInAnyOrder is add for integers that no order of the statement settles: it notes whether some order
// of them overflows. Every sum on the way, in any order, lies between that of the negative values and that of the
// positive ones, and one order has each of the two.
func (s *sum) addInAnyOrder(v *s4qlpb.Value) {
	s.add(v)
	if !v.HasInteger() {
		return
	}
	at := &s.rise
	if v.GetInteger() < 0 {
		at = &s.fall
	}
	x := v.GetInteger()
	next := *at + x
	s.unsafe = s.unsafe || (*at^next)&(x^next) < 0
	*at = next
}

// splitInteger follows SQLite's kahanBabuskaNeumaierInit. Both parts
// are exactly representable and the split determines the order of rounding.
func splitInteger(x int64) (float64, float64) {
	if x <= -1<<52 || x >= 1<<52 {
		lo := x % 16384
		return float64(x - lo), float64(lo)
	}
	return float64(x), 0
}

// addReal performs one Kahan-Babuška-Neumaier step. Subtract the
// rounded sum from the operand of larger magnitude first.
func (s *sum) addReal(x float64) {
	t := s.total + x
	if math.Abs(s.total) > math.Abs(x) {
		s.correction += (s.total - t) + x
	} else {
		s.correction += (x - t) + s.total
	}
	s.total = t
}

func (s *sum) result(term aggInput, b *bugs) (*s4qlpb.Value, error) {
	if s.count == 0 && term.agg != stmt.AggTotal {
		return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build(), nil
	}
	if s.unsafe {
		// SQLite's average and total go on in reals from the first overflow, and then depend on the order too.
		return nil, &stepError{err: integerOverflow()}
	}
	if term.agg == stmt.AggSum {
		if s.overflow {
			return nil, &stepError{err: integerOverflow()}
		}
		if !s.approx {
			return s4qlpb.Value_builder{Integer: new(s.integer)}.Build(), nil
		}
	}
	r := float64(s.integer)
	if s.approx {
		r = s.total
		// The planted bug: discard the rounding correction of a real sum.
		plain := b.sumPlain && term.agg == stmt.AggSum
		// SQLite discards a non-finite correction when the sum overflows.
		if !plain && !math.IsInf(s.correction, 0) && !math.IsNaN(s.correction) {
			r += s.correction
		}
	}
	if term.agg == stmt.AggAvg {
		if b.avgInteger && !s.approx {
			// The planted bug: truncate before converting to real.
			r = float64(s.integer / s.count)
		} else {
			r /= float64(s.count)
		}
	}
	if math.IsInf(r, 0) || math.IsNaN(r) {
		return nil, &expr.Error{Kind: expr.ErrNotFinite, Op: stmt.ExprAggregate, Aggregate: term.agg, Span: term.span}
	}
	return s4qlpb.Value_builder{Real: new(r)}.Build(), nil
}

// addWrapping implements the planted bugs that let an integer sum wrap.
// Each wrap changes the exact total by a signed multiple of 2^64.
func (s *sum) addWrapping(x int64, wraps *int64) {
	s.count++
	next := s.integer + x
	if x > 0 && next < s.integer {
		*wraps++
	} else if x < 0 && next > s.integer {
		*wraps--
	}
	s.integer = next
}
