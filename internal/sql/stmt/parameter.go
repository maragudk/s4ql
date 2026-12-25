package stmt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/token"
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
// number. A text of many statements such as `select ?32766` so holds no list of every number for each.
type parameterNames struct {
	names  []numberedName
	number int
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
		r.reject(fmt.Sprintf("parameter %v, which is number %v for SQLite, since it numbers names in the order of the text; write ?1 for the first argument, ?2 for the second, and so on, in place of every parameter", text, number))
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
	// The advice of each refusal after this one is a parameter of the kind of those before it.
	if first := r.numbering.first; first != "" && parameterKind(first) != parameterKind(text) && !r.numbering.takes(first, text) {
		r.reject(fmt.Sprintf(twoKinds+", %v and %v; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name", first, text))
	}
	name := text[1:]
	switch {
	case text[0] == '?':
		if name == "" {
			break
		}
		if number, err := strconv.Atoi(name); err != nil || number < 1 || number > maxParameters {
			// SQLite gives `variable number must be between ?1 and ?32766` while it parses.
			r.reject(fmt.Sprintf("parameter with a number outside 1 to %v; number the parameters from ?1", maxParameters))
		}
		if name[0] == '0' {
			// SQLite takes ?1 and ?01 for one parameter, but not for one term of GROUP BY.
			r.reject("parameter with a number that starts with 0; write ?" + strings.TrimLeft(name, "0"))
		}
	case text[0] == '#':
		r.reject("parameter that starts with #; write : in its place, before a name that no other parameter has")
	case strings.ContainsFunc(name, func(c rune) bool { return !isNameCharacter(c) }):
		r.reject(fmt.Sprintf("parameter with another name than ASCII letters, digits, and _; write one such as %vname, which no other parameter has", text[:1]))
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

// InKind gives err, a refusal of a statement whose parameters are names, as [Statement.ParameterNames] gives
// them, with what to write in place of each plain ? that its advice adds to the statement, since a statement
// has parameters of one kind. Any other error stays as it is.
func InKind(err error, names []string) error {
	refused, ok := err.(*NotSupportedError)
	if !ok {
		return err
	}
	return inKind(refused, names)
}

func inKind(refused *NotSupportedError, names []string) *NotSupportedError {
	at := slices.IndexFunc(names, func(name string) bool { return name != "" && name != "?" })
	if at < 0 || !addsParameter(refused.What) {
		return refused
	}
	first := names[at]
	if first[0] == '#' {
		first = ":" + first[1:]
	}
	instead := ""
	switch {
	case first[0] == '?':
		// The parameters after the refusal can be ones that s4ql refuses too.
		has, most := make([]bool, maxParameters+1), 0
		for _, name := range names {
			if number, err := strconv.Atoi(strings.TrimPrefix(name, "?")); err == nil && name[0] == '?' && number >= 1 && number <= maxParameters {
				has[number], most = true, max(most, number)
			}
		}
		free := most + 1
		if free > maxParameters {
			// The first number that no parameter has, or none.
			if free = 1 + slices.Index(has[1:], false); free == 0 {
				return refused
			}
		}
		instead = fmt.Sprintf("a number that it does not have, such as ?%v", free)
	case slices.ContainsFunc(names, func(name string) bool { return name != "" && isNumber(name[1:]) }):
		instead = "?1, ?2, and so on, also in place of every parameter of the statement"
	default:
		name := first[:1] + "value"
		for i := 2; slices.Contains(names, name); i++ {
			name = fmt.Sprintf("%cvalue%v", first[0], i)
		}
		instead = "a name that it does not have, such as " + name
	}
	return &NotSupportedError{What: refused.What + "; a statement has parameters of one kind, so where this one keeps its own, write for a ? of this advice " + instead, Offset: refused.Offset}
}

// addsParameter reports whether the advice of the refusal what has a plain ? to write. The advice for GLOB
// has the ? of its patterns, and that for a body beside another table the statement to write, or one of its
// own.
func addsParameter(what string) bool {
	_, advice, found := strings.Cut(what, "; ")
	if !found || strings.HasPrefix(what, "GLOB") || strings.HasPrefix(what, twoKinds) || strings.HasPrefix(what, beside) {
		return false
	}
	for i := 0; i < len(advice); i++ {
		if advice[i] == '?' && (i+1 == len(advice) || advice[i+1] < '0' || advice[i+1] > '9') {
			return true
		}
	}
	return false
}

// variables are the texts of the parameters among the tokens, in their order.
func variables(tokens []ast.Token) []string {
	var texts []string
	for _, t := range tokens {
		if t.Kind == token.Variable {
			texts = append(texts, t.Text)
		}
	}
	return texts
}
