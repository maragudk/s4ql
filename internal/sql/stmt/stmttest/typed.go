package stmttest

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// Typed is a text whose parameters are a plain ? written with numbers or with names, as [Retype] writes it,
// so that a statement whose answer is known gives the same answer in every kind of parameters: with the
// arguments that it takes, and with what turns an answer to it into one to the plain text.
type Typed struct {
	// Plain is the text with a plain ? for each parameter, and Src the typed one.
	Plain, Src string
	// Takes are the arguments of the text in the order to give them, each as its number from 0 among those of
	// the plain text, or -1 for that of a number below the largest that no parameter has.
	Takes []int
	// Names of the arguments, one for each of Takes, or nil for arguments by position.
	Names []string
	// Parameters of each statement of the text that has one, by their number less one, as
	// sqlite3_bind_parameter_name gives them: "" for a number that no parameter has.
	Parameters [][]string
	// Direct reports whether Plain is the typed text itself, whose terms no plain ? can say, so that an answer
	// to it is one to Plain as it is.
	Direct bool
	// Kind of the parameters of the text, one of [TypedKinds].
	Kind string
	// statements of the text that have a parameter, and failed the one that an error without an offset is
	// of, from 0.
	statements []typedStatement
	failed     int
}

// TypedKinds are the kinds of [Typed.Kind]: a text whose statements have parameters of several kinds, each of
// its own, is of that of the first.
var TypedKinds = []string{"numbered", "named by name", "named by position"}

type typedStatement struct {
	// parameters in the order of the text.
	parameters []typedParameter
	// start and end of the statement in the typed text.
	start, end int
}

type typedParameter struct {
	text string
	// number of the parameter in its statement, from 1.
	number int
	// at is where it starts in the plain text, and typedAt where in the typed one.
	at, typedAt int
}

// Retype gives the text src, whose every parameter is a plain ?, with its parameters written with numbers or
// with names, drawn from r, and false for a text without a parameter, or one that has another, or that is too
// long for the longer names under [LengthLimit], or that has such a name elsewhere, as in a literal, or a ? with
// a name right before or after it.
//
// Of the n arguments, same reports whether two are the same value. Two parameters with the same value can
// become one that the text repeats, if one query compares both with the same column, or they are the values of
// one column of an insert, so that a refusal of the argument for its type says the same of both; and not if
// both are in terms that SQLite compares as expressions, as those of GROUP BY and of the select list are, since
// no plain ? is the same expression as another, and not in a text with a common table expression or a subquery in FROM,
// whose refusal can say in which order another statement takes the arguments. A number below the
// largest can have no parameter. With strict, as for arguments that s4ql refuses, or too many or too few of
// them, each parameter is one of its own, in the order of the text, and by position.
func Retype(r Rand, src string, n int, same func(i, j int) bool, strict bool) (Typed, bool) {
	return retype(r, src, n, same, strict, false)
}

