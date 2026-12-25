package expr

import (
	"math"
	"strings"
	"unicode/utf8"
	"unsafe"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The functions of [stmt.Function.Computes], among them CAST, as the C functions of SQLite 3.54.1 in
// internal/sqlite/c/sqlite3.c compute them, byte for byte, also for text that is not valid UTF-8, where
// SQLite's loops do not all agree on what a character is.

// computed gives the value of the call n of a function that [stmt.Function.Computes] on the row. Every
// argument is computed, from the left, before the function.
func (b Bound) computed(n *node, row []*s4qlpb.Value) (Value, error) {
	if n.function.ReadsJSON() {
		return b.json(n, row)
	}
	if n.function.Cast() != 0 {
		if read := &b.x.nodes[n.list[0]]; read.function == stmt.FuncJSONValue {
			return b.field(n, read, row)
		}
	}
	var few [3]Value
	args := few[:0]
	blob := false
	for _, j := range n.list {
		v, err := b.view(j, row)
		if err != nil {
			return Value{}, err
		}
		blob = blob || v.kind == kindBlob
		args = append(args, v)
	}
	if b.fault != 0 {
		if v, ok := b.faultyCall(n, args); ok {
			return v, nil
		}
	}
	for i, v := range args {
		if v.kind == kindNull && n.function.GivesNull(i) {
			return Value{}, nil
		}
	}
	v, kind := b.function(n, args)
	if kind != nil {
		return Value{}, &Error{Kind: kind, Op: n.kind, Function: n.function, Span: n.span}
	}
	if blob && v.text != "" {
		// The bytes of a blob may be those of the row, which can change.
		v.text = strings.Clone(v.text)
	}
	return v, nil
}

// view of the value of the node at i on the row, which is that of [Bound.evalNode], but that the bytes of
// a blob of the row or of an argument are not copied.
func (b Bound) view(i int32, row []*s4qlpb.Value) (Value, error) {
	n := &b.x.nodes[i]
	switch n.kind {
	case stmt.ExprParameter, stmt.ExprColumn, stmt.ExprAggregate:
		p, err := b.leaf(n, row)
		if err != nil {
			return Value{}, err
		}
		if p.WhichKind() == s4qlpb.Value_Blob_case && (n.kind == stmt.ExprParameter || n.typ == TypeBlob) {
			bytes := p.GetBlob()
			return blobValue(unsafe.String(unsafe.SliceData(bytes), len(bytes))), nil
		}
	}
	return b.evalNode(i, row)
}

// function gives the value of the function of n for args, or the kind of its error. Its arguments are not
// NULL, but where [stmt.Function.GivesNull] says that the function is not NULL for it.
func (b Bound) function(n *node, args []Value) (Value, error) {
	x := args[0]
	switch n.function {
	case stmt.FuncLength:
		if x.kind == kindBlob {
			return integerValue(int64(len(x.text))), nil
		}
		return integerValue(int64(characters(x.text))), nil
	case stmt.FuncOctetLength:
		return integerValue(int64(len(x.text))), nil
	case stmt.FuncUpper:
		// SQLite allocates a byte more than the text, as for lower.
		if len(x.text)+1 > b.limit {
			return Value{}, ErrTooLong
		}
		return textValue(upper(x.text)), nil
	case stmt.FuncSubstr, stmt.FuncSubstring:
		length := int64(math.MaxInt64)
		if len(args) > 2 {
			length = int64(args[2].bits)
		}
		return substr(x, int64(args[1].bits), length), nil
	case stmt.FuncReplace:
		return b.replace(x.text, args[1].text, args[2])
	case stmt.FuncTrim, stmt.FuncLtrim, stmt.FuncRtrim:
		set := " "
		if len(args) > 1 {
			set = args[1].text
			// SQLite allocates 12 bytes for each character of the set.
			if 12*int64(skips(set)) > int64(b.limit) {
				return Value{}, ErrTooLong
			}
		}
		return textValue(trim(x.text, set, n.function != stmt.FuncRtrim, n.function != stmt.FuncLtrim)), nil
	case stmt.FuncInstr:
		return integerValue(instr(x.text, args[1].text, x.kind == kindText)), nil
	case stmt.FuncAbs:
		if x.kind == kindInteger {
			i := int64(x.bits)
			if i == math.MinInt64 {
				return Value{}, ErrAbsolute
			}
			return integerValue(max(i, -i)), nil
		}
		f := x.float()
		if f < 0 {
			f = -f
		}
		return realValue(f), nil
	case stmt.FuncRound:
		digits := int64(0)
		if len(args) > 1 {
			digits = int64(args[1].bits)
		}
		return realValue(round(x.float(), digits)), nil
	case stmt.FuncUnicode:
		if x.text == "" || x.text[0] == 0 {
			return Value{}, nil
		}
		return integerValue(firstCharacter(x.text)), nil
	case stmt.FuncChar:
		return b.char(args)
	case stmt.FuncTypeof:
		return textValue(x.Type().String()), nil
	case stmt.FuncCastInteger:
		return integerValue(castInteger(x)), nil
	case stmt.FuncCastReal:
		if x.kind == kindInteger || x.kind == kindReal {
			return realValue(x.float()), nil
		}
		f := stmt.RealOf(x.text)
		if math.IsInf(f, 0) {
			return Value{}, ErrNotFinite
		}
		return realValue(f), nil
	case stmt.FuncCastText:
		s := castText(x)
		if x.kind == kindBlob && (!utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0) {
			return Value{}, ErrInvalidText
		}
		return textValue(s), nil
	case stmt.FuncCastBlob:
		return blobValue(castText(x)), nil
	}
	return Value{}, internalError("a call of function %v", int(n.function))
}

// castInteger of x as SQLite's CAST(x AS INTEGER) gives it: a real without its fraction, or the nearest
// integer of 64 bits for one beyond them; and of a text or the bytes of a blob the longest prefix that is
// a decimal integer, after spaces and with or without a sign, held to 64 bits in the same way, or 0.
func castInteger(x Value) int64 {
	switch x.kind {
	case kindInteger:
		return int64(x.bits)
	case kindReal:
		switch f := x.float(); {
		case f < -9223372036854774784.0:
			return math.MinInt64
		case f > 9223372036854774784.0:
			return math.MaxInt64
		default:
			return int64(f)
		}
	}
	s := strings.TrimLeft(x.text, " \t\n\v\f\r")
	negative := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		negative = s[0] == '-'
		s = s[1:]
	}
	var u uint64
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		if u > math.MaxInt64/10 {
			u = math.MaxUint64
			break
		}
		// u*10 is at most the largest int64, so the sum fits.
		u = u*10 + uint64(s[i]-'0')
	}
	switch {
	case negative && u > math.MaxInt64:
		return math.MinInt64
	case u > math.MaxInt64:
		return math.MaxInt64
	case negative:
		return -int64(u)
	}
	return int64(u)
}

