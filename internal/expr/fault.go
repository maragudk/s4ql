package expr

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"encoding/json/jsontext"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Fault is one wrong decision in CASE, the functions, and CAST, which a test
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
	// FaultLengthBytes makes length count the bytes of a text.
	FaultLengthBytes
	// FaultSubstrZero makes substr count its positions from 0.
	FaultSubstrZero
	// FaultSubstrStart makes substr count a negative position from the start.
	FaultSubstrStart
	// FaultUpperUnicode makes upper change letters beyond ASCII too.
	FaultUpperUnicode
	// FaultLowerUnicode makes lower change letters beyond ASCII too.
	FaultLowerUnicode
	// FaultHexLower makes hex write its digits in lower case.
	FaultHexLower
	// FaultHexNull makes hex of a NULL give NULL, where it gives an empty text.
	FaultHexNull
	// FaultConcatTurned makes || write its right operand before its left one.
	FaultConcatTurned
	// FaultConcatNull makes || give its other operand for a NULL.
	FaultConcatNull
	// FaultTrimSpaces makes trim, ltrim, and rtrim take spaces off where they are given other characters.
	FaultTrimSpaces
	// FaultReplaceEmpty makes replace find the empty text before every character.
	FaultReplaceEmpty
	// FaultCastRounds makes a cast of a text to an integer round the number in place of cutting its fraction off.
	FaultCastRounds
	// FaultCastHex makes a cast of a text to an integer read a number in hexadecimal.
	FaultCastHex
	// FaultInstrBytes makes instr count the bytes of a text.
	FaultInstrBytes
	// FaultNullArgument makes a function that is NULL for a NULL give its value for an empty text or 0 in its
	// place, but for abs of a NULL and substr of one.
	FaultNullArgument
	// FaultExtremeNull makes min and max pass over a NULL.
	FaultExtremeNull
	// FaultRoundEven makes round without digits take a half to the even integer.
	FaultRoundEven
	// FaultJSONComma makes -> and ->> take a document with a comma after the last element or member, as SQLite does.
	FaultJSONComma
	// FaultJSONFirstName makes -> and ->> take a document with a name twice, and give the first value, as SQLite does.
	FaultJSONFirstName
	// FaultJSONMalformed makes -> and ->> give NULL for a text that is no JSON.
	FaultJSONMalformed
	// FaultJSONLast makes [#-n] count from the place after the last element.
	FaultJSONLast
	// FaultJSONSplitName splits a name in quotes at a dot.
	FaultJSONSplitName
	// FaultJSONMissing makes a path that leads to nothing lead to a JSON null.
	FaultJSONMissing
	// FaultJSONSpace makes -> write a space after each comma.
	FaultJSONSpace
	// FaultJSONCanonical makes -> write numbers and strings in their shortest spelling, and sort the members.
	FaultJSONCanonical
	// FaultJSONEscaped makes ->> leave the escapes in a string.
	FaultJSONEscaped
	// FaultJSONNull makes ->> of a JSON null in a cast to a text give the text null.
	FaultJSONNull
	// FaultJSONTrue makes ->> of a boolean give SQLite's 1 or 0 in a cast to a text or a real too.
	FaultJSONTrue
	// FaultJSONWide makes ->> of a number that is no integer of 64 bits give SQLite's integer for it in a cast to one.
	FaultJSONWide
)

// faultyHex gives what [Bound.hex] gives, v, for the call n on the row with the planted fault of b.
func (b Bound) faultyHex(n *node, v Value, row []*s4qlpb.Value) (Value, error) {
	switch {
	case b.fault == FaultHexLower:
		return textValue(strings.ToLower(v.text)), nil
	case b.fault == FaultHexNull && v.text == "":
		if x, err := b.evalNode(n.left, row); err != nil || x.Null() {
			return Value{}, err
		}
	}
	return v, nil
}