// retype is [Retype], or, if anywhere, for a text whose two parameters are one wherever same says so.
func retype(r Rand, src string, n int, same func(i, j int) bool, strict, anywhere bool) (Typed, bool) {
	var plain []plainParameter
	var ends []int
	statement := 0
	// clauses is the clause of the statement and of each open parenthesis.
	clauses := []typedClause{{}}
	bodies := false
	// compared are the clauses whose terms SQLite compares as expressions.
	compared := []token.Kind{token.Select, token.Group, token.Having, token.Order, token.Over, token.Returning}
	tokens := slices.DeleteFunc(token.Tokens(src), func(t token.Token) bool { return t.Kind == token.Space || t.Kind == token.Comment })
	for i, t := range tokens {
		c := &clauses[len(clauses)-1]
		switch t.Kind {
		case token.Variable:
			if t.Len != 1 {
				return Typed{}, false
			}
			if rest := src[t.Offset+1:]; rest != "" && (isLetter(rest[0]) || strings.Contains("$:(", rest[:1])) {
				// It would be a part of the longer name.
				return Typed{}, false
			}
			if t.Offset > 0 && (isLetter(src[t.Offset-1]) || isDigit(src[t.Offset-1]) || src[t.Offset-1] == '$') {
				// The $ of a name would be a part of what is before it.
				return Typed{}, false
			}
			p := plainParameter{at: t.Offset, statement: statement, compared: slices.Contains(compared, c.kind)}
			if name := comparedColumn(src, tokens, i); name != "" && c.row == 0 {
				p.beside = fmt.Sprint(c.query, " ", name)
			} else if c.row == 1 && (tokens[i-1].Kind == token.LP || tokens[i-1].Kind == token.Comma) && i+1 < len(tokens) && (tokens[i+1].Kind == token.RP || tokens[i+1].Kind == token.Comma) {
				p.beside = fmt.Sprint("value ", c.commas)
			}
			plain = append(plain, p)
		case token.LP:
			inner := *c
			if c.row > 0 || c.kind == token.Values {
				inner.row++
			}
			clauses = append(clauses, inner)
		case token.RP:
			if len(clauses) > 1 {
				clauses = clauses[:len(clauses)-1]
			}
		case token.Comma:
			if c.row == 1 {
				c.commas++
			}
		case token.Semi:
			ends = append(ends, t.Offset)
			statement++
			clauses = []typedClause{{}}
		case token.With:
			bodies = true
		case token.Select, token.From, token.Join, token.Where, token.On, token.Group, token.Having, token.Order, token.Limit, token.Offset, token.Over, token.Set, token.Values, token.Returning:
			bodies = bodies || t.Kind == token.Select && (c.kind == token.From || c.kind == token.Join)
			*c = typedClause{kind: t.Kind, query: c.query}
			if t.Kind == token.Select {
				c.query = t.Offset
			}
		}
	}
	ends = append(ends, len(src))
	if len(plain) == 0 {
		return Typed{}, false
	}
	strict = strict || n != len(plain)
	if bodies && !anywhere {
		// The refusal of a body beside another table names the arguments of the statement that it writes.
		same = func(int, int) bool { return false }
	}
	kind := TypedKinds[r.IntN(len(TypedKinds))]
	byName := kind == "named by name" && !strict
	if kind == "named by name" && strict {
		kind = "named by position"
	}
	y := Typed{Plain: src, Kind: kind}
	// names that the arguments have, for arguments by name.
	names := map[string]int{}
	var b strings.Builder
	written := 0
	for first := 0; first < len(plain); {
		last := first
		for last < len(plain) && plain[last].statement == plain[first].statement {
			last++
		}
		numbered := kind == "numbered"
		if first > 0 && !byName {
			// Each statement of a text has a kind of its own.
			numbered = r.IntN(2) == 0
		}
		texts, numbers, parameters := retyped(r, src, plain[first:last], first, retyping{anywhere: anywhere, numbered: numbered, byName: byName, strict: strict, digits: !byName && r.IntN(6) == 0}, same, names)
		s := typedStatement{end: ends[plain[first].statement]}
		if i := plain[first].statement; i > 0 {
			s.start = ends[i-1] + 1 + b.Len() - written
		}
		for i, p := range plain[first:last] {
			b.WriteString(src[written:p.at])
			s.parameters = append(s.parameters, typedParameter{text: texts[i], number: numbers[i], at: p.at, typedAt: b.Len()})
			b.WriteString(texts[i])
			written = p.at + 1
		}
		s.end += b.Len() - written
		y.statements, y.Parameters = append(y.statements, s), append(y.Parameters, parameters)
		if !byName {
			takes := slices.Repeat([]int{-1}, len(parameters))
			for i, number := range slices.Backward(numbers) {
				takes[number-1] = first + i
			}
			y.Takes = append(y.Takes, takes...)
		}
		first = last
	}
	b.WriteString(src[written:])
	y.Src = b.String()
	if strict {
		// The arguments as they are, also where they are too many or too few.
		y.Takes = nil
		for i := range n {
			y.Takes = append(y.Takes, i)
		}
	}
	if byName {
		y.Names = slices.Sorted(maps.Keys(names))
		for i := range y.Names {
			j := i + r.IntN(len(y.Names)-i)
			y.Names[i], y.Names[j] = y.Names[j], y.Names[i]
			y.Takes = append(y.Takes, names[y.Names[i]])
		}
	}
	if len(y.Src) > LengthLimit && !anywhere || slices.ContainsFunc(typedText.FindAllString(src, -1), func(text string) bool { return y.Text(text) == "?" }) {
		return Typed{}, false
	}
	return y, true
}

