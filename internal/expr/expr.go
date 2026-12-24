// Package expr evaluates a [stmt.Expression] over the values of a row and the arguments of a
// statement: the arithmetic +, -, *, and / on integers and reals, and - before an operand; the
// concatenation || of text; the functions lower, hex, strftime, and randomblob, and date, time,
// datetime, unixepoch, and julianday of the current time; and, as the whole
// expression, a comparison, a test for NULL, and IN and NOT IN of a list, and OR and AND of those,
// which give the integer 1 or 0, or NULL. For every expression it gives the
// value that SQLite gives, bit for bit and of the same type, or an error, and never another value;
// for randomblob, a blob of the length that SQLite gives, of bytes from the [Env] of the statement.
//
// An expression is checked once, before any row is read, by [Check], which finds its columns and
// refuses one of a type that its place does not take: text or a blob in arithmetic, a number or a
// blob in a concatenation or as the argument of lower, a number as the argument of hex, and
// anything but an integer as the length of randomblob; and
// operands of two types in a comparison, by the rule of exact types. Once the arguments of the
// statement are known, [Program.Bind] refuses an argument of such a type in the same way, and gives
// the type of the result. [Bound.Eval] then computes the value for a row, or gives an
// [*Error]: for an integer overflow, a division by zero, or a real result that is not finite, where
// SQLite gives a real, NULL, or an infinity; and for a text longer than the length limit, where
// SQLite fails too; and for a length of randomblob that is NULL or below 1, where SQLite gives one
// byte. Arithmetic allocates nothing; an operation that makes new text or a blob allocates it.
package expr

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"time"
	"unsafe"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Type of the values of an expression.
type Type int

// The types of an expression. The zero value is no type.
const (
	// TypeInteger is an expression whose every value is an integer or NULL.
	TypeInteger Type = iota + 1
	// TypeReal is an expression whose every value is a real or NULL.
	TypeReal
	// TypeNull is an expression whose every value is NULL, because an argument of it is NULL.
	TypeNull
	// TypeText is an expression whose every value is text or NULL: a concatenation, a call, or a
	// column of type TEXT alone.
	TypeText
	// TypeBlob is an expression whose every value is a blob or NULL: a column of type BLOB alone, or
	// a call of randomblob.
	TypeBlob
)

// String of the type: "integer", "real", "null", "text", or "blob", or "" for no type.
func (t Type) String() string {
	switch t {
	case TypeInteger:
		return "integer"
	case TypeReal:
		return "real"
	case TypeNull:
		return "null"
	case TypeText:
		return "text"
	case TypeBlob:
		return "blob"
	}
	return ""
}

// Column of a table, as an expression reads it from a row: the position of its value in the row,
// from 0, and its declared type.
type Column struct {
	Position int
	Type     s4qlpb.Type
}

// Slot of an aggregate result in the row passed to [Bound.Eval]: its position in the row, from 0,
// and its type ([TypeInteger], [TypeReal], [TypeText], [TypeBlob], or [TypeNull]). For a compound
// expression bound as a [Bound], [Bound.Slot] preserves the sort of a [TypeNull] result so that a
// comparison against it keeps the rule of exact types.
type Slot struct {
	Position int
	Type     Type
	nullSort sort
}

// Program of a checked expression, with its columns resolved to their positions in a row, in the
// form that [Bound.Eval] computes. It is not changed after [Check], so it is safe for concurrent use.
// The zero Program is not checked, and its [Program.Bind] fails.
type Program struct {
	// nodes of the expression, each operator after its operands, so that the last is the root.
	nodes []node
	// typ is the type of the expression, or 0 if it has a parameter.
	typ Type
}

// place of a node: what the node above it takes.
type place uint8

const (
	// placeRoot is the root, where a column alone takes every type.
	placeRoot place = iota
	// placeArithmetic is an operand of arithmetic, which takes a number.
	placeArithmetic
	// placeConcat is an operand of ||, which takes text.
	placeConcat
	// placeLower is the argument of lower, which takes text.
	placeLower
	// placeHex is the argument of hex, which takes text or a blob.
	placeHex
	// placeStrftime is the format of strftime, which takes text.
	placeStrftime
	// placeLength is the length of randomblob, which takes an integer.
	placeLength
	// placeCompare is an operand of a comparison or of a test for NULL, which takes every type, and a
	// literal NULL.
	placeCompare
	// placeCondition is an operand of OR and AND, which is a condition: a comparison, a test for NULL,
	// IN, or an OR or AND of its own.
	placeCondition
)

// String of the place, as a refusal or an internal error names it: "in arithmetic".
func (p place) String() string {
	switch p {
	case placeConcat:
		return "in a concatenation"
	case placeLower:
		return "in a call of lower"
	case placeHex:
		return "in a call of hex"
	case placeStrftime:
		return "in a call of strftime"
	case placeLength:
		return "as the length of randomblob"
	case placeCompare:
		return "in a comparison"
	case placeCondition:
		return "as a condition"
	case placeRoot:
		return "at the root"
	}
	return "in arithmetic"
}

// takes reports whether a value of the type t may stand in the place p.
func (p place) takes(t Type) bool {
	switch p {
	case placeConcat, placeLower, placeStrftime:
		return t == TypeText
	case placeHex:
		return t == TypeText || t == TypeBlob
	case placeLength:
		return t == TypeInteger
	case placeRoot, placeCompare:
		return true
	}
	return t == TypeInteger || t == TypeReal
}

// placeOf an operand of a node of the kind k. The function f is that of a call, and one that takes an
// operand.
func placeOf(k stmt.ExpressionKind, f stmt.Function) place {
	switch {
	case k == stmt.ExprConcat:
		return placeConcat
	case k == stmt.ExprCall && f == stmt.FuncLower:
		return placeLower
	case k == stmt.ExprCall && f == stmt.FuncStrftime:
		return placeStrftime
	case k == stmt.ExprCall && f == stmt.FuncRandomblob:
		return placeLength
	case k == stmt.ExprCall:
		return placeHex
	case k == stmt.ExprCompare || k == stmt.ExprIsNull || k == stmt.ExprIn:
		return placeCompare
	case k == stmt.ExprOr || k == stmt.ExprAnd:
		return placeCondition
	}
	return placeArithmetic
}

