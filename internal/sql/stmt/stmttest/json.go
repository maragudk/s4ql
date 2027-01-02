package stmttest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/jsondoc/jsondoctest"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// jsonSequence draws the calls of [Profile.JSON]: -> and ->> in every place that takes an expression, over the
// documents of two tables of its own, and the writes of those, whose setup comes again now and then, since a
// transaction can roll back any part of it.
type jsonSequence struct {
	setup []string
	// good is set for a sequence whose documents are all strict, and whose fields have the types that their names
	// say or are null or missing, so that no statement of it fails for a document.
	good bool
	// queue holds the calls that come next.
	queue []Call
}

// newJSONSequence draws the documents of the tables. docs has a document or NULL in d, and in j the text of one
// within a string of another; tags has a document in each row, whose doc is a key of docs.
func newJSONSequence(r Rand) *jsonSequence {
	s := &jsonSequence{good: r.IntN(5) < 2, setup: []string{
		"create table if not exists docs (k int primary key, d text, j text, n int, s text, r real) strict, without rowid",
		"create table if not exists tags (k int primary key, doc int, d text not null) strict, without rowid",
		"create index if not exists tags_doc on tags (doc)",
	}}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists docs_n on docs ("+[]string{"n", "n desc", "s", "n, s"}[r.IntN(4)]+")")
	}
	d := &jsonDraw{r: r, s: s}
	var docs, tags []string
	for k := range 8 {
		inner := "null"
		if r.IntN(3) > 0 {
			inner = quoteText(`{"in":` + jsonString(d.document()) + `}`)
		}
		doc := quoteText(d.document())
		if r.IntN(8) == 0 {
			doc = "null"
		}
		docs = append(docs, fmt.Sprintf("(%v, %v, %v, %v, %v, %v)", k+1, doc, inner, d.pick("0", "1", "1", "2", "3", "null"), d.pick("'x'", "'abc'", "''", "'true'", "'[]'", "null"), d.pick("0.5", "2.0", "null")))
	}
	for k := range 6 {
		tags = append(tags, fmt.Sprintf("(%v, %v, %v)", k+1, d.pick("1", "2", "3", "4", "5", "null"), quoteText(d.document())))
	}
	s.setup = append(s.setup, "insert into docs values "+strings.Join(docs, ", ")+" on conflict (k) do nothing", "insert into tags values "+strings.Join(tags, ", ")+" on conflict (k) do nothing")
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// quoteText is the text s as a literal of SQL.
func quoteText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// jsonString is the text s, of characters that are no control characters but for space, as a string of JSON.
func jsonString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(s) + `"`
}

// next call: one from the queue, the setup again, a write, or a query.
func (s *jsonSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &jsonDraw{r: r, s: s}
	switch n := r.IntN(42); {
	case n >= 40:
		return d.wide()
	case n == 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case n < 6:
		return d.refused()
	case n < 8:
		return d.malformed()
	case n < 15:
		return d.write()
	case n < 20:
		return d.join()
	case n < 25 && s.good:
		return d.nested()
	case n < 29 && s.good:
		return d.groups()
	}
	return d.query()
}

// jsonDraw is a call as it is drawn.
type jsonDraw struct {
	r Rand
	s *jsonSequence
	// doc is the column of the documents, columns the other ones by their type, and args the arguments of the
	// parameters drawn, as [calledWith] takes them.
	doc     []string
	columns map[string][]string
	args    []any
	// fixed is set where no value is a parameter.
	fixed bool
}

