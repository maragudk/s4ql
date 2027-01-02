package stmttest

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// returningSequence draws the calls of [Profile.ReturningExprs]: inserts of one row and of several, with
// and without ON CONFLICT, updates, and deletes, whose RETURNING computes values, on two tables of its own,
// one with an integer as its key and defaults that read the clock and draw random bytes, and one with a
// text. [PlanReturning] holds each that s4ql runs. Each call has a time of its own, as those of
// [timeSequence] do.
type returningSequence struct {
	clock timeSequence
	setup []string
	// queue holds the calls that follow a refusal.
	queue []Call
	// next key of an insert of a new row.
	key int64
}

// returningDraw draws the parts of one call.
type returningDraw struct {
	timeDraw
	// table that the statement changes.
	table string
	// values of the parameters that the draws wrote, of which a statement keeps those of its text: see
	// [returningDraw.call].
	values []any
	// fails is set once an expression of the statement can fail for some of its rows, so that at most one
	// does but for those of the RETURNING.
	fails bool
	// deletes is set for a delete, whose RETURNING gives a REAL column through a CASE and a function.
	deletes bool
	// nothing is set for an insert with DO NOTHING, whose rows often do nothing and then fail with nothing.
	nothing bool
}

// newReturningSequence draws the first time, the defaults, and the indexes of the tables.
func newReturningSequence(r Rand) *returningSequence {
	d := &timeDraw{r: r}
	s := &returningSequence{clock: timeSequence{at: timeStarts[r.IntN(len(timeStarts))]}}
	s.setup = []string{
		"create table if not exists notes (k int primary key, n int, m int not null default " + d.pick("7", "-1", "(3 * 2)") + ", r real, s text, u text not null default " + d.pick("'d'", "''", "('D' || 'e')") +
			", b blob, at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), id text not null default ('n_' || lower(hex(randomblob(4))))) strict, without rowid",
		"create table if not exists tags (name text primary key, n int not null default 1, seen text default " + d.pick("current_timestamp", "(date())") + ", b blob default (randomblob(2))) strict, without rowid",
		"create index if not exists notes_n on notes (" + d.pick("n", "n desc", "n, k desc") + ")",
	}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists notes_u on notes ("+d.pick("u, n desc", "u desc")+")")
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	s.queue = append(s.queue,
		Call{Src: "insert into notes (k, n, r, s, u, b) values (1, 3, 1.5, 'Ab', 'x', x'00ff'), (2, null, 0.0, '', 'y', x''), (3, 0, null, null, 'x', null), (4, -4, 1e308, 'é', 'Z', x'61')", Supported: true},
		Call{Src: "insert into tags (name, n) values ('a', 1), ('B', 0), ('c', -2)", Supported: true})
	s.key = 5
	return s
}

// next call: one that follows a refusal, a write, a refused form, a select of a whole table, or a part of the setup
// again, since a transaction can roll it back, each at the next time.
func (s *returningSequence) next(r Rand) Call {
	s.clock.advance(r)
	var c Call
	if len(s.queue) > 0 {
		c, s.queue = s.queue[0], s.queue[1:]
	} else {
		c = s.draw(&returningDraw{timeDraw: timeDraw{r: r}, table: "notes"})
	}
	c.At = s.clock.at
	return c
}

// param writes a mark for the value v, for which [returningDraw.call] writes a ?.
func (d *returningDraw) param(v any) string {
	d.values = append(d.values, v)
	return fmt.Sprintf("{%v}", len(d.values)-1)
}

var returningMark = regexp.MustCompile(`\{\d+\}`)

// call of src, whose marks become parameters in the order of the text, through Query, or in one draw in
// eight through Exec.
func (d *returningDraw) call(src string) Call {
	var args []any
	src = returningMark.ReplaceAllStringFunc(src, func(mark string) string {
		n, err := strconv.Atoi(mark[1 : len(mark)-1])
		if err != nil {
			panic(err)
		}
		args = append(args, d.values[n])
		return "?"
	})
	return Call{Src: src, Args: args, Supported: true, Query: strings.HasPrefix(src, "select") || strings.Contains(src, " returning ") && d.r.IntN(8) > 0}
}