// node of a [Program]: a literal, a parameter, a column, an operator, or a call.
type node struct {
	kind stmt.ExpressionKind
	// function of a call.
	function stmt.Function
	// op of a comparison, a test for NULL, or IN of a list.
	op stmt.Operator
	// place of the node.
	place place
	// nullSort of an [stmt.ExprAggregate] whose typ is [TypeNull].
	nullSort sort
	// value of a literal.
	value Value
	// index of the value of a column in the row, or of the argument of a parameter, from 0.
	index int
	// typ of a column: [TypeInteger], [TypeReal], [TypeText], or [TypeBlob].
	typ Type
	// left and right operands of an operator, as indexes in the nodes. A negation and a call have a
	// left one only, and nothing reads them for another node. IN has the operand before it as its
	// left one, and its elements in list. OR and AND have neither.
	left, right int32
	// list of the elements of IN, or of the operands of OR and AND, as indexes in the nodes, in the
	// order of the text.
	list []int32
	// set is the number of the subquery of IN, whose list is nil then, or 0.
	set int
	// span of the node in the text of the statement.
	span stmt.Span
}

// Check the expression e, before any row is read, with resolve to find each column that it names:
// the [Program], or an error. The error is the first that resolve gives, in the order of the text, or
// else the [stmt.NotSupportedError] for the first column, in the order of the text, of a type that
// its place does not take, at its offset: "column of type TEXT in arithmetic" or "column of type BLOB
// in arithmetic" for an operand of arithmetic; "column of type INT in a concatenation" for one of ||,
// of a type other than TEXT; "column of type REAL in a call of lower" for the argument of lower, of a
// type other than TEXT; and "column of type INTEGER in a call of hex" for the argument of hex, of a
// type other than TEXT and BLOB. Then it refuses a comparison of operands of two types, at the
// comparison, as "an integer compared with a real", for an expression without a parameter, by the
// sorts that [Program.typeOf] gives. Every name is resolved before any type is looked at, so that an
// error of resolve, such as SQLite's for a column that the table does not have, comes before a
// refusal for the type of another column, as in SQLite, which finds the names when it prepares the
// statement. A column alone, as in `set a = b`, is an expression too, of the type of its column.
func Check(e stmt.Expression, resolve func(stmt.Name) (Column, error)) (*Program, error) {
	columns := map[string]Column{}
	if err := resolveColumns(e, resolve, columns); err != nil {
		return nil, err
	}
	x := &Program{}
	if _, err := x.add(e, placeRoot, columns, nil); err != nil {
		return nil, err
	}
	if !x.hasParameter() {
		typ, err := x.typeOf(nil, nil)
		if err != nil {
			return nil, err
		}
		x.typ = typ
	}
	return x, nil
}

// CheckAggregate checks the expression e over aggregate results, with slot giving the [Slot] of
// each [stmt.ExprAggregate] node in the order of the text. An [stmt.ExprColumn] is not allowed in
// e. Type checking and [Program.Bind] work as for [Check], except that each aggregate node reads
// its slot from the row passed to [Bound.Eval] and refuses a slot of a type that its place does
// not take, as "aggregate of type text in arithmetic" (with [TypeNull] allowed, as for a NULL
// argument).
func CheckAggregate(e stmt.Expression, slot func(stmt.Expression) (Slot, error)) (*Program, error) {
	return CheckGrouped(e, nil, slot)
}

