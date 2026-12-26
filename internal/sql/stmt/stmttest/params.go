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

// paramSequence draws the calls of [Profile.Params], on two tables of its own.
type paramSequence struct {
	queue []Call
}

// paramSetup are the statements that make the tables of [paramSequence].
var paramSetup = []string{
	"create table if not exists p (k int primary key, n int, m int, s text) strict, without rowid",
	"create table if not exists q (k int primary key, p int, v int, s text) strict, without rowid",
	"create index if not exists p_n on p (n)",
	"create index if not exists q_p on q (p, v)",
}

func newParamSequence(r Rand) *paramSequence {
	q := &paramSequence{}
	for _, src := range paramSetup {
		q.queue = append(q.queue, Call{Src: src, Supported: true})
	}
	for k := range int64(5) {
		q.queue = append(q.queue,
			Call{Src: "insert into p values (?, ?, ?, ?)", Args: []any{k + 1, int64(r.IntN(4)), int64(r.IntN(4)), paramTexts[r.IntN(len(paramTexts))]}, Supported: true},
			Call{Src: "insert into q values (?, ?, ?, ?)", Args: []any{k + 1, int64(r.IntN(6)), int64(r.IntN(4)), paramTexts[r.IntN(len(paramTexts))]}, Supported: true})
	}
	return q
}

var paramTexts = []string{"a", "A", "b", ""}

// next call of the sequence.
func (q *paramSequence) next(r Rand) Call {
	if len(q.queue) > 0 {
		c := q.queue[0]
		q.queue = q.queue[1:]
		return c
	}
	d := &paramDraw{r: r}
	switch r.IntN(20) {
	case 0:
		return Call{Src: paramSetup[r.IntN(len(paramSetup))], Supported: true}
	case 1:
		return Call{Src: "select * from p order by k", Query: true, Supported: true, Ordered: true}
	case 2, 3, 4:
		return d.wrong()
	case 5, 6:
		c, then := d.refused()
		q.queue = append(q.queue, then)
		return c
	case 7:
		return d.several()
	}
	return d.call(d.statement())
}

// paramDraw draws a statement. A parameter of it can stand in several places.
type paramDraw struct {
	r Rand
	// values of the parameters that the text can have, by the number that [paramDraw.place] writes.
	values []any
	// ints and texts are the parameters of each type.
	ints, texts []int
	// grouped is set for a statement in which SQLite takes two terms for the same because their parameter is
	// one, which no statement of plain ? says.
	grouped bool
	// mistyped are the parameters that stand where their type is refused, which the text need not have.
	mistyped map[int]bool
	// ordered is set for a query whose ORDER BY leaves no two rows tied.
	ordered bool
}