// integer, real, text, blob, and truth give an expression of their type over the columns of the table, with
// up to depth operators on each other. A truth is the 1, the 0, or the NULL of a condition, which can stand
// only alone.
func (d *returningDraw) integer(depth int) string {
	if depth == 0 {
		return d.pick(d.columns("n", "n", "k", "m")...)
	}
	switch d.r.IntN(9) {
	case 0:
		return d.param(int64(d.r.IntN(9)-4)) + d.pick(" + ", " - ", " * ") + d.integer(depth-1)
	case 1:
		return "-" + d.integer(0)
	case 2:
		return "(" + d.integer(0) + d.pick(" + ", " - ") + d.pick("1", "2", "10") + ") * " + d.pick("2", "-3")
	case 3:
		return d.integer(depth-1) + " / " + d.pick("2", "3", "-2")
	case 4:
		return d.form("sec") + d.pick("", " - 86400", " / 60")
	}
	return d.integer(depth-1) + d.pick(" + ", " - ", " * ") + d.pick("1", "2", "3", d.integer(0))
}

func (d *returningDraw) real(depth int) string {
	if d.table == "tags" || depth == 0 && d.r.IntN(3) > 0 {
		return d.integer(depth) + d.pick(" * 0.5", " + 0.25", " / 4.0")
	}
	switch d.r.IntN(6) {
	case 0:
		return "-" + d.pick(d.columns("r")...)
	case 1:
		return d.form("jd")
	case 2:
		return d.param(d.pickReal()) + " - " + d.pick(d.columns("r")...)
	}
	return d.pick(d.columns("r")...) + d.pick(" / 2", " * -0.5", " + 1", " - r", " + "+d.integer(0))
}

func (d *returningDraw) pickReal() float64 {
	return []float64{0.5, -2.25, 1e-3, math.Copysign(0, -1)}[d.r.IntN(4)]
}

func (d *returningDraw) text(depth int) string {
	columns := d.columns("s", "u", "id", "at")
	if depth == 0 {
		return d.pick(append(columns, "'x'", "'É'")...)
	}
	switch d.r.IntN(9) {
	case 0, 1:
		return "lower(" + d.text(depth-1) + ")"
	case 2:
		return "hex(" + d.pick(append(d.columns("b"), d.text(depth-1))...) + ")"
	case 3:
		return "strftime(" + d.pick("'%Y-%m-%dT%H:%M:%fZ'", "'%s'", "'%f', 'now'") + ")"
	case 4:
		return "'n_' || lower(hex(randomblob(" + d.pick("1", "4", "8") + ")))"
	case 5:
		return d.form(d.pick("at", "day", "hms"))
	case 6:
		return d.text(depth-1) + " || " + d.param(d.pick("", "-", "Ω"))
	}
	return d.text(depth-1) + " || " + d.text(0)
}

func (d *returningDraw) blob() string {
	return "randomblob(" + d.pick("1", "2", "9", d.param(int64(1+d.r.IntN(4)))) + ")"
}

func (d *returningDraw) truth() string {
	op := d.pick(" = ", " <> ", " < ", " <= ", " > ", " >= ")
	switch d.r.IntN(8) {
	case 0:
		return d.pick(d.columns("n", "s", "r", "b")...) + d.pick(" is null", " is not null")
	case 1:
		return d.integer(d.r.IntN(2)) + d.pick(" in (", " not in (") + d.param(int64(d.r.IntN(5)-1)) + ", 3" + d.pick("", ", null", ", "+d.integer(0)) + ")"
	case 2:
		return d.text(d.r.IntN(2)) + op + d.text(0)
	case 3:
		return d.pick(d.columns("u")...) + d.pick(" in ('x', 'Z')", " not in ('a', "+d.param("y")+")")
	case 4:
		return d.form("at") + op + d.pick(d.columns("at")...)
	}
	return d.integer(1) + op + d.pick("1", "0", d.integer(0))
}