// CheckGrouped checks e over the columns of a group and the slots of its
// aggregates. Both kinds of position address the same finished row.
func CheckGrouped(e stmt.Expression, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (*Program, error) {
	if slot == nil {
		return nil, internalError("CheckGrouped without a slot resolver")
	}
	x := &Program{}
	if _, err := x.add(e, placeRoot, columns, slot); err != nil {
		return nil, err
	}
	if !x.hasParameter() {
		typ, err := x.typeOf(nil, nil)
		if err != nil {
			return nil, err
		}
		x.typ = typ
	}
	return x, nil
}

// resolveColumns of e with resolve into columns, by their folded names, in the order of the text:
// the first error of resolve, or nil.
func resolveColumns(e stmt.Expression, resolve func(stmt.Name) (Column, error), columns map[string]Column) error {
	if e.Kind == stmt.ExprColumn {
		c, err := resolve(e.Column)
		if err != nil {
			return err
		}
		columns[e.Column.Fold()] = c
	}
	for _, o := range e.Operands {
		if err := resolveColumns(o, resolve, columns); err != nil {
			return err
		}
	}
	return nil
}

// typeOfColumn of the declared type t, or 0 for no type.
func typeOfColumn(t s4qlpb.Type) Type {
	switch t {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		return TypeInteger
	case s4qlpb.Type_TYPE_REAL:
		return TypeReal
	case s4qlpb.Type_TYPE_TEXT:
		return TypeText
	case s4qlpb.Type_TYPE_BLOB:
		return TypeBlob
	}
	return 0
}

// add the node e, in the place p, and its operands to x, its operands first, with the columns that
// [Check] resolved by their folded names (or slot for [CheckAggregate]), and give the index of e in
// the nodes.
func (x *Program) add(e stmt.Expression, p place, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (int32, error) {
	if p == placeRoot && (e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter) {
		// A literal or a parameter alone is no expression of the pass, and is held to the rules of
		// arithmetic.
		p = placeArithmetic
	}
	// condition reports whether a comparison, a test for NULL, IN, OR, or AND may stand there.
	condition := p == placeRoot || p == placeCondition
	if p == placeCondition {
		switch e.Kind {
		case stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprOr, stmt.ExprAnd:
		default:
			return 0, internalError("%v %v", nodeName(e.Kind, e.Function), p)
		}
	}
	// A slot holds the value of a key of GROUP BY, and takes the place of any kind of node, so
	// the kind of a condition is checked before.
	if slot != nil && e.Group != 0 {
		e.Kind = stmt.ExprAggregate
	}
	n := node{kind: e.Kind, place: p, span: e.Span}
	operands := 0
	switch e.Kind {
	case stmt.ExprValue:
		switch v := e.Value.(type) {
		case stmt.Integer:
			n.value = integerValue(int64(v))
		case stmt.Real:
			n.value = realValue(float64(v))
		case stmt.Text:
			n.value = textValue(string(v))
		case stmt.Blob:
			n.value = blobValue(string(v))
		}
		// An integer literal below 1 as the length of randomblob is computed to [ErrRandomLength], as
		// any other length below 1 is.
		if _, null := e.Value.(stmt.Null); null != (p == placeCompare && n.value.Null()) || !p.takes(n.value.Type()) {
			return 0, internalError("a literal of %T %v", e.Value, p)
		}
	case stmt.ExprParameter:
		if e.Parameter < 1 {
			return 0, internalError("a parameter numbered %v", e.Parameter)
		}
		n.index = e.Parameter - 1
	case stmt.ExprColumn:
		if columns == nil {
			return 0, internalError("a column in an aggregate expression")
		}
		c := columns[e.Column.Fold()]
		n.typ = typeOfColumn(c.Type)
		switch {
		case n.typ == 0:
			return 0, internalError("a column of type %v", c.Type)
		case !p.takes(n.typ):
			what := fmt.Sprintf("column of type %v %v", strings.TrimPrefix(c.Type.String(), "TYPE_"), p)
			return 0, &stmt.NotSupportedError{What: what, Offset: e.Span.Start}
		case c.Position < 0:
			return 0, internalError("a column at position %v", c.Position)
		}
		n.index = c.Position
	case stmt.ExprAggregate:
		if slot == nil {
			return 0, internalError("an expression of kind %v", int(e.Kind))
		}
		s, err := slot(e)
		if err != nil {
			return 0, err
		}
		switch {
		case s.Type < TypeInteger || s.Type > TypeBlob:
			return 0, internalError("an aggregate slot of type %v", int(s.Type))
		case s.Type != TypeNull && !p.takes(s.Type):
			what := fmt.Sprintf("aggregate of type %v %v", s.Type, p)
			return 0, &stmt.NotSupportedError{What: what, Offset: e.Span.Start}
		case s.Position < 0:
			return 0, internalError("an aggregate slot at position %v", s.Position)
		}
		n.typ = s.Type
		n.nullSort = s.nullSort
		n.index = s.Position
	case stmt.ExprNegate:
		operands = 1
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		operands = 2
	case stmt.ExprCall:
		operands = 1
		if e.Function.Current() {
			operands = 0
		}
		if len(e.Operands) != operands || e.Function < stmt.FuncLower || e.Function > stmt.FuncJulianday {
			return 0, internalError("a call of function %v with %v operands", int(e.Function), len(e.Operands))
		}
		if operands == 0 && !p.takes(typeOfCurrent(e.Function)) {
			return 0, internalError("%v %v", e.Function, p)
		}
		n.function = e.Function
	case stmt.ExprCompare, stmt.ExprIsNull:
		// The pass gives a comparison and a test for NULL as the whole value of a result column, or as a
		// condition, only.
		if !condition || e.Kind == stmt.ExprCompare && (e.Operator < stmt.OpEqual || e.Operator > stmt.OpGreaterOrEqual) ||
			e.Kind == stmt.ExprIsNull && e.Operator != stmt.OpIsNull && e.Operator != stmt.OpIsNotNull {
			return 0, internalError("%v of the operator %v %v", e.Kind, int(e.Operator), p)
		}
		n.op = e.Operator
		operands = 2
		if e.Kind == stmt.ExprIsNull {
			operands = 1
		}
	case stmt.ExprIn:
		// The pass gives IN as the whole value of a result column, or as a condition, only, with one
		// element or more, or a subquery.
		if !condition || e.Operator != stmt.OpIn && e.Operator != stmt.OpNotIn || len(e.Operands) == 0 || (e.Subquery > 0) != (len(e.Operands) == 1) {
			return 0, internalError("%v of the operator %v with %v operands %v", e.Kind, int(e.Operator), len(e.Operands), p)
		}
		n.op, n.set = e.Operator, e.Subquery
		operands = len(e.Operands)
	case stmt.ExprOr, stmt.ExprAnd:
		if !condition || len(e.Operands) < 2 {
			return 0, internalError("%v with %v operands %v", e.Kind, len(e.Operands), p)
		}
		for _, o := range e.Operands {
			i, err := x.add(o, placeCondition, columns, slot)
			if err != nil {
				return 0, err
			}
			n.list = append(n.list, i)
		}
		x.nodes = append(x.nodes, n)
		return int32(len(x.nodes) - 1), nil
	default:
		return 0, internalError("an expression of kind %v", int(e.Kind))
	}
	if e.Kind != stmt.ExprAggregate && len(e.Operands) != operands {
		return 0, internalError("%v with %v operands", e.Kind, len(e.Operands))
	}
	if operands > 0 {
		// The pass never puts text in arithmetic or the length of randomblob, nor arithmetic in a
		// concatenation or a call but randomblob, nor randomblob where a blob is not taken.
		blob := e.Kind == stmt.ExprCall && e.Function == stmt.FuncRandomblob
		text := !blob && (e.Kind == stmt.ExprConcat || e.Kind == stmt.ExprCall)
		number := p == placeArithmetic || p == placeLength
		if text && number || blob && !p.takes(TypeBlob) ||
			!text && !blob && !number && !condition && p != placeCompare {
			return 0, internalError("%v %v", nodeName(e.Kind, e.Function), p)
		}
	}
	operandPlace := placeOf(e.Kind, e.Function)
	var err error
	if operands > 0 {
		if n.left, err = x.add(e.Operands[0], operandPlace, columns, slot); err != nil {
			return 0, err
		}
	}
	switch {
	case e.Kind == stmt.ExprIn:
		for _, o := range e.Operands[1:] {
			j, err := x.add(o, operandPlace, columns, slot)
			if err != nil {
				return 0, err
			}
			n.list = append(n.list, j)
		}
	case operands > 1:
		if n.right, err = x.add(e.Operands[1], operandPlace, columns, slot); err != nil {
			return 0, err
		}
	}
	x.nodes = append(x.nodes, n)
	return int32(len(x.nodes) - 1), nil
}

// typeOfCurrent is the type of the function f of [stmt.Function.Current], which is never NULL.
func typeOfCurrent(f stmt.Function) Type {
	switch f {
	case stmt.FuncUnixepoch:
		return TypeInteger
	case stmt.FuncJulianday:
		return TypeReal
	}
	return TypeText
}

// nodeName of an operator of the kind k, or of a call of the function f, or of a literal, in a
// message: "+", "||", "lower", or "a literal".
func nodeName(k stmt.ExpressionKind, f stmt.Function) string {
	switch k {
	case stmt.ExprCall:
		return f.String()
	case stmt.ExprValue:
		return "a literal"
	case stmt.ExprParameter:
		return "a parameter"
	case stmt.ExprColumn:
		return "a column"
	}
	return k.String()
}

// hasParameter reports whether a node of x is a parameter, or IN of a subquery, whose values have a type
// that [Program.Bind] learns too.
func (x *Program) hasParameter() bool {
	for _, n := range x.nodes {
		if n.kind == stmt.ExprParameter || n.set > 0 {
			return true
		}
	}
	return false
}

// readsClock reports whether x has a call of a function that reads the time of the statement.
func (x *Program) readsClock() bool {
	for _, n := range x.nodes {
		if n.kind == stmt.ExprCall && (n.function == stmt.FuncStrftime || n.function.Current()) {
			return true
		}
	}
	return false
}

// calls reports whether x has a call of the function f.
func (x *Program) calls(f stmt.Function) bool {
	for _, n := range x.nodes {
		if n.kind == stmt.ExprCall && n.function == f {
			return true
		}
	}
	return false
}

// Type of the values of x, and true, if x has no parameter: [TypeInteger], [TypeReal], [TypeText],
// or [TypeBlob]. It is 0 and false if x has one, since its type then depends on the arguments, and
// [Bound.Type] gives it.
func (x *Program) Type() (Type, bool) {
	return x.typ, x.typ != 0
}

// typeOf x with the arguments args: the type of a literal, a column, or an argument is that of its
// value; that of a negation that of its operand; that of an operator of arithmetic [TypeNull] if an
// operand is NULL, which only an argument is for every row, or else [TypeReal] if an operand is a
// real, and [TypeInteger] otherwise; that of a concatenation, of lower, and of strftime [TypeNull]
// if an operand is NULL, and [TypeText] otherwise; and that of hex [TypeText], since hex(NULL) is
// the empty text; that of randomblob [TypeBlob], and that of a function of the current time
// [TypeText], [TypeInteger], or [TypeReal], since they are never NULL; and that of a comparison
// [TypeNull] if an operand is NULL, and [TypeInteger] otherwise, and that of a test for NULL
// [TypeInteger]; that of OR and AND [TypeNull] if every operand is NULL, and [TypeInteger] otherwise;
// and that of IN [TypeNull] if the operand before it is NULL or every element is,
// and [TypeInteger] otherwise. The error is a refusal for the first parameter, in the order of the text, whose
// argument is of a type that its place does not take, or else for a length of randomblob of
// arithmetic of a real, at the length, as "real as the length of randomblob", or else for a
// comparison of operands of two sorts that do not meet, as [sort.meets] says: "text compared with
// an integer", at the comparison, or for the first element of IN, in the order of the text, whose
// sort does not meet that of the operand before IN, at IN, as for a comparison of the two.
//
// IN of a subquery is a [TypeInteger], and its operand must meet the type of the values in sets.
func (x *Program) typeOf(args []*s4qlpb.Value, sets map[int]Set) (Type, error) {
	types := make([]Type, len(x.nodes))
	for i, n := range x.nodes {
		switch n.kind {
		case stmt.ExprValue:
			types[i] = n.value.Type()
		case stmt.ExprColumn, stmt.ExprAggregate:
			types[i] = n.typ
		case stmt.ExprParameter:
			if n.index >= len(args) {
				return 0, internalError("parameter %v of %v arguments", n.index+1, len(args))
			}
			var name string
			switch a := args[n.index]; a.WhichKind() {
			case s4qlpb.Value_Integer_case:
				types[i], name = TypeInteger, "an integer"
			case s4qlpb.Value_Real_case:
				types[i], name = TypeReal, "a real"
			case s4qlpb.Value_Text_case:
				types[i], name = TypeText, "text"
			case s4qlpb.Value_Blob_case:
				types[i], name = TypeBlob, "a blob"
			case s4qlpb.Value_Null_case:
				types[i] = TypeNull
			default:
				return 0, internalError("argument %v of no kind", n.index+1)
			}
			if p := n.place; types[i] != TypeNull && !p.takes(types[i]) {
				return 0, &stmt.NotSupportedError{What: fmt.Sprintf("argument %v %v, which is %v", n.index+1, p, name), Offset: n.span.Start}
			}
		case stmt.ExprNegate:
			types[i] = types[n.left]
		case stmt.ExprConcat:
			types[i] = TypeText
			if types[n.left] == TypeNull || types[n.right] == TypeNull {
				types[i] = TypeNull
			}
		case stmt.ExprCall:
			types[i] = TypeText
			switch {
			case n.function.Current():
				types[i] = typeOfCurrent(n.function)
			case n.function == stmt.FuncRandomblob && types[n.left] == TypeReal:
				// SQLite takes the integer part of a real as the length.
				return 0, &stmt.NotSupportedError{What: "real as the length of randomblob", Offset: x.nodes[n.left].span.Start}
			case n.function == stmt.FuncRandomblob:
				types[i] = TypeBlob
			case n.function != stmt.FuncHex && types[n.left] == TypeNull:
				types[i] = TypeNull
			}
		case stmt.ExprIsNull:
			types[i] = TypeInteger
		case stmt.ExprOr, stmt.ExprAnd:
			types[i] = TypeNull
			for _, j := range n.list {
				if types[j] != TypeNull {
					types[i] = TypeInteger
				}
			}
		case stmt.ExprIn:
			l := x.sortOf(n.left, types)
			if n.set > 0 {
				r := sortOfType(sets[n.set].Type())
				if sets[n.set].Arithmetic() {
					r = sortNumber
				}
				if !l.meets(r) {
					return 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v compared with %v%v", l, r, ConvertSet), Offset: n.span.Start}
				}
				types[i] = TypeInteger
				continue
			}
			null := true
			for _, j := range n.list {
				if r := x.sortOf(j, types); !l.meets(r) {
					return 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v compared with %v", l, r), Offset: n.span.Start}
				}
				null = null && types[j] == TypeNull
			}
			types[i] = TypeInteger
			if types[n.left] == TypeNull || null {
				types[i] = TypeNull
			}
		case stmt.ExprCompare:
			l, r := x.sortOf(n.left, types), x.sortOf(n.right, types)
			if !l.meets(r) {
				return 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v compared with %v", l, r), Offset: n.span.Start}
			}
			types[i] = TypeInteger
			if types[n.left] == TypeNull || types[n.right] == TypeNull {
				types[i] = TypeNull
			}
		default:
			switch l, r := types[n.left], types[n.right]; {
			case l == TypeNull || r == TypeNull:
				types[i] = TypeNull
			case l == TypeReal || r == TypeReal:
				types[i] = TypeReal
			default:
				types[i] = TypeInteger
			}
		}
	}
	return types[len(types)-1], nil
}

// sort of the values of an operand of a comparison, for the rule of exact types: the type of its
// values, and for an operand whose every value is NULL what it is. A literal NULL and an argument
// that is NULL meet every sort, arithmetic whose every value is NULL every number, and text whose
// every value is NULL text only.
type sort uint8

const (
	sortAny sort = iota
	sortInteger
	sortReal
	sortText
	sortBlob
	sortNumber
)

// String of the sort s, as a refusal names it: "an integer", "a real", "text", "a blob", "arithmetic
// of NULL", or "NULL".
func (s sort) String() string {
	switch s {
	case sortInteger:
		return "an integer"
	case sortReal:
		return "a real"
	case sortText:
		return "text"
	case sortBlob:
		return "a blob"
	case sortNumber:
		return "arithmetic of NULL"
	}
	return "NULL"
}

// meets reports whether values of the sorts s and o may be compared: where they are the same, or
// either is NULL, or one is arithmetic of NULL and the other a number. So an integer never meets a
// real, and a number never meets text or a blob.
func (s sort) meets(o sort) bool {
	number := func(s sort) bool { return s == sortInteger || s == sortReal || s == sortNumber }
	return s == o || s == sortAny || o == sortAny || s == sortNumber && number(o) || o == sortNumber && number(s)
}

// sortOfType of values of the type t, or sortAny for [TypeNull].
func sortOfType(t Type) sort {
	switch t {
	case TypeInteger:
		return sortInteger
	case TypeReal:
		return sortReal
	case TypeText:
		return sortText
	case TypeBlob:
		return sortBlob
	}
	return sortAny
}

// sortOf the node at the index i of x, whose type is in types.
func (x *Program) sortOf(i int32, types []Type) sort {
	if s := sortOfType(types[i]); s != sortAny {
		return s
	}
	switch x.nodes[i].kind {
	case stmt.ExprValue, stmt.ExprParameter:
		return sortAny
	case stmt.ExprAggregate:
		return x.nodes[i].nullSort
	case stmt.ExprConcat, stmt.ExprCall:
		return sortText
	}
	return sortNumber
}

// Env of a statement: what its expressions read beyond their rows and its arguments. Either
// function may be nil for an expression that does not call it, as [Program.Bind] says.
type Env struct {
	// Now gives the time of the statement, which every call of a function of date and time reads.
	Now func() time.Time
	// Random fills p with random bytes, at each call of randomblob, for each row. It keeps no
	// reference to p after it returns, since the blob of the call is p.
	Random func(p []byte)
	// Set gives the values of the subquery of IN or NOT IN of the number, or the refusal of it.
	Set func(number int) (Set, error)
}

// ConvertSet is what the refusal of IN of a subquery ends with where its values are of another type than
// the side on the left: what to write instead.
const ConvertSet = "; run the subquery as a statement of its own first, convert its values without rounding to the type of the other side in the application, for the number of a column, but not of an expression, in text to each spelling that the text has, and write them in the list"

// Set is the values of a subquery of IN or NOT IN.
type Set interface {
	// Type of the values, or [TypeNull] where every one is NULL. Arithmetic reports whether they are
	// then values of arithmetic, which meets numbers alone.
	Type() Type
	Arithmetic() bool
	// Open the set, before the operand on the left of IN is computed, each time that it is. It gives
	// the error of the subquery where it runs only now.
	Open() error
	// Find reports whether v is one of the values, as = compares them, whether one of them is NULL, and
	// whether there is none.
	Find(v Value) (found, null, empty bool, err error)
}

// Bound is a [Program] with the arguments of its statement, the length limit, and the [Env], from
// [Program.Bind]. The zero Bound is not bound, and its [Bound.Eval] fails.
type Bound struct {
	x     *Program
	args  []*s4qlpb.Value
	typ   Type
	limit int
	// now is the time of the statement, as a Julian day number times 86,400,000.
	now int64
	// random fills the bytes of a call of randomblob.
	random func(p []byte)
	// sets of the subqueries of IN, by their number, or nil without one.
	sets map[int]Set
}

// Bind the arguments args of the statement to x, by the numbers of its parameters, which count from
// 1, with the length limit, the largest text or blob in bytes that SQLite makes, which must be
// positive, and which Bind takes as SQLite does: a limit below 30 as 30, and one above
// 1,000,000,000 as 1,000,000,000; and with the env of the statement, whose Now gives the time of the
// statement that every call of a function of date and time reads, to the millisecond, rounded down, as
// SQLite reads the clock of the system, and whose Random gives the bytes of every call of randomblob. It gives the
// [Bound], or the [stmt.NotSupportedError] for the first parameter of x, in
// the order of the text, whose argument is of a type that its place does not take: "argument 2 in
// arithmetic, which is text" or "argument 2 in arithmetic, which is a blob" for an operand of
// arithmetic; "argument 2 in a concatenation, which is an integer", "..., which is a real", or
// "..., which is a blob" for an operand of ||, and the same "in a call of lower" or "in a call of
// strftime" for the argument of lower or the format of strftime; and "argument 2 in a call of hex,
// which is an integer" or "..., which is a real" for the argument of hex; "argument 2 as the length
// of randomblob, which is a real", "..., which is text", or "..., which is a blob" for the length of
// randomblob, whose argument may be NULL, which [Bound.Eval] refuses; or a refusal of the length of
// randomblob or of a comparison of two types, as [Check] gives it. Then it gives an [*Error] of the kind [ErrTooLong]
// for the first literal, in the order of the text, that is a text or a blob longer than the limit:
// SQLite fails for such a text with `string or blob too big`, where it computes the literal, and
// reads such a blob as NULL. Bound holds args, which must not change while it is used. The
// arguments are not checked otherwise: a real that is not finite gives what the arithmetic gives,
// an error that the result is not finite or a value, and a text or a blob longer than the limit,
// which SQLite refuses when it binds it, gives the error of the first operation that makes a text
// longer than the limit, or NULL. An expression without a parameter takes any args, also nil, and
// allocates nothing. Bind calls env.Now once, after every refusal and error, if x has a call of
// a function of date and time, and not otherwise; env.Now may be nil for an x without one, and env.Random for an x
// without a call of randomblob. Bind never calls env.Random.
func (x *Program) Bind(args []*s4qlpb.Value, limit int, env Env) (Bound, error) {
	switch {
	case len(x.nodes) == 0:
		return Bound{}, internalError("a program that is not checked")
	case limit < 1:
		return Bound{}, internalError("a length limit of %v", limit)
	}
	limit = min(max(limit, 30), 1_000_000_000)
	var sets map[int]Set
	for _, n := range x.nodes {
		if n.set == 0 {
			continue
		}
		if env.Set == nil {
			return Bound{}, internalError("IN of a subquery without its values")
		}
		s, err := env.Set(n.set)
		if err != nil {
			return Bound{}, err
		}
		if sets == nil {
			sets = map[int]Set{}
		}
		sets[n.set] = s
	}
	typ := x.typ
	if typ == 0 {
		var err error
		if typ, err = x.typeOf(args, sets); err != nil {
			return Bound{}, err
		}
	}
	for i := range x.nodes {
		if n := &x.nodes[i]; n.kind == stmt.ExprValue && len(n.value.text) > limit {
			return Bound{}, &Error{Kind: ErrTooLong, Op: n.kind, Span: n.span}
		}
	}
	b := Bound{x: x, args: args, typ: typ, limit: limit, random: env.Random, sets: sets}
	if x.calls(stmt.FuncRandomblob) && env.Random == nil {
		return Bound{}, internalError("a call of randomblob without random bytes")
	}
	if x.readsClock() {
		if env.Now == nil {
			return Bound{}, internalError("a function of date and time without the time of the statement")
		}
		b.now = julianMillis(env.Now())
	}
	return b, nil
}

// Type of the values of b: [TypeInteger], [TypeReal], [TypeText], [TypeBlob], or [TypeNull].
func (b Bound) Type() Type {
	return b.typ
}

// Slot of the values of b at position, for use as an aggregate slot in [CheckAggregate].
func (b Bound) Slot(position int) Slot {
	s := Slot{Position: position, Type: b.typ}
	if b.typ == TypeNull && b.x != nil && len(b.x.nodes) > 0 {
		switch b.x.nodes[len(b.x.nodes)-1].kind {
		case stmt.ExprValue, stmt.ExprParameter:
			s.nullSort = sortAny
		case stmt.ExprConcat, stmt.ExprCall:
			s.nullSort = sortText
		default:
			s.nullSort = sortNumber
		}
	}
	return s
}

// Eval b on the row, which holds the values of the columns of the table at their positions: its
// value, which has the [Bound.Type] of b or is NULL, or an [*Error].
//
// Each operator computes its left operand, then its right one, then itself, and the first error
// ends the evaluation. An operator with a NULL operand is NULL, and an error of its other operand
// still comes, so that whether an operator fails depends on its own operands only.
//
// Integers give an integer, and / truncates toward zero; an operand that is a real makes the
// operation real, and an integer operand is converted to the nearest real. A - before an operand is
// 0 minus the operand, as SQLite computes it, so that the negation of the real 0.0 or -0.0 is 0.0.
//
// A comparison is an operator too: NULL if an operand is NULL, and else the integer 1 or 0, with
// numbers compared by their value and text and blobs by their bytes. A test for NULL computes its
// operand, and is 1 or 0, never NULL. IN computes the operand before it and then every element, in
// the order of the text, also after one that is equal, so that an error of any of them comes; any
// text or blob element whose 1-column record ([InRecordLength]) exceeds the limit fails with
// [ErrTooLong]. It is 1 if the operand equals an element, as = compares them, and else NULL if the
// operand or an element is NULL, and else 0. NOT IN is 0 for 1, 1 for 0, and NULL for NULL.
//
// OR and AND are conditions, of which only whether they are true counts, so they compute no more than
// that takes, as SQLite does for a row that a condition keeps or leaves out. OR computes its operands
// from the left up to the first that is true, and is 1 then, and else NULL if one is NULL, and else 0.
// AND computes them up to the first that is not true, and is that one, 0 or NULL, and else 1. So the
// error of an operand after that one does not come.
//
// || joins the bytes of its operands; lower changes the ASCII letters A to Z to a to z and leaves
// every other byte as it is, as SQLite does without ICU; and hex writes each byte of a blob, or of
// the UTF-8 of a text, as two upper-case hexadecimal digits, and is the empty text for NULL. Each
// is an [ErrTooLong] where SQLite gives `string or blob too big`: a concatenation longer than the
// limit, lower of a text as long as the limit or longer, and hex of a text or a blob at least half
// as long as the limit, since SQLite allocates one byte more than the result.
//
// randomblob computes its length, then fills a new blob of that many bytes from the [Env], at each
// call: an [ErrRandomLength] for a length that is NULL or below 1, where SQLite gives one byte, and an
// [ErrTooLong] for a length above the limit, before anything is allocated, where SQLite gives
// `string or blob too big`.
//
// Arithmetic allocates nothing but an error, and so does a text operation whose result is one of its
// operands or empty: a concatenation with the empty text, lower of a text without an upper-case
// ASCII letter, and hex of the empty text, the empty blob, or NULL. Any other text operation
// allocates its result once. The text of a value is not copied from the row, the arguments, or a
// literal, so a value may share its bytes with them; Go's strings never change, so the caller may
// keep a value after the row changes, and a [Value.Proto] of it. A column of type BLOB alone is the
// one value whose bytes Eval copies.
func (b Bound) Eval(row []*s4qlpb.Value) (Value, error) {
	if b.x == nil {
		return Value{}, internalError("an expression that is not bound")
	}
	return b.evalNode(int32(len(b.x.nodes)-1), row)
}

// evalNode of the nodes at the index i on the row.
func (b Bound) evalNode(i int32, row []*s4qlpb.Value) (Value, error) {
	n := &b.x.nodes[i]
	switch n.kind {
	case stmt.ExprValue:
		return n.value, nil
	case stmt.ExprParameter, stmt.ExprColumn, stmt.ExprAggregate:
		p, err := b.leaf(n, row)
		if err != nil {
			return Value{}, err
		}
		if n.kind == stmt.ExprParameter {
			return valueOf(p, 0)
		}
		return valueOf(p, n.typ)
	case stmt.ExprNegate:
		v, err := b.evalNode(n.left, row)
		if err != nil || v.kind == kindNull {
			return v, err
		}
		return arithmetic(stmt.ExprSubtract, integerValue(0), v, n)
	case stmt.ExprCall:
		switch n.function {
		case stmt.FuncHex:
			return b.hex(n, row)
		case stmt.FuncStrftime:
			return b.strftime(n, row)
		case stmt.FuncRandomblob:
			return b.randomblob(n, row)
		case stmt.FuncDate, stmt.FuncTime, stmt.FuncDatetime, stmt.FuncUnixepoch, stmt.FuncJulianday:
			return b.current(n)
		case stmt.FuncLower:
		default:
			return Value{}, internalError("a call of function %v", int(n.function))
		}
		v, err := b.evalNode(n.left, row)
		if err != nil || v.kind == kindNull {
			return v, err
		}
		// SQLite allocates a byte more than the text, for the NUL at its end, and refuses that
		// allocation where it is larger than the limit.
		if len(v.text)+1 > b.limit {
			return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Function: n.function, Span: n.span}
		}
		return textValue(lower(v.text)), nil
	case stmt.ExprIsNull:
		v, err := b.evalNode(n.left, row)
		if err != nil {
			return Value{}, err
		}
		return truth(v.Null() == (n.op == stmt.OpIsNull)), nil
	case stmt.ExprIn:
		return b.in(n, row)
	case stmt.ExprOr, stmt.ExprAnd:
		return b.connective(n, row)
	}
	l, err := b.evalNode(n.left, row)
	if err != nil {
		return Value{}, err
	}
	r, err := b.evalNode(n.right, row)
	if err != nil {
		return Value{}, err
	}
	if l.kind == kindNull || r.kind == kindNull {
		return Value{}, nil
	}
	if n.kind == stmt.ExprCompare {
		return compare(n, l, r)
	}
	if n.kind == stmt.ExprConcat {
		if len(l.text)+len(r.text) > b.limit {
			return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Span: n.span}
		}
		return textValue(l.text + r.text), nil
	}
	return arithmetic(n.kind, l, r, n)
}