// faultyConcat gives l || r with the planted fault of b, and whether the fault changes it.
func (b Bound) faultyConcat(l, r Value) (Value, bool) {
	switch {
	case b.fault == FaultConcatTurned && !l.Null() && !r.Null():
		return textValue(r.text + l.text), true
	case b.fault == FaultConcatNull && l.Null() != r.Null():
		return textValue(l.text + r.text), true
	}
	return Value{}, false
}

// faultyFind gives what [Bound.find] gives for the document doc at the path p with the planted fault of b.
func (b Bound) faultyFind(doc string, p jsondoc.Path) (jsondoc.Value, bool, error) {
	written := p.String()
	switch b.fault {
	case FaultJSONLast:
		written = regexp.MustCompile(`#-[0-9]+`).ReplaceAllStringFunc(written, func(s string) string {
			n, _ := strconv.Atoi(s[2:])
			return fmt.Sprint("#-", n+1)
		})
	case FaultJSONSplitName:
		written = strings.ReplaceAll(written, `."a.b"`, ".a.b")
	}
	if changed, err := jsondoc.ParsePath(written); err == nil {
		p = changed
	}
	v, ok, err := jsondoc.Find(doc, p)
	switch {
	case b.fault == FaultJSONComma && errors.Is(err, jsondoc.ErrJSON5):
		if v, ok, err := jsondoc.Find(regexp.MustCompile(`,(\s*[\]}])`).ReplaceAllString(doc, "$1"), p); err == nil {
			return v, ok, nil
		}
	case b.fault == FaultJSONFirstName && errors.Is(err, jsondoc.ErrDuplicateName):
		return jsondoc.Find(firstNames(doc), p)
	case b.fault == FaultJSONMalformed && errors.Is(err, jsondoc.ErrMalformed):
		return jsondoc.Value{}, false, nil
	case b.fault == FaultJSONMissing && err == nil && !ok:
		return jsondoc.Find("null", jsondoc.Path{})
	}
	return v, ok, err
}

// firstNames is the document doc, which has a name twice in an object, with the first member of each name alone.
func firstNames(doc string) string {
	d := jsontext.NewDecoder(strings.NewReader(doc), jsontext.AllowDuplicateNames(true))
	var value func() string
	value = func() string {
		if k := d.PeekKind(); k != '{' && k != '[' {
			v, err := d.ReadValue()
			if err != nil {
				panic(err)
			}
			return string(v)
		}
		open, _ := d.ReadToken()
		var parts []string
		seen := map[string]bool{}
		for d.PeekKind() != '}' && d.PeekKind() != ']' {
			if open.Kind() == '[' {
				parts = append(parts, value())
				continue
			}
			name, _ := d.ReadToken()
			member := name.String()
			quoted, _ := jsontext.AppendQuote(nil, member)
			if text := value(); !seen[member] {
				seen[member] = true
				parts = append(parts, string(quoted)+":"+text)
			}
		}
		end, _ := d.ReadToken()
		return open.String() + strings.Join(parts, ",") + end.String()
	}
	return value()
}

// faultyJSON gives the text s of a ->, with the planted fault of b.
func (b Bound) faultyJSON(s string) string {
	v := jsontext.Value(s)
	switch b.fault {
	case FaultJSONSpace:
		if err := v.Format(jsontext.Multiline(false), jsontext.SpaceAfterComma(true)); err != nil {
			panic(err)
		}
	case FaultJSONCanonical:
		if err := v.Canonicalize(); err != nil {
			panic(err)
		}
	}
	return string(v)
}

