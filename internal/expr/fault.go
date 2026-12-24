package expr

import (
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Fault is one wrong decision in CASE and the functions that give one of their arguments, which a test
// plants through [Env] to show that its checks find it. The zero Fault plants nothing.
type Fault int

const (
	// FaultEager computes every operand of a CASE or a function that gives one of its arguments, also
	// those that it does not take.
	FaultEager Fault = iota + 1
	// FaultLastNotNull makes coalesce and ifnull give their last argument that is not NULL.
	FaultLastNotNull
	// FaultIfnullTurned makes ifnull give its second argument where the first is not NULL, and the first
	// where it is.
	FaultIfnullTurned
	// FaultNullifSecond makes nullif give its second argument in place of its first.
	FaultNullifSecond
	// FaultLastTrue makes a CASE take the last of its branches that is true.
	FaultLastTrue
	// FaultNullTrue makes a condition of a CASE or of iif that is NULL true.
	FaultNullTrue
	// FaultElseZero makes a CASE or iif without an ELSE give 0, 0.0, an empty text, or an empty blob, of
	// the type of its other values, where no condition is true.
	FaultElseZero
	// FaultNullsEqual makes a CASE with an operand that is NULL take the branch of a NULL.
	FaultNullsEqual
	// FaultFirstType makes a CASE or a function that gives one of integers and reals give each in the
	// type of the first of them.
	FaultFirstType
)

// faulty gives the value of the node n, which gives one of its operands, on the row, with the planted
// fault of b, if ok, and otherwise n is to be computed as it is without one.
func (b Bound) faulty(n *node, row []*s4qlpb.Value) (v Value, ok bool, err error) {
	coalesces := n.function == stmt.FuncCoalesce || n.function == stmt.FuncIfnull
	switch b.fault {
	case FaultEager:
		for _, i := range n.list {
			if _, err := b.evalNode(i, row); err != nil {
				return Value{}, true, err
			}
		}
	case FaultLastNotNull:
		if !coalesces {
			break
		}
		for _, i := range n.list {
			o, err := b.evalNode(i, row)
			if err != nil {
				return Value{}, true, err
			}
			if !o.Null() {
				v = o
			}
		}
		return v, true, nil
	case FaultIfnullTurned:
		if n.function != stmt.FuncIfnull {
			break
		}
		if v, err = b.evalNode(n.list[0], row); err != nil || v.Null() {
			return v, true, err
		}
		v, err = b.evalNode(n.list[1], row)
		return v, true, err
	case FaultNullifSecond:
		if n.function != stmt.FuncNullif {
			break
		}
		if v, err = b.nullif(n, row); err != nil || v.Null() {
			return v, true, err
		}
		v, err = b.evalNode(n.list[1], row)
		return v, true, err
	case FaultLastTrue, FaultNullTrue, FaultElseZero, FaultNullsEqual:
		if n.kind == stmt.ExprCall && n.function != stmt.FuncIif && n.function != stmt.FuncIf {
			break
		}
		v, err = b.faultyCase(n, row)
		return v, true, err
	case FaultFirstType:
		if v, err = b.chosen(n, row); err != nil {
			return Value{}, true, err
		}
		switch typ := b.x.staticType(n.list[n.choices[0]]); {
		case typ == TypeReal && v.kind == kindInteger:
			v = realValue(v.float())
		case typ == TypeInteger && v.kind == kindReal:
			v = integerValue(int64(v.float()))
		}
		return v, true, nil
	}
	return Value{}, false, nil
}

// faultyCase gives the value of the CASE or the call of iif n on the row with the planted fault of b.
func (b Bound) faultyCase(n *node, row []*s4qlpb.Value) (Value, error) {
	var x Value
	i := 0
	if n.kind == stmt.ExprMatch {
		var err error
		if x, err = b.evalNode(n.list[0], row); err != nil {
			return Value{}, err
		}
		i = 1
	}
	taken, typ := int32(-1), TypeNull
	for ; i+1 < len(n.list); i += 2 {
		if t := b.x.staticType(n.list[i+1]); typ == TypeNull {
			typ = t
		}
		c, err := b.evalNode(n.list[i], row)
		if err != nil {
			return Value{}, err
		}
		holds := c.isTrue() || b.fault == FaultNullTrue && c.Null()
		if n.kind == stmt.ExprMatch {
			switch {
			case x.Null() || c.Null():
				holds = b.fault == FaultNullsEqual && x.Null() && c.Null()
			default:
				if holds, err = equal(x, c); err != nil {
					return Value{}, err
				}
			}
		}
		if holds {
			taken = n.list[i+1]
			if b.fault != FaultLastTrue {
				break
			}
		}
	}
	switch {
	case taken >= 0:
		return b.evalNode(taken, row)
	case i < len(n.list):
		return b.evalNode(n.list[i], row)
	case b.fault != FaultElseZero:
		return Value{}, nil
	}
	switch typ {
	case TypeText:
		return textValue(""), nil
	case TypeReal:
		return realValue(0), nil
	case TypeBlob:
		return blobValue(""), nil
	case TypeInteger:
		return integerValue(0), nil
	}
	return Value{}, nil
}

// staticType of the values of the node at i, as far as its literals and its columns tell, or [TypeNull].
func (x *Program) staticType(i int32) Type {
	n := &x.nodes[i]
	switch n.kind {
	case stmt.ExprColumn, stmt.ExprAggregate:
		return n.typ
	case stmt.ExprValue:
		return n.value.Type()
	case stmt.ExprNegate:
		return x.staticType(n.left)
	case stmt.ExprConcat:
		return TypeText
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide:
		if l := x.staticType(n.left); l != TypeInteger {
			return l
		}
		return x.staticType(n.right)
	case stmt.ExprCall:
		if n.function == stmt.FuncLower || n.function == stmt.FuncHex || n.function == stmt.FuncStrftime {
			return TypeText
		}
	}
	for _, c := range n.choices {
		if t := x.staticType(n.list[c]); t != TypeNull {
			return t
		}
	}
	return TypeNull
}