// leaf of the parameter or the column n: its value in the arguments or the row, which is not
// checked for the type of the column.
func (b Bound) leaf(n *node, row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if n.kind == stmt.ExprParameter {
		return b.args[n.index], nil
	}
	if n.index >= len(row) {
		return nil, internalError("the column at %v of a row of %v values", n.index, len(row))
	}
	return row[n.index], nil
}

// hex of the argument of the call n on the row. The bytes of an argument or a column are read
// where they are, so that a blob is not copied.
func (b Bound) hex(n *node, row []*s4qlpb.Value) (Value, error) {
	var s string
	var bs []byte
	switch o := &b.x.nodes[n.left]; o.kind {
	case stmt.ExprParameter, stmt.ExprColumn, stmt.ExprAggregate:
		p, err := b.leaf(o, row)
		if err != nil {
			return Value{}, err
		}
		var typ Type
		switch p.WhichKind() {
		case s4qlpb.Value_Text_case:
			s, typ = p.GetText(), TypeText
		case s4qlpb.Value_Blob_case:
			bs, typ = p.GetBlob(), TypeBlob
		case s4qlpb.Value_Null_case:
		default:
			return Value{}, internalError("a value of kind %v", p.WhichKind())
		}
		if (o.kind == stmt.ExprColumn || o.kind == stmt.ExprAggregate) && typ != 0 && typ != o.typ {
			return Value{}, internalError("a value of type %v in a column of type %v", typ, o.typ)
		}
	default:
		v, err := b.evalNode(n.left, row)
		if err != nil {
			return Value{}, err
		}
		s = v.text
	}
	// SQLite allocates two bytes for each byte and one more, for the NUL at the end, and refuses
	// that allocation where it is larger than the limit.
	if 2*(len(s)+len(bs))+1 > b.limit {
		return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Function: n.function, Span: n.span}
	}
	if bs != nil {
		return textValue(hexOf(bs)), nil
	}
	return textValue(hexOf(s)), nil
}