// columns of the table among names, or for tags the columns of their types, each by its name, in some draws
// with the name of the table.
func (d *returningDraw) columns(names ...string) []string {
	if d.table == "tags" {
		tags := map[string]string{"k": "n", "m": "n", "s": "seen", "u": "name", "id": "name", "at": "seen", "r": "n"}
		names = slices.Clone(names)
		for i, n := range names {
			if tag, ok := tags[n]; ok {
				names[i] = tag
			}
		}
	}
	if d.r.IntN(6) == 0 {
		for i, n := range names {
			names[i] = d.table + "." + n
		}
	}
	if d.r.IntN(8) == 0 {
		for i, n := range names {
			names[i] = strings.ToUpper(n)
		}
	}
	return names
}

// failing gives an expression that fails for some rows, for all of them, or before the first, and now and
// then for none.
func (d *returningDraw) failing() string {
	n := d.pick(d.columns("n", "n", "m")...)
	switch d.r.IntN(17) {
	case 13, 15:
		// SQLite computes LIKE with the first row, also one without a column.
		return d.pick("'a' like 'a' escape 'ab'", "'a' not like "+d.param("a%")+" escape ''", "'a' like 'a' escape 'ab'", d.pick(d.columns("s", "u")...)+" like 'x' escape "+d.param("ab"), "'x' like lower('A') escape lower('AB')")
	case 0, 1, 2:
		return "100 / (" + n + " - " + d.param(int64(d.r.IntN(8)-1)) + ")"
	case 3:
		return "9223372036854775806 + " + n
	case 4:
		return n + " * " + d.param(int64(math.MaxInt64/2))
	case 5:
		return "randomblob(" + n + ")"
	case 6:
		return "randomblob(" + n + " - 1)"
	case 7:
		if d.table == "notes" {
			return "r * 1e300"
		}
		return "n * 1e308"
	case 8:
		return d.pick("1 / (1 - 1)", "-(-9223372036854775807 - 1)", "9223372036854775807 + 1")
	case 9, 16:
		return d.pick(d.columns("u")...) + " || " + d.param(strings.Repeat("x", LengthLimit-d.r.IntN(3)))
	case 10:
		return "hex(randomblob(500 + " + n + "))"
	case 11:
		// A constant with a call, whose part fails.
		if d.r.IntN(2) == 0 {
			return d.pick("unixepoch() * (1 / (1 - 1))", "unixepoch() - (9223372036854775807 + 1)", "julianday() + (1e308 * 10)")
		}
		return d.pick("lower(", "strftime(", "'' || lower(", "hex(x'') || (") + d.param(strings.Repeat("x", LengthLimit)) + " || " + d.param("y") + ")"
	case 12:
		// An operand that is taken fails, or a part that is computed before the first row.
		return d.pick("coalesce("+n+", 1 / (1 - 1))", "case when "+n+" <> 0 then 1 else 7 / "+n+" end", "iif("+n+" > 0, "+n+", 9223372036854775806 - "+n+")", "nullif(7 / "+n+", 7)",
			"case when 1 / (1 - 1) = 0 and "+n+" = 1 then 1 end", "ifnull(6 / (3 - 3), "+n+")")
	}
	return "7 / " + n
}

// still gives what draw does, without random bytes.
func still(draw func() string) string {
	for {
		if text := draw(); !strings.Contains(text, "randomblob") {
			return text
		}
	}
}

// like gives a LIKE or a NOT LIKE of texts, with and without a column.
func (d *returningDraw) like() string {
	text := func() string { return still(func() string { return d.text(d.r.IntN(2)) }) }
	return text() + d.pick(" like ", " like ", " not like ") + d.pick("'%a%'", "'a_'", "'%x'", "'%!%'", d.param("_%"), d.param(nil), "lower("+d.param("%É")+")", text()+" || '%'", text()) +
		d.pick("", "", "", " escape '!'", " escape "+d.param("é"), " escape null")
}

