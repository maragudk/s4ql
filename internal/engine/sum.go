package engine

import (
	"math"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// sum follows SQLite's sumStep, also for integers and reals in one scan,
// which only a CASE or a function that gives one of several values has.
type sum struct {
	count, integer    int64
	total, correction float64
	approx, overflow  bool
}

func (s *sum) add(v *s4qlpb.Value) {
	if v.HasNull() {
		return
	}
	s.count++
	if v.HasReal() {
		if s.approx {
			// SQLite forgets an integer overflow at a real after it.
			s.overflow = false
		} else {
			s.approx = true
			s.total, s.correction = splitInteger(s.integer)
		}
		s.addReal(v.GetReal())
		return
	}
	x := v.GetInteger()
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
	if s.count == 0 {
		return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build(), nil
	}
	if term.agg == stmt.AggSum {
		if s.overflow {
			return nil, &stepError{err: &sqlerr.Error{
				Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "integer overflow", Offset: -1,
			}}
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