// strftime of the format, the argument of the call n, on the row, at the time of the statement: NULL
// for a format that is NULL; an [ErrTimeRange] for a time outside the range of SQLite's functions of
// date and time, from 1 to 464269060799999 as a Julian day number times 86,400,000, where SQLite
// gives NULL, but for strftime(format) after 9999, which it computes from a date of no time at all;
// NULL for a format that SQLite gives NULL for, as [strftime] says; an [ErrTooLong] where SQLite's
// buffer of the text must hold a byte more than the limit, for a text as long as the limit or
// longer, since SQLite allocates a byte more than the text, or for the room that SQLite asks for at
// a %f or a %J, as [strftime] says; or else the text.
func (b Bound) strftime(n *node, row []*s4qlpb.Value) (Value, error) {
	v, err := b.evalNode(n.left, row)
	if err != nil || v.kind == kindNull {
		return v, err
	}
	if err := b.timeRange(n); err != nil {
		return Value{}, err
	}
	s, long, ok := strftime(v.text, b.now, b.limit)
	switch {
	case !ok:
		return Value{}, nil
	case long:
		return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Function: n.function, Span: n.span}
	}
	return textValue(s), nil
}

// timeRange is an [ErrTimeRange] of the call n for a time of the statement outside the range of
// SQLite's functions of date and time, as [Bound.strftime] says, and nil inside it.
func (b Bound) timeRange(n *node) error {
	if b.now < 1 || b.now > 464269060799999 {
		return &Error{Kind: ErrTimeRange, Op: n.kind, Function: n.function, Span: n.span}
	}
	return nil
}

