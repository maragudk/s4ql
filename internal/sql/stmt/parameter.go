package stmt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/parser"
)

// twoKinds is what the refusal of a mix of parameters starts with.
const twoKinds = "parameters of two kinds"

// numbering of the parameters of a statement, as SQLite numbers them in the order of the text: a plain ? is
// one more than the largest number before it, ?3 is 3, and a name is the number that it has already, or one
// more than the largest. A statement has parameters of one kind, so that a ? and a name never take a number
// that ?3 means, and the other way around.
type numbering struct {
	// names of the parameters that are not plain, in the order of the text.
	names []numberedName
	// numberOf a parameter that is not plain, by its text.
	numberOf map[string]int
	// first parameter of the statement, whose kind is that of the statement, or "" before it.
	first string
	// taken numbers, one for each parameter in the order of the text.
	taken []int
	// mixed is the planted bug of [PlantMix], or [unmixed].
	mixed mixing
}

// mixing says which mix of kinds of parameters the planted bugs of [PlantMix] take.
type mixing int

const (
	unmixed mixing = iota
	// mixedKinds are parameters of any kinds.
	mixedKinds
	// mixedPrefixes are names that start with different characters, and are one parameter if they are the same
	// after it.
	mixedPrefixes
)

// PlantMix is a planted bug: it gives the statement of the text src, which [Check] refuses with err for its
// parameters of two kinds, with the numbers that SQLite gives them, or, if prefixes, only one with names that
// start with different characters, and with :a and @a as one parameter. For any other text it gives err.
func PlantMix(src string, err error, prefixes bool) (Statement, error) {
	refused, ok := err.(*NotSupportedError)
	if !ok || !strings.HasPrefix(refused.What, twoKinds) {
		return nil, err
	}
	tree, _, perr := parser.ParseAt(src, 0, len(src))
	if perr != nil || tree == nil {
		return nil, err
	}
	mixed := mixedKinds
	if prefixes {
		mixed = mixedPrefixes
	}
	s, ns := recognizeMixed(src, tree, mixed)
	if ns != nil {
		return nil, ns
	}
	return s, nil
}

// numberedName is the text of a parameter and its number.
type numberedName struct {
	number int
	text   string
}

// parameterNames of a statement, for [Statement.ParameterNames]: those that are not plain, and the largest
// number. A text of many statements such as `select ?32766` so holds no list of every number for each. It
// also has what [Statement.Shared] gives, since every statement has one.
type parameterNames struct {
	names  []numberedName
	number int
	// unshared is for [Statement.Shared].
	unshared bool
}

// Shared is [Statement.Shared].
func (p parameterNames) Shared() bool {
	return !p.unshared
}

func (p *parameterNames) setUnshared() {
	p.unshared = true
}

// ParameterNames of the statement by their number less one, as sqlite3_bind_parameter_name gives them: each
// with its first character, such as `?3` or `:a`, and "" for a number below the largest that no parameter
// has, such as the 2 of `?1` and `?3`. It is nil for a statement whose parameters are all a plain ?, or that
// has none.
func (p parameterNames) ParameterNames() []string {
	if p.names == nil {
		return nil
	}
	names := make([]string, p.number)
	for _, n := range slices.Backward(p.names) {
		// SQLite keeps the first name of a number, which has a second one only with [mixedKinds].
		names[n.number-1] = n.text
	}
	return names
}

func (p *parameterNames) setParameterNames(names []numberedName, number int) {
	p.names, p.number = names, number
}

// parameterKind of the text of a parameter: ? for a plain one, ?1 for a numbered one, and for a named one its
// first character before a name.
func parameterKind(text string) string {
	switch {
	case text == "?":
		return "?"
	case text[0] == '?':
		return "?1"
	}
	return text[:1] + "name"
}

// number of the parameter of the text, the next token of the statement, after those that the recognizer has
// taken. It refuses one of another kind than those before it, one that s4ql does not read, and after
// [maxParameters] a new one, as `parameter beyond SQLite's limit`.
func (r *recognizer) number(text string) int {
	r.refuseParameter(text)
	n := &r.numbering
	if n.mixed == mixedPrefixes && len(text) > 1 && text[0] != '?' {
		text = ":" + text[1:]
	}
	if n.first == "" {
		n.first = text
	}
	if number, ok := n.numberOf[text]; ok {
		return number
	}
	number := r.parameters + 1
	if text != "?" && text[0] == '?' {
		number, _ = strconv.Atoi(text[1:])
	} else if r.parameters == maxParameters {
		// SQLite gives `too many SQL variables` while it parses, whatever the database holds.
		r.reject("parameter beyond SQLite's limit")
	}
	if digits := text[1:]; text != "?" && isNumber(digits) && digits != fmt.Sprint(number) {
		// The name says one place among the arguments, and SQLite gives it another.
		r.reject(fmt.Sprintf("parameter %v, which is number %v for SQLite", text, number))
	}
	r.parameters = max(r.parameters, number)
	if text == "?" {
		return number
	}
	if n.numberOf == nil {
		n.numberOf = map[string]int{}
	}
	n.numberOf[text] = number
	n.names = append(n.names, numberedName{number: number, text: text})
	return number
}

// refuseParameter of the text, the next token, that s4ql does not read, or whose kind is not that of the
// parameters before it.
func (r *recognizer) refuseParameter(text string) {
	if first := r.numbering.first; first != "" && parameterKind(first) != parameterKind(text) && !r.numbering.takes(first, text) {
		r.reject(fmt.Sprintf(twoKinds+", %v and %v", first, text))
	}
	name := text[1:]
	switch {
	case text[0] == '?':
		if name == "" {
			break
		}
		if number, err := strconv.Atoi(name); err != nil || number < 1 || number > maxParameters {
			// SQLite gives `variable number must be between ?1 and ?32766` while it parses.
			r.reject(fmt.Sprintf("parameter with a number outside 1 to %v", maxParameters))
		}
		if name[0] == '0' {
			// SQLite takes ?1 and ?01 for one parameter, but not for one term of GROUP BY.
			r.reject("parameter with a number that starts with 0")
		}
	case text[0] == '#':
		r.reject("parameter that starts with #")
	case strings.ContainsFunc(name, func(c rune) bool { return !isNameCharacter(c) }):
		r.reject("parameter with another name than ASCII letters, digits, and _")
	}
}

// takes reports whether the planted bug of the numbering takes the parameters a and b in one statement.
func (n *numbering) takes(a, b string) bool {
	return n.mixed == mixedKinds || n.mixed == mixedPrefixes && a[0] != '?' && b[0] != '?'
}

func isNameCharacter(c rune) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

func isNumber(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(c rune) bool { return c < '0' || c > '9' })
}
