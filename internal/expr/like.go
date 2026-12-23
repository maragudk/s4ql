package expr

import (
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// LikeFunc gives x LIKE pattern, or x LIKE pattern ESCAPE escape if escapes, as [Like] does.
type LikeFunc func(x, pattern, escape Value, escapes bool) (Value, error)

// Like gives x LIKE pattern, or x LIKE pattern ESCAPE escape if escapes, as SQLite gives it: the
// integer 1 where the text of x matches the pattern, 0 where it does not, and NULL where one of them is
// NULL.
//
// Each of them is read as text: an integer as its decimal digits, a real as SQLite writes it, with
// at most 17 digits, and a blob as its bytes. A text ends before its first NUL, which only a blob can
// hold here.
//
// In the pattern, % matches any number of characters, also none, _ matches one, and every other
// character itself, where the ASCII letters A to Z match a to z and no other letter matches another. The
// escape character before a character makes that character match itself; at the end of the pattern it
// matches nothing. An escape character that is % or _ is no wildcard anywhere in the pattern. A
// character is one of UTF-8, and of a blob that is not UTF-8 what [readCharacter] reads.
//
// The error is [ErrLikePattern] for a pattern longer than 50,000 bytes, and else [ErrLikeEscape] for an
// escape that is not one character, unless it is NULL, both also where another operand is NULL.
func Like(x, pattern, escape Value, escapes bool) (Value, error) {
	p := pattern.likeText()
	// SQLite's default. A match takes at most the product of the lengths of the pattern and the text.
	if len(p) > 50_000 {
		return Value{}, ErrLikePattern
	}
	// No character that [readCharacter] reads is 0, but at the end of a text.
	var e uint32
	if escapes {
		if escape.Null() {
			return Value{}, nil
		}
		text := beforeNUL(escape.likeText())
		if text == "" {
			return Value{}, ErrLikeEscape
		}
		var end int
		if e, end = readCharacter(text, 0); end != len(text) {
			return Value{}, ErrLikeEscape
		}
	}
	if x.Null() || pattern.Null() {
		return Value{}, nil
	}
	return truth(matches(beforeNUL(x.likeText()), beforeNUL(p), e)), nil
}

// likeText of v, as [Like] reads it: the text of a number, or the bytes of a text or a blob, or the
// empty text for NULL.
func (v Value) likeText() string {
	switch v.kind {
	case kindInteger:
		return strconv.FormatInt(int64(v.bits), 10)
	case kindReal:
		return realText(v.float())
	}
	return v.text
}

// beforeNUL gives s up to its first NUL.
func beforeNUL(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

// matches reports whether s matches the pattern p with the escape character escape, or 0 for none, as
// [Like] says. Neither holds a NUL.
//
// The last % that the match has passed takes as few characters as it can, and one more each time that
// the pattern after it fails. An earlier % never has to take more: what comes between two of them has
// matched as early in s as it can, which leaves the later one every choice that a later match would.
func matches(s, p string, escape uint32) bool {
	i, j := 0, 0
	// after the last %, in p, and where in s the pattern after it is tried, or -1 before the first %.
	after, from := -1, 0
	for {
		for j < len(p) {
			c, next := readCharacter(p, j)
			switch {
			case c == escape:
				if next == len(p) {
					return false
				}
				c, next = readCharacter(p, next)
			case c == '%':
				// Each _ after it takes its character once, for every place where the rest is tried.
				for j = next; j < len(p) && (p[j] == '%' || p[j] == '_') && uint32(p[j]) != escape; j++ {
					if p[j] == '%' {
						continue
					}
					if i == len(s) {
						return false
					}
					_, i = readCharacter(s, i)
				}
				if j == len(p) {
					return true
				}
				after, from = j, i
				continue
			case c == '_':
				if i == len(s) {
					return false
				}
				_, i = readCharacter(s, i)
				j = next
				continue
			}
			if i == len(s) {
				return false
			}
			d, end := readCharacter(s, i)
			if c != d && (c >= 0x80 || d >= 0x80 || foldASCII(c) != foldASCII(d)) {
				break
			}
			i, j = end, next
		}
		switch {
		case j == len(p) && i == len(s):
			return true
		case after < 0:
			return false
		}
		_, from = readCharacter(s, from)
		i, j = from, after
	}
}

// foldASCII gives the ASCII letters A to Z as a to z, and every other character as it is.
func foldASCII(c uint32) uint32 {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// readCharacter gives the character of s at i, which is before its end, and where the next one starts,
// as SQLite reads UTF-8 (sqlite3Utf8Read): a byte below 0xC0 is a character of its own, also one that
// only continues another in UTF-8, and one from 0xC0 takes every byte after it that continues it,
// however many. A character that is below 0x80 written so, or half of a pair of UTF-16, is 0xFFFD. A
// text of valid UTF-8 gives its code points.
func readCharacter(s string, i int) (uint32, int) {
	c := uint32(s[i])
	i++
	if c < 0xC0 {
		return c, i
	}
	switch {
	case c < 0xE0:
		c &= 0x1F
	case c < 0xF0:
		c &= 0x0F
	case c < 0xF8:
		c &= 0x07
	case c < 0xFC:
		c &= 0x03
	case c < 0xFE:
		c &= 0x01
	default:
		c = 0
	}
	for i < len(s) && s[i]&0xC0 == 0x80 {
		c = c<<6 | uint32(s[i]&0x3F)
		i++
	}
	if c < 0x80 || c&0xFFFFF800 == 0xD800 {
		c = 0xFFFD
	}
	return c, i
}

// like gives LIKE or NOT LIKE of the node n on the row, as [Bound.Eval] says.
func (b Bound) like(n *node, row []*s4qlpb.Value) (Value, error) {
	x, err := b.evalNode(n.left, row)
	if err != nil {
		return Value{}, err
	}
	pattern, err := b.evalNode(n.list[0], row)
	if err != nil {
		return Value{}, err
	}
	var escape Value
	if len(n.list) > 1 {
		if escape, err = b.evalNode(n.list[1], row); err != nil {
			return Value{}, err
		}
	}
	v, err := b.match(x, pattern, escape, len(n.list) > 1)
	switch {
	case err != nil:
		return Value{}, &Error{Kind: err, Op: n.kind, Span: n.span}
	case v.Null() || n.op == stmt.OpLike:
		return v, nil
	}
	return truth(v.bits == 0), nil
}
