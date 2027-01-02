package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// valuesSequence draws the calls of [Profile.ValuesExprs]: inserts of one row and of several with
// expressions in VALUES, on two tables of its own with a column of each type, defaults that are
// expressions, and indexes, beside updates, deletes, and selects of what they stored. Each call has a
// time of its own, as those of [timeSequence] have.
type valuesSequence struct {
	clock *timeSequence
	setup []string
	// queue holds the setup, and then the calls that follow a refusal.
	queue []Call
}

// valuesDraw draws the parts of one call. Every part writes its arguments in the order of the text.
type valuesDraw struct {
	*timeDraw
}

// newValuesSequence draws the time, the defaults, and the indexes of the tables.
func newValuesSequence(r Rand) *valuesSequence {
	d := valuesDraw{&timeDraw{r: r}}
	s := &valuesSequence{clock: &timeSequence{at: timeStarts[r.IntN(len(timeStarts))]}}
	s.setup = []string{
		"create table if not exists v (k int primary key, n int" + d.pick("", "", "", " default (2 * 3)", " default (2 * 3)", " default (2 * 3)", " default 7", " default 7", " default 7", " default (9223372036854775807 + 1)") + ", r real" + d.pick("", "", " default 0.5", " default 0.5", " default 0.5", " default (julianday())", " default (julianday())", " default (0.0 * -1)") +
			", s text" + d.pick("", " default ('d' || current_date)") + ", b blob" + d.pick("", " default (randomblob(3))") +
			", at text not null default " + d.pick("current_timestamp", "(datetime())") + ", m int not null default (4 - 1)) strict, without rowid",
		"create table if not exists w (s text primary key" + d.pick("", " default (hex(randomblob(4)))") + ", n int not null, sec int default (unixepoch())) strict, without rowid",
		"create index if not exists v_n on v (" + d.pick("n", "n desc", "n, s") + ")",
		"create index if not exists v_s on v (" + d.pick("s", "s desc", "at, s") + ")",
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	for k := range 4 {
		// The tables again, for a sequence whose first creation of one failed.
		s.queue = append(s.queue, Call{Src: s.setup[k%2], Supported: true})
		s.queue = append(s.queue, Call{Src: "insert into v (k, n, s) values (?, ? * 10, 'r_' || ?) on conflict (k) do nothing", Args: []any{int64(3*k + 1), int64(k), fmt.Sprint(k)}, Supported: true})
	}
	return s
}

// next call, as [timeSequence.next] gives it.
func (s *valuesSequence) next(r Rand) Call {
	s.clock.advance(r)
	var c Call
	if len(s.queue) > 0 {
		c, s.queue = s.queue[0], s.queue[1:]
	} else {
		c = s.draw(valuesDraw{&timeDraw{r: r}})
	}
	c.At = s.clock.at
	return c
}

// integer, real, text, and blob give an expression of their type without a column.
func (d valuesDraw) integer() string {
	small := func() any { return d.wrong(int64(d.r.IntN(9) - 3)) }
	switch d.r.IntN(18) {
	case 0:
		return d.timeDraw.integer()
	case 1:
		return "-" + d.param(small())
	case 2:
		return "(" + d.param(small()) + " + 2) * " + d.param(small())
	case 3:
		return d.pick("7", "100", "-9") + " / " + d.param(int64(d.r.IntN(5)))
	case 4:
		return d.pick("9223372036854775807 + ", "9223372036854775800 + ") + d.param(int64(d.r.IntN(9)))
	case 5:
		return "-(" + d.param(small()) + " - " + d.param(small()) + ")"
	case 6:
		return d.param(nil) + " + 1"
	case 7:
		return d.pick("2 + 3", "10 - 4 * 2", "-(2 * 3)", "7 / 2", "-9223372036854775808 + 1", "6 / 3 - 2")
	case 8:
		return "-9223372036854775808 - " + d.param(int64(d.r.IntN(2)))
	}
	return d.param(small()) + d.pick(" + ", " - ", " * ") + d.param(small())
}

func (d valuesDraw) real() string {
	small := func() any { return d.wrong(float64(d.r.IntN(9)-3) / 2) }
	switch d.r.IntN(12) {
	case 0:
		return d.timeDraw.real()
	case 10, 11:
		// A -0.0 for some.
		return "0.0 * " + d.param(small())
	case 1:
		return "-" + d.param(small())
	case 2:
		return "1.5 / " + d.param(float64(d.r.IntN(4)))
	case 3:
		return "1e308 * " + d.param([]any{10.0, 0.5}[d.r.IntN(2)])
	case 4:
		return d.param(nil) + " * 0.5"
	case 5:
		return d.param(int64(d.r.IntN(5))) + " + 0.25"
	}
	return d.param(small()) + d.pick(" + ", " - ", " * ") + d.param(small())
}

// wrong gives v, or one time in 64 an argument of another type, which no operand of arithmetic takes.
func (d valuesDraw) wrong(v any) any {
	if d.r.IntN(64) > 0 {
		return v
	}
	return []any{"7", []byte{7}}[d.r.IntN(2)]
}

// word is an argument of text: a short one, one with a letter outside ASCII, NULL,
// or now and then one that is more than half of [LengthLimit].
func (d valuesDraw) word() any {
	switch d.r.IntN(20) {
	case 0:
		return nil
	case 1:
		return "ÆB"
	case 2, 3:
		return strings.Repeat("Lo", LengthLimit*3/10)
	case 4:
		return ""
	}
	return fmt.Sprint(d.pick("a", "B", "Zz_"), d.r.IntN(5))
}

func (d valuesDraw) text() string {
	if d.r.IntN(12) == 0 {
		// Longer than [LengthLimit], of parts that are not.
		long := strings.Repeat("Lo", LengthLimit*3/10)
		if d.r.IntN(2) == 0 {
			return "hex(" + d.param(long) + ")"
		}
		return d.param(long) + " || " + d.param(long)
	}
	switch d.r.IntN(14) {
	case 0, 1, 2:
		return d.timeDraw.text()
	case 3, 4:
		return "lower(" + d.param(d.word()) + ")"
	case 5:
		if d.r.IntN(2) == 0 {
			return "hex(" + d.param([]byte{0, 0xab, byte(d.r.IntN(4))}) + ")"
		}
		return "hex(" + d.param(d.word()) + ")"
	case 6:
		return "hex(randomblob(" + d.pick("1", "2", "8") + "))"
	case 7:
		return d.param(d.word()) + " || '_' || lower(hex(" + d.param(d.word()) + "))"
	case 8:
		if d.r.IntN(2) == 0 {
			return d.param(d.word()) + " || " + d.param(d.word())
		}
		return "strftime('%Q') || " + d.param(d.word())
	case 9:
		return "lower('ID-' || " + d.param(d.word()) + ")"
	}
	return d.pick("'p_'", "'A'", "''") + " || " + d.param(d.word())
}

func (d valuesDraw) blob() string {
	switch d.r.IntN(8) {
	case 0:
		return "randomblob(" + d.param(int64(d.r.IntN(4))) + ")"
	case 1:
		return "randomblob(1 + " + d.param(int64(d.r.IntN(4))) + ")"
	case 2:
		return "randomblob(" + d.param(int64(LengthLimit*3/5)) + ")"
	}
	return "randomblob(" + d.pick("1", "3", "8", "16") + ")"
}

// value of the class of a column: an expression three times in four, and a literal or a parameter
// otherwise. One time in 48 it is an expression of another class.
func (d valuesDraw) value(class string) string {
	if d.r.IntN(48) == 0 {
		class = d.pick("n", "r", "s", "b")
	}
	plain := d.r.IntN(4) == 0
	switch class {
	case "n", "m", "sec":
		if plain {
			return []string{d.pick("0", "5", "-2", "null"), "?"}[d.plain(int64(d.r.IntN(9)))]
		}
		return d.integer()
	case "r":
		if plain {
			return []string{d.pick("0.5", "-2.0", "null"), "?"}[d.plain(float64(d.r.IntN(9))/4)]
		}
		return d.real()
	case "b":
		if plain {
			return []string{d.pick("x'00ff'", "x''", "null"), "?"}[d.plain([]byte{1, byte(d.r.IntN(3))})]
		}
		return d.blob()
	case "at":
		if plain {
			return []string{d.pick("'2026-12-03'", "null"), "?"}[d.plain("x")]
		}
		if d.r.IntN(2) == 0 {
			return d.form(d.pick("at", "day", "hms"))
		}
	default:
		if plain {
			return []string{d.pick("'a'", "''", "null"), "?"}[d.plain(d.word())]
		}
	}
	return d.text()
}

// plain gives 1 and the argument v for a parameter, or 0 for a literal.
func (d valuesDraw) plain(v any) int {
	if d.r.IntN(2) == 0 {
		return 0
	}
	d.param(v)
	return 1
}

// key of the table v, one of a few, so that rows meet each other and those of the table.
func (d valuesDraw) key() string {
	n := int64(1 + d.r.IntN(16))
	switch d.r.IntN(8) {
	case 0:
		return fmt.Sprint(n)
	case 1:
		return d.param(n)
	case 2:
		return fmt.Sprint(n, " + ") + d.param(int64(d.r.IntN(3)))
	case 3:
		return "-" + d.param(-n)
	case 4:
		return d.param(n) + " * 1"
	case 5:
		if d.r.IntN(4) == 0 {
			return d.param(nil) + " + 1"
		}
	}
	return d.param(n) + d.pick(" + 1", " - 1", " + 0")
}

// insert into v or w, with a list of columns, of one to four rows, now and then with ON CONFLICT and
// with RETURNING.
func (d valuesDraw) insert() string {
	table, key := "v", "k"
	columns := []string{"k"}
	if d.r.IntN(5) == 0 {
		table, key, columns = "w", "s", []string{"s", "n"}
		if d.r.IntN(2) == 0 {
			columns = append(columns, "sec")
		}
		if d.r.IntN(6) == 0 {
			// The key has a default in some sequences.
			columns = columns[1:]
		}
	} else {
		for _, c := range []string{"n", "r", "s", "b", "at", "m"} {
			if d.r.IntN(5) < 2 {
				columns = append(columns, c)
			}
		}
		if d.r.IntN(4) == 0 {
			// The key last, whose expression is computed last.
			columns = append(columns[1:], "k")
		}
	}
	rows := make([]string, []int{1, 1, 1, 2, 2, 3, 4}[d.r.IntN(7)])
	for n := range rows {
		var row []string
		for _, c := range columns {
			switch {
			case c == "k":
				row = append(row, d.key())
			case c == "s" && key == "s" && d.r.IntN(3) > 0:
				row = append(row, d.pick("'k_'", "lower('K') || '_'")+" || "+d.param(fmt.Sprint(d.r.IntN(8))))
			default:
				row = append(row, d.value(c))
			}
		}
		rows[n] = "(" + strings.Join(row, ", ") + ")"
	}
	src := "insert into " + table + " (" + strings.Join(columns, ", ") + ") values " + strings.Join(rows, ", ")
	switch d.r.IntN(5) {
	case 0:
		src += " on conflict (" + key + ") do nothing"
	case 1, 2:
		if table == "w" {
			src += " on conflict (s) do update set " + d.pick("n = excluded.n", "n = n + excluded.n", "sec = excluded.sec, n = excluded.n + 1")
			break
		}
		var set []string
		for _, c := range columns {
			if c == "k" || c != "b" && d.r.IntN(4) == 0 {
				continue
			}
			switch c {
			case "n", "r", "m":
				set = append(set, c+" = "+d.pick("excluded."+c, "excluded."+c, c+" + excluded."+c))
			case "s":
				set = append(set, "s = "+d.pick("excluded.s", "excluded.s", "s || excluded.s"))
			default:
				set = append(set, c+" = excluded."+c)
			}
		}
		if len(set) == 0 {
			set = []string{d.pick("n = excluded.n", "at = excluded.at", "m = m + 1", "m = excluded.m / (n - 2)")}
		}
		src += " on conflict (k) do update set " + strings.Join(set, ", ")
		if d.r.IntN(4) == 0 {
			src += " where " + d.pick("excluded.k > 3", "n is null", "at <= "+d.form("at"))
		}
	}
	return src + d.pick("", "", "", " returning *", " returning "+strings.Join(columns, ", "))
}

// nulled is an insert into v whose expressions for columns with a default give NULL.
func (d valuesDraw) nulled() string {
	// A parameter counts as soon as it is drawn.
	operand := func() string {
		switch d.r.IntN(3) {
		case 0:
			return " + " + d.param(int64(3))
		case 1:
			return " * 2"
		}
		return " + 1"
	}
	src := "insert into v (k, n, r) values (" + d.key() + ", " + d.param(nil) + operand() + ", " + d.param(nil) + d.pick(" + 0.5", " * 0.5") + ")"
	return src + d.pick("", " on conflict (k) do update set n = excluded.n, r = excluded.r") + d.pick("", " returning *", " returning k, n, r")
}

func (s *valuesSequence) draw(d valuesDraw) Call {
	r := d.r
	switch r.IntN(24) {
	case 0, 1:
		// The tables first, since every other call fails without them.
		return d.call(s.setup[[]int{0, 0, 0, 0, 1, 1, 2, 3}[r.IntN(8)]])
	case 2:
		return d.call(d.faulty())
	case 3:
		return s.refused(d)
	case 4:
		return d.call("delete from v where k " + d.pick("= ", "> ") + d.param(int64(3+r.IntN(14))))
	case 5:
		return d.call("delete from w where n " + d.pick("= ", "> ") + d.param(int64(r.IntN(6))))
	case 6:
		set := "m = m + 1"
		switch r.IntN(4) {
		case 0, 1:
			set = "n = " + d.integer()
		case 2:
			set = "r = " + d.pick("r * -1.0", d.real())
		}
		return d.call("update v set " + set + " where k <= " + d.param(int64(r.IntN(16))))
	case 7:
		return d.call("select k, n, s, at from v where " + d.pick("n = ", "n > ") + d.param(int64(r.IntN(8))))
	case 8:
		return d.call("select " + d.pick("*", "k, b, r", "count(*), max(n), min(s)") + " from v")
	case 9:
		return d.call("select * from w")
	}
	if r.IntN(8) == 0 {
		return d.call(d.nulled())
	}
	return d.call(d.insert())
}

// faulty is an insert that SQLite does not prepare: a name in VALUES, or another number of values.
func (d valuesDraw) faulty() string {
	name := d.pick("n", "v.n", "excluded.n", "zz", "n + 1", "lower(s)", `"a"`, "v.zz || 'a'")
	switch d.r.IntN(8) {
	case 0:
		return "insert into v (k, n) values (" + d.key() + ", " + name + ")"
	case 1:
		return "insert into v (k, n) values (" + d.key() + ", 1), (" + name + ", " + d.integer() + ")"
	case 2:
		return "insert into v (k, n) values (" + d.key() + ", " + d.integer() + ", 3)"
	case 3:
		return "insert into v (k, s) values (" + d.key() + ", hex(randomblob(2))), (5)"
	case 4:
		return "insert into v (k, zz) values (" + d.key() + ", " + name + ")"
	case 5:
		return "insert into nope values (" + d.pick(name, "1 + 1), (2, 3") + ")"
	case 6:
		return "insert into v (k, n) values (" + d.key() + ", " + name + ") on conflict (zz) do nothing"
	}
	return "insert into v (k, n) values (" + d.key() + ", " + d.integer() + ") returning zz"
}

// refused gives a form in VALUES that s4ql refuses, and puts the calls that follow it in the queue.
func (s *valuesSequence) refused(d valuesDraw) Call {
	refuse := func(src, why, form string, then ...Call) Call {
		for _, c := range then {
			c.Follows, c.Supported = why, true
			s.queue = append(s.queue, c)
		}
		c := d.call(src)
		c.Supported, c.Refusal, c.Form = false, why, form
		return c
	}
	k := fmt.Sprint(20 + d.r.IntN(9))
	insert := func(value string) string {
		return "insert into v (k, n) values (" + k + ", " + value + ") on conflict (k) do nothing"
	}
	pass := func(v any) Call { return Call{Src: insert("?"), Args: []any{v}} }
	switch d.r.IntN(9) {
	case 0:
		return refuse(insert("sign(-3)"), "compute a function in the application", "function that s4ql does not have", pass(int64(-1)))
	case 1:
		return refuse(insert("(4)"), "leave the parentheses out", "parentheses", Call{Src: insert("4")})
	case 2:
		return refuse(insert("+4"), "leave the sign out", "+ sign", Call{Src: insert("4")})
	case 3:
		return refuse(insert("(select max(k) from v)"), "run the subquery of a value on its own", "subquery",
			Call{Src: "select max(k) from v", Query: true})
	case 4:
		return refuse(insert("true"), "write 1 for true", "TRUE or FALSE", Call{Src: insert("1")})
	case 5:
		return refuse(insert("1 or 0"), "compute an or in the application", "OR in VALUES", pass(int64(1)))
	case 6:
		return refuse(insert("9 % 4"), "compute an operator in the application", "binary operator", pass(int64(1)))
	case 7:
		return refuse(insert("0x10"), "write a hex literal as a decimal", "hex literal", pass(int64(16)))
	}
	return refuse("insert into v default values", "name a column in place of DEFAULT VALUES", "DEFAULT VALUES",
		Call{Src: "insert into w (n) values (" + d.pick("4 - 1", "3") + ") on conflict (s) do nothing"})
}

// Kinds counts with count what the insert reached: its shape by its outcome, each kind of expression
// that it computed, and what the value of one met.
func (p *ValuesPlan) Kinds(count func(kind string)) {
	rows := map[bool]string{true: "one row", false: "several rows"}[p.s.More == nil]
	outcome := "ok"
	switch {
	case len(p.Refusals) > 0:
		outcome = "refused"
	case p.TooBig:
		outcome = "string or blob too big"
	case p.DefaultMessage != "":
		outcome = "evaluation error of a default"
	case len(p.Failures) > 0:
		outcome = "evaluation error"
		count("evaluation error: " + strings.TrimPrefix(p.Failures[0].Kind.Error(), "s4ql: "))
	case strings.Contains(p.Err, "UNIQUE"):
		outcome = "UNIQUE constraint failed"
	case p.Err != "":
		outcome = "NOT NULL constraint failed"
	}
	count(InsertShape(p.s) + " of " + rows + ": " + outcome)
	if p.Failed > 0 && p.s.More != nil {
		count(map[bool]string{true: "the first row fails: ", false: "a later row fails: "}[p.Failed == 1] + outcome)
	}
	if !p.Succeeds() {
		return
	}
	positions, _ := Positions(p.columns, p.s)
	// computed holds, for each row, the columns whose value is an expression.
	computed := make([]map[int]bool, len(p.s.Rows()))
	literals, at := false, 0
	var forms func(e stmt.Expression)
	forms = func(e stmt.Expression) {
		switch {
		case e.Kind == stmt.ExprParameter:
			count("computed: a parameter in an expression")
		case e.Kind == stmt.ExprCall && e.Function.Current():
			count("computed: the current time")
		case e.Kind == stmt.ExprCall:
			count("computed: " + e.Function.String())
		case e.Kind != stmt.ExprValue:
			count("computed: " + e.Kind.String())
		}
		for _, o := range e.Operands {
			forms(o)
		}
	}
	for n, row := range p.s.Rows() {
		computed[n] = map[int]bool{}
		expressions := false
		for i, v := range row {
			if v.Parameter > 0 {
				at++
				continue
			}
			if !v.Expression.Present() {
				continue
			}
			expressions = true
			computed[n][positions[i]] = true
			forms(v.Expression)
			if c := p.columns[positions[i]]; c.PrimaryKey {
				count("computed key")
			} else if p.Args[at] == nil {
				count("NULL of an expression for a column " + map[bool]string{true: "without a default", false: "with a default"}[defaultIsNull(c)])
			}
			at++
		}
		literals = literals || !expressions
	}
	if literals {
		count("a row without an expression beside one with one")
	}
	if p.Walk.Met > 0 {
		count("a row that meets an earlier row of its statement")
	}
	for _, a := range p.s.Conflict.Set {
		for _, name := range excludedNames(a.Value.Expression) {
			if slices.ContainsFunc(p.Walk.UpdatedRows, func(n int) bool { return computed[n][ColumnOf(p.columns, name)] }) {
				count("excluded.c of a computed value")
			}
		}
	}
}

// excludedNames are the columns of excluded in e.
func excludedNames(e stmt.Expression) []stmt.Name {
	var names []stmt.Name
	if e.Kind == stmt.ExprExcluded {
		names = append(names, e.Column)
	}
	for _, o := range e.Operands {
		names = append(names, excludedNames(o)...)
	}
	return names
}
