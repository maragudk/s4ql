package jsondoc

import "strings"

// sqliteReads reports whether SQLite 3.54.1 reads the text s, which has no NUL, as JSON: RFC 8259, JSON5,
// and what it takes besides, no deeper than 1,000. It is jsonTranslateTextToBlob of
// internal/sqlite/c/sqlite3.c without its result, token for token, also where that takes less than JSON5,
// as for a name such as Infinity without quotes.
//
// It only tells which error a text gets that is no strict document, so a fault in it gives a wrong error
// and never a wrong value.
func sqliteReads(s string) bool {
	r := json5(s)
	depth := 0
	i, end := r.element(0, &depth)
	if end != endOfElement {
		return false
	}
	return i+r.space(i) == len(s)
}

// json5 is a text that [sqliteReads] reads.
type json5 string

// ending of an element: what [json5.element] found.
type ending int

const (
	// endOfElement is after an element.
	endOfElement ending = iota
	// failed is at what is no element.
	failed
	// The others are at the end of the text and at a mark, with the index of the mark.
	endOfText
	endOfObject
	endOfArray
	comma
	colon
)

// at gives the byte at i, or 0 after the end.
func (s json5) at(i int) byte {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// has reports whether s has the ASCII text t in lower case at i, in any case of its letters.
func (s json5) has(i int, t string) bool {
	return i+len(t) <= len(s) && strings.EqualFold(string(s[i:i+len(t)]), t)
}

// element at i, after any space, and the index after it or of what it ends at.
func (s json5) element(i int, depth *int) (int, ending) {
	i += s.space(i)
	switch c := s.at(i); {
	case i >= len(s):
		return i, endOfText
	case c == '{':
		return s.object(i, depth)
	case c == '[':
		return s.array(i, depth)
	case c == '"' || c == '\'':
		return s.quoted(i)
	case c == '}':
		return i, endOfObject
	case c == ']':
		return i, endOfArray
	case c == ',':
		return i, comma
	case c == ':':
		return i, colon
	case c == '+' || c == '-' || c == '.' || isDigit(c):
		return s.number(i)
	case c == 't':
		return s.word(i, "true")
	case c == 'f':
		return s.word(i, "false")
	}
	if strings.HasPrefix(string(s[i:]), "null") && !isAlphanumeric(s.at(i+4)) {
		return i + 4, endOfElement
	}
	for _, w := range []string{"inf", "infinity", "nan", "qnan", "snan"} {
		if s.has(i, w) && !isAlphanumeric(s.at(i+len(w))) {
			return i + len(w), endOfElement
		}
	}
	return i, failed
}

// word w at i.
func (s json5) word(i int, w string) (int, ending) {
	if strings.HasPrefix(string(s[i:]), w) && !isAlphanumeric(s.at(i+len(w))) {
		return i + len(w), endOfElement
	}
	return i, failed
}

// object at i.
func (s json5) object(i int, depth *int) (int, ending) {
	if *depth++; *depth > maxDepth {
		return i, failed
	}
	for j := i + 1; ; j++ {
		start := j + s.space(j)
		next, end := s.element(j, depth)
		switch {
		case end == endOfObject:
			*depth--
			return next + 1, endOfElement
		case end != endOfElement:
			if next = s.name(start); next == start {
				return start, failed
			}
		case s.at(start) != '"' && s.at(start) != '\'':
			// An element that is no string, also a word such as true or NaN.
			return start, failed
		}
		if next, end = s.element(next, depth); end != colon {
			return next, failed
		}
		if next, end = s.element(next+1, depth); end != endOfElement {
			return next, failed
		}
		switch j, end = s.element(next, depth); end {
		case comma:
		case endOfObject:
			*depth--
			return j + 1, endOfElement
		default:
			return j, failed
		}
	}
}

// name without quotes at i, and the index after it, or i where there is none.
func (s json5) name(i int) int {
	if c := s.at(i); !isNameByte(c) || isDigit(c) {
		if !s.escapedHex(i) {
			return i
		}
	}
	// SQLite goes on after the first byte, also after the backslash of an escape, whose u and digits are
	// bytes of a name.
	for i++; isNameByte(s.at(i)) && s.space(i) == 0 || s.escapedHex(i); i++ {
	}
	return i
}

// escapedHex reports whether s has \u and four hexadecimal digits at i.
func (s json5) escapedHex(i int) bool {
	return s.at(i) == '\\' && s.at(i+1) == 'u' && s.hex(i+2, 4)
}

// array at i.
func (s json5) array(i int, depth *int) (int, ending) {
	if *depth++; *depth > maxDepth {
		return i, failed
	}
	for j := i + 1; ; j++ {
		next, end := s.element(j, depth)
		switch end {
		case endOfElement:
		case endOfArray:
			*depth--
			return next + 1, endOfElement
		default:
			return next, failed
		}
		switch j, end = s.element(next, depth); end {
		case comma:
		case endOfArray:
			*depth--
			return j + 1, endOfElement
		default:
			return j, failed
		}
	}
}

// quoted string at i, in the quotes that it starts with.
func (s json5) quoted(i int) (int, ending) {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case s[i]:
			return j + 1, endOfElement
		case '\\':
			j++
			switch c := s.at(j); {
			case strings.IndexByte("\"\\/bfnrt'v\n", c) >= 0 && c != 0:
			case c == '\r':
				if s.at(j+1) == '\n' {
					j++
				}
			case c == 'u' && s.hex(j+1, 4):
			case c == 'x' && s.hex(j+1, 2):
			case c == '0' && !isDigit(s.at(j+1)):
			case c == 0xe2 && s.at(j+1) == 0x80 && (s.at(j+2) == 0xa8 || s.at(j+2) == 0xa9):
			default:
				return j, failed
			}
		}
	}
	return len(s), failed
}