// plainParameter is a ? of a text: where it is, in which statement, whether SQLite can compare the term
// that it is in with another, as an expression, and what it stands beside, the column that its query compares
// it with or the column of an insert that it is the value of, or "" for any other.
type plainParameter struct {
	at, statement int
	compared      bool
	beside        string
}

// comparedColumn gives the name of the column that the token of the number i, a parameter, is compared with,
// and nothing else: by a comparison operator before it, or in the list of an IN or as a limit of a BETWEEN of
// the column. It gives "" for any other parameter, such as one in an expression.
func comparedColumn(src string, tokens []token.Token, i int) string {
	comparisons := []token.Kind{token.EQ, token.NE, token.LT, token.LE, token.GT, token.GE}
	values := []token.Kind{token.Variable, token.Integer, token.Float, token.String, token.Blob}
	kind := func(j int) token.Kind {
		if j < 0 || j >= len(tokens) {
			return token.Semi
		}
		return tokens[j].Kind
	}
	if !slices.Contains([]token.Kind{token.Semi, token.RP, token.Comma, token.And, token.Or, token.Order, token.Group, token.Limit, token.Returning}, kind(i+1)) {
		return ""
	}
	j := i - 1
	switch {
	case slices.Contains(comparisons, kind(j)):
	case kind(j) == token.Between:
	case kind(j) == token.And && slices.Contains(values, kind(j-1)) && kind(j-2) == token.Between:
		j -= 2
	case kind(j) == token.LP || kind(j) == token.Comma:
		for kind(j) == token.Comma || slices.Contains(values, kind(j)) {
			j--
		}
		if kind(j) != token.LP || kind(j-1) != token.In {
			return ""
		}
		j--
	default:
		return ""
	}
	j--
	if kind(j) == token.Not {
		j--
	}
	name := ""
	for ; ; j -= 2 {
		if kind(j) != token.ID {
			return ""
		}
		name = stmt.Name{Value: strings.Trim(tokens[j].Text(src), "\"")}.Fold() + "." + name
		if kind(j-1) != token.Dot {
			break
		}
	}
	if !slices.Contains([]token.Kind{token.Where, token.On, token.And, token.Or, token.LP, token.Having}, kind(j-1)) {
		return ""
	}
	return name
}