// faultyField gives the value of a cast to the function to of the value v with the planted fault of b, if ok, and
// otherwise it is to be computed as it is without one.
func (b Bound) faultyField(to stmt.Function, v jsondoc.Value) (value Value, ok bool) {
	truth := v.Kind == jsondoc.Boolean
	number := 0.0
	if truth && v.True() {
		number = 1
	}
	switch {
	case b.fault == FaultJSONEscaped && to == stmt.FuncCastText && v.Kind == jsondoc.String:
		s := v.JSON()
		return textValue(s[1 : len(s)-1]), true
	case b.fault == FaultJSONNull && to == stmt.FuncCastText && v.Kind == jsondoc.Null:
		return textValue("null"), true
	case b.fault == FaultJSONTrue && to == stmt.FuncCastText && truth:
		return textValue(fmt.Sprint(number)), true
	case b.fault == FaultJSONTrue && to == stmt.FuncCastReal && truth:
		return realValue(number), true
	case b.fault == FaultJSONWide && to == stmt.FuncCastInteger && (v.Kind == jsondoc.Integer || v.Kind == jsondoc.Real):
		if i, ok := v.Integer(); ok {
			return integerValue(i), true
		}
		switch f := stmt.RealOf(v.Number()); {
		case f >= math.MaxInt64:
			return integerValue(math.MaxInt64), true
		case f <= math.MinInt64:
			return integerValue(math.MinInt64), true
		default:
			return integerValue(int64(f)), true
		}
	}
	return Value{}, false
}

// faultyCall gives the value of the call n of a function that [stmt.Function.Computes] for args with the
// planted fault of b, if ok, and otherwise n is to be computed as it is without one.
func (b Bound) faultyCall(n *node, args []Value) (v Value, ok bool) {
	f, x := n.function, args[0]
	switch b.fault {
	case FaultNullArgument:
		if x.kind == kindNull && typeOfResult(f) == 0 {
			// The value has the type of the first argument, which a NULL does not show.
			return Value{}, false
		}
		found := false
		for i := range args {
			if args[i].kind == kindNull && f.GivesNull(i) {
				args[i], found = Value{kind: kindText}, true
			}
		}
		if !found {
			return Value{}, false
		}
		v, err := b.function(n, args)
		return v, err == nil
	case FaultReplaceEmpty:
		if f == stmt.FuncReplace && x.kind == kindText && args[1].kind == kindText && args[1].text == "" && args[2].kind == kindText {
			return textValue(strings.ReplaceAll(x.text, "", args[2].text)), true
		}
	}
	if x.kind == kindNull {
		return Value{}, false
	}
	text := x.kind == kindText
	switch b.fault {
	case FaultLengthBytes:
		if f == stmt.FuncLength {
			return integerValue(int64(len(x.text))), true
		}
	case FaultSubstrZero, FaultSubstrStart:
		if f != stmt.FuncSubstr && f != stmt.FuncSubstring || args[1].kind == kindNull || len(args) > 2 && args[2].kind == kindNull {
			break
		}
		from, length, bounded := int64(args[1].bits), int64(math.MaxInt64), len(args) > 2
		if bounded {
			length = int64(args[2].bits)
		}
		switch {
		case b.fault == FaultSubstrZero && from >= 0 && from < math.MaxInt64:
			from++
		case b.fault == FaultSubstrStart && from < 0 && from > math.MinInt64:
			from = -from
		}
		return substr(x, from, length, bounded), true
	case FaultUpperUnicode:
		if f == stmt.FuncUpper {
			return textValue(strings.ToUpper(x.text)), true
		}
	case FaultTrimSpaces:
		if f == stmt.FuncTrim || f == stmt.FuncLtrim || f == stmt.FuncRtrim {
			return textValue(trim(x.text, " ", f != stmt.FuncRtrim, f != stmt.FuncLtrim)), true
		}
	case FaultCastRounds:
		if f == stmt.FuncCastInteger && text {
			if r := stmt.RealOf(x.text); math.Abs(r) < 1<<53 {
				return integerValue(int64(math.Round(r))), true
			}
		}
	case FaultCastHex:
		if f == stmt.FuncCastInteger && text {
			if i, err := strconv.ParseInt(strings.TrimSpace(x.text), 0, 64); err == nil {
				return integerValue(i), true
			}
		}
	case FaultInstrBytes:
		if f == stmt.FuncInstr && text && args[1].kind == kindText {
			return integerValue(int64(strings.Index(x.text, args[1].text) + 1)), true
		}
	case FaultRoundEven:
		if f == stmt.FuncRound && len(args) == 1 {
			return realValue(math.RoundToEven(x.float())), true
		}
	}
	return Value{}, false
}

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
