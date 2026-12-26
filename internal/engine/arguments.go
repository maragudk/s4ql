package engine

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// argumentsError is an error of the names of arguments, which matches [ErrArguments]. Its message names
// parameters and arguments, and holds no value.
type argumentsError struct {
	what string
}

func (e *argumentsError) Error() string { return "s4ql: wrong arguments: " + e.what }

func (e *argumentsError) Is(target error) bool { return target == ErrArguments }

func argumentsErrorf(format string, args ...any) error {
	return &argumentsError{what: fmt.Sprintf(format, args...)}
}

// placed gives the arguments args of the statement s in the order of its parameters: as they are for arguments
// by position, whose names are nil, and else the one of the name of each parameter, which each of names gives
// for the argument at its place, without the first character of the parameter. Every error matches
// [ErrArguments]: another number of arguments than of parameters, by position, and by name an argument
// without a name, a name twice, a name that no parameter has, and a parameter whose name no argument has.
func placed(s stmt.Statement, names []string, args []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if names == nil {
		return args, countArguments(s, len(args))
	}
	if err := checkNames(names, len(args), []stmt.Statement{s}); err != nil {
		return nil, err
	}
	return byName(s, names, args)
}

// checkNames of the n arguments of a text with the statements ss: whether each has a name, no two the same
// one, and one that a parameter of the statements has. For statements of which not every one is known, ss is
// nil, and the last is not checked. Names that are nil are those of arguments by position.
func checkNames(names []string, n int, ss []stmt.Statement) error {
	if names == nil {
		return nil
	}
	if len(names) != n {
		return argumentsErrorf("%v names for %v arguments", len(names), n)
	}
	seen := make(map[string]bool, len(names))
	for i, name := range names {
		switch {
		case name == "":
			named := slices.IndexFunc(names, func(name string) bool { return name != "" })
			if named < 0 {
				return argumentsErrorf("argument %v has an empty name", i+1)
			}
			return argumentsErrorf("argument %v has no name, and argument %v is named %q; pass every argument by name, or every one by position", i+1, named+1, names[named])
		case seen[name]:
			return argumentsErrorf("two arguments named %q", name)
		}
		seen[name] = true
	}
	if ss == nil || len(names) == 0 {
		return nil
	}
	var known []string
	// has holds the names, and listed the parameters, which can start with different characters in two statements.
	has, listed := map[string]bool{}, map[string]bool{}
	parameters := 0
	for _, s := range ss {
		parameters += s.Parameters()
		for _, p := range s.ParameterNames() {
			if isName(p) && !listed[p] {
				known = append(known, p)
				has[p[1:]], listed[p] = true, true
			}
		}
	}
	switch {
	case parameters == 0:
		return argumentsErrorf("the argument named %q, and no parameter", names[0])
	case len(known) == 0:
		return positionsOnly(names[0])
	}
	for _, name := range names {
		if !has[name] {
			return argumentsErrorf("the argument named %q, and no parameter of that name; the names, whose case counts, are %v", name, nameList(known))
		}
	}
	return nil
}

// positionsOnly is the error of an argument of the name for a statement whose parameters have none.
func positionsOnly(name string) error {
	return argumentsErrorf("the argument named %q for parameters without names; pass the arguments by position, or write :name for each ? of the statement", name)
}

// byName gives the arguments args of the names for the parameters of s, in their order. Arguments that no
// parameter of s has are left out.
func byName(s stmt.Statement, names []string, args []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	if s.Parameters() == 0 {
		return nil, nil
	}
	parameters := s.ParameterNames()
	if parameters == nil || !slices.ContainsFunc(parameters, isName) {
		if len(names) == 0 {
			return nil, countArguments(s, 0)
		}
		return nil, positionsOnly(names[0])
	}
	argument := make(map[string]int, len(names))
	for i, name := range names {
		argument[name] = i
	}
	values := make([]*s4qlpb.Value, len(parameters))
	for i, p := range parameters {
		at, ok := argument[p[1:]]
		if !ok {
			instead := ""
			if first := p[1] | 0x20; first < 'a' || first > 'z' {
				// [database/sql.Named] gives an argument no such name.
				instead = "; database/sql takes a name that begins with a letter, so rename the parameter, or pass every argument by position"
			}
			return nil, argumentsErrorf("no argument named %q for the parameter %v%v", p[1:], p, instead)
		}
		values[i] = args[at]
	}
	return values, nil
}

// isName reports whether the name of a parameter, as [stmt.Statement.ParameterNames] gives it, is one that an
// argument can have, and not a number, or "" for none.
func isName(parameter string) bool {
	return parameter != "" && parameter[0] != '?'
}

// nameList of names, up to ten of them.
func nameList(names []string) string {
	if len(names) > 10 {
		return fmt.Sprintf("%v, and %v more", strings.Join(names[:10], ", "), len(names)-10)
	}
	return strings.Join(names, ", ")
}

// countArguments: [ErrArguments] if n arguments by position are not one for each parameter of s, with both
// numbers in its message and, for parameters that are not all a plain ?, the first that gets none; and nil
// otherwise.
func countArguments(s stmt.Statement, n int) error {
	parameters := s.Parameters()
	if n == parameters {
		return nil
	}
	return fmt.Errorf("%w: %v for a statement with %v %v%v", ErrArguments, n, parameters, parameterNoun(parameters), without(s, n))
}

// without says which parameter of s is the first to get none of n arguments by position, or "" for a statement
// of plain ? and for more arguments than parameters.
func without(s stmt.Statement, n int) string {
	names := s.ParameterNames()
	if n >= len(names) {
		return ""
	}
	at := n + slices.IndexFunc(names[n:], func(name string) bool { return name != "" })
	text := ", none for " + names[at]
	if gap := slices.Index(names, ""); gap >= 0 {
		text += fmt.Sprintf("; SQLite counts every number up to the largest, also %v, which no parameter has", gap+1)
	}
	return text
}

// gaps are the numbers below the largest that no parameter has, of the names of the parameters of a statement
// by their number less one.
func gaps(names []string) []int {
	var numbers []int
	for i, name := range names {
		if name == "" {
			numbers = append(numbers, i+1)
		}
	}
	return numbers
}

var argumentNumber = regexp.MustCompile(`\bargument ([0-9]+)\b`)

// ofNames gives the refusal err of a statement whose parameters have the names, by their number less one, or
// nil for plain ones: with "argument :b" for an argument that it names by the number of its parameter, which
// is not its place among arguments by name, and with what to write for a ? of its advice, as [stmt.InKind]
// says. Any other error stays as it is.
func ofNames(err error, names []string) error {
	if names == nil || !errors.Is(err, stmt.ErrNotSupported) {
		return err
	}
	rename := func(what string) string {
		return argumentNumber.ReplaceAllStringFunc(what, func(s string) string {
			number, err := strconv.Atoi(strings.TrimPrefix(s, "argument "))
			if err != nil || number < 1 || number > len(names) || !isName(names[number-1]) {
				return s
			}
			return "argument " + names[number-1]
		})
	}
	if refused, ok := err.(*stmt.NotSupportedError); ok {
		return stmt.InKind(&stmt.NotSupportedError{What: rename(refused.What), Offset: refused.Offset}, names)
	}
	prefix := stmt.ErrNotSupported.Error()
	if what, ok := strings.CutPrefix(err.Error(), prefix); ok {
		if renamed := rename(what); renamed != what {
			return fmt.Errorf("%w%v", stmt.ErrNotSupported, renamed)
		}
	}
	return err
}