// castText of x as SQLite's CAST(x AS TEXT) gives it: an integer in decimal, a real as [stmt.RealText]
// writes it, and a text and the bytes of a blob as they are.
func castText(x Value) string {
	switch x.kind {
	case kindInteger:
		return x.String()
	case kindReal:
		return stmt.RealText(x.float())
	}
	return x.text
}

// end gives the index after the character of s at i, as SQLite's length and substr
// read it: one byte below 0x80, or any other byte and the continuation bytes after it.
func end(s string, i int) int {
	i++
	if s[i-1] < 0x80 {
		return i
	}
	for i < len(s) && s[i]&0xc0 == 0x80 {
		i++
	}
	return i
}

// skip gives the index after the character of s at i, as SQLite's trim, and its substr with a start below
// 0, read it: a continuation byte that follows no lead byte is a character of its own.
func skip(s string, i int) int {
	if s[i] < 0xc0 {
		return i + 1
	}
	return end(s, i)
}

// characters of s up to the first NUL, as [end] reads them.
func characters(s string) int {
	n := 0
	for i := 0; i < len(s) && s[i] != 0; i = end(s, i) {
		n++
	}
	return n
}

// skips gives the number of the characters of s up to the first NUL, as [skip] reads them.
func skips(s string) int {
	n := 0
	for i := 0; i < len(s) && s[i] != 0; i = skip(s, i) {
		n++
	}
	return n
}

