package stmt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

// twoKinds is what the refusal of a mix of parameters starts with.
const twoKinds = "parameters of two kinds"

// numbering of the parameters of a statement, as SQLite numbers them in the order of the text: a plain ? is
// one more than the largest number before it, ?3 is 3, and a name is the number that it has already, or one
// more than the largest. A statement has parameters of one kind, so that a ? and a name never take a number
// that ?3 means, and the other way around.
type numbering struct {
	// names of the parameters by their number less one, each as the text writes it, "" for a number below the
	// largest that no parameter has, or nil for a statement of plain ones.
	names []string
	// numberOf a parameter that is not plain, by its text.
	numberOf map[string]int
	// first parameter of the statement, whose kind is that of the statement, or "" before it.
	first string
	// taken numbers, one for each parameter in the order of the text.
	taken []int
}

// parameterNames of a statement, for [Statement.ParameterNames].
type parameterNames struct {
	names []string
}

// ParameterNames of the statement by their number less one, as sqlite3_bind_parameter_name gives them: each
// with its first character, such as `?3` or `:a`, and "" for a number below the largest that no parameter
// has, such as the 2 of `?1` and `?3`. It is nil for a statement whose parameters are all a plain ?, or that
// has none.
func (p parameterNames) ParameterNames() []string { return p.names }

func (p *parameterNames) setParameterNames(names []string) { p.names = names }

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
		// The argument of a name of digits has no name of its own in Go, and comes by its position, which is
		// not the one that the name says.
		r.reject(fmt.Sprintf("parameter %v, which is number %v for SQLite, since it numbers names in the order of the text; write ?1 for the first argument, ?2 for the second, and so on, in place of every %c1", text, number, text[0]))
	}
	r.parameters = max(r.parameters, number)
	if text == "?" {
		return number
	}
	if n.numberOf == nil {
		n.numberOf = map[string]int{}
	}
	n.numberOf[text] = number
	n.names = append(n.names, make([]string, r.parameters-len(n.names))...)
	n.names[number-1] = text
	return number
}

// refuseParameter of the text, the next token, that s4ql does not read, or whose kind is not that of the
// parameters before it.
func (r *recognizer) refuseParameter(text string) {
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
		r.reject("parameter that starts with #; write : in its place")
	case strings.ContainsFunc(name, func(c rune) bool { return !isNameCharacter(c) }):
		r.reject("parameter with another name than ASCII letters, digits, and _; write one such as :name")
	}
	if first := r.numbering.first; first != "" && parameterKind(first) != parameterKind(text) {
		r.reject(fmt.Sprintf(twoKinds+", %v and %v; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name", first, text))
	}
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
	instead := ""
	switch {
	case first[0] == '?':
		highest := 0
		for _, name := range names {
			if len(name) > 1 {
				number, _ := strconv.Atoi(name[1:])
				highest = max(highest, number)
			}
		}
		instead = fmt.Sprintf("a number that it does not have, such as ?%v", highest+1)
	case slices.ContainsFunc(names, func(name string) bool { return name != "" && isNumber(name[1:]) }):
		instead = fmt.Sprintf("?1, ?2, and so on, also in place of every %c1", first[0])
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
