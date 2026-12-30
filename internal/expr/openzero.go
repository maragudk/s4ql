package expr

import (
	"math"
	"slices"
	"sync/atomic"

	"google.golang.org/protobuf/encoding/protowire"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// 0.0 and -0.0 are equal and not the same. Where rows with both are one group, or tie in an order, which of the two a
// value has depends on the order in which the rows are read. Such a value is an open zero: it is equal to 0.0 and has
// no sign.
//
// As a [s4qlpb.Value] it is the real 0.0 with a mark, so everything that compares, sorts, or adds it takes it for the 0.0 that it is
// equal to. The mark is an unknown field of the message, which stays in a copy and in its encoding. It has a number, by which two copies of
// one open zero, which have one sign, are told from two that can differ.
//
// As a [Value] it has the bits of a real that is not a number, with a pattern in its first 16 that neither Go nor the arithmetic gives.

// openZeros counts the open zeros.
var openZeros atomic.Uint64

// newOpenZero gives an open zero of its own.
func newOpenZero() Value {
	return openZeroOf(openZeros.Add(1))
}

// openZeroOf gives the open zero of the number n.
func openZeroOf(n uint64) Value {
	return Value{kind: kindReal, bits: 0xfffe<<48 | n&(1<<48-1)}
}

// OpenZero is a zero that is 0.0 or -0.0 by the order of the rows, of its own.
func OpenZero() *s4qlpb.Value {
	return newOpenZero().Proto()
}

// IsOpenZero reports whether v is an [OpenZero].
func IsOpenZero(v *s4qlpb.Value) bool {
	return v.HasReal() && v.GetReal() == 0 && len(v.ProtoReflect().GetUnknown()) > 0
}

// openZero reports whether v is an open zero.
func (v Value) openZero() bool {
	return v.kind == kindReal && v.bits>>48 == 0xfffe
}

// realOf gives the real of v, which can be an open zero.
func realOf(v *s4qlpb.Value) Value {
	if f := v.GetReal(); f != 0 || !IsOpenZero(v) {
		return realValue(f)
	}
	_, _, tag := protowire.ConsumeTag(v.ProtoReflect().GetUnknown())
	n, _ := protowire.ConsumeFixed64(v.ProtoReflect().GetUnknown()[tag:])
	return openZeroOf(n)
}

// setOpen makes p, a real, the open zero v.
func (v Value) setOpen(p *s4qlpb.Value) {
	p.SetReal(0)
	p.ProtoReflect().SetUnknown(protowire.AppendFixed64(protowire.AppendTag(nil, 100, protowire.Fixed64Type), v.bits&(1<<48-1)))
}

// openZeroRead is what [Bound.evalNode] gives for an expression that reads an open zero, in the row or in an argument that
// is a value of another row. [Bound.Eval] never gives it.
type openZeroRead struct{ zero Value }

func (openZeroRead) Error() string { return "s4ql: internal error: a zero without a sign" }

// signed gives the values with the zero f in place of every copy of the open zero.
func (o openZeroRead) signed(values []*s4qlpb.Value, f float64) []*s4qlpb.Value {
	values = slices.Clone(values)
	for i, v := range values {
		if IsOpenZero(v) && realOf(v) == o.zero {
			values[i] = realValue(f).Proto()
		}
	}
	return values
}

// evalOpen is [Bound.Eval] for a row with the open zero that read has, which the expression reads. It computes the
// expression for 0.0 and for -0.0 in place of it: where both give one value, as z + 0.0 and z = 0.0 do, the sign does not show, and
// otherwise the value is an open zero too, since the sign of a zero changes the value of no expression but for the sign of
// another zero. After six of them, of which tried is the number, every zero counts as open: each doubles the work.
func (b Bound) evalOpen(row []*s4qlpb.Value, read openZeroRead, tried int) (Value, error) {
	eval := func(f float64) (Value, error) {
		signed, row := b, read.signed(row, f)
		signed.args = read.signed(b.args, f)
		v, err := signed.evalNode(int32(len(b.x.nodes)-1), row)
		if next, open := err.(openZeroRead); open {
			return signed.evalOpen(row, next, tried+1)
		}
		return v, err
	}
	v, err := eval(0)
	if err != nil {
		return Value{}, err
	}
	zero := v.kind == kindReal && v.float() == 0
	if !zero {
		return v, nil
	}
	if tried < 6 {
		negative, err := eval(math.Copysign(0, -1))
		if err != nil || negative == v && !v.openZero() {
			return negative, err
		}
		if len(b.x.nodes) == 1 {
			// The column alone.
			return read.zero, nil
		}
	}
	return newOpenZero(), nil
}