// typedClause is a clause of a text as [Retype] reads it: how many parentheses deep it is in the values of an
// insert, of which the first is that of the row, and after how many commas of the row.
type typedClause struct {
	kind        token.Kind
	row, commas int
	// query is where the select of the clause starts, or 0.
	query int
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' || c == '_' || c >= 0x80 }

// retyping says how [retyped] writes the parameters of a statement: with numbers or with names, for arguments
// by name, with a parameter of its own for each ?, or with the names 1, 2, and so on. With anywhere, the
// parameters with one value are one.
type retyping struct {
	numbered, byName, strict, digits, anywhere bool
}

// retyped gives the text and the number of each of the parameters ps of a statement, whose arguments start at
// the number first, and the names of its parameters by their number, as SQLite gives them. For arguments by
// name it adds the argument of each name to names, by its number.
func retyped(r Rand, src string, ps []plainParameter, first int, how retyping, same func(i, j int) bool, names map[string]int) (texts []string, numbers []int, parameters []string) {
	// group is the number of the parameter that each is a repetition of, or its own, from 0 in the order of
	// the text.
	group := make([]int, len(ps))
	groups := 0
	for i := range ps {
		group[i] = -1
		for j := range i {
			if how.anywhere && same(first+j, first+i) || !how.strict && ps[i].beside != "" && ps[i].beside == ps[j].beside && same(first+j, first+i) && r.IntN(4) != 0 && !comparedWith(ps, group, i, j) {
				group[i] = group[j]
				break
			}
		}
		if group[i] < 0 {
			group[i] = groups
			groups++
		}
	}
	number := make([]int, groups)
	most := groups
	for i := range number {
		number[i] = i + 1
	}
	text := make([]string, groups)
	if how.numbered {
		if !how.strict {
			if r.IntN(3) == 0 {
				most += 1 + r.IntN(2)
				// The largest number has a parameter, and those of the others are any below it.
				all := shuffled(r, most-1)
				for i := range number {
					number[i] = all[i]
				}
				number[r.IntN(groups)] = most
			} else if r.IntN(3) != 0 {
				number = shuffled(r, groups)
			}
		}
		for i, n := range number {
			text[i] = fmt.Sprint("?", n)
		}
	} else {
		// Some names differ only in their case, and one is the start of another.
		words := []string{"a", "A", "b", "name", "Name", "p1", "p12", "x_1", "value", "limit", "select", "k"}
		prefix := string(":@$"[r.IntN(3)])
		used := map[string]bool{}
		for i := range text {
			name := fmt.Sprint(i + 1)
			if !how.digits {
				name = words[r.IntN(len(words))]
				for n := 2; used[name] || strings.Contains(src, prefix+name) || how.byName && !free(names, name, group, i, first, same); n++ {
					name = fmt.Sprint(words[r.IntN(len(words))], n)
				}
			}
			used[name] = true
			if how.byName {
				names[name] = first + slices.Index(group, i)
			}
			text[i] = prefix + name
		}
	}
	parameters = make([]string, most)
	for _, g := range group {
		texts, numbers = append(texts, text[g]), append(numbers, number[g])
		parameters[number[g]-1] = text[g]
	}
	return texts, numbers, parameters
}

// comparedWith reports whether the parameter i is in a term that SQLite compares, and so is j or one that is
// the same as j.
func comparedWith(ps []plainParameter, group []int, i, j int) bool {
	for k := range i {
		if group[k] == group[j] && ps[k].compared && ps[i].compared {
			return true
		}
	}
	return false
}

// free reports whether the name is free for the parameter of the group g, or that of an argument of an
// earlier statement with its value.
func free(names map[string]int, name string, group []int, g, first int, same func(i, j int) bool) bool {
	argument, ok := names[name]
	return !ok || same(argument, first+slices.Index(group, g))
}

// shuffled numbers from 1 to n.
func shuffled(r Rand, n int) []int {
	ns := make([]int, n)
	for i := range ns {
		j := r.IntN(i + 1)
		ns[i] = ns[j]
		ns[j] = i + 1
	}
	return ns
}

// Arguments is the number of those of the plain text.
func (y Typed) Arguments() int {
	n := 0
	for _, s := range y.statements {
		n += len(s.parameters)
	}
	if y.Direct {
		n = len(y.Parameters[0])
	}
	return n
}

// Fits reports whether the arguments of the plain text of which same says that two are the same value give each
// parameter of y one value, since a parameter in two places takes one argument for both.
func (y Typed) Fits(same func(i, j int) bool) bool {
	first := map[string]int{}
	n := 0
	for k, s := range y.statements {
		for _, p := range s.parameters {
			key := fmt.Sprint(k, " ", p.number)
			if y.Names != nil {
				key = p.text[1:]
			}
			if i, ok := first[key]; !ok {
				first[key] = n
			} else if !same(i, n) {
				return false
			}
			n++
		}
	}
	return true
}

// Insert gives y with the text put into both texts at the offset at, which is before the first parameter of
// the first statement.
func (y Typed) Insert(at int, text string) Typed {
	y.Plain, y.Src = y.Plain[:at]+text+y.Plain[at:], y.Src[:at]+text+y.Src[at:]
	statements := slices.Clone(y.statements)
	for i, s := range statements {
		s.parameters, s.end = slices.Clone(s.parameters), s.end+len(text)
		if s.start > at {
			s.start += len(text)
		}
		for j := range s.parameters {
			s.parameters[j].at += len(text)
			s.parameters[j].typedAt += len(text)
		}
		statements[i] = s
	}
	y.statements = statements
	return y
}

// Offset gives the offset at in the typed text as one in the plain text, and -1 for one inside a parameter, after
// its first character.
func (y Typed) Offset(at int) int {
	moved := 0
	for _, s := range y.statements {
		for _, p := range s.parameters {
			switch {
			case at >= p.typedAt+len(p.text):
				moved = p.typedAt + len(p.text) - p.at - 1
			case at > p.typedAt:
				return -1
			case at == p.typedAt:
				return p.at
			}
		}
	}
	return at - moved
}

var (
	typedText = regexp.MustCompile(`[?:@$][0-9A-Za-z_]+`)
	// typedArgument names an argument by its number or by its parameter.
	typedArgument = regexp.MustCompile(`\bargument ([0-9]+|[:@$][0-9A-Za-z_]+)\b( of type )?`)
	// typedNote is what the refusal of a statement whose parameters are not plain says besides.
	typedNote  = regexp.MustCompile(`; a statement has parameters of one kind, so where this one keeps its own, write for a \? of this advice (.*?)( \(at offset |$)`)
	typedOrder = regexp.MustCompile(`, with the arguments by name, or by position in the order ([^;\n]*?)(:\n|; )`)
	// typedBody is the statement that the refusal of a body beside another table writes, and what says how.
	typedBody   = regexp.MustCompile(`(?s)(, with each column named as its table spells it)(.*?:\n)(.*)\n`)
	typedOffset = regexp.MustCompile(`\bat offset ([0-9]+)`)
	typedNone   = regexp.MustCompile(`(s4ql: wrong number of arguments: ([0-9]+) for a (?:statement with|text whose statements up to the one at offset [0-9]+ have) ([0-9]+) parameters?)(, none for [?:@$][0-9A-Za-z_]+(; SQLite counts every number up to the largest, also [0-9]+, which no parameter has)?)?`)
	// typedAdvice is what follows the name of a refusal, with a plain ? to write.
	typedAdvice = regexp.MustCompile(`; .*\?([^0-9]|$)`)
)

// Text gives the text s, of an answer to the typed text, such as the name of a result column, with a plain ?
// for each parameter.
func (y Typed) Text(s string) string {
	return typedText.ReplaceAllStringFunc(s, func(text string) string {
		for _, s := range y.statements {
			for _, p := range s.parameters {
				if p.text == text {
					return "?"
				}
			}
		}
		return text
	})
}

// FailedIn says that the errors of the text are those of its statement between the offsets start and end of the
// typed text, for one that names an argument and no offset.
func (y *Typed) FailedIn(start, end int) {
	y.failed = max(0, slices.IndexFunc(y.statements, func(s typedStatement) bool {
		return start <= s.parameters[0].typedAt && s.parameters[0].typedAt < end
	}))
}

// Message gives the message of an error of the typed text as that of the plain text: with the offsets and the
// numbers of the arguments of the plain one, a plain ? for each parameter, and without what it says of the
// kind of the parameters. What it says of them and should not, or does not say and should, stays or is added,
// so that the message is not that of the plain text.
func (y Typed) Message(m string) string {
	failed, plain := y.failed, false
	if at := typedOffset.FindStringSubmatch(m); at != nil {
		offset, _ := strconv.Atoi(at[1])
		plain = !slices.ContainsFunc(y.statements, func(s typedStatement) bool { return s.start <= offset && offset <= s.end })
		for i, t := range slices.Backward(y.statements) {
			if offset <= t.end {
				failed = i
			}
		}
	}
	s, names := y.statements[failed], y.Parameters[failed]
	body := typedBody.FindStringSubmatchIndex(m)
	// A statement without a parameter of its own can take a plain ?.
	// The advice for GLOB has the ? of its patterns, and that for a body beside another table no ? to add.
	adds := body == nil && !plain && !strings.Contains(m, "GLOB") && !strings.Contains(m, "beside another table") && typedAdvice.MatchString(typedNote.ReplaceAllString(m, "$2"))
	if adds != strings.Contains(m, "write for a ? of this advice") {
		return "a ? of the advice without what to write for it, or the other way around: " + m
	}
	m = typedNote.ReplaceAllStringFunc(m, func(note string) string {
		if parts := typedNote.FindStringSubmatch(note); parts[1] == instead(names) {
			return parts[2]
		}
		return note
	})
	m = typedNone.ReplaceAllStringFunc(m, func(wrong string) string {
		parts := typedNone.FindStringSubmatch(wrong)
		n, _ := strconv.Atoi(parts[2])
		parameters, _ := strconv.Atoi(parts[3])
		// The statements before this one have as many arguments as they have parameters.
		n -= parameters - len(names)
		if n < 0 || wrong != parts[1]+strings.TrimPrefix(WrongCount(n, len(names), names), WrongCount(n, len(names), nil)) {
			return "not the parameter that has none: " + wrong
		}
		return parts[1]
	})
	if body != nil {
		order := ""
		m = typedOrder.ReplaceAllStringFunc(m, func(text string) string {
			parts := typedOrder.FindStringSubmatch(text)
			order = parts[1]
			return parts[2]
		})
		body = typedBody.FindStringSubmatchIndex(m)
		if s, err := stmt.Check(m[body[6]:body[7]]); err != nil || s == nil {
			return fmt.Sprintf("the statement to write fails with %v: %v", err, m)
		}
		if want := orderIn(m[body[6]:body[7]], names); order != want {
			return fmt.Sprintf("the order %q of the arguments, where the statement to write has %q: %v", order, want, m)
		}
	}
	if body != nil {
		var order []string
		same := true
		for _, t := range token.Tokens(m[body[6]:body[7]]) {
			if t.Kind != token.Variable {
				continue
			}
			text := m[body[6]+t.Offset : body[6]+t.Offset+t.Len]
			at := slices.IndexFunc(s.parameters, func(p typedParameter) bool {
				// The statement to write can have ?1 for $1.
				return p.text == text || text[0] == '?' && p.text == p.text[:1]+text[1:]
			}) + 1
			order = append(order, fmt.Sprint(at))
			same = same && at == len(order)
		}
		m = m[:body[6]] + PlainParameters(m[body[6]:body[7]]) + m[body[7]:]
		if !same || len(order) != len(s.parameters) {
			m = m[:body[3]] + ", with the arguments in the order " + strings.Join(order, ", ") + m[body[3]:]
		}
	}
	m = typedArgument.ReplaceAllStringFunc(m, func(text string) string {
		if strings.HasSuffix(text, " of type ") {
			// The Go type of an argument by position, which is said by its place.
			return text
		}
		name := strings.TrimPrefix(text, "argument ")
		// A parameter with a name is said by its name, and any other by its number.
		is := func(p typedParameter) bool { return strings.TrimPrefix(p.text, "?") == name }
		if last := len(s.parameters) - 1; strings.Contains(m, " for LIMIT") && is(s.parameters[last]) {
			// The parameter can stand elsewhere before.
			return fmt.Sprint("argument ", last+1)
		}
		if name[0] >= '0' && name[0] <= '9' && s.parameters[0].text[0] != '?' {
			return "the parameter without its name, " + text
		}
		for i, p := range s.parameters {
			if is(p) {
				return fmt.Sprint("argument ", i+1)
			}
		}
		return "without a parameter, " + text
	})
	m = typedOffset.ReplaceAllStringFunc(m, func(text string) string {
		offset, _ := strconv.Atoi(strings.TrimPrefix(text, "at offset "))
		return fmt.Sprint("at offset ", y.Offset(offset))
	})
	return y.Text(m)
}

// instead is what the note of a refusal says to write for a plain ? in a statement whose parameters have the
// names.
func instead(names []string) string {
	first := names[slices.IndexFunc(names, func(name string) bool { return name != "" })]
	switch {
	case first[0] == '?':
		return fmt.Sprint("a number that it does not have, such as ?", len(names)+1)
	case strings.ContainsAny(first[1:2], "123456789"):
		return "?1, ?2, and so on, also in place of every parameter of the statement"
	}
	name := first[:1] + "value"
	for i := 2; slices.Contains(names, name); i++ {
		name = fmt.Sprint(first[:1], "value", i)
	}
	return "a name that it does not have, such as " + name
}

// orderIn gives the order of the arguments of the statement sql, which stands in place of one whose parameters
// have the names by their number less one, as a refusal says it: "" where each has the number that it had.
func orderIn(sql string, names []string) string {
	var order []string
	for _, t := range token.Tokens(sql) {
		if text := sql[t.Offset : t.Offset+t.Len]; t.Kind == token.Variable && !slices.Contains(order, text) {
			order = append(order, text)
		}
	}
	if len(order) == 0 || order[0][0] == '?' || slices.Equal(order, names) {
		return ""
	}
	return strings.Join(order, ", ")
}

// PlainParameters gives the text src with a plain ? for each of its parameters.
func PlainParameters(src string) string {
	var b strings.Builder
	for _, t := range token.Tokens(src) {
		if t.Kind == token.Variable {
			b.WriteByte('?')
			continue
		}
		b.WriteString(src[t.Offset : t.Offset+t.Len])
	}
	return b.String()
}