func (d *jsonDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// space between two tokens of a document.
func (d *jsonDraw) space() string {
	return d.pick("", "", "", "", " ", "  ", "\n\t")
}

// field draws the value of the field of the name, of its type, or, of a sequence that is not good, now and then of
// another, or one that few types take or none.
func (d *jsonDraw) field(name string) string {
	switch n := d.r.IntN(20); {
	case n < 3:
		return "null"
	case n < 5 && !d.s.good:
		name = d.pick("a", "n", "r", "b", "b", "b", "l", "o")
	case n == 5 && !d.s.good:
		return d.pick("1e999", "-1e999", "9223372036854775808", "1.0", "2.5", `"1.5"`, `"x\u0000"`)
	}
	switch name {
	case "a", "a b", "p":
		return d.pick(`"x"`, `"x"`, `"\u0078"`, `"abc"`, `""`, `"it's"`, `"é"`, `"\u00e9"`, `"\"q\""`, `"a\\b"`, `"42"`, `"\ud83d\ude42"`, `"日本"`, `"a\/b"`, `"true"`)
	case "n", "a.b":
		return d.pick("0", "1", "1", "2", "3", "-7", "42", "10", "9223372036854775807", "true", "false", "-0")
	case "r":
		return d.pick("0.5", "1.50", "2.0", "1e2", "-1.5E+1", "3", "0.1", "9223372036854775808", "123456789012345678901", "-0.0")
	case "b":
		return d.pick("true", "false")
	case "l":
		var elements []string
		for range d.r.IntN(4) {
			elements = append(elements, d.space()+d.pick("1", "2", "3", "10")+d.space())
		}
		return "[" + strings.Join(elements, ",") + d.space() + "]"
	}
	return "{" + d.member("p") + "}"
}

// member draws a field with its name, spelled with an escape now and then.
func (d *jsonDraw) member(name string) string {
	spelled := name
	if d.r.IntN(10) == 0 {
		spelled = fmt.Sprintf(`\u%04x`, name[0]) + name[1:]
	}
	return d.space() + `"` + spelled + `"` + d.space() + ":" + d.space() + d.field(name) + d.space()
}

// document draws an object of fields whose names say their types, or, of a sequence that is not good, now and then
// one that is not strict, or any text that SQLite takes.
func (d *jsonDraw) document() string {
	var members []string
	for _, name := range []string{"a", "n", "r", "b", "l", "o", "a b", "a.b"} {
		if d.r.IntN(5) > 0 {
			members = append(members, d.member(name))
		}
	}
	if !d.s.good {
		switch d.r.IntN(80) {
		case 0, 6:
			// A name twice, whose first value SQLite takes.
			members = append(members, d.member(d.pick("a", "n", "l")))
		case 1:
			return "{" + strings.Join(members, ",") + ",}"
		case 2:
			members = append(members, d.pick("c: 1", "'c': 1", `"c": .5`, `"c": 0x1F`, `"c": Infinity`, `"c": 'x'`, `"c": 1 /* c */`, `"c": [1,]`))
		case 3:
			members = append(members, d.pick(`"c": "\ud83d"`, `"\udc00": 1`))
		case 4:
			members = append(members, `"c\u0000": 1`)
		case 5:
			for {
				// Of every form, but for a character that SQLite drops from a text, and what it does not take.
				doc := jsondoctest.Document(d.r, []jsondoctest.Kind{jsondoctest.Strict, jsondoctest.Odd, jsondoctest.Duplicate}[d.r.IntN(3)])
				if lower := strings.ToLower(doc); len(doc) < 300 && !strings.Contains(lower, `\udd99`) && !strings.Contains(doc, "\U00099999") && !strings.ContainsAny(doc, "?\x00") {
					return doc
				}
			}
		}
	}
	return "{" + strings.Join(members, ",") + "}"
}

// docs makes the columns of the table docs those of the expressions, with the qualifier before each.
func (d *jsonDraw) docs(before string) {
	d.doc = []string{before + "d", before + "d", before + "d", before + "d", before + "d", before + "d", "coalesce(" + before + "d, '{}')", "cast(" + before + "j ->> '$.in' as text)"}
	d.columns = map[string][]string{"text": {before + "s"}, "integer": {before + "n", before + "k"}, "real": {before + "r"}}
}

// document gives the document that an operator reads: most often that of the row.
func (d *jsonDraw) from() string {
	switch d.r.IntN(25) {
	case 0:
		return quoteText(d.document())
	case 1:
		if d.fixed {
			break
		}
		if d.r.IntN(4) == 0 {
			return d.param(nil)
		}
		return d.param(d.document())
	}
	return d.doc[d.r.IntN(len(d.doc))]
}

// param draws a parameter with the argument.
func (d *jsonDraw) param(arg any) string {
	d.args = append(d.args, arg)
	return fmt.Sprintf("\x00%v\x00", len(d.args)-1)
}

// jsonPaths of the fields by their type, and of what no document has.
var jsonPaths = map[string][]string{
	"text":    {"$.a", "$.a", "$.a", `$."a"`, `$."a b"`, "$.o.p", `$."o"."p"`, `$."\u0061"`, "$.x", "$.a.b", "$.a[0]"},
	"integer": {"$.n", "$.n", "$.n", `$."a.b"`, "$.b", "$.l[0]", "$.l[1]", "$.l[#-1]", "$.l[#-1]", "$.l[#-2]", "$.l[9]", "$.x"},
	"real":    {"$.r", "$.r", "$.r", "$.r", "$.l[0]", "$.x.y"},
	"any":     {"$", "$.a", "$.n", "$.r", "$.b", "$.b", "$.l", "$.l", "$.o", "$.o", `$."a b"`, `$."a.b"`, "$.l[0]", "$.l[#-1]", "$.l[#-3]", "$.x", "$[0]", "$.a.b"},
}

// wide draws a CAST to an integer of a number that mostly is no integer of 64 bits, or is not written as one, in a document of its own.
func (d *jsonDraw) wide() Call {
	d.docs("")
	doc := `{"n": ` + d.pick("9223372036854775808", "2.5", "1e999", "-9223372036854775809", "1e2", "7") + "}"
	from := quoteText(doc)
	if d.r.IntN(2) == 0 {
		from = d.param(doc)
	}
	return calledWith("select k, cast("+from+" ->> '$.n' as integer) as x from docs order by k"+d.down(), d.args, true)
}

// path of a field of the type.
func (d *jsonDraw) path(typ string) string {
	return " '" + d.pick(jsonPaths[typ]...) + "'"
}

// read draws a ->> in its CAST, or, of a text, a ->, whose value has the type.
func (d *jsonDraw) read(typ string) string {
	if typ == "text" && d.r.IntN(2) == 0 {
		return d.whole()
	}
	return d.cast(typ)
}

// cast draws a ->> in its CAST, whose value has the type.
func (d *jsonDraw) cast(typ string) string {
	return "cast(" + d.from() + " ->>" + d.path(typ) + " as " + map[string]string{"text": "text", "integer": d.pick("integer", "int"), "real": "real"}[typ] + ")"
}

// whole draws a ->, without parentheses around it.
func (d *jsonDraw) whole() string { return d.from() + " ->" + d.path("any") }

// value draws an expression of the type with an operator in it.
func (d *jsonDraw) value(typ string) string {
	if d.r.IntN(3) > 0 {
		return d.read(typ)
	}
	switch typ {
	case "integer":
		return d.pick("length("+d.read("text")+")", "coalesce("+d.read("integer")+", 0)", "coalesce(cast("+d.from()+" ->> '$.b' as integer), 1) + 1", "case when "+d.choosing()+" then 1 else 0 end", "instr("+d.whole()+", '1')")
	case "real":
		return d.pick("coalesce("+d.read("real")+", 0.0)", "abs("+d.read("real")+")", d.read("real")+" * 2.0")
	}
	return d.pick("'<' || ("+d.whole()+")", "upper("+d.read("text")+")", "coalesce("+d.read("text")+", "+d.column("text")+")", "substr("+d.whole()+", 1, 2)", "case "+d.whole()+" when 'true' then 'yes' when 'null' then 'none' else 'other' end",
		"nullif("+d.whole()+", '[]')", "max("+d.read("text")+", 'b')", "case when "+d.choosing()+" then "+d.whole()+" end")
}

// column draws a column of the type, or a literal.
func (d *jsonDraw) column(typ string) string {
	if c := d.columns[typ]; len(c) > 0 && d.r.IntN(4) > 0 {
		return c[d.r.IntN(len(c))]
	}
	return d.plain(typ)
}

// plain draws a literal or a parameter of the type, among the values of the fields.
func (d *jsonDraw) plain(typ string) string {
	values := map[string][]any{"text": {"x", "x", "abc", "", "é", "42", `"q"`}, "integer": {int64(0), int64(1), int64(1), int64(3), int64(-7), int64(42), int64(9223372036854775807)}, "real": {0.5, 1.5, 100.0, 3.0}}[typ]
	v := values[d.r.IntN(len(values))]
	if !d.fixed && d.r.IntN(3) == 0 {
		if d.r.IntN(8) == 0 {
			v = nil
		}
		return d.param(v)
	}
	switch v := v.(type) {
	case string:
		return quoteText(v)
	case float64:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprint(v)
}

// typ draws a type of a field.
func (d *jsonDraw) typ() string { return d.pick("text", "text", "integer", "integer", "real") }

// condition draws one that reads a document.
func (d *jsonDraw) condition() string {
	switch d.r.IntN(10) {
	case 0, 1:
		return d.from() + " ->>" + d.path(d.pick("any", "text")) + d.pick(" is null", " is not null", " is not null")
	case 2:
		return d.whole() + d.pick(" is null", " is not null")
	case 3:
		return d.whole() + d.pick(" = ", " = ", " <> ") + d.pick("'true'", "'false'", "'null'", "'[]'", "'{}'", "'1'", `'"x"'`, `'{"p":"x"}'`)
	case 4:
		return d.whole() + d.pick(" in ", " not in ") + d.pick("('true', 'false')", "('null')", `('[]', '{}', '"x"')`)
	}
	typ := d.typ()
	switch d.r.IntN(8) {
	case 0:
		return d.plain(typ) + d.pick(" = ", " < ", " >= ") + d.cast(typ)
	case 1:
		return d.cast(typ) + d.pick(" in (", " not in (") + d.plain(typ) + ", " + d.plain(typ) + ")"
	case 2:
		return d.cast(typ) + " = " + d.column(typ)
	case 3:
		return d.read("text") + d.pick(" like ", " not like ") + d.pick("'%x%'", "'a%'", `'"%'`, "'%1%'")
	case 4:
		return "length(" + d.read("text") + ")" + d.pick(" > ", " = ") + d.pick("1", "3")
	}
	return d.cast(typ) + d.pick(" = ", " = ", " <> ", " > ", " <= ") + d.plain(typ)
}

// choosing is a [jsonDraw.condition] that a CASE takes, which has no LIKE.
func (d *jsonDraw) choosing() string {
	for {
		if c := d.condition(); !strings.Contains(c, " like ") {
			return c
		}
	}
}

// where draws a WHERE of a statement on docs, or "".
func (d *jsonDraw) where(often int) string {
	if d.r.IntN(4) >= often {
		return ""
	}
	terms := []string{d.condition()}
	if d.r.IntN(3) == 0 {
		terms = append(terms, d.pick("k > 2", "n = 1", "n is not null", "k <= 6", "k = 3", "s = 'x'"))
	}
	if d.r.IntN(6) == 0 {
		terms = append(terms, d.condition())
	}
	if len(terms) > 1 && d.r.IntN(2) == 0 {
		terms[0], terms[1] = terms[1], terms[0]
	}
	if d.s.good && len(terms) > 1 && d.r.IntN(5) == 0 {
		return " where " + strings.Join(terms, " or ")
	}
	return " where " + strings.Join(terms, " and ")
}

func (d *jsonDraw) down() string { return d.pick("", " asc", " desc") }

// call of the text src with the arguments drawn. No document of a good sequence fails it.
func (d *jsonDraw) call(src string, query bool) Call {
	c := calledWith(src, d.args, query)
	c.Sound = d.s.good
	return c
}

// query draws a select from docs, or one without a table.
func (d *jsonDraw) query() Call {
	if d.r.IntN(10) == 0 {
		d.doc = []string{quoteText(d.document()), d.param(d.document())}
		return d.call("select "+d.value(d.typ())+", "+d.value(d.typ())+" as x", true)
	}
	d.docs("")
	if d.r.IntN(4) == 0 {
		// Columns alone, whose rows and whose errors the WHERE decides.
		return d.call("select "+d.pick("*", "k", "k, d")+" from docs"+d.where(4)+d.pick("", "", " order by k", " order by n, k", " order by k desc limit 3"), true)
	}
	src := "select k, " + d.value(d.typ()) + " as x"
	for d.r.IntN(3) == 0 {
		src += ", " + d.pick(d.value(d.typ()), d.value(d.typ()), d.condition())
	}
	src += " from docs" + d.where(2)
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

// groups draws a select of aggregates, of a DISTINCT, or with a window function.
func (d *jsonDraw) groups() Call {
	d.docs("")
	aggregate := func() string {
		return d.pick("count("+d.whole()+")", "count("+d.read(d.typ())+")", d.pick("min", "max")+"("+d.read(d.pick("text", "real"))+")", "sum(length("+d.whole()+"))", "sum(cast(d ->> '$.b' as integer))",
			"max(d) -> '$.b'", "cast(min(d) ->> '$.a' as text)", "count(distinct "+d.whole()+")")
	}
	where := d.where(2)
	d.fixed = true
	switch d.r.IntN(6) {
	case 0:
		return d.call("select "+aggregate()+", "+aggregate()+" as x from docs"+where, true)
	case 1:
		return d.call("select distinct "+d.read(d.pick("text", "integer"))+" as x from docs"+where+" order by x"+d.down(), true)
	case 2:
		return d.call("select k, "+d.whole()+" as x, "+d.pick("count(*) over ()", "row_number() over (order by cast(d ->>"+d.path("text")+" as text), k)", "row_number() over (partition by d ->"+d.path("any")+" order by k)")+" from docs"+where, true)
	}
	term := d.pick("d -> '$.b'", "cast(d ->> '$.a' as text)", "cast(d ->> '$.n' as integer)", "d -> '$.l[#-1]'", "n")
	src := "select " + term + ", " + aggregate() + " as x from docs" + where + " group by " + term
	if d.r.IntN(3) == 0 {
		src += " having " + d.pick("max("+d.read("text")+") is not null", "count("+d.whole()+") > 1", "max(d) ->> '$.a' is not null", "max(d -> '$.b') = 'true'", "min(d) -> '$.b' = 'true'")
	}
	return d.call(src+d.pick("", " order by "+term+d.down(), " order by x"+d.down()+", "+term), true)
}

// nested draws a select with a subquery, a CTE, or a UNION ALL.
func (d *jsonDraw) nested() Call {
	d.docs("")
	inner := func() string { return "cast(d ->> '$.n' as integer)" }
	switch d.r.IntN(7) {
	case 0:
		return d.call("select k from docs where k in (select "+inner()+" from tags"+d.pick("", " where d ->> '$.b' is not null")+") order by k", true)
	case 1:
		return d.call("select k, "+d.read("text")+" from docs where cast(d ->> '$.a' as text) in (select cast(d ->> '$.a' as text) from tags)", true)
	case 2:
		return d.call("select k from docs where exists (select 1 from tags where tags.doc = docs.k and "+d.pick("tags.d -> '$.b' = 'true'", "tags.d ->> '$.a' is not null", "cast(tags.d ->> '$.a' as text) = cast(docs.d ->> '$.a' as text)")+")", true)
	case 3:
		return d.call("with x as (select k, "+d.whole()+" as v, "+d.read("text")+" as t from docs"+d.where(1)+") select k, v, t from x where "+d.pick("v is not null", "t = 'x'", "k > 2", "v -> '$' is not null")+" order by k", true)
	case 4:
		return d.call("select x.a, count(*) from (select "+d.read(d.typ())+" as a from docs) as x group by x.a", true)
	case 5:
		return d.call("select k, "+d.whole()+" as v from docs union all select k, d -> '$.a' from tags order by k, v", true)
	}
	return d.call("select k from docs where k = (select max("+inner()+") from tags where doc "+d.pick("> 1", "is not null")+")", true)
}

// join draws a select from docs and tags.
func (d *jsonDraw) join() Call {
	src := " from docs as x " + d.pick("left join", "left join", "join") + " tags as y on " + d.pick("y.doc = x.k", "y.doc = x.n", "y.k = x.k")
	d.docs("x.")
	d.doc = append(d.doc, "y.d", "y.d", "y.d", "y.d", "y.d", "y.d", "y.d")
	d.columns["integer"] = append(d.columns["integer"], "y.k", "y.doc")
	if d.r.IntN(2) == 0 {
		src += " and " + d.condition()
	}
	if d.r.IntN(3) == 0 {
		src += " where " + d.condition()
	}
	if d.s.good && d.r.IntN(4) == 0 {
		return d.call("select count("+d.whole()+"), "+d.pick("min", "max")+"("+d.read("text")+")"+src, true)
	}
	if d.r.IntN(4) == 0 {
		return d.call("select x.k, y.k, "+d.read(d.typ())+" as z"+src+" order by z"+d.down()+", x.k, y.k"+d.pick("", " limit 3"), true)
	}
	return d.call("select x.k, y.k, "+d.value(d.typ())+src, true)
}

// write draws an insert, an update, a delete, or an upsert.
func (d *jsonDraw) write() Call {
	d.docs("")
	key := func() string { return fmt.Sprint(1 + d.r.IntN(12)) }
	assignment := func() string {
		typ := d.pick("text", "text", "integer", "real")
		column := map[string]string{"text": "s", "integer": "n", "real": "r"}[typ]
		if d.s.good && typ == "text" && d.r.IntN(4) == 0 {
			return "d = coalesce(" + d.pick("d -> '$'", "d -> '$.o'") + ", " + quoteText(d.document()) + ")"
		}
		if typ == "integer" {
			// A sum of n must not overflow, since SQLite fails for it in every query that asks for the groups.
			return column + " = max(min(" + d.value(typ) + ", 999), -999)"
		}
		return column + " = " + d.value(typ)
	}
	switch d.r.IntN(9) {
	case 0:
		return d.call("delete from docs where "+d.condition()+" and k > 5", false)
	case 1, 2:
		return d.call("insert into docs (k, d, n) values ("+key()+", "+d.param(d.document())+", 1) on conflict (k) do update set d = excluded.d", false)
	case 3:
		doc := d.param(d.document())
		d.doc, d.columns = []string{doc, quoteText(d.document())}, nil
		return d.call("insert into docs (k, d, s, n) values ("+key()+", "+d.pick(doc+" -> '$'", doc)+", "+d.read("text")+", "+d.pick("1", "2")+") on conflict (k) do nothing", false)
	case 4:
		copy(d.doc, []string{"excluded.d", "excluded.d", "excluded.d"})
		d.doc = d.doc[:6]
		src := "insert into docs values (" + key() + ", " + quoteText(d.document()) + ", null, 2, 'x', 1.5) on conflict (k) do update set " + assignment()
		if d.r.IntN(3) == 0 {
			src += " where " + d.condition()
		}
		return d.call(src, false)
	case 5:
		return d.call("update docs set "+assignment()+d.where(3), false)
	case 6:
		if d.s.good {
			return d.call("update docs set "+assignment()+" where k = "+key()+" returning k, "+d.value(d.typ())+" as x", true)
		}
	}
	return d.call("update docs set "+assignment()+" where k = "+key(), false)
}

// malformed draws a statement with a text that is no JSON, for which SQLite fails too, and one that does not
// reach it. The text of one that reads rows is of a column, because s4ql computes an operator without a column
// before any row, and so fails also where SQLite reaches no row.
func (d *jsonDraw) malformed() Call {
	d.docs("")
	d.doc = []string{"s"}
	switch d.r.IntN(6) {
	case 0:
		return calledWith("select k, "+d.read(d.typ())+" from docs", d.args, true)
	case 1:
		return calledWith("select k from docs where "+d.doc[0]+" ->> '$.a' "+d.pick("is null", "is not null"), d.args, true)
	case 2:
		return calledWith("update docs set s = "+d.whole()+" where k = "+d.pick("1", "2", "99"), d.args, false)
	case 3:
		return calledWith("select k, case when k < 100 then s else "+d.whole()+" end from docs order by k", d.args, true)
	}
	d.doc = []string{d.param(d.pick("", " ", "{", `{"a":1`, `{"a"}`, "nope", "[1 2]", `{"a":1}}`, `"\q"`, "'"))}
	if d.r.IntN(2) == 0 {
		return calledWith("insert into docs (k, s) values (90, "+d.whole()+") on conflict (k) do nothing", d.args, false)
	}
	return calledWith("select "+d.read(d.typ()), d.args, true)
}

// refused draws a statement that s4ql refuses, which the next call follows.
func (d *jsonDraw) refused() Call {
	const ()
	refusals := []struct{ why, src, form, follows string }{
		{"->> without a CAST", "select k, d ->> '$.a' from docs where k = 1", "->> without a CAST directly around it", "select k, cast(d ->> '$.a' as text) from docs where k = 1"},
		{"->> without a CAST in WHERE", "select k from docs where k = 2 and d ->> '$.n' = 1", "->> without a CAST directly around it", "select k from docs where k = 2 and cast(d ->> '$.n' as integer) = 1"},
		{"->> without a CAST in SET", "update docs set s = d ->> '$.a' where k = 3", "->> without a CAST directly around it", "update docs set s = cast(d ->> '$.a' as text) where k = 3"},
		{"a CAST of ->> to BLOB", "select cast(d ->> '$.a' as blob) from docs where k = 1", "CAST of ->> to BLOB", "select cast(cast(d ->> '$.a' as text) as blob) from docs where k = 1"},
		{"a CAST of -> to INTEGER", "select cast(d -> '$.n' as integer) from docs where k = 1", "CAST of -> to a number", "select cast(d ->> '$.n' as integer) from docs where k = 1"},
		{"a CAST of -> to TEXT", "select cast(d -> '$.l' as text) from docs where k = 1", "CAST of -> to TEXT", "select d -> '$.l' from docs where k = 1"},
		{"a CAST of ->> tested for NULL", "select k from docs where k = 4 and cast(d ->> '$.a' as text) is null", "CAST of ->> tested for NULL", "select k from docs where k = 4 and d ->> '$.a' is null"},
		{"-> in arithmetic", "select (d -> '$.n') + 1 from docs where k = 1", "-> as a number", "select cast(d ->> '$.n' as integer) + 1 from docs where k = 1"},
		{"-> compared by its order", "select k from docs where k = 5 and d -> '$.n' > '1'", "-> compared by its order", "select k from docs where k = 5 and cast(d ->> '$.n' as integer) > 1"},
		{"-> compared with a value that is no JSON", "select k from docs where k = 5 and d -> '$.a' = 'x'", "-> compared with another value than a text of JSON in the statement", "select k from docs where k = 5 and cast(d ->> '$.a' as text) = 'x'"},
		{"-> compared with a number", "select k from docs where k = 5 and d -> '$.n' = 1", "-> compared with another value than a text of JSON in the statement", "select k from docs where k = 5 and cast(d ->> '$.n' as integer) = 1"},
		{"-> after ->", "select d -> '$.o' -> '$.p' from docs", "-> or ->> after another", "select d -> '$.o.p' from docs"},
		{"->> after ->", "select cast(d -> '$.l' ->> '$[#-1]' as integer) from docs where k = 6", "-> or ->> after another", "select cast(d ->> '$.l[#-1]' as integer) from docs where k = 6"},
		{"-> after ->>", "select j ->> '$.in' -> '$.a' from docs", "-> or ->> after another", "select cast(j ->> '$.in' as text) -> '$.a' from docs"},
		{"->> as a condition", "select k from docs where d ->> '$.b' and k = 1", "->> as a condition", "select k from docs where cast(d ->> '$.b' as integer) <> 0 and k = 1"},
		{"-> as a condition", "delete from docs where k = 8 and d -> '$.n'", "-> as a condition", "delete from docs where k = 8 and d ->> '$.n' is not null"},
		{"a path without $", "select d -> 'a b' from docs", "JSON …", `select d -> '$."a b"' from docs`},
		{"a path that is an index", "select '[1,2]' -> 1", "JSON path that is an integer", "select '[1,2]' -> '$[1]'"},
		{"a path with a name that needs quotes", "select d -> '$.a b' from docs", "JSON …", `select d -> '$."a b"' from docs`},
		{"a path that is a parameter", "select k, d -> s from docs", "JSON path that is no string in the statement", "select k, d -> '$.a' from docs"},
		{"json_extract", "select json_extract(d, '$.a') from docs where k = 2", "json_extract", "select cast(d ->> '$.a' as text) from docs where k = 2"},
		{"json_extract tested for NULL", "select k from docs where json_extract(d, '$.a') is not null", "json_extract", "select k from docs where d ->> '$.a' is not null"},
		{"json", "select k, json(d) from docs", "json", "select k, d -> '$' from docs"},
		{"json_type", "select k from docs where json_type(d, '$.b') = 'true'", "json_type", "select k from docs where d -> '$.b' in ('true')"},
		{"json_array_length", "select k from docs where json_array_length(d, '$.l') = 0", "json_array_length", "select k from docs where d -> '$.l' = '[]'"},
		{"json_each", "select k from docs where n in (select value from json_each('[1,2]'))", "json_each or json_tree", "select k from docs where n in (1, 2)"},
		{"json_set", "update docs set d = json_set(d, '$.n', 3) where k = 7", "json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert", `update docs set d = '{"n":3}' where k = 7`},
	}
	c := refusals[d.r.IntN(len(refusals))]
	query := strings.HasPrefix(c.src, "select")
	_, err := stmt.Check(c.src)
	d.s.queue = append(d.s.queue, Call{Src: c.follows, Query: query, Supported: true, Follows: c.why})
	return Call{Src: c.src, Query: query, Supported: err == nil, Refusal: c.why, Form: c.form}
}

// CountJSON of the statement s, which ran without an error where at is -1, or failed with an error of the
// evaluator at the offset at: each form of an operator of [Profile.JSON], and each of the places that one is in, and
// of an error the form that gave it.
func CountJSON(s stmt.Statement, at int, count func(kind string)) {
	form := func(e stmt.Expression) string {
		switch {
		case castsJSON(e):
			return "->> in a cast as " + e.Function.Cast().String()
		case e.Function == stmt.FuncJSON:
			return "->"
		}
		return ""
	}
	var walk func(place string, e stmt.Expression)
	walk = func(place string, e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			place = "an aggregate"
		}
		name := form(e)
		switch {
		case name != "" && at < 0:
			count(name)
			count("an operator in " + place)
			doc := e
			if e.Function != stmt.FuncJSON {
				doc = e.Operands[0]
			}
			if hasJSON(doc.Operands[0]) {
				count("a document within a string of another")
			}
		case at >= 0 && e.Span.Start == at && name != "":
			count("error of " + name)
		case at >= 0 && e.Span.Start == at && e.Function == stmt.FuncJSONValue:
			count("error of the document of ->>")
		}
		if e.Kind == stmt.ExprIsNull && e.Operands[0].Function == stmt.FuncJSONValue && at < 0 {
			count("->> tested for NULL")
			count("an operator in " + place)
		}
		for _, o := range e.Operands {
			walk(place, o)
		}
	}
	for _, site := range expressionSites(s, func(stmt.Expression) bool { return true }) {
		if at < 0 && site.root.Function == stmt.FuncJSONValue {
			// A condition of a WHERE or an ON has the test for NULL as its operator.
			count("->> tested for NULL")
			count("an operator in " + site.place)
		}
		walk(site.place, site.root)
	}
	if insert, ok := s.(*stmt.Insert); ok {
		for _, row := range insert.Rows() {
			for _, v := range row {
				walk("VALUES", v.Expression)
			}
		}
	}
}