// wholeReal gives a CASE or a function that chooses the value of the column r, or of tags one of an integer
// that became a real, written as real.
func (d *returningDraw) wholeReal(real string) string {
	n, condition := d.pick(d.columns("n", "m")...), still(d.truth)
	return d.pick("coalesce("+real+", 0.5)", "coalesce(null, "+real+")", "ifnull("+real+", "+d.param(d.pickReal())+")", "nullif("+real+", 0.5)", "case when "+condition+" then "+real+" else 0.25 end",
		"iif("+condition+", 1.5, "+real+")", "case "+n+" when 1 then null else "+real+" end", "coalesce(nullif("+real+", 2.0), 0.5)",
		"max("+real+", 1.5)", "min(4.5, "+real+")")
}

// choice gives a CASE or a function that gives one of its arguments, sometimes with an operand that would
// fail in a row that does not take it. It draws no random bytes, since those of an operand that is not
// taken are not drawn.
func (d *returningDraw) choice() string {
	condition := func() string {
		text := still(d.truth)
		if d.r.IntN(4) == 0 {
			text += " and " + still(d.truth)
		}
		return text
	}
	n, s := d.pick(d.columns("n", "n", "m")...), d.pick(d.columns("s", "s", "u")...)
	text := func() string { return still(func() string { return d.text(d.r.IntN(2)) }) }
	switch d.r.IntN(11) {
	case 10:
		real := d.columns("r")[0]
		if !d.deletes || d.table != "notes" || d.r.IntN(3) == 0 {
			real += " + 0.0"
		}
		return d.wholeReal(real)
	case 0:
		return "coalesce(" + n + ", " + d.pick("0", "null, 7", d.param(int64(5))) + ")"
	case 1:
		return "coalesce(" + s + ", " + text() + ", 'none')"
	case 2:
		return "ifnull(" + s + ", " + d.pick("''", d.param("p"), d.param(nil), "0") + ")"
	case 3:
		return "nullif(" + d.pick(n+", 0", s+", ''", s+", "+d.param("x"), n+", "+d.integer(0)) + ")"
	case 4:
		return d.pick("iif", "if") + "(" + condition() + ", " + text() + d.pick("", ", null", ", "+text()) + ")"
	case 5:
		return "case " + n + " when 0 then 'zero' when " + d.param(int64(d.r.IntN(4))) + " then " + s + d.pick("", " else "+text()) + " end"
	case 6:
		return "case " + s + " when " + text() + " then 1 else " + d.pick("null", "0", d.integer(0)) + " end"
	case 7:
		return d.pick("case when "+n+" = 0 then 0 else 10 / "+n+" end", "iif("+n+" <> 0, 100 / "+n+")", "coalesce("+d.pick(d.columns("k")...)+", 1 / (1 - 1))", "case when "+n+" < 100 then "+n+" * 4 end", "case "+n+" when 0 then null else -7 / "+n+" end")
	}
	return "case when " + condition() + " then " + text() + d.pick("", " when "+condition()+" then null") + d.pick("", " else "+text()) + " end"
}

// returning gives a RETURNING of one to four result columns, one of which computes a value, and in one draw
// in five one that can fail.
func (d *returningDraw) returning() string {
	count := 1 + d.r.IntN(4)
	computes, fails := d.r.IntN(count), -1
	if d.r.IntN(5) == 0 || d.nothing && d.r.IntN(4) == 0 {
		fails = d.r.IntN(count)
	}
	var list []string
	for i := range count {
		var item string
		draw := d.r.IntN(10)
		switch {
		case i == fails:
			item = d.failing()
		case i != computes && draw < 4:
			item = d.pick(d.columns("k", "n", "s", "u", "id", "b", "at", "r")...)
		case i != computes && draw == 4:
			list = append(list, "*")
			continue
		case draw == 5:
			item = d.pick("null", "1", "-2.5", "'t'", "x'0a'", d.param("p"), d.param(nil), d.param(int64(4)))
		default:
			item = d.value()
		}
		if d.r.IntN(3) == 0 {
			item += " as " + d.pick("a", "id", "N", `"A b"`, `"order"`, "k")
		}
		list = append(list, item)
	}
	return " returning " + strings.Join(list, ", ")
}

