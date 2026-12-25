// Package jsondoctest draws JSON documents and paths for tests, and has SQLite judge them. What SQLite says
// of a document in SQL is apart from the Go code that it is compared with: neither its reader of JSON nor
// its rules for what is no strict document come from there.
package jsondoctest

import (
	"fmt"
	"strings"
)

// Rand draws numbers, as [math/rand/v2.Rand] does.
type Rand interface {
	IntN(n int) int
}

// names of the members of the documents, as a document writes them. Several are one name in two spellings.
var names = []string{`a`, `a`, `a`, `b`, `b`, `c`, `k`, `n`, `a b`, `a.b`, `a[0]`, `\u0061`, `u\u0041`, `uA`, `é`, `\u00e9`, `$x`, `_1`, `1`, ``, `q\"r`, `s\\t`,
	`\/`, `日本`, `🙂`, `\ud83d\ude42`, `A`, `null`, `\t`}

// oddNames have a character that no name may have.
var oddNames = []string{`a\u0000`, `a\u0000b`, `\u0000`, `\ud83d`, `x\udc00`}

// strings that a document has as values.
var texts = []string{`x`, `x`, `abc`, ``, `a b`, `12abc`, `42`, `-7`, `1e3`, `true`, `null`, `a\u00e9`, `é`, `\n\t\r\b\f`, `\"q\"`, `\\`, `\/`, `it's`, `日本語`, `🙂`, `\ud83d\ude42`,
	`\u2028`, `\u0041\u0062`, `[1,2]`, `{\"b\":1}`, `/* c */`, `\uffff`, "\u2028", `%`, ` x `}

// oddTexts have a character that no text of a row has, or that SQLite drops.
var oddTexts = []string{`a\u0000b`, `\u0000`, `\uda26\udd99`, `x\uDA26\uDD99y`, "\U00099999", `\ud83d`, `\udc00a`, `\ud83d\u0041`, `\ude42\ud83d`}

// numbers of a document.
var numbers = []string{`0`, `1`, `1`, `2`, `3`, `42`, `-7`, `10`, `-0`, `0.0`, `-0.0`, `1.5`, `1.50`, `2.0`, `1e2`, `1E+2`, `1e-3`, `0.1`, `123456.789`, `9007199254740993`, `9223372036854775807`,
	`-9223372036854775808`, `5e-324`, `1.7976931348623157e308`}

// oddNumbers are outside 64 bits.
var oddNumbers = []string{`9223372036854775808`, `-9223372036854775809`, `726458832148592651685429`, `18446744073709551616`, `1e999`, `-1e999`, `1e400`, `123456789012345678901234567890.5`,
	`0.00000000000000000000000000000000000000000001e-300`}

// json5 values, which only SQLite takes, and a few that it does not take either.
var json5 = []string{`'x'`, `'it"s'`, `+1`, `.5`, `5.`, `-.5`, `0x1F`, `-0xff`, `+0x0`, `Infinity`, `-Infinity`, `+inf`, `inf`, `NaN`, `nan`, `QNaN`, `SNaN`, `[1,]`, `{"a":1,}`, `{a:1}`, `{$x_1:2}`, `{'a':1}`,
	`"\x41"`, `"\v"`, `"\0"`, `"\'"`, "\"a\tb\"", "\"a\\\nb\"", "\"a\\\r\nb\"", "\"a\\\u2028b\"", `/* c */ 1`, "// c\n1", "// c\u20281", "\u00a01", "\ufeff1", "\v1", `1/**/`, `{\u0061:1}`, `{é:1}`,
	`01`, `[1,,2]`, `True`, `{1:2}`, `{true:1}`, `{Infinity:1}`, `{inf1:1}`, `{nul:1}`, `1.e5`, `1e`, `.`, `-`, `+`, `/*`, `/*/`, `/`, `0x`, `00`, `"\01"`, `"\x4"`, `{a b:1}`, `{"a" 1}`, `[1 2]`, `'x"`, `tru`, `nulll`}

// broken texts, which are no JSON for SQLite either.
var broken = []string{``, ` `, `nope`, `{"a":1`, `{"a"}`, `{"a":}`, `[`, `]`, `{} {}`, `"x`, `[1}`, `{"a":1]`, `{,}`, `[,]`, `:`, `,`, `"\q"`, `"\u12g4"`, `1 2`, `tr ue`, `-a`, `{"a":1,,}`, `{:1}`}