// current value of the call n of date, time, datetime, unixepoch, or julianday, at the time of the
// statement, or an [ErrTimeRange], as [Bound.strftime] gives it. Every text is shorter than the
// least length limit.
func (b Bound) current(n *node) (Value, error) {
	if err := b.timeRange(n); err != nil {
		return Value{}, err
	}
	switch n.function {
	case stmt.FuncUnixepoch:
		return integerValue(unixepoch(b.now)), nil
	case stmt.FuncJulianday:
		return realValue(float64(b.now) / dayMillis), nil
	case stmt.FuncDate:
		return textValue(dateText(dateOf(b.now))), nil
	case stmt.FuncTime:
		return textValue(timeText(dateOf(b.now))), nil
	}
	d := dateOf(b.now)
	return textValue(dateText(d) + " " + timeText(d)), nil
}

// randomblob of the length, the argument of the call n, on the row: a new blob of that many bytes
// from the random bytes of the [Env], or an [ErrRandomLength] or an [ErrTooLong], as [Bound.Eval]
// says. The length is checked against the limit before the blob is allocated.
func (b Bound) randomblob(n *node, row []*s4qlpb.Value) (Value, error) {
	v, err := b.evalNode(n.left, row)
	length := int64(v.bits)
	switch {
	case err != nil:
		return Value{}, err
	case v.kind == kindNull, v.kind == kindInteger && length < 1:
		return Value{}, &Error{Kind: ErrRandomLength, Op: n.kind, Function: n.function, Span: n.span}
	case v.kind != kindInteger:
		return Value{}, internalError("a length of randomblob of type %v", v.Type())
	case length > int64(b.limit):
		// SQLite refuses a length above the limit before it allocates, with no byte for a NUL.
		return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Function: n.function, Span: n.span}
	}
	p := make([]byte, length)
	b.random(p)
	// p is never written again, so the blob may share its bytes, as a string never changes.
	return blobValue(unsafe.String(unsafe.SliceData(p), len(p))), nil
}

