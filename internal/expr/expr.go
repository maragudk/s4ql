// Package expr evaluates a [stmt.Expression] over the values of a row and the arguments of a
// statement: the arithmetic +, -, *, and / on integers and reals, and - before an operand; the
// concatenation || of text; the functions lower, hex, strftime, and randomblob, and date, time,
// datetime, unixepoch, and julianday of the current time; CASE and the functions coalesce, ifnull,
// nullif, iif, and if, which give the value of one of their operands; and, as the whole expression or
// as a condition of CASE or iif, a comparison, a test for NULL, IN and NOT IN of a list, and LIKE and NOT LIKE, and OR and
// AND of those, which give the integer 1 or 0, or NULL. For every expression it gives the
// value that SQLite gives, bit for bit and of the same type, or an error, and never another value;
// for randomblob, a blob of the length that SQLite gives, of bytes from the [Env] of the statement.
//
// An expression is checked once, before any row is read, by [Check], which finds its columns and
// refuses one of a type that its place does not take: text or a blob in arithmetic, a number or a
// blob in a concatenation or as the argument of lower, a number as the argument of hex, and
// anything but an integer as the length of randomblob; and
// operands of two types in a comparison, by the rule of exact types. LIKE takes every type, and
// reads the text of each value. A value that CASE or a function
// may give stands where the whole of it stands, and is held to the same rule. Once the arguments of the
// statement are known, [Program.Bind] refuses an argument of such a type in the same way, and gives
// the type of the result. [Bound.Eval] then computes the value for a row, or gives an
// [*Error]: for an integer overflow, a division by zero, or a real result that is not finite, where
// SQLite gives a real, NULL, or an infinity; and for a text longer than the length limit, where
// SQLite fails too; for a pattern or an escape character that LIKE refuses, as SQLite does; and for a
// length of randomblob that is NULL or below 1, where SQLite gives one byte. Arithmetic allocates nothing; an operation that makes new text or a blob allocates it.
package expr

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"
	"time"
	"unsafe"

	"maragu.dev/s4ql/internal/jsondoc"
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
	// TypeNumber is an expression whose values are integers and reals, or NULL: a CASE or a function
	// that gives one of several values, of which some are of [TypeInteger] and some of [TypeReal], and
	// arithmetic of it.
	TypeNumber
	// TypeMixed is an expression whose values are of several types, or NULL, not only numbers.
	TypeMixed
)

// String of the type: "integer", "real", "null", "text", "blob", "number", or "mixed", or "" for no
// type.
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
	case TypeNumber:
		return "number"
	case TypeMixed:
		return "mixed"
	}
	return ""
}

// Column of a table, as an expression reads it from a row: the position of its value in the row,
// from 0, and its declared type.
type Column struct {
	Position int
	Type     s4qlpb.Type
}

// The types of a [Column] of the rows of another select, whose values are of several types. No table has
// a column of one, and the commit format has neither.
const (
	// ColumnNumber is a column of [TypeNumber].
	ColumnNumber s4qlpb.Type = -1
	// ColumnMixed is a column of [TypeMixed].
	ColumnMixed s4qlpb.Type = -2
)

// Slot of an aggregate result in the row passed to [Bound.Eval]: its position in the row, from 0,
// and its type, that of a sum of integers and reals being [TypeNumber]. For a compound
// expression bound as a [Bound], [Bound.Slot] preserves the sort of a [TypeNull] result so that a
// comparison against it keeps the rule of exact types.
type Slot struct {
	Position int
	Type     Type
	// valueSort of the values of a slot of [TypeNull], and of one that gives the value of one of several
	// operands, some of which may be NULL for the arguments of the statement.
	valueSort sort
}

// Program of a checked expression, with its columns resolved to their positions in a row, in the
// form that [Bound.Eval] computes. It is not changed after [Check], so it is safe for concurrent use.
// The zero Program is not checked, and its [Program.Bind] fails.
type Program struct {
	// nodes of the expression, each operator after its operands, so that the last is the root.
	nodes []node
	// typ is the type of the expression, or 0 if it has a parameter, and sort the sort of its values
	// then.
	typ  Type
	sort sort
}

// place of a node: what the node above it takes. The places from [placeArgument] on are those of the
// arguments of the functions that [stmt.Function.Computes], as [argumentPlace] gives them.
type place uint16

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
	// placeCompare is an operand of a comparison, of a test for NULL, or of LIKE, which takes every
	// type, and a literal NULL.
	placeCompare
	// placeCondition is a condition of CASE or iif, or an operand of OR and AND: a comparison, a test for
	// NULL, IN, LIKE, or an OR or AND of its own.
	placeCondition
	// placeArgument is less than the place of every argument, which has a [stmt.Argument] added to it, and
	// the function in its upper byte.
	placeArgument
	// placeCompared is added to the place of an argument for a value of a call there that
	// [stmt.Function.Compares].
	placeCompared place = 1 << 15
)

// argumentPlace of the argument at i of the function f, which [stmt.Function.Computes].
func argumentPlace(f stmt.Function, i int) place {
	return placeArgument + place(f.Argument(i)) | place(f)<<8
}