// Kind of a document that [Document] draws.
type Kind int

// The kinds of documents.
const (
	// Strict documents are JSON that every engine reads alike.
	Strict Kind = iota
	// Duplicate documents may have an object with a name twice.
	Duplicate
	// Odd documents have strings, names, and numbers at the edges.
	Odd
	// JSON5 documents have a value that only SQLite takes, or none.
	JSON5
	// Mutated documents are a strict one with a byte or a token changed.
	Mutated
	// Broken texts are no JSON.
	Broken
	// Deep documents have about as many levels as SQLite takes.
	Deep
)

// draw of a document.
type draw struct {
	r    Rand
	kind Kind
}

func (d draw) pick(options []string) string { return options[d.r.IntN(len(options))] }

// Document of the kind.
func Document(r Rand, kind Kind) string {
	d := draw{r: r, kind: kind}
	switch kind {
	case Broken:
		return d.pick(broken)
	case Mutated:
		return d.mutated(d.top())
	case Deep:
		n := 998 + r.IntN(5)
		if r.IntN(2) == 0 {
			return strings.Repeat("[", n) + "1" + strings.Repeat("]", n)
		}
		return strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n)
	}
	return d.top()
}

// top of a document: mostly an object.
func (d draw) top() string {
	if d.r.IntN(10) == 0 {
		return d.space() + d.value(1) + d.space()
	}
	return d.space() + d.object(3) + d.space()
}

// space between two tokens, mostly none.
func (d draw) space() string {
	if d.r.IntN(4) > 0 {
		return ""
	}
	return d.pick([]string{" ", " ", "\n", "\t", "\r\n", "  \n "})
}

// object with a few members, of at most depth levels.
func (d draw) object(depth int) string {
	var members []string
	seen := map[string]bool{}
	for range d.r.IntN(6) {
		name := d.pick(names)
		if d.r.IntN(3) > 0 {
			name = d.pick([]string{"a", "a", "b", "c"})
		}
		if d.kind == Odd && d.r.IntN(12) == 0 {
			name = d.pick(oddNames)
		}
		key := name
		if same, ok := map[string]string{`\u0061`: "a", `u\u0041`: "uA", `\u00e9`: "é", `\ud83d\ude42`: "🙂"}[name]; ok {
			key = same
		}
		if seen[key] && (d.kind != Duplicate || d.r.IntN(2) == 0) {
			continue
		}
		seen[key] = true
		members = append(members, d.space()+`"`+name+`"`+d.space()+":"+d.space()+d.value(depth-1)+d.space())
	}
	return "{" + strings.Join(members, ",") + "}"
}

// value of at most depth levels.
func (d draw) value(depth int) string {
	switch n := d.r.IntN(20); {
	case d.kind == JSON5 && n < 4:
		return d.pick(json5)
	case n < 5:
		if d.kind == Odd && d.r.IntN(3) == 0 {
			return `"` + d.pick(oddTexts) + `"`
		}
		return `"` + d.pick(texts) + `"`
	case n < 10:
		if d.kind == Odd && d.r.IntN(3) == 0 {
			return d.pick(oddNumbers)
		}
		if d.r.IntN(12) == 0 {
			return d.digits()
		}
		return d.pick(numbers)
	case n < 12:
		return d.pick([]string{"true", "false"})
	case n < 13:
		return "null"
	case depth <= 0:
		return d.pick([]string{"{}", "[]", "1", `"x"`})
	case n < 16:
		return d.object(depth)
	}
	var elements []string
	for range d.r.IntN(4) {
		elements = append(elements, d.space()+d.value(depth-1)+d.space())
	}
	return "[" + strings.Join(elements, ",") + "]"
}

// digits of a number with many of them.
func (d draw) digits() string {
	var s strings.Builder
	s.WriteString(d.pick([]string{"", "-"}) + fmt.Sprint(1+d.r.IntN(9)))
	for range d.r.IntN(25) {
		s.WriteString(fmt.Sprint(d.r.IntN(10)))
	}
	if d.r.IntN(3) == 0 {
		s.WriteString("." + fmt.Sprint(d.r.IntN(1000000)))
	}
	if d.r.IntN(3) == 0 {
		s.WriteString("e" + d.pick([]string{"", "-", "+"}) + fmt.Sprint(d.r.IntN(30)))
	}
	return s.String()
}