func (d *returningDraw) value() string {
	switch d.r.IntN(12) {
	case 8, 9, 10:
		return d.choice()
	case 11:
		return d.like()
	case 0, 1, 2:
		return d.integer(1 + d.r.IntN(2))
	case 3:
		return d.real(d.r.IntN(2))
	case 4, 5:
		return d.text(1 + d.r.IntN(2))
	case 6:
		return d.blob()
	}
	return d.truth()
}

// row gives the values of k, n, r, s, u, and b of a row of notes with the key.
func (d *returningDraw) row(key int64) string {
	r := d.pick("null", "0.5", "0.0", "0.0", "3.0", "-2.0", "1e200", "1e308", "-3.25")
	if d.r.IntN(24) == 0 {
		// The insert fails.
		r = "-0.0"
	}
	return "(" + strings.Join([]string{d.param(key), d.pick("null", "0", "1", "2", "-3", "9", "9223372036854775807", d.param(int64(d.r.IntN(12)-2))), r,
		d.pick("null", "'a'", "'Ab'", "'É'", "''"), d.pick("'x'", "'Z'", "'y'", d.pick("'x'", "'Z'", "'y'", "null")), d.pick("null", "x'00'", "x'c3a9'", "x''")}, ", ") + ")"
}

// where gives the condition of an update or a delete, which chooses some of the rows, and sometimes none.
func (d *returningDraw) where() string {
	if d.table == "tags" {
		return " where " + d.pick("name = "+d.param(d.pick("a", "B", "c", "d")), "n > 0", "n < "+d.param(int64(d.r.IntN(5))), "name <> 'a'")
	}
	switch d.r.IntN(14) {
	case 0, 1, 2:
		return " where k = " + d.param(int64(1+d.r.IntN(14)))
	case 3, 4:
		return " where k > " + d.param(int64(1+d.r.IntN(12))) + d.pick("", " and k < 12", " and n is not null")
	case 5:
		return " where n " + d.pick("= ", "< ", ">= ") + d.param(int64(d.r.IntN(6)-1))
	case 6:
		return " where u = " + d.pick("'x'", "'Z'") + d.pick("", " and n > 0")
	case 7:
		return " where n is null"
	case 8:
		return " where k in (" + d.param(int64(1+d.r.IntN(8))) + ", 2, 5)"
	case 9:
		return " where k = 1 or n = " + d.param(int64(d.r.IntN(5)))
	case 10:
		return " where n = (select max(n) from notes)"
	case 11:
		if !d.fails {
			d.fails = true
			return " where 12 / n = " + d.param(int64(d.r.IntN(7)))
		}
	case 12:
		return " where k = 99"
	}
	return " where k + 1 > " + d.param(int64(d.r.IntN(10)))
}

// set gives one to three assignments, at most one of which can fail.
func (d *returningDraw) set() string {
	if d.table == "tags" {
		return d.pick("n = n + 1", "seen = current_timestamp", "seen = null, n = -n", "b = randomblob(3)", "name = name || '+'")
	}
	assignments := []string{
		"n = " + d.pick("n + 1", "m", "null", d.param(int64(d.r.IntN(9)-3))),
		"m = " + d.pick("m + 1", "k", "2 * m - 1"),
		"s = " + d.pick("u", "lower(s)", "s || 'x'", "null", d.param("new")),
		"r = " + d.pick("r / 2", "r * -1.0", "0.0 * n", "0.125", "2.0", d.param(d.pickReal())),
		"at = strftime('%Y-%m-%dT%H:%M:%fZ')",
		"b = " + d.pick("randomblob(2)", "null"),
		"u = " + d.pick("'x'", "u || u", "hex(b)"),
	}
	if d.r.IntN(8) == 0 {
		assignments = append(assignments, "k = k "+d.pick("+ 20", "- 20", "+ 1"))
	}
	if !d.fails && d.r.IntN(12) == 0 {
		d.fails = true
		return d.pick("n = 60 / n", "m = n", "n = n * 4611686018427387904")
	}
	first := d.r.IntN(len(assignments))
	var set []string
	for i := range 1 + d.r.IntN(3) {
		set = append(set, assignments[(first+i)%len(assignments)])
	}
	return strings.Join(set, ", ")
}