// InRecordLength reports the byte length of SQLite's 1-column ephemeral index record holding a
// text or blob value of n bytes: a 1-byte header length, the varint serial type, and the n bytes
// of payload.
func InRecordLength(n int, text bool) int {
	serial := uint64(n)*2 + 12
	if text {
		serial++
	}
	varint := 1
	for serial >>= 7; serial != 0 && varint < 9; serial >>= 7 {
		varint++
	}
	return 1 + varint + n
}

// in gives IN or NOT IN of the node n on the row, as [Bound.Eval] says.
func (b Bound) in(n *node, row []*s4qlpb.Value) (Value, error) {
	if n.set > 0 {
		return b.inSet(n, row)
	}
	x, err := b.evalNode(n.left, row)
	if err != nil {
		return Value{}, err
	}
	found, null := false, x.Null()
	for _, j := range n.list {
		v, err := b.evalNode(j, row)
		switch {
		case err != nil:
			return Value{}, err
		case (v.kind == kindText || v.kind == kindBlob) && InRecordLength(len(v.text), v.kind == kindText) > b.limit:
			return Value{}, &Error{Kind: ErrTooLong, Op: n.kind, Span: n.span}
		case v.Null():
			null = true
		case !x.Null() && !found:
			if found, err = equal(x, v); err != nil {
				return Value{}, err
			}
		}
	}
	switch {
	case found:
		return truth(n.op == stmt.OpIn), nil
	case null:
		return Value{}, nil
	}
	return truth(n.op == stmt.OpNotIn), nil
}