func (d *paramDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// paramPlace is what stands for a parameter in the text before [paramDraw.plain] writes it, after the LIMIT
// that it is of.
var paramPlace = regexp.MustCompile(`( limit )?\{([0-9]+)\}`)

// place of the parameter i.
func (d *paramDraw) place(i int) string { return fmt.Sprint("{", i, "}") }

// parameter of the value v, a new one.
func (d *paramDraw) parameter(v any) int {
	d.values = append(d.values, v)
	return len(d.values) - 1
}

// plain text of src, with a plain ? at each place, the parameter of each, and the places, by their number from
// 1, that refuse the type of its value, or its NULL for a LIMIT.
func (d *paramDraw) plain(src string) (text string, at, mistyped []int) {
	src = paramPlace.ReplaceAllStringFunc(src, func(place string) string {
		limit, number, _ := strings.Cut(place, "{")
		i, _ := strconv.Atoi(strings.TrimSuffix(number, "}"))
		at = append(at, i)
		if d.mistyped[i] || limit != "" && d.values[i] == nil {
			mistyped = append(mistyped, len(at))
		}
		return limit + "?"
	})
	return src, at, mistyped
}

// integer is a parameter that is an integer, two times in three one that the statement can have already.
func (d *paramDraw) integer() string {
	if len(d.ints) > 0 && d.r.IntN(3) > 0 {
		return d.place(d.ints[d.r.IntN(len(d.ints))])
	}
	var v any = int64(d.r.IntN(6))
	if d.r.IntN(24) == 0 {
		v = nil
	}
	d.ints = append(d.ints, d.parameter(v))
	return d.place(d.ints[len(d.ints)-1])
}

// text is a parameter that is a text, half the time one that the statement can have already, and one time in
// 40 a new one that is an integer, which its place does not take, but in a grouped statement, whose refusals no
// rule gives.
func (d *paramDraw) text() string {
	if !d.grouped && d.r.IntN(40) == 0 {
		i := d.parameter(int64(d.r.IntN(3)))
		if d.mistyped == nil {
			d.mistyped = map[int]bool{}
		}
		d.mistyped[i] = true
		return d.place(i)
	}
	if len(d.texts) > 0 && d.r.IntN(2) == 0 {
		return d.place(d.texts[d.r.IntN(len(d.texts))])
	}
	d.texts = append(d.texts, d.parameter(paramTexts[d.r.IntN(len(paramTexts))]))
	return d.place(d.texts[len(d.texts)-1])
}

// failing is a value of an integer that fails for some parameters.
func (d *paramDraw) failing(column string) string {
	return d.pick(column+" / "+d.integer(), column+" + 9223372036854775803 + "+d.integer())
}

func (d *paramDraw) condition(alias string) string {
	return d.pick(
		fmt.Sprintf("(%vn = %v or %vm = %v)", alias, d.integer(), alias, d.integer()),
		alias+d.pick("n", "k")+" in ("+d.integer()+", "+d.integer()+", "+d.integer()+")",
		alias+"s = "+d.text(),
		alias+"s <> "+d.text()+" and "+alias+"n >= "+d.integer(),
		alias+"k > "+d.integer()+" and "+alias+"k <= "+d.integer()+" + 3",
		alias+"n = "+d.integer(),
		alias+"s like "+d.text()+" || '%'",
		alias+"m - "+d.integer()+" < "+d.integer(),
		alias+"k "+d.pick(">", "<", "<>", "=")+" "+d.integer(),
	)
}

func (d *paramDraw) list(alias string) string {
	return alias + d.pick("k, ", "s, ") + d.pick(alias+"n + "+d.integer()+" as x, ", "") + d.value(alias)
}

// value of a select list.
func (d *paramDraw) value(alias string) string {
	return d.pick(
		d.integer(),
		"coalesce("+alias+"s, "+d.text()+") || "+d.text(),
		"case when "+alias+"n > "+d.integer()+" then "+d.integer()+" else "+alias+"m end",
		d.pick(d.failing(alias+"n"), alias+"n - "+d.integer()),
		d.largest(),
		alias+"m - "+d.integer(),
	)
}

// largest is a subquery that reads the row of p around it, between two parameters.
func (d *paramDraw) largest() string {
	return "(select max(q.v) + " + d.integer() + " from q where q.p = p.k and q.v <> " + d.integer() + ")"
}

func (d *paramDraw) limit() string {
	return d.pick("", "", " limit "+d.integer())
}

func (d *paramDraw) returning() string {
	return d.pick("", " returning k, n - "+d.integer()+", "+d.integer(), " returning *")
}

// statement gives a statement, and whether it is a query.
func (d *paramDraw) statement() (string, bool) {
	turn := d.pick("", " desc")
	switch d.r.IntN(18) {
	case 0, 1:
		d.ordered = true
		return "select " + d.list("p.") + " from p where " + d.condition("p.") + " order by p.k" + turn + d.limit(), true
	case 2:
		return "select k, n from p where " + d.condition("") + " and " + d.condition(""), true
	case 3:
		d.ordered = true
		return "select p.k, q.k, q.v + " + d.integer() + " from p join q on q.p = p.k and q.v >= " + d.integer() + " where " + d.condition("p.") + " order by p.k" + turn + ", q.k" + d.limit(), true
	case 4:
		d.ordered = true
		return "select p.k, q.k, " + d.integer() + " from p left join q on q.p = p.k and q.v = " + d.integer() + " where p.n <> " + d.integer() + " order by p.k, q.k", true
	case 5, 6:
		d.ordered = true
		return "select p.k from p where " + d.pick(
			"exists (select 1 from q where q.p = p.k and q.v > "+d.integer()+")",
			"p.n in (select q.v from q where q.p = p.k and q.v <> "+d.integer()+" and q.s <> p.s)",
			"p.n < "+d.largest(),
		) + " and p.k <> " + d.integer() + " order by p.k", true
	case 7:
		d.ordered = true
		return "with x as (select k, n, s from p where n >= " + d.integer() + ") select k, " + d.integer() + ", s || " + d.text() + " from x where n <> " + d.integer() + " order by k" + d.limit(), true
	case 8:
		d.ordered = true
		return "select k, n, " + d.integer() + " from p where " + d.condition("") + d.pick(" union all ", " union ") + "select k + 10, v, " + d.integer() + " from q where v = " + d.integer() + " order by 1, 2, 3", true
	case 9, 10, 11:
		return d.group(), true
	case 12, 13:
		src := "insert into p " + d.pick(
			"values ("+d.integer()+" + "+d.integer()+", "+d.integer()+", "+d.integer()+", "+d.text()+")",
			"(s, k, n) values ("+d.text()+", "+d.integer()+", "+d.integer()+")",
			"(s, k, m, n) values ("+d.text()+", "+d.integer()+", "+d.integer()+", "+d.integer()+"), ("+d.text()+", "+d.place(d.parameter(int64(6+d.r.IntN(4))))+", "+d.integer()+", "+d.integer()+")",
		) + d.pick("", " on conflict (k) do nothing", " on conflict (k) do update set n = excluded.n + "+d.integer()+", s = "+d.text()+" where k <> "+d.integer())
		returning := d.returning()
		return src + returning, returning != ""
	case 14, 15:
		returning := d.returning()
		return "update p set n = " + d.integer() + ", s = " + d.text() + d.pick("", ", m = m + "+d.integer(), ", m = "+d.largest(), ", m = "+d.failing("m")) + " where " + d.condition("") + returning, returning != ""
	case 16:
		returning := d.pick("", " returning k, "+d.integer())
		return "delete from " + d.pick("p", "q") + " where k = " + d.integer() + " or k = " + d.integer() + " and s <> " + d.text() + returning, returning != ""
	}
	// An error of SQLite.
	return d.pick("select k, zz from p where n = "+d.integer()+" and s = "+d.text(), "select k from p where s <> "+d.text()+" and zz = "+d.integer()+" or n = "+d.integer()), true
}

// group gives a query whose terms are the same only because their parameter is one.
func (d *paramDraw) group() string {
	d.grouped, d.ordered = true, true
	term := d.pick("n + ", "m - ", "n * 2 - ") + d.integer()
	return d.pick(
		"select "+term+", count(*) from p where "+d.condition("")+" group by "+term+" order by "+term,
		"select "+term+" as x, sum(m) from p group by "+term+" having count(*) > "+d.integer()+" or "+term+" = "+d.integer()+" order by "+term+" desc",
		"select distinct "+term+" from p where k <> "+d.integer()+" order by "+term,
		"select "+term+", max(case when m > "+d.integer()+" then "+d.integer()+" else n end) from p group by "+term+" order by "+term+" limit "+d.integer(),
	)
}

// call of the statement src, with its parameters also as numbers or names.
func (d *paramDraw) call(src string, query bool) Call {
	src, at, mistyped := d.plain(src)
	c := Call{Src: src, Query: query, Supported: true, Ordered: d.ordered, Mistyped: mistyped}
	for _, i := range at {
		c.Args = append(c.Args, d.values[i])
	}
	y, ok := retype(d.r, src, len(at), func(i, j int) bool { return at[i] == at[j] }, false, true)
	switch {
	case !ok && d.grouped:
		return Call{Src: "select k from p order by k", Query: true, Supported: true, Ordered: true}
	case !ok:
		return c
	case d.grouped:
		return y.direct(c)
	}
	c.Typed = &y
	return c
}

// UnreadArgument is the argument that a call gives a number that no parameter has.
const UnreadArgument = "no parameter has this"

// direct gives the call c of the plain text as one whose text is the typed one of y, with an argument for each
// of its numbers.
func (y Typed) direct(c Call) Call {
	values := make([]any, len(y.Parameters[0]))
	for i := range values {
		values[i] = UnreadArgument
	}
	direct := Typed{Plain: y.Src, Src: y.Src, Names: y.Names, Kind: y.Kind, Parameters: y.Parameters, Direct: true}
	for i, place := range c.Mistyped {
		c.Mistyped[i] = y.statements[0].parameters[place-1].number
	}
	for i, take := range y.Takes {
		number := i
		if y.Names != nil {
			number = slices.IndexFunc(y.Parameters[0], func(p string) bool { return p[1:] == y.Names[i] })
		}
		direct.Takes = append(direct.Takes, number)
		if take >= 0 {
			values[number] = c.Args[take]
		}
	}
	c.Src, c.Args, c.Typed = y.Src, values, &direct
	return c
}

// several gives a text of two or three statements, each with parameters of its own, which arguments by name
// can share.
func (d *paramDraw) several() Call {
	var texts []string
	n := 2 + d.r.IntN(2)
	for range n {
		one := &paramDraw{r: d.r, values: d.values, mistyped: maps.Clone(d.mistyped)}
		src, _ := one.statement()
		// Only statements whose answer one run of SQLite gives: no query with a table by its name, or with a
		// body, and no insert of several rows.
		for one.grouped || strings.Contains(src, " q ") || strings.Contains(src, "p.") || strings.HasPrefix(src, "with") || strings.Contains(src, "), (") {
			*one = paramDraw{r: d.r, values: d.values, mistyped: maps.Clone(d.mistyped)}
			src, _ = one.statement()
		}
		d.values, d.mistyped = one.values, one.mistyped
		texts = append(texts, src)
	}
	d.ordered = false
	c := d.call(strings.Join(texts, "; "), false)
	c.Supported, c.Statements, c.Each, c.Supports = false, n, true, slices.Repeat([]bool{true}, n)
	return c
}

// wrong gives a call whose arguments are not one for each parameter, with the error of s4ql.
func (d *paramDraw) wrong() Call {
	src, query := d.statement()
	plain, at, _ := d.plain(src)
	args := make([]any, len(at))
	for i := range at {
		args[i] = d.values[at[i]]
	}
	y, ok := retype(d.r, plain, len(at), func(i, j int) bool { return at[i] == at[j] }, false, true)
	if !ok {
		return d.call(src, query)
	}
	// The arguments by number, and the names of the parameters without their first character.
	c := y.direct(Call{Args: args})
	c.Typed, c.Query = nil, query
	names := y.Parameters[0]
	named := func(parameter string) bool { return parameter != "" && parameter[0] != '?' }
	const wrong = "s4ql: wrong arguments: "
	if !slices.ContainsFunc(names, named) || d.r.IntN(3) == 0 {
		if named(names[0]) || d.r.IntN(4) > 0 {
			return d.miscounted(c, names)
		}
		c.Named = make([]string, len(c.Args))
		for i := range c.Named {
			c.Named[i] = fmt.Sprint("a", i)
		}
		c.Wrong, c.Fault = wrong+`the argument named "a0" for parameters without names; pass the arguments by position, or write :name for each ? of the statement`, "named arguments for numbers"
		return c
	}
	for _, name := range names {
		c.Named = append(c.Named, name[1:])
	}
	known := strings.Join(names, ", ")
	if len(names) > 10 {
		known = fmt.Sprintf("%v, and %v more", strings.Join(names[:10], ", "), len(names)-10)
	}
	i := d.r.IntN(len(names))
	name := c.Named[i]
	switch d.r.IntN(5) {
	case 0:
		c.Named, c.Args = slices.Delete(c.Named, i, i+1), slices.Delete(c.Args, i, i+1)
		c.Wrong, c.Fault = fmt.Sprintf("%vno argument named %q for the parameter %v", wrong, name, names[i]), "no argument of a name"
		if name[0] <= '9' {
			c.Wrong += "; database/sql takes a name that begins with a letter, so rename the parameter, or pass every argument by position"
		}
		if len(c.Named) == 0 {
			// Without any argument, there is no name to go by.
			c.Named = nil
			return d.miscounted(c, names)
		}
	case 1:
		c.Named, c.Args = append(c.Named, "other"), append(c.Args, int64(1))
		c.Wrong, c.Fault = fmt.Sprintf("%vthe argument named %q, and no parameter of that name; the names, whose case counts, are %v", wrong, "other", known), "an argument of another name"
	case 2:
		c.Named, c.Args = append(c.Named, name), append(c.Args, c.Args[i])
		c.Wrong, c.Fault = fmt.Sprintf("%vtwo arguments named %q", wrong, name), "a name twice"
	case 3:
		c.Named = append([]string{name}, slices.Repeat([]string{""}, len(names)-1)...)
		c.Wrong, c.Fault = fmt.Sprintf("%vargument 2 has no name, and argument 1 is named %q; pass every argument by name, or every one by position", wrong, name), "arguments with and without names"
		if len(names) == 1 {
			c.Named, c.Args = append(c.Named, ""), append(c.Args, int64(1))
		}
	default:
		other := swapCase(name)
		if slices.Contains(c.Named, other) || other == name {
			return d.miscounted(Call{Src: c.Src, Args: c.Args, Query: query}, names)
		}
		c.Named[i] = other
		c.Wrong, c.Fault = fmt.Sprintf("%vthe argument named %q, and no parameter of that name; the names, whose case counts, are %v", wrong, other, known), "a name in another case"
	}
	return c
}

// miscounted gives the call c, whose arguments are by position, with fewer or one more than it takes.
func (d *paramDraw) miscounted(c Call, names []string) Call {
	if len(c.Args) > 0 && len(c.Args) == len(names) && d.r.IntN(3) == 0 {
		c.Args, c.Fault = append(c.Args, int64(1)), "one argument too many"
	} else {
		c.Args, c.Fault = c.Args[:min(len(c.Args), d.r.IntN(len(names)))], "too few arguments"
	}
	c.Wrong = WrongCount(len(c.Args), len(names), names)
	return c
}

// WrongCount is the message of s4ql's error of n arguments by position for a statement with another number of
// parameters, of the names, by their number less one, or nil for a statement of plain ones.
func WrongCount(n, parameters int, names []string) string {
	noun := "parameters"
	if parameters == 1 {
		noun = "parameter"
	}
	message := fmt.Sprintf("s4ql: wrong number of arguments: %v for a statement with %v %v", n, parameters, noun)
	if n >= len(names) {
		return message
	}
	at := n
	for names[at] == "" {
		at++
	}
	message += ", none for " + names[at]
	if gap := slices.Index(names, ""); gap >= 0 {
		message += fmt.Sprintf("; SQLite counts every number up to the largest, also %v, which no parameter has", gap+1)
	}
	return message
}

// refused gives a statement whose parameters s4ql refuses with advice, and the call that follows it.
func (d *paramDraw) refused() (Call, Call) {
	r := d.r
	one, two := []string{"?", "?1", ":a", "@a", "$a"}, []string{"?", "?2", ":b", "@b", "$b"}
	src := "select k, " + "%v" + " as x from p where n >= %v order by k"
	args := []any{int64(r.IntN(6)), int64(r.IntN(3))}
	refuse := func(why, advice, first, second string, then ...string) (Call, Call) {
		return Call{Src: fmt.Sprintf(src, first, second), Args: args, Query: true, Refusal: why, Advice: advice},
			Call{Src: fmt.Sprintf(src, then[0], then[1]), Args: args, Query: true, Supported: true, Ordered: true, Follows: why}
	}
	switch r.IntN(7) {
	case 0:
		return refuse("write the number without 0", "parameter with a number that starts with 0; write ?1", "?01", "?2", "?1", "?2")
	case 1:
		return refuse("write : for #", "parameter that starts with #; write : in its place, before a name that no other parameter has", "#a", "#b", ":a", ":b")
	case 2:
		name := d.pick("$a::x", ":é", "$a(1)")
		return refuse("write a name of ASCII letters", "parameter with another name than ASCII letters, digits, and _; write one such as "+name[:1]+"name, which no other parameter has",
			name, name[:1]+"b", name[:1]+"name", name[:1]+"b")
	case 3:
		return refuse("write numbers for names of digits", "write ?1 for the first argument, ?2 for the second, and so on", "$2", "$1", "?1", "?2")
	}
	i := r.IntN(len(one))
	j := (i + 1 + r.IntN(len(one)-1)) % len(one)
	k := 1 + r.IntN(len(one)-1)
	return refuse("write one kind", fmt.Sprintf("parameters of two kinds, %v and %v; write every parameter of the statement as one kind, ?, ?1, :name, @name, or $name", one[i], two[j]), one[i], two[j], one[k], two[k])
}

// ParamKinds counts with count what the call c of [Params] reached, whose outcome is of the kind ok, SQLite's
// error, evaluation error, not supported, or wrong arguments.
func ParamKinds(c Call, outcome string, count func(kind string)) {
	switch {
	case c.Wrong != "":
		count("wrong arguments: " + c.Fault)
		return
	case c.Follows != "" && outcome == "ok":
		count("advice followed: " + c.Follows)
	}
	y := c.Typed
	if y == nil {
		return
	}
	if c.Statements > 0 {
		count("several statements, " + y.Kind + ": " + outcome)
		return
	}
	s, _ := stmt.Check(c.Src)
	if s == nil {
		return
	}
	what := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	count(what + ", " + y.Kind + ": " + outcome)
	if outcome != "ok" {
		return
	}
	names := y.Parameters[0]
	has := map[string]bool{}
	for _, name := range names {
		if name == "" {
			count(what + " with a number that no parameter has")
		} else if fold := strings.ToLower(name); has[fold] {
			count(what + " with names that differ in their case")
		} else {
			has[fold] = true
		}
	}
	texts := variablesOf(y.Src)
	if len(texts) > len(slices.Compact(slices.Sorted(slices.Values(texts)))) {
		count(what + " with a parameter in two places")
		if y.Direct {
			count("terms that are the same by their parameter")
		}
		if strings.Contains(c.Src, "q.p = p.k") && strings.Contains(c.Src, "(select") {
			count(what + " with a parameter in two places and a subquery that reads the row around it")
		}
	}
	if y.Names != nil && !slices.IsSorted(y.Takes) {
		count(what + " with arguments by name in another order")
	}
	if y.Kind == "numbered" && !slices.IsSortedFunc(slices.Compact(texts), byNumber) {
		count(what + " with numbers in another order than the text")
	}
}

// variablesOf the text src, in their order.
func variablesOf(src string) []string {
	var texts []string
	for _, t := range token.Tokens(src) {
		if t.Kind == token.Variable {
			texts = append(texts, src[t.Offset:t.Offset+t.Len])
		}
	}
	return texts
}

// byNumber compares two parameters with a number by it.
func byNumber(a, b string) int {
	x, _ := strconv.Atoi(a[1:])
	y, _ := strconv.Atoi(b[1:])
	return x - y
}