// upper of s: s with the ASCII letters a to z as A to Z, and every other byte as it is. It is s itself
// where s has no such letter.
func upper(s string) string {
	i := 0
	for i < len(s) && (s[i] < 'a' || s[i] > 'z') {
		i++
	}
	if i == len(s) {
		return s
	}
	t := []byte(s)
	for ; i < len(t); i++ {
		if 'a' <= t[i] && t[i] <= 'z' {
			t[i] -= 'a' - 'A'
		}
	}
	return unsafe.String(unsafe.SliceData(t), len(t))
}

// substr of the text or the blob x: length characters or bytes from the start, which counts from 1, or
// from the end below 0, and where 0 is a place before the first. A length below 0 takes those before the
// start. It is NULL for an empty blob, which SQLite's C interface gives no address for.
func substr(x Value, start, length int64) Value {
	s := x.text
	size := int64(len(s))
	switch {
	case x.kind == kindBlob && s == "":
		return Value{}
	case x.kind == kindText && start < 0:
		size = int64(skips(s))
	}
	switch {
	case start < 0:
		start += size
		if start < 0 {
			if length < 0 {
				length = 0
			} else {
				length += start
			}
			start = 0
		}
	case start > 0:
		start--
	case length > 0:
		length--
	}
	if length < 0 {
		// The characters before the start, as many as there are.
		if length < -start {
			length = start
		} else {
			length = -length
		}
		start -= length
	}
	if x.kind == kindBlob {
		if start >= size {
			return blobValue("")
		}
		return blobValue(s[start : start+min(length, size-start)])
	}
	i := 0
	for ; start > 0 && i < len(s) && s[i] != 0; start-- {
		i = end(s, i)
	}
	j := i
	for ; length > 0 && j < len(s) && s[j] != 0; length-- {
		j = end(s, j)
	}
	return textValue(s[i:j])
}

// replace gives the text s with the text of y for each pattern in it, from the left, or s for an empty
// pattern, whatever y is, and NULL where y is. It is [ErrTooLong] where SQLite's buffer, which holds a
// byte more than the text, would be longer than the limit: for s, and for the result with a replacement
// longer than the pattern as far as it is written, but not for that byte.
func (b Bound) replace(s, pattern string, y Value) (Value, error) {
	switch {
	case pattern == "" || pattern[0] == 0:
		return textValue(s), nil
	case y.kind == kindNull:
		return Value{}, nil
	case len(s)+1 > b.limit:
		return Value{}, ErrTooLong
	}
	n := strings.Count(s, pattern)
	if grown := len(y.text) - len(pattern); grown > 0 && int64(len(s))+int64(n)*int64(grown) > int64(b.limit) {
		return Value{}, ErrTooLong
	}
	return textValue(strings.ReplaceAll(s, pattern, y.text)), nil
}

// trim of s without the characters of the set at its start, if left, and at its end, if right, which are
// compared by their bytes. The set ends at a NUL.
func trim(s, set string, left, right bool) string {
	// at gives the length of the first character of the set that s, or its end, has, or 0.
	at := func(has func(s, c string) bool) int {
		for i := 0; i < len(set) && set[i] != 0; {
			j := skip(set, i)
			if has(s, set[i:j]) {
				return j - i
			}
			i = j
		}
		return 0
	}
	for left {
		n := at(strings.HasPrefix)
		if n == 0 {
			break
		}
		s = s[n:]
	}
	for right {
		n := at(strings.HasSuffix)
		if n == 0 {
			break
		}
		s = s[:len(s)-n]
	}
	return s
}