// conflict gives an ON CONFLICT of an insert into the table.
func (d *returningDraw) conflict() string {
	if d.table == "tags" {
		return " on conflict (name) do " + d.pick("nothing", "update set n = n + 1", "update set n = excluded.n - n, seen = excluded.seen", "update set n = 5 where n <> 5")
	}
	if d.r.IntN(3) == 0 {
		return " on conflict (k) do nothing"
	}
	return " on conflict (k) do update set " + d.pick("n = n + 1", "n = excluded.n, s = excluded.s", "s = u || excluded.u, m = m + 1", "u = excluded.u, at = excluded.at", "r = excluded.r / 2, b = null", "r = excluded.r * -2, b = null", "r = excluded.n * -0.0", "n = "+d.param(int64(d.r.IntN(9)))) +
		d.pick("", "", " where excluded.n > 0", " where n < excluded.n", " where u <> 'x'")
}

// insert gives an insert of a row, or of up to five, of keys that the table has or has not.
func (s *returningSequence) insert(d *returningDraw) string {
	rows := 1
	if d.r.IntN(2) == 0 {
		rows = 2 + d.r.IntN(4)
	}
	conflict, conflicts := "", false
	if d.r.IntN(5) > 1 {
		// In one draw in four every row has a key that the table mostly has, so that no row can come back.
		conflict, conflicts = d.conflict(), d.r.IntN(4) == 0
		d.nothing = strings.Contains(conflict, "do nothing")
		if conflicts && strings.Contains(conflict, " update ") && !strings.Contains(conflict, " where ") {
			conflict += d.pick(" where excluded.n > 100", " where u = 'none'")
		}
	}
	var values []string
	for i := range rows {
		if d.table == "tags" {
			name := d.pick("a", "B", "c", "d", "é") + d.pick("", "", fmt.Sprint(s.key))
			if conflicts {
				name = d.pick("a", "B", "c")
			}
			values = append(values, "("+d.param(name)+", "+d.pick("0", "1", "-7", d.param(int64(i)))+")")
			continue
		}
		key := s.key
		if s.key++; d.r.IntN(5) == 0 || conflict != "" && d.r.IntN(2) == 0 {
			key = int64(1 + d.r.IntN(12))
		}
		if conflicts {
			key = int64(1 + d.r.IntN(6))
		}
		values = append(values, d.row(key))
	}
	columns := " (k, n, r, s, u, b)"
	if d.table == "tags" {
		columns = " (name, n)"
	}
	return "insert into " + d.table + columns + " values " + strings.Join(values, ", ") + conflict
}

// negated gives an upsert of a row that the table mostly has, whose DO UPDATE stores a zero times a negative number.
func (d *returningDraw) negated() string {
	return "insert into notes (k, n, r) values (" + d.param(int64(1+d.r.IntN(5))) + ", " + d.pick("0", "1", "2") + ", 0.0) on conflict (k) do update set r = " +
		d.pick("excluded.r * -2", "excluded.n * -0.0", "excluded.r * -0.5", "excluded.r * 2") + d.pick("", " returning k", " returning k, r")
}

