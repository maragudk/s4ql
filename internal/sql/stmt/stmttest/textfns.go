package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// textFnsSequence draws the calls of [Profile.TextFns]: the functions of [stmt.Function.Computes], among
// them CAST, and min and max of several arguments, in every place that takes an expression, of statements
// on one table and on a join, and writes to the tables, whose setup comes again now and then, since a
// transaction can roll back any part of it.
type textFnsSequence struct {
	setup []string
	// queue holds the calls that come next.
	queue []Call
}

// textFnsTexts are texts with characters of one to four bytes, a combining character, letters of both
// cases that are and are not ASCII, spaces of several kinds, and texts that read as numbers in part.
var textFnsTexts = []string{"'abc'", "'aXbXc'", "'  ab '", "''", "'xxabxx'", "'blåbær ØL'", "'e\u0301te\u0301'", "'æøåÆØÅ'", "'🙂a🙂'", "'\u00a0a'", "'a\tb'",
	"'12abc'", "' 42 '", "'-7.9'", "'0x1F'", "' 0x10 '", "'1e3'", "'+5'", "'9223372036854775808'", "'-99999999999999999999'", "'aaaa'", "'日本語'", "'%'", "'.5'"}

// newTextFnsSequence draws the rows of the tables. texts has columns of every type, whose b is text as bytes and whose
// c is any bytes; words and marks are the tables of a join, and have no REAL and no BLOB.
func newTextFnsSequence(r Rand) *textFnsSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &textFnsSequence{setup: []string{
		"create table if not exists texts (k int primary key, s text, t text, b blob, c blob, n int, m int not null, r real) strict, without rowid",
		"create table if not exists words (k int primary key, s text, n int) strict, without rowid",
		"create table if not exists marks (k int primary key, w int, t text, n int) strict, without rowid",
	}}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists texts_n on texts ("+pick("n", "n desc", "s", "n, m")+")")
	}
	s.setup = append(s.setup, "create index if not exists marks_w on marks (w)")
	text := func() string { return pick(append([]string{"null", "null", "'abc'", "'aXbXc'"}, textFnsTexts...)...) }
	var texts, words, marks []string
	for k := range 7 + r.IntN(5) {
		texts = append(texts, fmt.Sprintf("(%v, %v, %v, %v, %v, %v, %v, %v)", k+1, text(), pick("'X'", "'a'", "'x'", "' '", "''", "'ø'", "'ab'", "null"),
			pick("x''", "x'616263'", "x'c3a662c3a6'", "x'3132'", "x'2d372e39'", "null"), pick("x'ff'", "x'6100'", "x'c3'", "x'eda080'", "x'c080'", "x'efbfbe'", "x'f09f9982'", "x'616200c3a6'", "x''", "x'20616220'", "null"),
			pick("0", "1", "2", "3", "-1", "-2", "7", "null"), pick("1", "2", "3", "4"), pick("0.5", "-0.5", "2.5", "-2.5", "2.345", "1.005", "-7.25", "1e18", "123456.789", "null")))
	}
	for k := range 5 + r.IntN(3) {
		words = append(words, fmt.Sprintf("(%v, %v, %v)", k+1, text(), pick("0", "1", "2", "3", "null")))
		marks = append(marks, fmt.Sprintf("(%v, %v, %v, %v)", k+1, pick("1", "2", "3", "3", "null", "9"), text(), pick("1", "2", "-1", "null")))
	}
	for i, rows := range [][]string{texts, words, marks} {
		s.setup = append(s.setup, "insert into "+[]string{"texts", "words", "marks"}[i]+" values "+strings.Join(rows, ", ")+" on conflict (k) do nothing")
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one from the queue, the setup again, a write, or a query.
func (s *textFnsSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &textFnsDraw{r: r, s: s}
	switch n := r.IntN(36); {
	case n == 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case n < 4:
		return d.refused()
	case n < 6:
		return d.defaults()
	case n < 8:
		return d.edge()
	case n < 14:
		return d.write()
	case n < 19:
		return d.join()
	case n < 24:
		return d.groups()
	}
	return d.query()
}

// textFnsDraw is a call as it is drawn.
type textFnsDraw struct {
	r Rand
	s *textFnsSequence
	// columns by the type of their values, none for an expression without a column.
	columns map[string][]string
	// parameters is set where a value may be a parameter. args holds the arguments of those drawn, and a
	// text has \x00 around the index of its argument for each, since not every text drawn is used.
	parameters bool
	args       []any
	// fallible is set where a function may fail, and joined for a statement whose model has no REAL and no
	// BLOB.
	fallible, joined bool
}

func (d *textFnsDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// texts makes the columns of the table texts those of the expressions.
func (d *textFnsDraw) texts() {
	d.columns = map[string][]string{"text": {"s", "s", "s", "t"}, "blob": {"b", "c"}, "integer": {"n", "m", "k"}, "real": {"r"}}
	d.parameters, d.fallible = d.r.IntN(2) == 0, d.r.IntN(3) == 0
}

// typ draws a type.
func (d *textFnsDraw) typ() string {
	if d.joined {
		return d.pick("text", "integer")
	}
	return d.pick("text", "text", "integer", "integer", "real", "blob")
}

// leaf draws a column, a literal, or a parameter of the type.
func (d *textFnsDraw) leaf(typ string) string {
	columns := d.columns[typ]
	switch n := d.r.IntN(12); {
	case n < 7 && len(columns) > 0:
		return columns[d.r.IntN(len(columns))]
	case n < 9 && d.parameters:
		values := map[string][]any{"text": {"Aé", "x", "", " ab  ", "blåbær"}, "integer": {int64(0), int64(1), int64(-2), int64(3)}, "real": {0.5, -1.25, 1e300}, "blob": {[]byte("ab"), []byte("æ")}}[typ]
		if values = append(values, nil); d.r.IntN(15) == 0 {
			// Of another type, which most places refuse.
			values = []any{int64(1), 0.5, "a", []byte{1}}
		}
		d.args = append(d.args, values[d.r.IntN(len(values))])
		return fmt.Sprintf("\x00%v\x00", len(d.args)-1)
	}
	switch typ {
	case "integer":
		return d.pick("0", "1", "2", "3", "-1", "-2", "1000000")
	case "real":
		return d.pick("0.5", "2.5", "-2.5", "1.005", "1e18", "12345.6789")
	case "blob":
		return d.pick("x''", "x'6162'", "x'c3a6'")
	}
	return textFnsTexts[d.r.IntN(len(textFnsTexts))]
}

// value draws an expression of the type, at most depth calls deep, most often with a call at its root.
func (d *textFnsDraw) value(typ string, depth int) string {
	if depth <= 0 || d.r.IntN(5) == 0 {
		return d.leaf(typ)
	}
	return d.function(typ, depth)
}

// place draws a number of a character, or a length of a part.
func (d *textFnsDraw) place(depth int) string {
	if d.r.IntN(3) > 0 {
		return d.pick("0", "1", "1", "2", "3", "-1", "-2", "-4", "9")
	}
	return d.value("integer", depth-1)
}

// part draws a call of substr of a value of the type.
func (d *textFnsDraw) part(typ string, depth int) string {
	text := d.pick("substr", "substr", "substring") + "(" + d.value(typ, depth-1) + ", " + d.place(depth)
	if d.r.IntN(3) > 0 {
		text += ", " + d.place(depth)
	}
	return text + ")"
}

// extreme draws a call of min or max of values of the type.
func (d *textFnsDraw) extreme(typ string, depth int) string {
	text := d.pick("min", "max") + "(" + d.value(typ, depth-1) + ", " + d.value(typ, depth-1)
	if d.r.IntN(3) == 0 {
		text += ", " + d.leaf(typ)
	}
	return text + ")"
}

// function draws a call whose values have the type.
func (d *textFnsDraw) function(typ string, depth int) string {
	sub := func(typ string) string { return d.value(typ, depth-1) }
	switch typ {
	case "text":
		switch d.r.IntN(15) {
		case 0, 1:
			return "upper(" + sub("text") + ")"
		case 2, 3, 4:
			return d.part("text", depth)
		case 5, 6:
			return "replace(" + sub("text") + ", " + d.pick("''", "'X'", "'a'", "'æ'", "'aa'", sub("text")) + ", " + d.pick("''", "'-'", "'aXa'", sub("text")) + ")"
		case 7:
			return d.pick("trim", "ltrim", "rtrim") + "(" + sub("text") + ")"
		case 8, 9:
			return d.pick("trim", "ltrim", "rtrim") + "(" + sub("text") + ", " + d.pick("'x'", "'a '", "'æåb'", "' x'", "''", sub("text")) + ")"
		case 10:
			if !d.joined && d.r.IntN(5) == 0 {
				return "typeof(" + d.pick("julianday()", "unixepoch('now')") + ")"
			}
			return "typeof(" + d.pick("null", d.value(d.typ(), depth-1), d.leaf(d.typ())) + ")"
		case 11:
			return d.pick("lower", "hex") + "(" + sub("text") + ")"
		case 12:
			return d.extreme("text", depth)
		case 13:
			if !d.joined {
				return "char(" + d.codes(depth) + ")"
			}
		}
		return d.castText(depth)
	case "integer":
		switch d.r.IntN(12) {
		case 0, 1:
			return "length(" + sub("text") + ")"
		case 2:
			if !d.joined && d.r.IntN(4) == 0 {
				// The text of a time has one length, whatever the time is.
				return "length(" + d.pick("datetime()", "substr(current_date, 2)") + ")"
			}
			return "length(" + d.bytes(depth) + ")"
		case 3:
			return "octet_length(" + d.pick(sub("text"), d.bytes(depth)) + ")"
		case 4, 5:
			if !d.joined && d.r.IntN(3) == 0 {
				return "instr(" + d.bytes(depth) + ", " + d.pick("x''", "x'62'", "x'ff'", d.leaf("blob")) + ")"
			}
			if columns := d.columns["text"]; len(columns) > 0 && d.r.IntN(2) == 0 {
				// A part of the text itself, which most often is where it was taken from.
				c := columns[d.r.IntN(len(columns))]
				return "instr(" + c + ", substr(" + c + ", " + d.pick("2", "3", "3", "-1", "-2", "4") + "))"
			}
			return "instr(" + sub("text") + ", " + d.pick("'a'", "'b'", "'X'", "'æ'", "''", "'c'", sub("text")) + ")"
		case 6:
			return "abs(" + sub("integer") + ")"
		case 7:
			return "unicode(" + sub("text") + ")"
		case 8:
			return d.extreme("integer", depth)
		case 9:
			if d.fallible {
				return sub("integer") + d.pick(" + ", " - ") + d.pick("1", "2")
			}
			return d.leaf("integer") + d.pick(" + ", " - ") + d.pick("1", "2")
		}
		from := d.pick("text", "text", d.typ())
		if from == "blob" {
			return "cast(" + d.bytes(depth) + " as " + d.pick("integer", "int") + ")"
		}
		return "cast(" + d.pick(d.leaf(from), d.value(from, depth-1)) + " as " + d.pick("integer", "int") + ")"
	case "real":
		switch d.r.IntN(8) {
		case 0:
			return "abs(" + sub("real") + ")"
		case 1, 2:
			return "round(" + d.pick(sub("real"), sub("real"), sub("integer")) + ")"
		case 3, 4:
			return "round(" + sub("real") + ", " + d.pick("0", "1", "2", "3", "-1", "31", sub("integer")) + ")"
		case 5:
			return d.extreme("real", depth)
		}
		if d.fallible && d.r.IntN(3) == 0 {
			return "cast('1e999' as real)"
		}
		return "cast(" + d.value(d.pick("text", "text", "integer", "real"), depth-1) + " as real)"
	}
	if d.r.IntN(2) == 0 {
		return d.part("blob", depth)
	}
	return "cast(" + d.value(d.typ(), depth-1) + " as blob)"
}

// bytes draws a value that is a blob, or a text for a statement of a join.
func (d *textFnsDraw) bytes(depth int) string {
	if d.joined {
		return d.value("text", depth-1)
	}
	return d.value("blob", depth-1)
}

// castText draws a cast to text, of bytes that are no text only where a function may fail.
func (d *textFnsDraw) castText(depth int) string {
	switch {
	case d.joined:
		return d.pick("upper", "trim") + "(" + d.value("text", depth-1) + ")"
	case d.fallible && d.r.IntN(2) == 0:
		return "cast(" + d.pick(d.leaf("blob"), "x'ff'", "x'6100'", d.part("blob", depth)) + " as text)"
	case d.r.IntN(3) == 0 && d.columns != nil:
		return "cast(b as text)"
	}
	return "cast(" + d.value(d.pick("integer", "real", "real", "text"), depth-1) + " as text)"
}

// codes draws the arguments of char.
func (d *textFnsDraw) codes(depth int) string {
	codes := []string{d.pick("65", "230", "8364", "128578", "-1", "1114112", "65534")}
	if len(d.columns["integer"]) > 0 {
		codes = append(codes, "k + 64")
	}
	for d.r.IntN(3) == 0 {
		codes = append(codes, d.pick("97", "10", "55295", "57344"))
	}
	if d.fallible && d.r.IntN(2) == 0 {
		codes = append(codes, d.pick("0", "55296", "57343", d.value("integer", depth-1)))
	}
	return strings.Join(codes, ", ")
}

// until is [textFnsDraw.function], drawn again until it is one that has a column.
func (d *textFnsDraw) until(typ string, depth int) string {
	for {
		if text := d.function(typ, depth); slices.ContainsFunc(strings.FieldsFunc(text, func(c rune) bool { return strings.ContainsRune("(), ", c) }), func(word string) bool {
			return slices.Contains(slices.Concat(d.columns["text"], d.columns["blob"], d.columns["integer"], d.columns["real"]), word)
		}) {
			return text
		}
	}
}

func (d *textFnsDraw) call(src string, query bool) Call { return calledWith(src, d.args, query) }

// calledWith is the call of the text src, with a ? in place of the index between two \x00 of each
// argument in values.
func calledWith(src string, values []any, query bool) Call {
	c := Call{Query: query, Supported: true}
	for i, part := range strings.Split(src, "\x00") {
		if i%2 == 0 {
			c.Src += part
			continue
		}
		at, _ := strconv.Atoi(part)
		c.Src, c.Args = c.Src+"?", append(c.Args, values[at])
	}
	return c
}

// condition draws a comparison of a call with a value of its type.
func (d *textFnsDraw) condition(depth int) string {
	typ := d.typ()
	left := d.until(typ, depth)
	switch d.r.IntN(12) {
	case 0, 1:
		return left + d.pick(" in (", " not in (") + d.leaf(typ) + ", " + d.value(typ, 1) + ")"
	case 2:
		return d.leaf(typ) + d.pick(" = ", " < ", " >= ") + left
	}
	right := d.leaf(typ)
	switch {
	case typ == "integer" && d.r.IntN(2) == 0:
		right = d.pick("0", "1", "2", "3", "4")
	case typ == "text" && d.r.IntN(2) == 0:
		right = d.pick("'abc'", "'a'", "'text'", "'ABC'", "''")
	}
	return left + d.pick(" = ", " <> ", " < ", " >= ", " > ", " > ") + right
}

// where draws a WHERE of a statement on texts, or "".
func (d *textFnsDraw) where(often int) string {
	if d.r.IntN(4) >= often {
		return ""
	}
	var terms []string
	if d.r.IntN(3) == 0 {
		terms = append(terms, d.pick("k > 2", "n = 1", "n is not null", "m >= 2", "k <= 6"))
	}
	terms = append(terms, d.condition(2))
	if d.r.IntN(4) == 0 {
		terms = append(terms, d.pick("k < 7", "m <> 3", "s is not null", d.condition(1)))
	}
	return " where " + strings.Join(terms, " and ")
}

func (d *textFnsDraw) down() string { return d.pick("", " asc", " desc") }

// query draws a select from texts, or one without a table.
func (d *textFnsDraw) query() Call {
	if d.r.IntN(8) == 0 {
		d.parameters, d.fallible = true, d.r.IntN(3) == 0
		return d.call("select "+d.function(d.typ(), 3)+", "+d.function(d.typ(), 2)+" as x", true)
	}
	d.texts()
	if d.r.IntN(5) == 0 {
		// Columns alone, whose rows and whose errors the WHERE decides.
		return d.call("select "+d.pick("*", "k", "k, s")+" from texts"+d.where(4)+d.pick("", "", " order by k", " order by n, k", " order by k desc limit 3"), true)
	}
	src := "select k, " + d.function(d.typ(), 3) + " as x"
	for d.r.IntN(3) == 0 {
		src += ", " + d.function(d.typ(), 2)
	}
	if d.r.IntN(12) == 0 {
		src += ", case when " + d.condition(1) + " then " + d.value("text", 1) + " else upper(s) end"
	}
	src += " from texts" + d.where(2)
	limit := d.pick("", "", " limit 3", " limit 1")
	switch d.r.IntN(6) {
	case 0:
		src += " order by x" + d.down() + ", k" + d.down() + limit
	case 1:
		src += " order by n" + d.down() + ", k" + d.down() + limit
	case 2:
		src += " order by k" + d.down() + limit
	}
	return d.call(src, true)
}

// groups draws a select of aggregates.
func (d *textFnsDraw) groups() Call {
	d.texts()
	d.parameters, d.fallible = false, false
	key := func() string { return d.pick("text", "integer") }
	aggregate := func() string {
		return d.pick(
			"sum(length(s))",
			"sum("+d.pick("abs(n)", "octet_length(b)", "instr(s, 'b')", "cast(substr(s, 1, 2) as integer)", "min(n, m)")+")",
			d.pick("min", "max")+"("+d.function(key(), 2)+")",
			"count("+d.function(d.typ(), 2)+")",
			d.pick("upper(", "length(", "typeof(", "unicode(")+"max(s))",
			"max(length(s))",
			"cast(count(*) as text)",
			"cast(sum(n) as real)",
			"round(avg(n), 1)",
			"max(min(m), count(*))",
			"replace(min(s), 'a', 'A')",
			"substr(max(s), -2)",
		)
	}
	where := d.where(2)
	if d.r.IntN(3) == 0 {
		return d.call("select "+aggregate()+", "+aggregate()+" as x from texts"+where, true)
	}
	term := d.pick("n", "s", d.until(key(), 1), d.until(key(), 2), d.until(key(), 2))
	order := d.pick("", " order by "+term+d.down(), " order by x"+d.down()+", "+term)
	given := term
	if d.r.IntN(3) == 0 {
		given = "typeof(" + term + ")"
	}
	src := "select " + given + ", " + aggregate() + " as x from texts" + where + " group by " + term
	if d.r.IntN(3) == 0 {
		src += " having " + d.pick("length(max(s)) > 1", "abs(sum(n)) < 5", "typeof(max(s)) = 'text'", "cast(count(*) as text) <> '1'", "upper(min(s)) >= 'A'", "max(count(*), 2) = 2")
	}
	return d.call(src+order, true)
}

// write draws an update, a delete, or an upsert.
func (d *textFnsDraw) write() Call {
	d.texts()
	key := func() string { return fmt.Sprint(1 + d.r.IntN(10)) }
	assignment := func() string {
		typ := d.pick("text", "text", "integer", "blob", "real")
		column := map[string]string{"text": d.pick("s", "t"), "integer": "n", "blob": "c", "real": "r"}[typ]
		value := d.function(typ, 2)
		if typ == "integer" && strings.Contains(value, "cast(") {
			// A sum of n must not overflow, since SQLite fails for it in every query that asks for the groups.
			value = "max(min(" + value + ", 999), -999)"
		}
		return column + " = " + value
	}
	switch d.r.IntN(8) {
	case 0:
		return d.call("delete from texts where "+d.condition(2)+" and k > 5", false)
	case 1, 2:
		args := []any{int64(1 + d.r.IntN(10)), []any{"aXbXc", "ÆæØ", nil}[d.r.IntN(3)], []any{[]byte("ab"), []byte{0xff}, nil}[d.r.IntN(3)], int64(d.r.IntN(4))}
		return Call{Src: "insert into texts (k, s, c, m) values (?, ?, ?, ?) on conflict (k) do nothing", Args: args, Supported: true}
	case 3, 4:
		src := "insert into texts values (" + key() + ", " + textFnsTexts[d.r.IntN(len(textFnsTexts))] + ", 'x', x'6162', null, 2, 1, 1.5) on conflict (k) do update set "
		for typ, columns := range d.columns {
			for _, c := range columns {
				d.columns[typ] = append(d.columns[typ], "excluded."+c)
			}
		}
		src += assignment()
		if d.r.IntN(3) == 0 {
			src += " where " + d.condition(1)
		}
		return d.call(src, false)
	case 5:
		return d.call("update texts set "+assignment()+d.where(3), false)
	}
	return d.call("update texts set "+assignment()+" where k = "+key(), false)
}

// defaults creates a table whose defaults are of functions, and puts rows into it that leave them out.
func (d *textFnsDraw) defaults() Call {
	d.fallible = d.r.IntN(5) == 0
	value := func(typ string) string {
		for {
			text := d.function(typ, d.r.IntN(2)+1)
			_, err := stmt.Check("create table t (k int primary key, v " + map[string]string{"integer": "int"}[typ] + map[string]string{"real": "real", "text": "text", "blob": "blob"}[typ] + " default (" + text + ")) strict, without rowid")
			if err == nil {
				return text
			}
		}
	}
	src := "create table if not exists filled (k int primary key, n int default (" + value("integer") + "), x real default (" + value("real") + "), s text default (" + value("text") + "), b blob default (" + value("blob") + ")) strict, without rowid"
	for k := range 2 {
		d.s.queue = append(d.s.queue, Call{Src: fmt.Sprintf("insert into filled (k%v) values (%v%v)", []string{"", ", s"}[k], k+1, []string{"", ", null"}[k]), Supported: true})
	}
	d.s.queue = append(d.s.queue, Call{Src: "select * from filled order by k", Query: true, Supported: true}, Call{Src: "drop table if exists filled", Supported: true})
	return d.call(src, false)
}

// join draws a select from words and marks.
func (d *textFnsDraw) join() Call {
	d.columns = map[string][]string{"text": {"x.s", "y.t", "y.t"}, "integer": {"x.k", "x.n", "y.k", "y.n"}}
	d.joined = true
	src := " from words as x " + d.pick("left join", "left join", "join") + " marks as y on " + d.pick("y.w = x.k", "y.w = x.n", "y.k = x.k")
	if d.r.IntN(2) == 0 {
		src += " and " + d.condition(2)
	}
	if d.r.IntN(3) == 0 {
		src += " where " + d.condition(2)
	}
	typ := d.typ()
	switch d.r.IntN(5) {
	case 0:
		key := d.pick("x.n", "length(y.t)", d.until(typ, 2))
		src += " group by " + key
		if d.r.IntN(3) == 0 {
			src += " having " + d.pick("length(max(y.t)) > 1", "max(count(*), 1) = 1")
		}
		return d.call("select "+key+", "+d.pick("sum(length(y.t))", "max(upper(x.s))", "count(unicode(y.t))", "upper(min(y.t))")+src, true)
	case 1:
		return d.call("select sum(length(x.s)), "+d.pick("min", "max")+"("+d.function(typ, 2)+")"+src, true)
	case 2:
		return d.call("select x.k, y.k, "+d.function(typ, 2)+" as z"+src+" order by z"+d.down()+", x.k, y.k"+d.pick("", " limit 3"), true)
	}
	return d.call("select x.k, y.k, "+d.function(typ, 3)+src, true)
}

// edge draws a call whose text is near [LengthLimit], or abs of the smallest integer.
func (d *textFnsDraw) edge() Call {
	text := func(c string, n int) string { return strings.Repeat(c, n/len(c)) }
	near := LengthLimit - 3 + d.r.IntN(5)
	call := func(src string, args ...any) Call { return Call{Src: src, Args: args, Query: true, Supported: true} }
	switch d.r.IntN(9) {
	case 0:
		return call("select length(upper(?))", text("a", near))
	case 1:
		return call("select length(replace(?, 'a', ?))", text("a", 100), text("æ", 8+2*d.r.IntN(3)))
	case 2:
		return call("select length(replace(?, 'b', 'c'))", text("a", near))
	case 3:
		return call("select trim('abc', ?)", text("æ", 2*(LengthLimit/12-2+d.r.IntN(5))))
	case 4:
		return call("select k, length(replace(s, 'X', ?)) from texts", text("x", LengthLimit/2-3+d.r.IntN(5)))
	case 5:
		return call("select k, octet_length(cast(? as blob)), length(substr(?, 2)) from texts", text("a", near), text("a", near))
	case 6:
		return Call{Src: "update texts set t = replace(t, 'x', ?) where k = ?", Args: []any{text("b", near), int64(1 + d.r.IntN(9))}, Supported: true}
	}
	return call(d.pick("select abs(-9223372036854775807 - 1)", "select k, abs(m - 9223372036854775807 - 2) from texts order by k", "select k from texts where abs(m - 9223372036854775807 - 3) > 0 order by k desc"))
}

// refused draws a statement that s4ql refuses, whose advice the next call follows.
func (d *textFnsDraw) refused() Call {
	refusals := []struct{ why, src, advice, follows string }{
		{"a number for a text", "select k, length(12.5) from texts", "write CAST(... AS TEXT)", "select k, length(cast(12.5 as text)) from texts"},
		{"a column of numbers for a text", "select k, length(r) from texts", "write CAST(... AS TEXT)", "select k, length(cast(r as text)) from texts"},
		{"a column of numbers for a text in WHERE", "select k from texts where instr(n, '7') > 0", "write CAST(... AS TEXT)", "select k from texts where instr(cast(n as text), '7') > 0"},
		{"a blob for a text", "select k, upper(b) from texts", "write CAST(... AS TEXT)", "select k, upper(cast(b as text)) from texts"},
		{"a text and a blob in instr", "select k, instr(s, b) from texts", "write CAST(... AS TEXT) for the blob", "select k, instr(s, cast(b as text)) from texts"},
		{"a number for a text in SET", "update texts set n = octet_length(m) where k = 2", "write CAST(... AS TEXT)", "update texts set n = octet_length(cast(m as text)) where k = 2"},
		{"a text for an integer", "select k, substr(s, '2') from texts", "write CAST(... AS INTEGER)", "select k, substr(s, cast('2' as integer)) from texts"},
		{"a column of reals for an integer", "select k, substr(s, r) from texts", "write CAST(... AS INTEGER)", "select k, substr(s, cast(r as integer)) from texts"},
		{"arithmetic of reals for an integer", "select k, round(2.345, m / 2.0) from texts", "write CAST(... AS INTEGER)", "select k, round(2.345, cast(m / 2.0 as integer)) from texts"},
		{"a text for a number", "select k, abs(s) from texts", "write CAST(... AS REAL)", "select k, abs(cast(s as real)) from texts"},
		{"NULL for a text", "select k, length(null) from texts", "write CAST(NULL AS TEXT)", "select k, length(cast(null as text)) from texts"},
		{"a date for an integer", "select k, substr(s, julianday()) from texts", "write CAST(... AS INTEGER)", "select k, substr(s, cast(julianday() as integer)) from texts"},
		{"a part of a blob for a text", "select k, upper(substr(b, 2)) from texts", "write CAST(... AS TEXT)", "select k, upper(cast(substr(b, 2) as text)) from texts"},
		{"NULL as the replacement", "select k, replace(s, 'a', null) from texts", "write CAST(NULL AS TEXT)", "select k, replace(s, 'a', cast(null as text)) from texts"},
		{"char without an argument", "select k, char() from texts", "write ''", "select k, '' from texts"},
		{"another type of CAST for integers", "select k, cast(s as bigint) from texts", "write INTEGER", "select k, cast(s as integer) from texts"},
		{"another type of CAST for text", "select k, cast(n as varchar(10)) from texts", "write TEXT", "select k, cast(n as text) from texts"},
		{"CAST to numeric", "select k, cast(t as numeric) from texts", "write INTEGER for digits alone that fit 64 bits, or REAL", "select k, cast(t as real) from texts"},
		{"several types in max", "select k, max(r, 0) from texts", "write every argument with one type, such as 0.0 instead of 0 beside a real", "select k, max(r, 0.0) from texts"},
	}
	c := refusals[d.r.IntN(len(refusals))]
	query := strings.HasPrefix(c.src, "select")
	_, err := stmt.Check(c.src)
	d.s.queue = append(d.s.queue, Call{Src: c.follows, Query: query, Supported: true, Follows: c.why})
	return Call{Src: c.src, Query: query, Supported: err == nil, Refusal: c.why, Advice: c.advice}
}

// CountFunctions of the statement s, which ran without an error where at is -1, or failed with an error of
// the evaluator at the offset at: each function of [Profile.TextFns], each of the places that one is in,
// and of an error the function that gave it.
func CountFunctions(s stmt.Statement, at int, count func(kind string)) {
	drawn := func(e stmt.Expression) bool {
		return e.Function.Computes() || e.Function == stmt.FuncMin || e.Function == stmt.FuncMax
	}
	var walk func(place string, e stmt.Expression)
	walk = func(place string, e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			place = "an aggregate"
		}
		if drawn(e) {
			name := e.Function.String()
			if t := e.Function.Cast(); t != 0 {
				name = "cast as " + t.String()
			}
			switch {
			case at < 0:
				count(name)
				count("a function in " + place)
				if slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return o.Kind == stmt.ExprAggregate }) {
					count("a function of an aggregate")
				}
			case e.Span.Start == at:
				count("error of " + name)
			}
		}
		for _, o := range e.Operands {
			walk(place, o)
		}
	}
	for _, site := range expressionSites(s, func(stmt.Expression) bool { return true }) {
		walk(site.place, site.root)
	}
}
