package stmttest

import (
	"fmt"
	"strings"
)

// likeSequence draws the calls of [Profile.Likes]: selects of one table and of a join, updates, and deletes
// with a LIKE in WHERE, in ON, in HAVING, in the select list, in GROUP BY, or in a subquery, on two tables
// of its own, and writes to these, whose setup runs again now and then.
//
// The texts and the patterns are few, and made to meet: texts that differ in the case of an ASCII letter
// and of another one, that hold a wildcard, and that are empty, and patterns that tell them apart.
type likeSequence struct {
	tables *joinSequence
}

// likeTexts are the texts of the tables, and likePatterns the patterns, most of which match some of the
// texts and not others. Each pattern with a \ is for ESCAPE '\'.
var (
	likeTexts    = []string{"apple", "Apple", "APPLE", "æble", "Æble", "a", "A", "a%b", "a_b", "axb", `a\b`, "", "12", "1", "50%", "ab", "banana", "É", "é", "x"}
	likePatterns = []string{"a%", "A%", "%e", "%", "_", "%b", "_ble", "æ%", "Æ%", "apple", "_____", "a_b", "a%b", "%an%", "", "1%", "%2", "é", "%a%a%", "a", "___", "%_%"}
	likeEscaped  = []string{`a\%b`, `a\_b`, `%\%`, `a\\b`, `\a%`, `5_\%`, `%\_%`, `\A_`, `%\`}
)

func newLikeSequence(r Rand) *likeSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &joinSequence{}
	for _, table := range []string{"words", "marks"} {
		s.setup = append(s.setup, "create table if not exists "+table+" (k int primary key, g int, h int not null, s text, t text, p text, e text, r real, b blob) strict, without rowid")
	}
	index := func(name, on string) {
		s.setup = append(s.setup, "create index if not exists "+name+" on "+on)
		s.indexes = append(s.indexes, name)
	}
	index("words_g", pick("words (g)", "words (g, k desc)", "words (g desc, h)", "words (g, s)"))
	index("marks_g", pick("marks (g)", "marks (g desc)", "marks (g, h desc)"))
	if r.IntN(2) == 0 {
		index("words_s", pick("words (s)", "words (s, k)", "words (s desc)", "words (s, p)"))
	}
	if r.IntN(2) == 0 {
		index("marks_s", pick("marks (s)", "marks (s, g)"))
	}
	quoted := func(texts []string) string { return "'" + pick(texts...) + "'" }
	// Every table has a text and its pattern, NULL beside each, and an escape that fails.
	fixed := map[string][][4]string{
		"words": {{"'Apple'", "'a%'", "null", "x'6162'"}, {"null", "'%'", `'\'`, "x'C3A6'"}, {`'a%b'`, `'a\%b'`, `'\'`, "x'FF61'"}, {"'æble'", "'Æ%'", "''", "x'610062'"}},
		"marks": {{"'A'", "'_'", "null", "x'41'"}, {"'a_b'", `'a\_b'`, `'\'`, "null"}, {"null", "null", "'ab'", "x''"}},
	}
	for _, table := range []string{"words", "marks"} {
		for k := range 7 + r.IntN(4) {
			row := [4]string{quoted(likeTexts), quoted(likePatterns), pick("null", `'\'`, `'\'`, `'a'`, `'%'`, "'æ'"), pick("null", "x'61'", "x'C386'", "x'6125'", "x'80'")}
			if k < len(fixed[table]) {
				row = fixed[table][k]
			} else {
				switch r.IntN(5) {
				case 0:
					row[1], row[2] = quoted(likeEscaped), `'\'`
				case 1:
					row[r.IntN(2)] = "null"
				}
			}
			s.setup = append(s.setup, fmt.Sprintf("insert into %v values (%v, %v, %v, %v, %v, %v, %v, %v, %v) on conflict (k) do nothing", table, k+1,
				pick("1", "1", "2", "3", "null"), pick("0", "1", "2", "12", "21", "3"), row[0], pick("'y'", "'Y'", "null"), row[1], row[2], pick("null", "1.5", "10.0", "-0.25", "1e20", "2.0"), row[3]))
		}
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return &likeSequence{tables: s}
}

// next call: one that follows a refusal, a statement with a LIKE, a write, or the setup.
func (s *likeSequence) next(r Rand) Call {
	if len(s.tables.queue) > 0 {
		return s.tables.next(r)
	}
	switch r.IntN(24) {
	case 0:
		return s.tables.again()
	case 1, 2, 3:
		return s.write(r)
	}
	d := &likeDraw{joinDraw: newJoinDraw(r, s.tables)}
	d.a.table, d.b.table = d.pick("words", "words", "marks"), d.pick("words", "marks", "marks")
	d.a.ref, d.b.ref = "x", "y"
	switch r.IntN(24) {
	case 0:
		return d.refused()
	case 1, 2, 3, 4, 5:
		return d.join()
	case 6, 7, 8, 9, 10:
		return d.change()
	case 11, 12, 13, 14:
		return d.grouped()
	case 15:
		return d.ofOneCharacter()
	}
	return d.one()
}

// write draws an insert or a change of one row, by its key.
func (s *likeSequence) write(r Rand) Call {
	table := []string{"words", "marks"}[r.IntN(2)]
	key := int64(1 + r.IntN(12))
	text := func(texts []string) any {
		if r.IntN(8) == 0 {
			return nil
		}
		return texts[r.IntN(len(texts))]
	}
	c := Call{Supported: true}
	switch r.IntN(4) {
	case 0, 1:
		c.Src, c.Args = "insert into "+table+` values (?, ?, ?, ?, 'y', ?, '\', ?, ?) on conflict (k) do nothing`,
			[]any{key, int64(1 + r.IntN(3)), int64(r.IntN(13)), text(likeTexts), text(likePatterns), float64(r.IntN(9)) / 2, []byte(likeTexts[r.IntN(len(likeTexts))])}
	case 2:
		c.Src, c.Args = "update "+table+" set s = ?, p = ? where k = ?", []any{text(likeTexts), text(likePatterns), key}
	default:
		c.Src, c.Args = "delete from "+table+" where k = ?", []any{key}
	}
	return c
}

// likeDraw is a statement with a LIKE as it is drawn. Its table a is the one that the statement reads or
// changes, and b the other one of a join.
type likeDraw struct {
	*joinDraw
	// refs are the sides whose columns a condition can name.
	refs []joinSide
	// calm reports whether no LIKE has an escape that fails.
	calm bool
}

// literal gives the text as a literal or as an argument.
func (d *likeDraw) literal(text string) joinTerm {
	if d.r.IntN(3) == 0 {
		return joinTerm{text: "?", args: []any{text}}
	}
	return joinTerm{text: "'" + text + "'"}
}

// spaced joins the terms with a space between them.
func spaced(terms ...joinTerm) joinTerm {
	t := joinTerm{text: terms[0].text, args: terms[0].args}
	for _, o := range terms[1:] {
		t.text, t.args = t.text+" "+o.text, append(t.args, o.args...)
	}
	return t
}

func (d *likeDraw) side() joinSide { return d.refs[d.r.IntN(len(d.refs))] }

// other draws an operand that is no text, or NULL.
func (d *likeDraw) other() joinTerm {
	switch d.r.IntN(6) {
	case 0:
		return joinTerm{text: "null"}
	case 1:
		return joinTerm{text: "?", args: []any{nil}}
	case 2:
		return joinTerm{text: d.pick("1", "12", "1.5", "-2")}
	case 3:
		return joinTerm{text: "?", args: []any{int64(d.r.IntN(13))}}
	case 4:
		return joinTerm{text: "?", args: []any{float64(d.r.IntN(9)) / 4}}
	}
	return joinTerm{text: "?", args: []any{[]byte(d.pick("a%", "%\xff%", "æ%", "a\x00%", "_", "\x80"))}}
}

// tested draws what a LIKE tests, of a column.
func (d *likeDraw) tested() joinTerm {
	s := d.side()
	switch d.r.IntN(20) {
	case 0, 1:
		return joinTerm{text: s.column(d.pick("k", "h", "g", "r"))}
	case 2:
		return joinTerm{text: s.column("b")}
	case 3:
		return joinTerm{text: d.pick("lower(", "hex(") + s.column("s") + ")"}
	case 4:
		return joinTerm{text: s.column("s") + " || " + d.pick("'b'", "'%'", s.column("s"))}
	case 5:
		return joinTerm{text: s.column("h") + d.pick(" + 1", " * 2", " - 2")}
	case 6:
		return joinTerm{text: s.column("p")}
	}
	return joinTerm{text: s.column("s")}
}

// like draws a LIKE or a NOT LIKE with an operand of a column, without parentheses around it.
func (d *likeDraw) like() joinTerm {
	op, s, x := joinTerm{text: d.pick("like", "like", "not like")}, d.side(), d.tested()
	text := func(options ...string) joinTerm { return joinTerm{text: d.pick(options...)} }
	switch d.r.IntN(12) {
	case 0, 1:
		// The pattern and its escape are those of a row.
		if d.r.IntN(2) == 0 && !d.calm {
			return spaced(x, op, joinTerm{text: s.column("p") + " escape " + s.column("e")})
		}
		return spaced(x, op, joinTerm{text: s.column("p")})
	case 2:
		if !d.calm {
			return spaced(x, op, joinTerm{text: "'a%' escape"}, text("''", "'ab'", "12", s.column("e")))
		}
	case 3:
		return spaced(text("'apple'", "'a%b'", "12", "'A'", "'æble'"), op, joinTerm{text: s.column("p")})
	case 4:
		return spaced(x, op, text(s.column("s")+" || '%'", "'%' || "+s.column("s"), "lower("+s.column("p")+")", s.column("g")+" + 1", s.column("h"), s.column("r"), s.column("b")))
	case 5:
		return spaced(x, op, d.other())
	case 6, 7:
		// A pattern with \ and the escape that it is for, or another one.
		escape := text(`'\'`, `'\'`, `'\'`, `'\'`, "'æ'", "null")
		if d.r.IntN(4) == 0 {
			escape = joinTerm{text: "?", args: []any{`\`}}
		}
		return spaced(joinTerm{text: s.column("s")}, op, d.literal(d.pick(likeEscaped...)), joinTerm{text: "escape"}, escape)
	case 8:
		return spaced(joinTerm{text: s.column("s")}, op, d.literal(d.pick(likeEscaped...)))
	case 9:
		// The escape is a wildcard, or a letter of the pattern.
		return spaced(joinTerm{text: s.column("s")}, op, d.literal(d.pick("a%%b", "a%", "%_b", "%a_b", "%%", "_%")), text("escape '%'", "escape '_'", "escape 'a'", "escape 'A'"))
	}
	return spaced(x, op, d.literal(d.pick(likePatterns...)))
}

// constant draws a LIKE between values, which holds for every row or for none, or fails.
func (d *likeDraw) constant() joinTerm {
	op := joinTerm{text: d.pick("like", "like", "not like")}
	x := spaced(d.literal(d.pick("apple", "A", "a%b", "")), op, d.literal(d.pick("a%", "A", `a\%b`, "%", "b%")))
	switch n := d.r.IntN(12); {
	case n < 4:
		x.text += ` escape '\'`
	case n == 4 && !d.calm:
		x.text += " escape " + d.pick("''", "'ab'")
	case n == 5:
		x = spaced(d.other(), op, d.other())
	case n == 6:
		x = spaced(joinTerm{text: "'a' || ?", args: []any{d.pick("", "b", "PPLE")}}, op, joinTerm{text: "'A' || '%'"})
	}
	return x
}

// guarded draws a LIKE whose escape fails for some rows, after a condition that leaves these out or before
// it.
func (d *likeDraw) guarded() joinTerm {
	s := d.side()
	like := joinTerm{text: s.column("s") + d.pick(" like ", " not like ") + s.column("p") + " escape " + s.column("e")}
	if d.r.IntN(2) == 0 {
		terms := []joinTerm{{text: d.pick(s.column("e")+` = '\'`, s.column("e")+" not in ('', 'ab')")}, like}
		if d.r.IntN(5) == 0 && !d.calm {
			terms[0], terms[1] = terms[1], terms[0]
		}
		return joined("and", terms)
	}
	terms := []joinTerm{{text: s.column("e") + " in ('', 'ab')"}, like}
	if d.r.IntN(5) == 0 && !d.calm {
		terms[0], terms[1] = terms[1], terms[0]
	}
	return joined("or", terms).parenthesized()
}

// conditions draws a WHERE or a part of ON: one LIKE or two, also in an OR, and conditions beside them
// that can serve an access.
func (d *likeDraw) conditions(s joinSide, beside bool) []joinTerm {
	terms := []joinTerm{d.like()}
	switch d.r.IntN(14) {
	case 0, 1:
		terms = append(terms, d.like())
	case 2:
		terms = append(terms, d.constant())
	case 3:
		terms[0] = d.constant()
	case 4:
		terms[0] = d.guarded()
	case 5, 6:
		k := s.column("k")
		terms[0] = joined("or", []joinTerm{terms[0], {text: d.pick(k+" = 2", k+" > 6", s.column("g")+" is null", s.column("s")+" in ('a', 'x')")}})
		if d.r.IntN(2) == 0 {
			terms[0] = joined("or", []joinTerm{d.like(), d.like()})
		}
		terms[0] = terms[0].parenthesized()
	case 7:
		terms[0] = joinTerm{text: s.column("k") + d.pick(" = ", " > ", " <= ") + "(select " + d.pick("max(k)", "min(k)", "count(*)") + " from marks where " + d.pick("s like 'a%'", "s not like 'A%'", `p like '%\%%' escape '\'`, "'apple' like p") + ")"}
	case 8:
		terms = append(terms, joinTerm{text: "exists (select * from marks where s like " + d.pick("'a%'", "'_'", "'zz%'", "p") + ")"})
	}
	if beside {
		k, g := s.column("k"), s.column("g")
		for range []int{0, 1, 1, 2}[d.r.IntN(4)] {
			terms = append(terms, joinTerm{text: d.pick(g+" = 1", g+" = 1", g+" = 2", g+" is null", g+" >= 1", k+" <= 6", k+" > 2", k+" = 3", s.column("h")+" >= 1", g+" in (1, 2)", s.column("s")+" >= 'a'", s.column("s")+" = 'Apple'")})
		}
	}
	shuffle(d.r, terms)
	return terms
}

// table makes the statement one of the table a alone, which it names by itself.
func (d *likeDraw) table() {
	d.a.ref = d.a.table
	d.refs = []joinSide{d.a}
	d.calm = d.r.IntN(4) > 0
}

// bare leaves the name of the table out before every column.
func (d *likeDraw) bare(c Call) Call {
	c.Src = strings.ReplaceAll(c.Src, d.a.table+".", "")
	return c
}

func (d *likeDraw) down() string { return d.pick("", "", " asc", " desc", " desc") }

// one draws a select of one table, with a LIKE in WHERE, in the select list, or in both.
func (d *likeDraw) one() Call {
	d.table()
	k := d.a.column("k")
	c := Call{Query: true, Supported: true}
	list := d.pick("*", k, k, k+", "+d.a.column("s"), k+", "+d.a.column("g")+", "+d.a.column("h"), k+", "+d.a.column("r")+", "+d.a.column("b"))
	listed := d.r.IntN(4) == 0
	if listed {
		t := d.like()
		list, c.Args = k+", "+t.text+d.pick("", " as m"), t.args
	}
	c.Src = "select " + list + " from " + d.a.table
	if !listed || d.r.IntN(2) == 0 {
		t := joined("and", d.conditions(d.a, true))
		c.Src, c.Args = c.Src+" where "+t.text, append(c.Args, t.args...)
	}
	tail := ""
	switch d.r.IntN(8) {
	case 0, 1:
		tail = " order by " + k + d.down()
	case 2:
		tail = " order by " + d.a.column("g") + d.down() + ", " + k + d.down()
	case 3:
		tail = " order by " + d.pick(d.a.column("h"), d.a.column("s")) + d.down() + ", " + k + d.down()
	case 4:
		tail = " order by " + d.pick(d.a.column("g"), d.a.column("s"))
	}
	if strings.HasSuffix(list, " as m") && d.r.IntN(2) == 0 {
		tail = " order by m" + d.down() + ", " + k + d.down()
	}
	if strings.Contains(tail, k) && d.r.IntN(3) == 0 {
		tail += fmt.Sprint(" limit ", []int{0, 1, 1, 2, 3, 20}[d.r.IntN(6)])
	}
	c.Src += tail
	if d.r.IntN(8) > 0 {
		return d.bare(c)
	}
	return c
}

// ofOneCharacter draws a select of one table in the order of its key whose pattern has a _ for a letter of two bytes.
func (d *likeDraw) ofOneCharacter() Call {
	d.table()
	k := d.a.column("k")
	c := Call{Query: true, Supported: true}
	t := spaced(joinTerm{text: d.a.column("s")}, joinTerm{text: "like"}, d.literal(d.pick("_ble", "_ble", "_ble", "_", "%_ble", "_bl%")))
	c.Src, c.Args = "select "+k+", "+d.a.column("s")+" from "+d.a.table+" where "+t.text+d.pick("", "", " and "+k+" < 9")+" order by "+k+d.down(), t.args
	return d.bare(c)
}

// grouped draws a select with aggregates of one table, with a LIKE in WHERE, in HAVING, or in GROUP BY.
func (d *likeDraw) grouped() Call {
	d.table()
	d.calm = true
	g, s, k := d.a.column("g"), d.a.column("s"), d.a.column("k")
	c := Call{Query: true, Supported: true}
	group := d.pick(g, s, s, "")
	if d.r.IntN(5) == 0 {
		group = s + d.pick(" like 'a%'", " not like 'A%'", ` like '%\%%' escape '\'`, " like "+d.a.column("p"))
	}
	list := d.pick("count(*)", "count(*), max("+k+")", "min("+s+"), sum("+k+")")
	if group != "" {
		list = group + ", " + list
	}
	c.Src = "select " + list + " from " + d.a.table
	having := !strings.Contains(group, " like ") && !strings.Contains(group, " not ") && d.r.IntN(3) > 0
	if group == g || group == s || group == "" {
		if !having || d.r.IntN(2) == 0 {
			t := joined("and", d.conditions(d.a, true))
			c.Src, c.Args = c.Src+" where "+t.text, t.args
		}
	}
	if group != "" {
		c.Src += " group by " + group
	}
	if having {
		options := []string{"max(" + s + ")", "min(" + s + ")", "min(" + s + ")", "count(*)", "sum(" + k + ")", "max(" + d.a.column("r") + ")"}
		if group != "" {
			options = append(options, group, group)
		}
		text := d.pick(options...) + d.pick(" like ", " like ", " not like ") + d.pick("'a%'", "'A%'", "'%b'", "'_'", "'1%'", "max("+d.a.column("p")+")", `'a\%b' escape '\'`, "'æ%'", "null")
		if d.r.IntN(4) == 0 {
			text += d.pick(" or ", " and ") + "count(*) > 1"
		}
		c.Src += " having " + text
	}
	if group != "" && d.r.IntN(2) == 0 {
		c.Src += " order by " + group + d.down() + d.pick("", " limit 2")
	}
	return d.bare(c)
}

// join draws a join with a LIKE in ON, in WHERE, or in both.
func (d *likeDraw) join() Call {
	d.refs = []joinSide{d.a, d.b}
	d.calm = d.r.IntN(4) > 0
	on := joinTerm{text: d.pick(d.equal(d.b.column("k"), d.a.column("k")), d.equal(d.b.column("k"), d.a.column("h")), d.equal(d.b.column("g"), d.a.column("g")), d.equal(d.b.column("g"), d.a.column("g")), d.equal(d.b.column("g"), "1"))}
	d.on = []joinTerm{on}
	inOn := d.r.IntN(3) > 0
	if inOn {
		d.on = append(d.on, d.conditions(d.b, false)...)
	}
	if !inOn || d.r.IntN(2) == 0 {
		d.where = d.conditions(d.a, true)
	}
	shuffle(d.r, d.on)
	d.output()
	return d.call()
}

// change draws an update or a delete, also with RETURNING.
func (d *likeDraw) change() Call {
	d.table()
	terms := d.conditions(d.a, true)
	c := Call{Supported: true}
	if d.r.IntN(3) == 0 {
		// A few rows, so that the tables keep some.
		terms = append(terms, joinTerm{text: d.a.column("k") + d.pick(" > 5", " = 2", " = 4")})
		c.Src = "delete from " + d.a.table
	} else {
		c.Src, c.Args = "update "+d.a.table+" set g = ?", []any{[]any{nil, int64(1), int64(2), int64(3)}[d.r.IntN(4)]}
		switch d.r.IntN(4) {
		case 0:
			c.Src += ", s = " + d.pick("'apple'", "'ÆBLE'", "null")
		case 1:
			c.Src += ", t = s || p"
		}
	}
	t := joined("and", terms)
	c.Src, c.Args = c.Src+" where "+t.text, append(c.Args, t.args...)
	if d.r.IntN(3) == 0 {
		c.Query = true
		c.Src += " returning " + d.pick("k", "k, s", "*")
	}
	return d.bare(c)
}

// refused draws a statement that s4ql refuses, and puts one that follows it in the queue.
func (d *likeDraw) refused() Call {
	d.table()
	src := "select k, s from " + d.a.table + " where "
	f := []struct{ why, form, text, instead string }{
		{"write NOT LIKE", "NOT operator", "not s like 'a%'", "s not like 'a%'"},
		{"write LIKE as a condition of its own", "LIKE as an operand", "(s like 'a%') = 1", "s like 'a%'"},
		{"write the operator for the function", "function like", `like('a\%%', s, '\')`, `s like 'a\%%' escape '\'`},
		{"write LIKE for GLOB", "GLOB", "s glob '?*b'", "s like '_%b'"},
		{"write the range of a prefix", "GLOB", "s glob 'ap*'", "s >= 'ap' and s < 'aq'"},
		{"leave COLLATE out", "COLLATE beside LIKE", "s like 'A%' collate nocase", "s like 'A%'"},
		{"give the value of a subquery as an argument", "subquery beside LIKE", "s like (select max(p) from marks)", "s like ?"},
	}[d.r.IntN(7)]
	follow := Call{Src: src + f.instead, Query: true, Supported: true, Follows: f.why}
	if strings.HasSuffix(f.instead, "?") {
		follow.Args = []any{d.pick(likePatterns...)}
	}
	d.s.queue = append(d.s.queue, follow)
	return Call{Src: src + f.text, Query: true, Refusal: f.why, Form: f.form}
}