func (s *returningSequence) draw(d *returningDraw) Call {
	if d.r.IntN(5) == 0 {
		d.table = "tags"
	}
	switch d.r.IntN(34) {
	case 32, 33:
		return d.call(d.negated())
	case 0, 1:
		// The tables first, since every other call fails without them.
		return d.call(s.setup[[]int{0, 0, 0, 1, 1, 2, len(s.setup) - 1}[d.r.IntN(7)]])
	case 2:
		return d.call("select * from " + d.table)
	case 3, 4:
		return s.refused(d)
	case 5:
		// Without RETURNING, so that the table fills and changes.
		return d.call(s.insert(d))
	case 6, 7, 8, 9, 10:
		d.deletes = true
		return d.call("delete from " + d.table + d.where() + d.returning())
	case 11, 12, 13, 14, 15, 16, 17, 18:
		return d.call("update " + d.table + " set " + d.set() + d.where() + d.returning())
	}
	return d.call(s.insert(d) + d.returning())
}

// refused gives a form that s4ql refuses, and puts the calls that follow it in the queue, or a form that SQLite
// refuses too.
func (s *returningSequence) refused(d *returningDraw) Call {
	d.table = "notes"
	key := fmt.Sprint(1 + d.r.IntN(12))
	write := d.pick("update notes set m = m + 1 where k = "+key, "delete from notes where k = "+key,
		"insert into notes (k, n) values ("+key+", 4) on conflict (k) do update set n = excluded.n")
	refuse := func(src, why, form string, then ...string) Call {
		for _, src := range then {
			s.queue = append(s.queue, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select") || strings.Contains(src, " returning "), Follows: why})
		}
		return Call{Src: src, Query: true, Refusal: why, Form: form}
	}
	switch d.r.IntN(8) {
	case 6, 7:
		// A whole real, which SQLite gives as an integer here.
		write, real := write, d.columns("r")[0]
		if strings.HasPrefix(write, "delete") {
			write = "insert into notes (k, n, r) values (" + key + ", 4, " + d.pick("3.0", "0.5", "-2.0") + ") on conflict (k) do " + d.pick("nothing", "update set r = 7.0", "update set n = excluded.n")
		}
		at := d.r.IntN(1 << 30)
		expression := func(real string) Call {
			again := &returningDraw{timeDraw: timeDraw{r: newStream(uint64(at), areaReturningExprs, "whole")}, table: "notes"}
			c := again.call(write + " returning k, " + again.wholeReal(real))
			c.Query = true
			return c
		}
		const why = "write r * 1.0 for a REAL column in a CASE or a function of RETURNING"
		c, then := expression(real), expression(real+" * 1.0")
		then.Follows = why
		s.queue = append(s.queue, then)
		// [stmt.Check] takes it, since the type of a column is that of the table.
		c.Refusal, c.Form = why, "REAL column as a value of CASE or of a function in RETURNING"
		return c
	case 0, 1:
		q := d.pick("select max(n) from notes", "select count(*) from notes", "select n from tags where name = 'a'")
		return refuse(write+" returning "+d.pick("k, ", "")+"("+q+")", "run a subquery of RETURNING after the statement", "subquery in RETURNING", write+" returning k, m + 0", q)
	case 2:
		q := "select k from notes where n > 0"
		return refuse(write+" returning exists ("+q+") as more", "run an EXISTS of RETURNING after the statement", "subquery in RETURNING", write+" returning k + 0", q)
	case 3:
		return refuse(write+" returning k, unixepoch('now', '-1 day')", "add seconds to the time in RETURNING", "modifier of a date and time function", write+" returning k, unixepoch() - 86400")
	case 4:
		return refuse(write+" returning "+d.pick("", "k + 1, ")+"notes.*", "write * for * of a table in RETURNING", "* of a table in RETURNING", write+" returning m - 1, *")
	}
	return Call{Src: write + " returning " + d.pick("count(*)", "max(n) + 1", "k, sum(n)", "nosuch + 1", "excluded.n + 1", "k, tags.n + 1", "lower(other)"), Query: true, Supported: true}
}