// argument that p is a place of, or 0 for a place that [argumentPlace] does not give.
func (p place) argument() stmt.Argument {
	if p < 1<<8 {
		return 0
	}
	return stmt.Argument(p&0xff - placeArgument)
}

// takesNull reports whether the literal NULL may stand in the place p, where nothing chooses it.
func (p place) takesNull() bool {
	return p == placeCompare || p.argument() == stmt.ArgAny
}

// advice of a refusal of a value of another type than p takes: the CAST that converts it as SQLite
// does, or nothing.
func (p place) advice() string {
	advice := ""
	switch p.argument() {
	case stmt.ArgText, stmt.ArgTextOrBlob:
		advice = "; write CAST(... AS TEXT)"
	case stmt.ArgInteger:
		advice = "; write CAST(... AS INTEGER)"
	case stmt.ArgNumber:
		advice = "; write CAST(... AS REAL)"
	}
	if advice != "" && p&placeCompared != 0 {
		// A CAST of one value changes what it compares as.
		advice += " around the outermost min, max, or nullif in the argument"
	}
	return advice
}

// String of the place, as a refusal or an internal error names it: "in arithmetic".
func (p place) String() string {
	if p.argument() != 0 {
		return "in a call of " + stmt.Function(p&^placeCompared>>8).String()
	}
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
	switch p.argument() {
	case stmt.ArgText:
		return t == TypeText
	case stmt.ArgTextOrBlob:
		return t == TypeText || t == TypeBlob
	case stmt.ArgInteger:
		return t == TypeInteger
	case stmt.ArgAny:
		return true
	}
	switch p {
	case placeConcat, placeLower, placeStrftime:
		return t == TypeText
	case placeHex:
		return t == TypeText || t == TypeBlob
	case placeLength, placeCondition:
		return t == TypeInteger
	case placeRoot, placeCompare:
		return true
	}
	return t == TypeInteger || t == TypeReal || t == TypeNumber
}

// placeOf an operand of a node of the kind k. The function f is that of a call, and one that takes an
// operand. [Program.addChoice] has the places of a node that gives the value of one of its operands.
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
	case k == stmt.ExprCompare || k == stmt.ExprIsNull || k == stmt.ExprIn || k == stmt.ExprLike:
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
	// op of a comparison, a test for NULL, IN of a list, or LIKE.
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
	// left one, and its elements in list, and so LIKE its pattern and its escape character. OR and AND
	// have neither.
	left, right int32
	// list of the elements of IN, of the pattern of LIKE and its escape character, or of the operands of
	// OR and AND, or of all those of CASE or of a
	// function that gives one of them, or of one that [stmt.Function.Computes], as indexes in the nodes,
	// in the order of the text.
	list []int32
	// set is the number of the subquery of IN, whose list is nil then, or 0.
	set int
	// path of a function that [stmt.Function.ReadsJSON], or nil.
	path *jsondoc.Path
	// choices are the operands in list whose value the node may give, as [stmt.Expression.Choices] says.
	choices []int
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
		var err error
		if x.typ, x.sort, err = x.typeOf(nil, nil); err != nil {
			return nil, err
		}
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
		var err error
		if x.typ, x.sort, err = x.typeOf(nil, nil); err != nil {
			return nil, err
		}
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
	case ColumnNumber:
		return TypeNumber
	case ColumnMixed:
		return TypeMixed
	}
	return 0
}