// hex reports whether s has n hexadecimal digits at i.
func (s json5) hex(i, n int) bool {
	for j := i; j < i+n; j++ {
		if !isHex(s.at(j)) {
			return false
		}
	}
	return true
}

// number at i, which starts with a sign, a point, or a digit.
func (s json5) number(i int) (int, ending) {
	real := false
	first := i
	switch s.at(i) {
	case '.':
		if !isDigit(s.at(i + 1)) {
			return i, failed
		}
		real = true
	case '+', '-':
		switch first++; {
		case s.has(first, "infinity"):
			return first + 8, endOfElement
		case s.has(first, "inf"):
			return first + 3, endOfElement
		case s.at(first) != '.' && !isDigit(s.at(first)):
			return i, failed
		}
	}
	if s.at(first) == '0' {
		switch next := s.at(first + 1); {
		case (next == 'x' || next == 'X') && isHex(s.at(first+2)):
			j := first + 3
			for isHex(s.at(j)) {
				j++
			}
			return j, endOfElement
		case isDigit(next):
			return first, failed
		}
	}
	j := i + 1
	exponent := false
	// pointed reports whether the point at j-1 has a digit before it.
	pointed := func() bool { return s.at(j-1) == '.' && j-2 >= i && isDigit(s.at(j-2)) }
	for ; ; j++ {
		switch c := s.at(j); {
		case isDigit(c):
			continue
		case c == '.':
			if real {
				return j, failed
			}
			real = true
			continue
		case c == 'e' || c == 'E':
			// SQLite takes a point before it with a digit before that.
			if s.at(j-1) < '0' && !pointed() || exponent {
				return j, failed
			}
			real, exponent = true, true
			if next := s.at(j + 1); next == '+' || next == '-' {
				j++
			}
			if !isDigit(s.at(j + 1)) {
				return j, failed
			}
			continue
		}
		break
	}
	if s.at(j-1) < '0' && !pointed() {
		return j, failed
	}
	return j, endOfElement
}

// space gives the length of the space at i: that of JSON, that of JSON5, and comments.
func (s json5) space(i int) int {
	start := i
	for {
		switch c := s.at(i); {
		case '\t' <= c && c <= '\r' || c == ' ':
			i++
			continue
		case c == '/' && s.at(i+1) == '*':
			// SQLite looks for the end from the second byte of the comment on.
			if i+3 > len(s) {
				return i - start
			}
			end := strings.Index(string(s[i+2:]), "*/")
			if end < 0 {
				return i - start
			}
			i += end + 4
			continue
		case c == '/' && s.at(i+1) == '/':
			end := len(s)
			for j := i + 2; j < len(s); j++ {
				if s[j] == '\n' || s[j] == '\r' {
					end = j + 1
					break
				}
				if s[j] == 0xe2 && s.at(j+1) == 0x80 && (s.at(j+2) == 0xa8 || s.at(j+2) == 0xa9) {
					end = j + 3
					break
				}
			}
			i = end
			continue
		case c >= 0x80:
			n := wideSpace(string(s[i:]))
			if n > 0 {
				i += n
				continue
			}
		}
		return i - start
	}
}

// wideSpace gives the length of the space of JSON5 outside ASCII at the start of s, or 0.
func wideSpace(s string) int {
	for _, w := range []string{
		"\u00a0", "\u1680", "\u2000", "\u2001", "\u2002", "\u2003", "\u2004", "\u2005", "\u2006", "\u2007", "\u2008",
		"\u2009", "\u200a", "\u2028", "\u2029", "\u202f", "\u205f", "\u3000", "\ufeff",
	} {
		if strings.HasPrefix(s, w) {
			return len(w)
		}
	}
	return 0
}

// isDigit reports whether c is an ASCII digit.
func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isHex reports whether c is a hexadecimal digit.
func isHex(c byte) bool { return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

// isAlphanumeric reports whether c is an ASCII letter or digit.
func isAlphanumeric(c byte) bool {
	return isDigit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// isNameByte reports whether SQLite takes c in a name without quotes: an ASCII letter or digit, _, $, or any
// byte of a character outside ASCII.
func isNameByte(c byte) bool { return isAlphanumeric(c) || c == '_' || c == '$' || c >= 0x80 }
