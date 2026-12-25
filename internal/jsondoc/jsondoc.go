// Package jsondoc reads one value of a JSON document in a text by its path, as SQLite's operators ->
// and ->> do, for strict documents and full paths only.
//
// A document is strict where it is JSON by RFC 8259 and gives one answer in every engine: no object in it
// has a name twice, no string in it an unpaired surrogate, no name in it the character NUL, and it is no
// deeper than 1,000. For every such document and every [Path], the package gives the value that SQLite
// 3.55.0 gives. For every other text it gives an error: [ErrMalformed] where SQLite fails too, and an
// error of its own where SQLite gives an answer.
package jsondoc

import (
	"bytes"
	"errors"
	"strconv"
	"strings"

	"encoding/json/jsontext"
)

// The errors of a document. The whole document is judged, and not only the way to the value, so that
// whether it is one does not depend on the path.
var (
	// ErrMalformed is the error of a text that SQLite reads as no JSON either, with `malformed JSON`:
	// also of the empty text, and of a document deeper than 1,000.
	ErrMalformed = errors.New("malformed JSON")
	// ErrJSON5 is the error of a text that is JSON for SQLite only, which reads JSON5 and more: with
	// comments, single quotes, trailing commas, names without quotes, hexadecimal numbers, NaN, and others.
	ErrJSON5 = errors.New("JSON5")
	// ErrDuplicateName is the error of a document with an object that has a name twice, of which SQLite
	// takes the first and other engines the last.
	ErrDuplicateName = errors.New("a name twice in one object")
	// ErrSurrogate is the error of a document with an escaped half of a surrogate pair without the other
	// half, or with a byte that is not UTF-8, both of which SQLite passes on.
	ErrSurrogate = errors.New("an unpaired surrogate")
	// ErrNULName is the error of a document with a name that has the character NUL, where SQLite takes the
	// name for one that ends before it.
	ErrNULName = errors.New("a name with the character NUL")
)

// maxDepth of a document in SQLite, its JSON_MAX_DEPTH.
const maxDepth = 1000

// Kind of a JSON value.
type Kind int

// The kinds of a JSON value. SQLite tells an integer from a real by its text: a number with a fraction or
// an exponent is a real, also 1.0 and 1e2.
const (
	Null Kind = iota + 1
	Boolean
	Integer
	Real
	String
	Array
	Object
)

// String of the kind, as an error names the value: "an object".
func (k Kind) String() string {
	switch k {
	case Null:
		return "null"
	case Boolean:
		return "a boolean"
	case Integer:
		return "an integer"
	case Real:
		return "a real"
	case String:
		return "a string"
	case Array:
		return "an array"
	case Object:
		return "an object"
	}
	return ""
}

// Value of a document.
type Value struct {
	Kind Kind
	raw  jsontext.Value
}

// Find the value at the path p in the document doc, and whether doc has one there. The error is one of
// this package's for a text that is no strict document, wherever its fault is.
func Find(doc string, p Path) (Value, bool, error) {
	root := jsontext.Value(doc)
	if err := check(doc, root); err != nil {
		return Value{}, false, err
	}
	for _, s := range p.steps {
		var ok bool
		if root, ok = s.of(root); !ok {
			return Value{}, false, nil
		}
	}
	root = bytes.TrimSpace(root)
	return Value{Kind: kindOf(root), raw: root}, true, nil
}

// kindOf the JSON value v without space around it.
func kindOf(v jsontext.Value) Kind {
	switch v.Kind() {
	case 'n':
		return Null
	case 't', 'f':
		return Boolean
	case '"':
		return String
	case '[':
		return Array
	case '{':
		return Object
	}
	if bytes.ContainsAny(v, ".eE") {
		return Real
	}
	return Integer
}

// check that the text doc, whose bytes are v, is a strict document.
func check(doc string, v jsontext.Value) error {
	// The defaults of jsontext refuse a duplicate name, an unpaired surrogate, and bytes that are not UTF-8.
	if !v.IsValid() {
		return refusal(doc, v)
	}
	// Only a text with so many brackets can be too deep, and only one with this escape have a NUL.
	brackets := strings.Count(doc, "[") + strings.Count(doc, "{")
	if brackets <= maxDepth && !strings.Contains(doc, `\u0000`) {
		return nil
	}
	nul := false
	d := jsontext.NewDecoder(bytes.NewBuffer(v))
	for {
		t, err := d.ReadToken()
		if err != nil {
			// The document is valid, so this is its end.
			break
		}
		if d.StackDepth() > maxDepth {
			return ErrMalformed
		}
		if kind, n := d.StackIndex(d.StackDepth()); kind == '{' && n%2 == 1 && strings.IndexByte(t.String(), 0) >= 0 {
			nul = true
		}
	}
	if nul {
		return ErrNULName
	}
	return nil
}

// refusal gives the error of the text doc, whose bytes are v, which is no strict document.
func refusal(doc string, v jsontext.Value) error {
	if !sqliteReads(doc) {
		return ErrMalformed
	}
	if !v.IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
		return ErrJSON5
	}
	if !v.IsValid(jsontext.AllowDuplicateNames(true)) {
		return ErrSurrogate
	}
	return ErrDuplicateName
}

// IsCompact reports whether s is what [Value.JSON] can give for some strict document: a strict document
// itself, without space between its tokens.
func IsCompact(s string) bool {
	v, _, err := Find(s, Path{})
	return err == nil && v.JSON() == s
}

// JSON text of v: its text in the document, without space between its tokens. Numbers and strings keep
// their spelling, and names their order.
func (v Value) JSON() string {
	switch v.Kind {
	case Array, Object:
		c := v.raw.Clone()
		if err := c.Compact(); err != nil {
			// It is part of a valid document.
			panic(err)
		}
		return string(c)
	}
	return string(v.raw)
}

// Text of v, a [String], with its escapes decoded. ok is false for a string that has a character that no
// text has, or that SQLite drops: NUL, and U+99999 written as an escape, SQLite's own mark of an invalid
// escape.
func (v Value) Text() (s string, ok bool) {
	b, err := jsontext.AppendUnquote(nil, v.raw)
	if err != nil {
		// It is part of a valid document.
		panic(err)
	}
	s = string(b)
	if strings.IndexByte(s, 0) >= 0 {
		return "", false
	}
	const dropped = "\U00099999"
	if strings.Contains(s, dropped) && strings.Count(s, dropped) != strings.Count(string(v.raw), dropped) {
		return "", false
	}
	return s, true
}

// Integer of v, an [Integer], or false where it does not fit 64 bits.
func (v Value) Integer() (int64, bool) {
	i, err := strconv.ParseInt(string(v.raw), 10, 64)
	return i, err == nil
}

// Number of v, an [Integer] or a [Real], as the document writes it.
func (v Value) Number() string {
	return string(v.raw)
}

// True reports whether v, a [Boolean], is true.
func (v Value) True() bool {
	return v.raw.Kind() == 't'
}