// add the node e, in the place p, and its operands to x, its operands first, with the columns that
// [Check] resolved by their folded names (or slot for [CheckAggregate]), and give the index of e in
// the nodes.
func (x *Program) add(e stmt.Expression, p place, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (int32, error) {
	return x.addNode(e, p, false, columns, slot)
}

// addNode is [Program.add] for a node that is chosen, a value that a CASE or a function in the place p
// may give, or not: a chosen one may be the literal NULL in every place.
func (x *Program) addNode(e stmt.Expression, p place, chosen bool, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (int32, error) {
	if p == placeRoot && !chosen && (e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter) {
		// A literal or a parameter alone is no operator and no call, and is held to the rules of
		// arithmetic.
		p = placeArithmetic
	}
	// condition reports whether a comparison, a test for NULL, IN, OR, or AND may stand there: not
	// as a value that a CASE or a function gives.
	condition := p == placeRoot && !chosen || p == placeCondition
	if p == placeCondition {
		switch e.Kind {
		case stmt.ExprCompare, stmt.ExprIsNull, stmt.ExprIn, stmt.ExprLike, stmt.ExprOr, stmt.ExprAnd:
		default:
			return 0, internalError("%v %v", nodeName(e.Kind, e.Function), p)
		}
	}
	// A slot holds the value of a key of GROUP BY, and takes the place of any kind of node, so
	// the kind of a condition is checked before.
	if slot != nil && e.Group != 0 {
		e.Kind = stmt.ExprAggregate
	}
	if e.Chooses() {
		return x.addChoice(e, p, columns, slot)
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
		if _, null := e.Value.(stmt.Null); null && chosen {
			break
		}
		// An integer literal below 1 as the length of randomblob is computed to [ErrRandomLength], as
		// any other length below 1 is.
		if _, null := e.Value.(stmt.Null); null != (p.takesNull() && n.value.Null()) || !p.takes(n.value.Type()) {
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
			what := fmt.Sprintf("column of type %v %v%v", strings.TrimPrefix(c.Type.String(), "TYPE_"), p, p.advice())
			if n.typ == TypeMixed || n.typ == TypeNumber {
				advice := OneType
				if a := p.argument(); a == stmt.ArgText || a == stmt.ArgInteger || a != 0 && n.typ == TypeNumber {
					// The CAST converts each value as SQLite does, which it does not for a blob that length takes.
					advice = p.advice()
				}
				what = fmt.Sprintf("column of values of several types %v%v", p, advice)
			}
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
		case s.Type < TypeInteger || s.Type > TypeNumber:
			return 0, internalError("an aggregate slot of type %v", int(s.Type))
		case s.Type != TypeNull && !p.takes(s.Type):
			what := fmt.Sprintf("aggregate of type %v %v%v", s.Type, p, p.advice())
			return 0, &stmt.NotSupportedError{What: what, Offset: e.Span.Start}
		case s.Position < 0:
			return 0, internalError("an aggregate slot at position %v", s.Position)
		}
		n.typ = s.Type
		n.nullSort = s.valueSort
		n.index = s.Position
	case stmt.ExprNegate:
		operands = 1
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		operands = 2
	case stmt.ExprCall:
		if e.Function.Computes() {
			return x.addComputed(e, p, columns, slot)
		}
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
	case stmt.ExprLike:
		// The pass gives LIKE as the whole value of a result column, or as a condition, only.
		if !condition || e.Operator != stmt.OpLike && e.Operator != stmt.OpNotLike || len(e.Operands) < 2 || len(e.Operands) > 3 {
			return 0, internalError("%v of the operator %v with %v operands %v", e.Kind, int(e.Operator), len(e.Operands), p)
		}
		n.op = e.Operator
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
		if text && !p.takes(TypeText) || blob && !p.takes(TypeBlob) || !text && !blob && !p.takes(TypeInteger) {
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
	case e.Kind == stmt.ExprIn || e.Kind == stmt.ExprLike:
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

// addComputed adds the call e, in the place p, of a function that [stmt.Function.Computes], and its
// arguments to x, as [Program.add] does.
func (x *Program) addComputed(e stmt.Expression, p place, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (int32, error) {
	least, most := e.Function.Arguments()
	if len(e.Operands) < least || most > 0 && len(e.Operands) > most {
		return 0, internalError("a call of function %v with %v operands", int(e.Function), len(e.Operands))
	}
	result := typeOfResult(e.Function)
	switch {
	case result != 0 && !p.takes(result) && (result != TypeReal || !p.takes(TypeInteger)):
		// [Program.typeOf] refuses a real where an integer is taken.
		return 0, internalError("%v %v", e.Function, p)
	case result == 0 && e.Function == stmt.FuncAbs && !p.takes(TypeInteger):
		return 0, internalError("%v %v", e.Function, p)
	case result == 0 && e.Function != stmt.FuncAbs && !p.takes(TypeText) && !p.takes(TypeBlob):
		return 0, internalError("%v %v", e.Function, p)
	}
	n := node{kind: e.Kind, function: e.Function, place: p, span: e.Span}
	if e.Function.ReadsJSON() {
		var err error
		if n.path, err = pathOf(e); err != nil {
			return 0, err
		}
	}
	for i, o := range e.Operands {
		j, err := x.add(o, argumentPlace(e.Function, i), columns, slot)
		if err != nil {
			return 0, err
		}
		n.list = append(n.list, j)
	}
	x.nodes = append(x.nodes, n)
	return int32(len(x.nodes) - 1), nil
}

// typeOfResult of the function f, which [stmt.Function.Computes], or 0 where its values have the type of
// its first argument.
func typeOfResult(f stmt.Function) Type {
	switch f.Result() {
	case stmt.TypeInteger:
		return TypeInteger
	case stmt.TypeReal:
		return TypeReal
	case stmt.TypeText:
		return TypeText
	case stmt.TypeBlob:
		return TypeBlob
	}
	return 0
}

// typeOfComputed is the type of the values of the call n of a function that [stmt.Function.Computes],
// where types has the types of its arguments and of all that they hold: [TypeNull] where an argument
// is NULL that makes the call NULL, and else the type of its result. The error is a refusal of a real
// where the function takes an integer, at the argument, and at the call of a text and a blob in one call
// of instr, and of a substr of a blob in a place that takes none.
func (x *Program) typeOfComputed(n *node, types []Type) (Type, error) {
	null := false
	for i, j := range n.list {
		t := types[j]
		if n.function.Argument(i) == stmt.ArgInteger && (t == TypeReal || t == TypeNumber) {
			// SQLite takes the integer part of the real.
			p := argumentPlace(n.function, i)
			return 0, &stmt.NotSupportedError{What: fmt.Sprintf("real %v%v", p, p.advice()), Offset: x.nodes[j].span.Start}
		}
		null = null || t == TypeNull && n.function.GivesNull(i)
	}
	if n.function == stmt.FuncInstr {
		if l, r := x.sortOf(n.list[0], types), x.sortOf(n.list[1], types); !l.meets(r) {
			return 0, &stmt.NotSupportedError{What: "text and a blob in a call of instr; write CAST(... AS TEXT) for the blob", Offset: n.span.Start}
		}
	}
	if (n.function == stmt.FuncSubstr || n.function == stmt.FuncSubstring) && !n.place.takes(TypeBlob) {
		if s := x.sortOf(n.list[0], types); s == sortBlob || s.several() {
			return 0, &stmt.NotSupportedError{What: fmt.Sprintf("blob %v%v", n.place, n.place.advice()), Offset: n.span.Start}
		}
	}
	switch t := typeOfResult(n.function); {
	case null:
		return TypeNull, nil
	case t != 0:
		return t, nil
	}
	return types[n.list[0]], nil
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

// addChoice adds the node e, in the place p, that gives the value of one of its operands, and its
// operands to x, as [Program.add] does. Each value that e may give stands in p; each condition in
// [placeCondition]; and the operand of CASE, the values that it is compared with, and the second
// argument of nullif in [placeCompare].
func (x *Program) addChoice(e stmt.Expression, p place, columns map[string]Column, slot func(stmt.Expression) (Slot, error)) (int32, error) {
	n := node{kind: e.Kind, function: e.Function, place: p, span: e.Span}
	least, other := 2, placeCondition
	switch {
	case e.Kind == stmt.ExprMatch:
		least, other = 3, placeCompare
	case e.Function == stmt.FuncNullif:
		other = placeCompare
	}
	two := e.Function == stmt.FuncIfnull || e.Function == stmt.FuncNullif
	if len(e.Operands) < least || two && len(e.Operands) != 2 {
		return 0, internalError("%v with %v operands", nodeName(e.Kind, e.Function), len(e.Operands))
	}
	n.choices = e.Choices()
	next := n.choices
	for i, o := range e.Operands {
		at, chosen := other, len(next) > 0 && next[0] == i
		if chosen {
			at, next = p, next[1:]
			if p.argument() != 0 && e.Function.Compares() {
				at |= placeCompared
			}
		}
		// A literal and a parameter that a value is compared with are held to nothing of their own.
		j, err := x.addNode(o, at, chosen, columns, slot)
		if err != nil {
			return 0, err
		}
		n.list = append(n.list, j)
	}
	x.nodes = append(x.nodes, n)
	return int32(len(x.nodes) - 1), nil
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

// typeOf x with the arguments args, and the sort of its values: the type of a literal, a column, or an argument is that of its
// value; that of a negation that of its operand; that of an operator of arithmetic [TypeNull] if an
// operand is NULL, which only an argument is for every row, or else [TypeReal] if an operand is a
// real, and [TypeInteger] otherwise; that of a concatenation, of lower, and of strftime [TypeNull]
// if an operand is NULL, and [TypeText] otherwise; and that of hex [TypeText], since hex(NULL) is
// the empty text; that of randomblob [TypeBlob], and that of a function of the current time
// [TypeText], [TypeInteger], or [TypeReal], since they are never NULL; and that of a comparison
// [TypeNull] if an operand is NULL, and [TypeInteger] otherwise, and that of a test for NULL
// [TypeInteger]; that of OR and AND [TypeNull] if every operand is NULL, and [TypeInteger] otherwise;
// that of LIKE [TypeNull] if an operand is NULL, and [TypeInteger] otherwise;
// and that of IN [TypeNull] if the operand before it is NULL or every element is,
// and [TypeInteger] otherwise; and that of a CASE or a function that gives one of several values the
// type of all of them that are not [TypeNull], or [TypeNumber] or [TypeMixed] where they differ. The
// error is a refusal for the first parameter, in the order of the text, whose
// argument is of a type that its place does not take, or else for a length of randomblob of
// arithmetic of a real, at the length, as "real as the length of randomblob", or else for a
// comparison of operands of two sorts that do not meet, as [sort.meets] says: "text compared with
// an integer", at the comparison, or for the first element of IN, in the order of the text, whose
// sort does not meet that of the operand before IN, at IN, as for a comparison of the two, or for the
// first value that does not meet the operand of its CASE, at the value, or for the two arguments of
// nullif, at the call.
//
// IN of a subquery is a [TypeInteger], and its operand must meet the type of the values in sets.
func (x *Program) typeOf(args []*s4qlpb.Value, sets map[int]Set) (Type, sort, error) {
	types := make([]Type, len(x.nodes))
	for i, n := range x.nodes {
		switch n.kind {
		case stmt.ExprValue:
			types[i] = n.value.Type()
		case stmt.ExprColumn, stmt.ExprAggregate:
			types[i] = n.typ
		case stmt.ExprParameter:
			if n.index >= len(args) {
				return 0, 0, internalError("parameter %v of %v arguments", n.index+1, len(args))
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
				return 0, 0, internalError("argument %v of no kind", n.index+1)
			}
			if p := n.place; types[i] != TypeNull && !p.takes(types[i]) {
				return 0, 0, &stmt.NotSupportedError{What: fmt.Sprintf("argument %v %v, which is %v%v", n.index+1, p, name, p.advice()), Offset: n.span.Start}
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
			case n.function.Computes():
				t, err := x.typeOfComputed(&x.nodes[i], types)
				if err != nil {
					return 0, 0, err
				}
				types[i] = t
			case n.function.Chooses():
				t, err := x.typeOfChoice(&x.nodes[i], types)
				if err != nil {
					return 0, 0, err
				}
				types[i] = t
			case n.function.Current():
				types[i] = typeOfCurrent(n.function)
			case n.function == stmt.FuncRandomblob && (types[n.left] == TypeReal || types[n.left] == TypeNumber):
				// SQLite takes the integer part of a real as the length.
				return 0, 0, &stmt.NotSupportedError{What: "real as the length of randomblob", Offset: x.nodes[n.left].span.Start}
			case n.function == stmt.FuncRandomblob:
				types[i] = TypeBlob
			case n.function != stmt.FuncHex && types[n.left] == TypeNull:
				types[i] = TypeNull
			}
		case stmt.ExprCase, stmt.ExprMatch:
			t, err := x.typeOfChoice(&x.nodes[i], types)
			if err != nil {
				return 0, 0, err
			}
			types[i] = t
		case stmt.ExprIsNull:
			types[i] = TypeInteger
		case stmt.ExprOr, stmt.ExprAnd:
			types[i] = TypeNull
			for _, j := range n.list {
				if types[j] != TypeNull {
					types[i] = TypeInteger
				}
			}
		case stmt.ExprLike:
			types[i] = TypeInteger
			if types[n.left] == TypeNull || slices.ContainsFunc(n.list, func(j int32) bool { return types[j] == TypeNull }) {
				types[i] = TypeNull
			}
		case stmt.ExprIn:
			l := x.sortOf(n.left, types)
			if n.set > 0 {
				r := sortOfType(sets[n.set].Type())
				if sets[n.set].Arithmetic() {
					r = sortNumber
				}
				switch {
				case l.several() || r.several():
					return 0, 0, unmet(l, r, n.span.Start)
				case !l.meets(r):
					return 0, 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v compared with %v%v", l, r, ConvertSet), Offset: n.span.Start}
				}
				types[i] = TypeInteger
				continue
			}
			null := true
			for _, j := range n.list {
				if r := x.sortOf(j, types); !l.meets(r) {
					return 0, 0, unmet(l, r, n.span.Start)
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
				return 0, 0, unmet(l, r, n.span.Start)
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
			case l == TypeNumber || r == TypeNumber:
				types[i] = TypeNumber
			default:
				types[i] = TypeInteger
			}
		}
	}
	root := len(types) - 1
	return types[root], x.sortOf(int32(root), types), nil
}

// typeOfChoice is the type of the node n that gives the value of one of its operands, whose types are
// in types, as [Program.typeOf] says, or the refusal of what it compares.
func (x *Program) typeOfChoice(n *node, types []Type) (Type, error) {
	switch {
	case n.function == stmt.FuncNullif:
		if l, r := x.sortOf(n.list[0], types), x.sortOf(n.list[1], types); !l.meets(r) {
			return 0, unmet(l, r, n.span.Start)
		}
	case n.kind == stmt.ExprMatch:
		l := x.sortOf(n.list[0], types)
		for i := 1; i+1 < len(n.list); i += 2 {
			if r := x.sortOf(n.list[i], types); !l.meets(r) {
				return 0, unmet(l, r, x.nodes[n.list[i]].span.Start)
			}
		}
	case n.function == stmt.FuncMin || n.function == stmt.FuncMax:
		s, null := sortAny, false
		for _, j := range n.list {
			o := x.sortOf(j, types)
			if o.several() {
				return 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v in a call of %v%v", o, n.function, OneType), Offset: n.span.Start}
			}
			if !s.meets(o) {
				return 0, &stmt.NotSupportedError{What: fmt.Sprintf("%v compared with %v in a call of %v; write every argument with one type, such as 0.0 instead of 0 beside a real", s, o, n.function), Offset: n.span.Start}
			}
			s = s.join(o)
			null = null || types[j] == TypeNull
		}
		if null {
			return TypeNull, nil
		}
	}
	typ := TypeNull
	for _, c := range n.choices {
		typ = typ.join(types[n.list[c]])
	}
	return typ, nil
}

// join of the types t and o: the type of an expression whose values are of either.
func (t Type) join(o Type) Type {
	number := func(t Type) bool { return t == TypeInteger || t == TypeReal || t == TypeNumber }
	switch {
	case t == o || o == TypeNull:
		return t
	case t == TypeNull:
		return o
	case number(t) && number(o):
		return TypeNumber
	}
	return TypeMixed
}

// OneType is what a refusal of values of several types says to write.
const OneType = "; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"

// unmet is the refusal of a comparison of the sorts l and r at the offset.
func unmet(l, r sort, offset int) error {
	what := fmt.Sprintf("%v compared with %v", l, r)
	if l.several() || r.several() {
		what += OneType
	}
	return &stmt.NotSupportedError{What: what, Offset: offset}
}

// sort of the values of an operand of a comparison, for the rule of exact types: the type of its
// values, and for an operand whose every value is NULL what it is. A literal NULL and an argument
// that is NULL meet every sort, arithmetic whose every value is NULL every number, and text whose
// every value is NULL text only. Values of several types, which only a CASE or a function that gives one
// of them has, meet nothing, not even NULL.
type sort uint8

const (
	sortAny sort = iota
	sortInteger
	sortReal
	sortText
	sortBlob
	sortNumber
	// sortNumbers is integers and reals, and sortMixed values of several types that are not all numbers.
	sortNumbers
	sortMixed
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
	case sortNumbers:
		return "integers and reals"
	case sortMixed:
		return "values of several types"
	}
	return "NULL"
}

// several reports whether the values of the sort s are of several types.
func (s sort) several() bool {
	return s == sortNumbers || s == sortMixed
}

// number reports whether s is a sort of numbers of one type, or arithmetic of NULL.
func (s sort) number() bool {
	return s == sortInteger || s == sortReal || s == sortNumber
}

// join of the sorts s and o: the sort of an expression whose values are of either.
func (s sort) join(o sort) sort {
	switch {
	case s == o || o == sortAny:
		return s
	case s == sortAny:
		return o
	case s == sortNumber && o.number():
		return o
	case o == sortNumber && s.number():
		return s
	case (s.number() || s == sortNumbers) && (o.number() || o == sortNumbers):
		return sortNumbers
	}
	return sortMixed
}

// meets reports whether values of the sorts s and o may be compared: where they are the same, or
// either is NULL, or one is arithmetic of NULL and the other a number. So an integer never meets a
// real, and a number never meets text or a blob.
func (s sort) meets(o sort) bool {
	if s.several() || o.several() {
		return false
	}
	return s == o || s == sortAny || o == sortAny || s == sortNumber && o.number() || o == sortNumber && s.number()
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
	case TypeNumber:
		return sortNumbers
	case TypeMixed:
		return sortMixed
	}
	return sortAny
}

// sortOf the node at the index i of x, whose type is in types. That of a CASE or a function that gives
// one of several values is that of all of them, also of those that are NULL for these arguments.
func (x *Program) sortOf(i int32, types []Type) sort {
	if n := &x.nodes[i]; n.choices != nil {
		s := sortAny
		for _, c := range n.choices {
			s = s.join(x.sortOf(n.list[c], types))
		}
		return s
	}
	if n := &x.nodes[i]; n.kind == stmt.ExprCall && n.function.Computes() {
		return x.sortOfComputed(n, types)
	}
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

// sortOfComputed is the sort of the call n of a function that [stmt.Function.Computes], also where it is
// NULL for these arguments: that of its result, or for substr and abs that of the first argument, where
// abs of NULL is arithmetic.
func (x *Program) sortOfComputed(n *node, types []Type) sort {
	switch typeOfResult(n.function) {
	case TypeInteger:
		return sortInteger
	case TypeReal:
		return sortReal
	case TypeText:
		return sortText
	case TypeBlob:
		return sortBlob
	}
	s := x.sortOf(n.list[0], types)
	if s == sortAny && n.function == stmt.FuncAbs {
		return sortNumber
	}
	return s
}

// Env of a statement: what its expressions read beyond their rows and its arguments. Either
// function may be nil for an expression that does not call it, as [Program.Bind] says.
type Env struct {
	// Now gives the time of the statement, which every call of a function of date and time reads.
	Now func() time.Time
	// Random fills p with random bytes, at each call of randomblob, for each row. It keeps no
	// reference to p after it returns, since the blob of the call is p.
	Random func(p []byte)
	// Fault is what a test plants in the evaluation, and 0 outside tests.
	Fault Fault
	// Like gives LIKE in place of [Like], or is nil for that.
	Like LikeFunc
	// Set gives the values of the subquery of IN or NOT IN of the number, or the refusal of it.
	Set func(number int) (Set, error)
}

// ConvertSet is what the refusal of IN of a subquery ends with where its values are of another type than
// the side on the left: what to write instead.
const ConvertSet = "; run the subquery as a statement of its own first, convert its values without rounding to the type of the other side in the application, for the number of a column, but not of an expression, in text to each spelling that the text has, and write them in the list"

// Set is the values of a subquery of IN or NOT IN.
type Set interface {
	// Type of the values, or [TypeNull] where every one is NULL. Arithmetic reports whether they are
	// then values of arithmetic, which meets numbers alone. Values that can be of several types are of
	// [TypeNumber] or [TypeMixed], and meet nothing.
	Type() Type
	Arithmetic() bool
	// Open the set, before the operand on the left of IN is computed, each time that it is. It gives
	// the error of the subquery where it runs only now.
	Open() error
	// Find reports whether v is one of the values, as = compares them, whether one of them is NULL, and
	// whether there is none.
	Find(v Value) (found, null, empty bool, err error)
}

// Matcher gives the function of e that gives LIKE: its Like, or [Like] where that is nil.
func (e Env) Matcher() LikeFunc {
	if e.Like != nil {
		return e.Like
	}
	return Like
}

// Bound is a [Program] with the arguments of its statement, the length limit, and the [Env], from
// [Program.Bind]. The zero Bound is not bound, and its [Bound.Eval] fails.
type Bound struct {
	x     *Program
	args  []*s4qlpb.Value
	typ   Type
	sort  sort
	limit int
	// now is the time of the statement, as a Julian day number times 86,400,000.
	now int64
	// random fills the bytes of a call of randomblob.
	random func(p []byte)
	// sets of the subqueries of IN, by their number, or nil without one.
	sets map[int]Set
	// fault of the [Env].
	fault Fault
	// matcher gives LIKE.
	matcher LikeFunc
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
	typ, of := x.typ, x.sort
	if typ == 0 {
		var err error
		if typ, of, err = x.typeOf(args, sets); err != nil {
			return Bound{}, err
		}
	}
	for i := range x.nodes {
		if n := &x.nodes[i]; n.kind == stmt.ExprValue && len(n.value.text) > limit {
			return Bound{}, &Error{Kind: ErrTooLong, Op: n.kind, Span: n.span}
		}
	}
	b := Bound{x: x, args: args, typ: typ, sort: of, limit: limit, random: env.Random, fault: env.Fault, sets: sets, matcher: env.Matcher()}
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

// WithRandom gives b with random in place of the Random of its [Env].
func (b Bound) WithRandom(random func(p []byte)) Bound {
	b.random = random
	return b
}

// Type of the values of b: any but 0.
func (b Bound) Type() Type {
	return b.typ
}

// Values of b, for the rule of exact types, which holds also for a value that is NULL for these arguments:
// the type of its values, [TypeNull] only for an expression that may stand beside every type, or, where
// arithmetic is set, for arithmetic of NULL, which may stand beside numbers only. Text of NULL is
// [TypeText]. A CASE or a function that gives one of several values has the type of all of them.
func (b Bound) Values() (typ Type, arithmetic bool) {
	return b.sort.typ()
}

// Values of s, as [Bound.Values] gives them.
func (s Slot) Values() (typ Type, arithmetic bool) {
	if s.Type != TypeNull && !s.valueSort.several() {
		return s.Type, false
	}
	return s.valueSort.typ()
}

// typ of the values of the sort s, as [Bound.Values] gives it.
func (s sort) typ() (typ Type, arithmetic bool) {
	switch s {
	case sortInteger:
		return TypeInteger, false
	case sortReal:
		return TypeReal, false
	case sortText:
		return TypeText, false
	case sortBlob:
		return TypeBlob, false
	case sortNumbers:
		return TypeNumber, false
	case sortMixed:
		return TypeMixed, false
	}
	return TypeNull, s == sortNumber
}

// Slot of the values of b at position, for use as an aggregate slot in [CheckAggregate].
func (b Bound) Slot(position int) Slot {
	s := Slot{Position: position, Type: b.typ}
	if b.x != nil && len(b.x.nodes) > 0 {
		switch root := &b.x.nodes[len(b.x.nodes)-1]; {
		case root.choices != nil || root.kind == stmt.ExprCall && root.function.Computes():
			s.valueSort = b.sort
		case b.typ != TypeNull:
		case root.kind == stmt.ExprValue || root.kind == stmt.ExprParameter:
			s.valueSort = sortAny
		case root.kind == stmt.ExprConcat || root.kind == stmt.ExprCall:
			s.valueSort = sortText
		default:
			s.valueSort = sortNumber
		}
	}
	return s
}

// Eval b on the row, which holds the values of the columns of the table at their positions: its
// value, which has the [Bound.Type] of b or is NULL, or an [*Error].
//
// A CASE and the functions coalesce, ifnull, iif, and if compute only what decides their value: the
// conditions in the order of the text up to the first that is true, or the values that the operand of
// CASE is compared with up to the first that is equal, and then the value after it, or the arguments of
// coalesce and ifnull up to the first that is not NULL. The operand of CASE is computed once, and
// matches nothing where it or the value is NULL. nullif computes both arguments.
//
// Every other operator computes its left operand, then its right one, then itself, and the first error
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
// LIKE computes the operand before it, its pattern, and then its escape character, in the order of the
// text, also after one that is NULL, so that an error of any of them comes, and matches as [Like] says,
// whose error it gives as an [ErrLikePattern] or an [ErrLikeEscape]. NOT LIKE is 0 for 1, 1 for 0, and
// NULL for NULL.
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

// Long computes the concatenations of b, which has no column, for one that is too long, and gives its
// [ErrTooLong], also where [Bound.Eval] gives an evaluation error before it, since SQLite goes on past
// that. A concatenation that such an error leaves without a value gives the error if its text could be
// too long. Long is nil where no concatenation is.
func (b Bound) Long() error {
	if _, err := b.Eval(nil); err == nil || errors.Is(err, ErrTooLong) {
		return err
	}
	_, err := b.extent(int32(len(b.x.nodes) - 1))
	return err
}

// extent of the text that the node at an index has in SQLite.
type extent struct {
	// most bytes that it has, and null where it is NULL.
	most int
	null bool
	// failed is the evaluation error that it has here, or nil where most is its length.
	failed error
}

// extent of the node at the index i of b, which is a literal, a parameter, a concatenation, a CAST, or
// arithmetic, or the error that [Bound.Long] gives for a concatenation in it. It adds the lengths of a
// concatenation and does not make its text.
func (b Bound) extent(i int32) (extent, error) {
	// The text of a number has fewer bytes.
	const number = 30
	n := &b.x.nodes[i]
	if n.kind == stmt.ExprConcat {
		l, err := b.extent(n.left)
		if err != nil {
			return extent{}, err
		}
		r, err := b.extent(n.right)
		if err != nil {
			return extent{}, err
		}
		if l.null || r.null {
			return extent{null: true}, nil
		}
		x := extent{most: l.most + r.most, failed: cmp.Or(l.failed, r.failed)}
		switch {
		case x.most <= b.limit:
			return x, nil
		case x.failed != nil:
			return extent{}, x.failed
		}
		return extent{}, &Error{Kind: ErrTooLong, Op: n.kind, Span: n.span}
	}
	v, failed := b.evalNode(i, nil)
	switch {
	case failed == nil:
		return extent{most: len(v.text), null: v.Null()}, nil
	case errors.Is(failed, ErrTooLong):
		return extent{}, failed
	}
	operands := n.list
	if len(operands) == 0 {
		operands = []int32{n.left, n.right}
		if n.kind == stmt.ExprNegate {
			operands = operands[:1]
		}
	}
	x := extent{most: number, failed: failed}
	for _, o := range operands {
		y, err := b.extent(o)
		if err != nil {
			return extent{}, err
		}
		x.null = x.null || y.null
		if t := n.function.Cast(); t == stmt.TypeText || t == stmt.TypeBlob {
			x.most = max(x.most, y.most)
		}
	}
	return x, nil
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
	case stmt.ExprCase, stmt.ExprMatch:
		return b.choice(n, row)
	case stmt.ExprCall:
		if n.function.Computes() {
			return b.computed(n, row)
		}
		switch n.function {
		case stmt.FuncCoalesce, stmt.FuncIfnull, stmt.FuncNullif, stmt.FuncIif, stmt.FuncIf, stmt.FuncMin, stmt.FuncMax:
			return b.choice(n, row)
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
	case stmt.ExprLike:
		return b.like(n, row)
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

// choice gives the value of the node n, a CASE or a call of a function that gives one of its arguments, on
// the row, with the fault of b, if a test planted one.
func (b Bound) choice(n *node, row []*s4qlpb.Value) (Value, error) {
	if b.fault != 0 {
		if v, ok, err := b.faulty(n, row); ok {
			return v, err
		}
	}
	return b.chosen(n, row)
}

// chosen gives the value of [Bound.choice] without a fault.
func (b Bound) chosen(n *node, row []*s4qlpb.Value) (Value, error) {
	switch {
	case n.kind == stmt.ExprMatch:
		return b.match(n, row)
	case n.function == stmt.FuncCoalesce || n.function == stmt.FuncIfnull:
		return b.coalesce(n, row)
	case n.function == stmt.FuncNullif:
		return b.nullif(n, row)
	case n.function == stmt.FuncMin || n.function == stmt.FuncMax:
		return b.extreme(n, row)
	}
	return b.cases(n, row)
}

// cases gives the value of the CASE without an operand n, or of the call of iif, on the row: that after
// the first condition that is true, or else that of ELSE, or NULL without one.
func (b Bound) cases(n *node, row []*s4qlpb.Value) (Value, error) {
	i := 0
	for ; i+1 < len(n.list); i += 2 {
		c, err := b.evalNode(n.list[i], row)
		switch {
		case err != nil:
			return Value{}, err
		case c.isTrue():
			return b.evalNode(n.list[i+1], row)
		}
	}
	if i < len(n.list) {
		return b.evalNode(n.list[i], row)
	}
	return Value{}, nil
}

// match gives the value of the CASE n with an operand on the row: that after the first value equal to
// the operand, or else that of ELSE, or NULL without one.
func (b Bound) match(n *node, row []*s4qlpb.Value) (Value, error) {
	x, err := b.evalNode(n.list[0], row)
	if err != nil {
		return Value{}, err
	}
	i := 1
	for ; i+1 < len(n.list); i += 2 {
		v, err := b.evalNode(n.list[i], row)
		if err != nil {
			return Value{}, err
		}
		if x.Null() || v.Null() {
			continue
		}
		found, err := equal(x, v)
		switch {
		case err != nil:
			return Value{}, err
		case found:
			return b.evalNode(n.list[i+1], row)
		}
	}
	if i < len(n.list) {
		return b.evalNode(n.list[i], row)
	}
	return Value{}, nil
}

// coalesce gives the first operand of n that is not NULL on the row, or NULL.
func (b Bound) coalesce(n *node, row []*s4qlpb.Value) (Value, error) {
	for _, j := range n.list {
		if v, err := b.evalNode(j, row); err != nil || !v.Null() {
			return v, err
		}
	}
	return Value{}, nil
}

// nullif gives the first operand of n on the row, or NULL where the two are equal.
func (b Bound) nullif(n *node, row []*s4qlpb.Value) (Value, error) {
	x, err := b.evalNode(n.list[0], row)
	if err != nil {
		return Value{}, err
	}
	y, err := b.evalNode(n.list[1], row)
	if err != nil || x.Null() || y.Null() {
		return x, err
	}
	if same, err := equal(x, y); err != nil || same {
		return Value{}, err
	}
	return x, nil
}

// isTrue reports whether v, which a condition gives, is 1.
func (v Value) isTrue() bool {
	return v.kind == kindInteger && v.bits == 1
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
