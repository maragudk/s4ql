package jsondoc

import (
	"bytes"
	"strconv"
	"strings"

	"encoding/json/jsontext"
)

// Path to a value of a document: $, and then any number of steps, each .name, ."name", [n], or [#-n].
// The zero Path is $, the document itself.
type Path struct {
	text  string
	steps []step
}

// String gives the text that p was parsed from.
func (p Path) String() string {
	if p.text == "" {
		return "$"
	}
	return p.text
}

// step of a [Path]: the member of an object with the name, or, without named, the element of an array at
// the index, from 0, or fromEnd, from 1 for the last one.
type step struct {
	named   bool
	name    string
	index   uint64
	fromEnd bool
}

// maxSteps of a [Path]. SQLite fails for a path of 1,000 steps where the document is so deep.
const maxSteps = 100

// PathError says why a text is no [Path], and what to write in its place where that is one.
type PathError struct {
	// Reason that the text is refused, such as "path without $".
	Reason string
	// Instead is the path that gives in SQLite what the text gives, or "" where there is none.
	Instead string
}

// Error gives the reason.
func (e *PathError) Error() string { return e.Reason }

// ParsePath s, which SQLite reads as the same path, or give the [*PathError] of s. It takes less than
// SQLite, which takes every character but . and [ in a name without quotes, a number with zeros before it,
// and [#], the place after the last element; which fails for a path that is none only where the document
// has the way to its fault; and which takes a text without $ for a name or an index.
func ParsePath(s string) (Path, error) {
	if !strings.HasPrefix(s, "$") {
		return Path{}, &PathError{Reason: "path without $", Instead: fullPath(s)}
	}
	p := Path{text: s}
	// written has the steps of s, each in a form that is taken, and whole is false once one has none.
	written, whole := []string{"$"}, true
	var refused *PathError
	refuse := func(reason, instead string) {
		if refused == nil {
			refused = &PathError{Reason: reason}
		}
		written, whole = append(written, instead), whole && instead != ""
	}
	for i := 1; i < len(s); {
		if len(p.steps) == maxSteps {
			return Path{}, &PathError{Reason: "path of more than 100 steps"}
		}
		start := i
		switch {
		case strings.HasPrefix(s[i:], `."`):
			end := i + 2
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				return Path{}, &PathError{Reason: "path with a name that does not end"}
			}
			i = end + 1
			name, err := jsontext.AppendUnquote(nil, s[start+1:i])
			if err != nil || bytes.IndexByte(name, 0) >= 0 {
				return Path{}, &PathError{Reason: "path with a name in quotes that is no JSON string or has the character NUL"}
			}
			p.steps = append(p.steps, step{named: true, name: string(name)})
		case s[i] == '.':
			i++
			for i < len(s) && s[i] != '.' && s[i] != '[' {
				i++
			}
			name := s[start+1 : i]
			if name == "" {
				return Path{}, &PathError{Reason: "path with a dot without a name"}
			}
			p.steps = append(p.steps, step{named: true, name: name})
			if !isPlain(name) {
				refuse("path with a name that needs quotes", quotedStep(name))
				continue
			}
		case s[i] == '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				return Path{}, &PathError{Reason: "path with an index that does not end"}
			}
			i += end + 1
			index := s[start+1 : i-1]
			digits, fromEnd := strings.CutPrefix(index, "#-")
			switch {
			case index == "#":
				return Path{}, &PathError{Reason: "path with [#], the place after the last element"}
			case digits == "" || strings.Trim(digits, "0123456789") != "":
				return Path{}, &PathError{Reason: "path with an index other than [n] or [#-n]"}
			}
			short := strings.TrimLeft(digits, "0")
			if short == "" {
				short = "0"
			}
			if fromEnd && short == "0" {
				return Path{}, &PathError{Reason: "path with [#-0], the place after the last element"}
			}
			n, err := strconv.ParseUint(short, 10, 32)
			if err != nil {
				return Path{}, &PathError{Reason: "path with an index beyond 32 bits"}
			}
			p.steps = append(p.steps, step{index: n, fromEnd: fromEnd})
			if short != digits {
				refuse("path with an index with zeros before it", s[start:start+1]+strings.TrimSuffix(index, digits)+short+"]")
				continue
			}
		default:
			return Path{}, &PathError{Reason: "path with a step other than .name, .\"name\", [n], or [#-n]"}
		}
		written = append(written, s[start:i])
	}
	if refused != nil {
		if whole {
			refused.Instead = strings.Join(written, "")
		}
		return Path{}, refused
	}
	return p, nil
}

// fullPath that SQLite reads the text s without a $ as, or "" where it is none that [ParsePath] takes: s is
// an index in brackets, or else one name, also with dots.
func fullPath(s string) string {
	var full string
	switch quoted := quotedStep(s); {
	case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		full = "$" + s
	case isPlain(s):
		full = "$." + s
	case s != "" && quoted != "":
		full = "$" + quoted
	}
	if full == "" {
		return ""
	}
	if _, err := ParsePath(full); err != nil {
		return ""
	}
	return full
}

// quotedStep to the member with the name, in quotes, or "" where SQLite reads a character of the name in
// another way there.
func quotedStep(name string) string {
	if strings.ContainsAny(name, `"\`) {
		return ""
	}
	quoted, err := jsontext.AppendQuote([]byte("."), name)
	if err != nil {
		return ""
	}
	return string(quoted)
}

// isPlain reports whether the name needs no quotes in a [Path]: ASCII letters, digits, _, and $, and no
// digit first.
func isPlain(name string) bool {
	for i := range len(name) {
		switch c := name[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', c == '_', c == '$', i > 0 && '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return name != ""
}

// Join the text of the path q to the text of p, both of which [ParsePath] takes: the one path to what q
// finds in what p finds.
func Join(p, q string) string {
	return p + strings.TrimPrefix(q, "$")
}

// of gives the value that s leads to in the JSON value v, a strict document or a part of one, and whether
// it has one.
func (s step) of(v jsontext.Value) (jsontext.Value, bool) {
	d := decoder(v)
	open := jsontext.Kind('[')
	if s.named {
		open = '{'
	}
	if d.PeekKind() != open {
		return nil, false
	}
	index := s.index
	if s.fromEnd {
		n := length(v)
		if index > n {
			return nil, false
		}
		index = n - index
	}
	if _, err := d.ReadToken(); err != nil {
		return nil, false
	}
	for i := uint64(0); d.PeekKind() != '}' && d.PeekKind() != ']'; i++ {
		found := !s.named && i == index
		if s.named {
			t, err := d.ReadToken()
			if err != nil {
				return nil, false
			}
			found = t.String() == s.name
		}
		if found {
			e, err := d.ReadValue()
			return e, err == nil
		}
		if err := d.SkipValue(); err != nil {
			return nil, false
		}
	}
	return nil, false
}

// length of the JSON array v.
func length(v jsontext.Value) uint64 {
	d := decoder(v)
	if _, err := d.ReadToken(); err != nil {
		return 0
	}
	n := uint64(0)
	for d.PeekKind() != ']' {
		if err := d.SkipValue(); err != nil {
			return 0
		}
		n++
	}
	return n
}

// decoder of v, whose names have been checked.
func decoder(v jsontext.Value) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewBuffer(v), jsontext.AllowDuplicateNames(true))
}