// instr gives the place of the first y in x, from 1, in characters if text and in bytes otherwise, or 0
// where x has none, and 1 for an empty y.
func instr(x, y string, text bool) int64 {
	if y == "" {
		return 1
	}
	if !text {
		return int64(strings.Index(x, y) + 1)
	}
	for n := int64(1); len(y) <= len(x); n++ {
		if strings.HasPrefix(x, y) {
			return n
		}
		// A place in a text is one at which no continuation byte is, but for the first.
		i := 1
		for i < len(x) && x[i]&0xc0 == 0x80 {
			i++
		}
		x = x[i:]
	}
	return 0
}

// round f to digits after the point, from 0 to 30, as SQLite does: away from zero for a half, by an
// addition of 0.5 without digits, and by the text of the real with them. A real from 2^52 on has no
// fraction.
func round(f float64, digits int64) float64 {
	switch digits = min(max(digits, 0), 30); {
	case f < -4503599627370496.0 || f > 4503599627370496.0:
		return f
	case digits > 0:
		return stmt.RoundReal(f, int(digits))
	case f < 0:
		return float64(int64(f - 0.5))
	}
	return float64(int64(f + 0.5))
}

// firstCharacter of s, which is not empty, as SQLite's unicode decodes it: also an overlong one, and
// U+FFFD for a surrogate and for a lead byte alone.
func firstCharacter(s string) int64 {
	c := uint32(s[0])
	if c < 0xc0 {
		return int64(c)
	}
	switch {
	case c < 0xe0:
		c &= 0x1f
	case c < 0xf0:
		c &= 0x0f
	case c < 0xf8:
		c &= 0x07
	case c < 0xfc:
		c &= 0x03
	case c < 0xfe:
		c &= 0x01
	default:
		c = 0
	}
	for i := 1; i < len(s) && s[i]&0xc0 == 0x80; i++ {
		c = c<<6 + uint32(s[i]&0x3f)
	}
	if c < 0x80 || c&0xfffff800 == 0xd800 {
		return 0xfffd
	}
	return int64(int32(c))
}

// char gives the text of the characters of the code points args, where one outside Unicode is U+FFFD, or
// [ErrInvalidText] for a NUL, which NULL is too, and for half of a surrogate pair, whose text SQLite
// gives, and which s4ql has no text for.
func (b Bound) char(args []Value) (Value, error) {
	var t strings.Builder
	for _, a := range args {
		c := int64(a.bits)
		switch {
		case c == 0 || c >= 0xd800 && c < 0xe000:
			return Value{}, ErrInvalidText
		case c < 0 || c > utf8.MaxRune:
			c = utf8.RuneError
		}
		t.WriteRune(rune(c))
	}
	if t.Len() > b.limit {
		return Value{}, ErrTooLong
	}
	return textValue(t.String()), nil
}

// extreme gives the least of the operands of n on the row, or the greatest for max, or NULL where one is
// NULL. Every operand is computed. Of equal ones, as 0.0 and -0.0 are, min gives the last and max the
// first, as SQLite does.
func (b Bound) extreme(n *node, row []*s4qlpb.Value) (Value, error) {
	var best Value
	null := false
	for i, j := range n.list {
		v, err := b.evalNode(j, row)
		switch {
		case err != nil:
			return Value{}, err
		case v.Null():
			null = b.fault != FaultExtremeNull
		case null:
		case i == 0 || best.Null():
			best = v
		default:
			op := stmt.OpLessOrEqual
			if n.function == stmt.FuncMax {
				op = stmt.OpGreater
			}
			better, err := compare(&node{op: op}, v, best)
			switch {
			case err != nil:
				return Value{}, err
			case better.isTrue():
				best = v
			}
		}
	}
	if null {
		return Value{}, nil
	}
	return best, nil
}