// mutated text s: with a token put in, or a byte taken out or doubled, once or twice.
func (d draw) mutated(s string) string {
	for range 1 + d.r.IntN(2) {
		i := d.r.IntN(len(s) + 1)
		// Not within a character.
		for i < len(s) && s[i]&0xc0 == 0x80 {
			i++
		}
		end := i + 1
		for end < len(s) && s[end]&0xc0 == 0x80 {
			end++
		}
		switch n := d.r.IntN(3); {
		case n == 0 || i == len(s):
			s = s[:i] + d.pick([]string{",", "'", `"`, "+", ".", "0", "x", "e", "/", "/**/", "//\n", `\`, "\v", "{", "}", "[", "]", ":", " ", "null", "\u00a0", "-", "a"}) + s[i:]
		case n == 1:
			s = s[:i] + s[end:]
		default:
			s = s[:end] + s[i:]
		}
	}
	return s
}

// paths that a statement may have, mostly to the names and the places of the documents.
var paths = []string{`$`, `$.a`, `$.a`, `$.a`, `$.a`, `$.b`, `$.b`, `$.c`, `$.k`, `$.n`, `$.a.b`, `$.a.a`, `$.a[0]`, `$.a[1]`, `$.a[#-1]`, `$.a[#-2]`, `$.b[#-1]`, `$[0]`, `$[1]`, `$[#-1]`, `$."a b"`,
	`$."a.b"`, `$."a[0]"`, `$."\u0061"`, `$."u\u0041"`, `$.uA`, `$."é"`, `$.$x`, `$._1`, `$."1"`, `$.""`, `$."q\"r"`, `$."s\\t"`, `$."/"`, `$."日本"`, `$."🙂"`, `$."\ud83d\ude42"`, `$.A`, `$.null`,
	`$."\t"`, `$[0].a`, `$[4294967295]`, `$[#-4294967295]`, `$.a.b.c`, `$.a[0][0]`, `$."a"[#-1].b`, `$.missing`}

// Path that [maragu.dev/s4ql/internal/jsondoc.ParsePath] takes.
func Path(r Rand) string {
	if r.IntN(3) > 0 {
		return []string{`$`, `$.a`, `$.a`, `$.a`, `$.b`, `$.b`, `$.c`, `$.a[0]`, `$.a[#-1]`, `$.a.b`, `$.b.a`, `$.a[1]`}[r.IntN(12)]
	}
	return paths[r.IntN(len(paths))]
}

// The reasons that a document is not strict, as [Reason] gives them.
const (
	ReasonMalformed = "malformed"
	ReasonJSON5     = "json5"
	ReasonSurrogate = "surrogate"
	ReasonDuplicate = "duplicate"
	ReasonNUL       = "nul"
)

// Reason gives an expression in SQL for why the text of the expression doc is no strict document: one of
// the reasons, as a text, or NULL for a strict one and for NULL. It has doc once. It is wrong for a name that
// has U+99999 as an escape, which json_tree drops and the look-up of a path does not.
func Reason(doc string) string {
	var halves []string
	for b := 0xa0; b < 0xc0; b++ {
		halves = append(halves, fmt.Sprintf("(x'ed%02x')", b))
	}
	// json_tree gives every name and every string with its escapes decoded, and half of a surrogate pair as
	// the three bytes that UTF-8 has for no character.
	half := "exists (select 1 from json_tree(d) as j, (values " + strings.Join(halves, ", ") + ") as h where instr(cast(j.atom as blob), h.column1) > 0 or typeof(j.key) = 'text' and instr(cast(j.key as blob), h.column1) > 0)"
	return "(select case when d is null then null when not json_valid(d, 2) then '" + ReasonMalformed + "' when not json_valid(d, 1) then '" + ReasonJSON5 + "'" +
		" when " + half + " then '" + ReasonSurrogate + "'" +
		" when exists (select 1 from json_tree(d) as j where typeof(j.key) = 'text' group by j.parent, j.key having count(*) > 1) then '" + ReasonDuplicate + "'" +
		" when exists (select 1 from json_tree(d) as j where typeof(j.key) = 'text' and instr(cast(j.key as blob), x'00') > 0) then '" + ReasonNUL + "' end" +
		" from (select " + doc + " as d))"
}