// inSet gives IN or NOT IN of a subquery of the node n on the row. Of no values it is 0 and 1, also for
// NULL.
func (b Bound) inSet(n *node, row []*s4qlpb.Value) (Value, error) {
	set := b.sets[n.set]
	if err := set.Open(); err != nil {
		return Value{}, err
	}
	x, err := b.evalNode(n.left, row)
	if err != nil {
		return Value{}, err
	}
	found, null, empty, err := set.Find(x)
	switch {
	case err != nil:
		return Value{}, err
	case found:
		return truth(n.op == stmt.OpIn), nil
	case !empty && (null || x.Null()):
		return Value{}, nil
	}
	return truth(n.op == stmt.OpNotIn), nil
}

// connective gives OR or AND of the node n on the row, as [Bound.Eval] says.
func (b Bound) connective(n *node, row []*s4qlpb.Value) (Value, error) {
	null := false
	for _, j := range n.list {
		v, err := b.evalNode(j, row)
		switch {
		case err != nil:
			return Value{}, err
		case v.Null() && n.kind == stmt.ExprAnd:
			return Value{}, nil
		case v.Null():
			null = true
		case (v.bits == 1) == (n.kind == stmt.ExprOr):
			return v, nil
		}
	}
	if null {
		return Value{}, nil
	}
	return truth(n.kind == stmt.ExprAnd), nil
}

// equal reports whether the values l and r, neither NULL and of the same type, are equal, as
// [compare] compares them for =.
func equal(l, r Value) (bool, error) {
	v, err := compare(&node{op: stmt.OpEqual}, l, r)
	return v.bits == 1, err
}

// truth of b as SQLite gives it: the integer 1 for true, and 0 for false.
func truth(b bool) Value {
	if b {
		return integerValue(1)
	}
	return integerValue(0)
}

// compare the values l and r of the comparison n, which are not NULL and of the same type, as the rule
// of exact types makes them, as SQLite compares them: integers and reals by their number, with 0.0
// the same as -0.0, and text and blobs by their bytes, the shorter first where it begins the other,
// as the collation BINARY compares text. It gives [truth] of the comparison.
func compare(n *node, l, r Value) (Value, error) {
	var c int
	switch {
	case l.kind != r.kind:
		return Value{}, internalError("a comparison of %v with %v", l.Type(), r.Type())
	case l.kind == kindInteger:
		c = cmp.Compare(int64(l.bits), int64(r.bits))
	case l.kind == kindReal:
		c = cmp.Compare(math.Float64frombits(l.bits), math.Float64frombits(r.bits))
	default:
		c = strings.Compare(l.text, r.text)
	}
	switch n.op {
	case stmt.OpEqual:
		return truth(c == 0), nil
	case stmt.OpNotEqual:
		return truth(c != 0), nil
	case stmt.OpLess:
		return truth(c < 0), nil
	case stmt.OpLessOrEqual:
		return truth(c <= 0), nil
	case stmt.OpGreater:
		return truth(c > 0), nil
	case stmt.OpGreaterOrEqual:
		return truth(c >= 0), nil
	}
	return Value{}, internalError("a comparison of the operator %v", int(n.op))
}

// lower of s: s with the ASCII letters A to Z as a to z, and every other byte as it is. It is s
// itself where s has no such letter.
func lower(s string) string {
	i := 0
	for i < len(s) && (s[i] < 'A' || s[i] > 'Z') {
		i++
	}
	if i == len(s) {
		return s
	}
	var t strings.Builder
	t.Grow(len(s))
	t.WriteString(s[:i])
	for ; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		t.WriteByte(c)
	}
	return t.String()
}

// hexOf the bytes of s: two upper-case hexadecimal digits for each, or "" for none.
func hexOf[T string | []byte](s T) string {
	if len(s) == 0 {
		return ""
	}
	const digits = "0123456789ABCDEF"
	var t strings.Builder
	t.Grow(2 * len(s))
	for i := range len(s) {
		t.WriteByte(digits[s[i]>>4])
		t.WriteByte(digits[s[i]&0xf])
	}
	return t.String()
}

// arithmetic of the operator op on the values l and r, neither NULL, for the node n, whose kind and
// span an error names.
func arithmetic(op stmt.ExpressionKind, l, r Value, n *node) (Value, error) {
	if l.kind == kindInteger && r.kind == kindInteger {
		v, kind := integerArithmetic(op, int64(l.bits), int64(r.bits))
		switch {
		case errors.Is(kind, ErrInternal):
			return Value{}, kind
		case kind != nil:
			return Value{}, &Error{Kind: kind, Op: n.kind, Span: n.span}
		}
		return integerValue(v), nil
	}
	a, b := l.float(), r.float()
	var f float64
	// Each result is converted to float64 explicitly, which rounds it, so that the compiler may not
	// fuse a multiplication and an addition into one instruction, as SQLite never does.
	switch op {
	case stmt.ExprAdd:
		f = float64(a + b)
	case stmt.ExprSubtract:
		f = float64(a - b)
	case stmt.ExprMultiply:
		f = float64(a * b)
	case stmt.ExprDivide:
		if b == 0 {
			return Value{}, &Error{Kind: ErrDivisionByZero, Op: n.kind, Span: n.span}
		}
		f = float64(a / b)
	default:
		return Value{}, internalError("arithmetic of the operator %v", op)
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return Value{}, &Error{Kind: ErrNotFinite, Op: n.kind, Span: n.span}
	}
	return realValue(f), nil
}

// integerArithmetic of the operator op on a and b: the result, or the kind of the error, an
// overflow or a division by zero, or an internal error for an operator that is not arithmetic.
func integerArithmetic(op stmt.ExpressionKind, a, b int64) (int64, error) {
	switch op {
	case stmt.ExprAdd:
		c := a + b
		if (a^c)&(b^c) < 0 {
			return 0, ErrOverflow
		}
		return c, nil
	case stmt.ExprSubtract:
		c := a - b
		if (a^b)&(a^c) < 0 {
			return 0, ErrOverflow
		}
		return c, nil
	case stmt.ExprMultiply:
		hi, lo := bits.Mul64(magnitude(a), magnitude(b))
		negative := (a < 0) != (b < 0)
		switch {
		case hi != 0, !negative && lo > math.MaxInt64, negative && lo > 1<<63:
			return 0, ErrOverflow
		case negative:
			return int64(-lo), nil
		}
		return int64(lo), nil
	case stmt.ExprDivide:
		switch {
		case b == 0:
			return 0, ErrDivisionByZero
		case a == math.MinInt64 && b == -1:
			return 0, ErrOverflow
		}
		return a / b, nil
	}
	return 0, internalError("arithmetic of the operator %v", op)
}

// magnitude of i, its absolute value, which fits a uint64 also for the smallest integer.
func magnitude(i int64) uint64 {
	if i < 0 {
		return -uint64(i)
	}
	return uint64(i)
}
