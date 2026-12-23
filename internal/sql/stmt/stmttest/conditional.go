package stmttest

import (
	"fmt"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// conditionalSequence draws the calls of [Profile.Conditional]: CASE and the functions that give one of
// their arguments in every place that takes an expression, of statements on one table and on a join, and
// writes to the tables, whose setup comes again now and then, since a transaction can roll back any part
// of it.
type conditionalSequence struct {
	setup []string
	// queue holds the calls that come next.
	queue []Call
}

// newConditionalSequence draws the rows of the tables. goods has columns of three types, whose integers are often 0
// and whose nullable columns are often NULL; parts, with goods, is the table of a join, and has no REAL.
func newConditionalSequence(r Rand) *conditionalSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &conditionalSequence{setup: []string{
		"create table if not exists goods (k int primary key, g int, h int not null, r real, s text, t text) strict, without rowid",
		"create table if not exists parts (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists owners (k int primary key, p int, h int not null, s text) strict, without rowid",
	}}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists goods_g on goods ("+pick("g", "g desc", "g, h")+")")
	}
	s.setup = append(s.setup, "create index if not exists parts_g on parts (g)")
	small := func() string { return pick("0", "1", "1", "2", "3", "null") }
	for k := range 6 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into goods values (%v, %v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, small(), pick("0", "1", "2", "2", "3"),
			pick("0.0", "0.5", "1.0", "-1.5", "null"), pick("'a'", "'b'", "'A'", "''", "null"), pick("'a'", "'x'", "null")))
	}
	for k := range 4 + r.IntN(3) {
		s.setup = append(s.setup, fmt.Sprintf("insert into parts values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, small(), pick("0", "1", "2"), pick("'a'", "'b'", "null")))
		s.setup = append(s.setup, fmt.Sprintf("insert into owners values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "2", "3", "null", "9"), pick("0", "1", "2"), pick("'a'", "'b'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one from the queue, the setup again, a write, or a query.
func (s *conditionalSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &conditionalDraw{r: r, s: s}
	switch n := r.IntN(32); {
	case n == 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case n < 3:
		return d.refused()
	case n < 5:
		return d.defaults()
	case n < 12:
		return d.write()
	case n < 17:
		return d.join()
	case n < 21:
		return d.groups()
	}
	return d.query()
}

// conditionalDraw is a call as it is drawn.
type conditionalDraw struct {
	r Rand
	s *conditionalSequence
	// columns by the type of their values, "integer", "real", and "text", none for an expression without
	// a column.
	columns map[string][]string
	// parameters is set where a value may be a parameter. args holds the arguments of those drawn, and a
	// text has \x00 around the index of its argument for each, since not every text drawn is used.
	parameters bool
	args       []any
	// fallible is set where an operator may fail.
	fallible bool
	// infix is set where the last [conditionalDraw.value] is one with an operator at its root, which needs
	// parentheses beside another.
	infix bool
}

func (d *conditionalDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// goods makes the columns of goods those of the expressions.
func (d *conditionalDraw) goods() {
	d.columns = map[string][]string{"integer": {"g", "g", "h", "k"}, "real": {"r"}, "text": {"s", "s", "t"}}
	d.parameters, d.fallible = d.r.IntN(2) == 0, d.r.IntN(3) == 0
}

// value draws an expression whose values have the type, or are NULL, at most depth operators deep.
func (d *conditionalDraw) value(typ string, depth int) string {
	d.infix = false
	if depth <= 0 || d.r.IntN(4) == 0 {
		return d.leaf(typ)
	}
	if d.r.IntN(5) < 3 {
		defer func() { d.infix = false }()
		return d.signed(typ, d.choice(typ, depth))
	}
	if typ == "text" && d.r.IntN(2) == 0 {
		defer func() { d.infix = false }()
		return "lower(" + d.value("text", depth-1) + ")"
	}
	defer func() { d.infix = true }()
	switch typ {
	case "text":
		return d.operand("text", depth) + " || " + d.operand("text", depth)
	case "real":
		return d.operand("real", depth) + d.pick(" + ", " - ", " * ") + d.operand(d.pick("real", "integer"), depth)
	}
	if d.fallible && d.r.IntN(2) == 0 {
		return d.fails()
	}
	return d.operand("integer", depth) + d.pick(" + ", " - ", " * ") + d.operand("integer", depth)
}

// fails draws an operator of integers that fails for some rows.
func (d *conditionalDraw) fails() string {
	ints := d.columns["integer"]
	if len(ints) == 0 {
		return d.pick("6 / (1 - 1)", "9223372036854775807 + 1", "6 / (3 - 1)")
	}
	x := ints[d.r.IntN(len(ints))]
	return d.pick("6 / "+x, "6 / ("+x+" - 1)", "9223372036854775807 + "+x)
}

// operand is [conditionalDraw.value] as it stands beside an operator.
func (d *conditionalDraw) operand(typ string, depth int) string {
	text := d.value(typ, depth-1)
	if d.infix {
		return "(" + text + ")"
	}
	return text
}

// leaf draws a column, a literal, or a parameter of the type, or NULL.
func (d *conditionalDraw) leaf(typ string) string {
	columns := d.columns[typ]
	switch n := d.r.IntN(12); {
	case n < 6 && len(columns) > 0:
		return columns[d.r.IntN(len(columns))]
	case n < 8 && d.parameters:
		values := map[string][]any{"integer": {int64(0), int64(1), int64(2)}, "real": {0.0, 0.5, -1.5}, "text": {"a", "b", ""}}[typ]
		if values = append(values, nil); d.r.IntN(12) == 0 {
			// Of another type, which most places refuse.
			values = []any{int64(1), 0.5, "a", []byte{1}}
		}
		d.args = append(d.args, values[d.r.IntN(len(values))])
		return fmt.Sprintf("\x00%v\x00", len(d.args)-1)
	}
	return map[string]string{"integer": d.pick("0", "1", "2", "7"), "real": d.pick("0.0", "0.5", "1.0", "2.5"), "text": d.pick("'a'", "'b'", "''", "'A'")}[typ]
}

// null is [conditionalDraw.value], or NULL now and then, which a value that is chosen may be.
func (d *conditionalDraw) null(typ string, depth int) string {
	if d.r.IntN(8) == 0 {
		return "null"
	}
	return d.value(typ, depth)
}

// chosen draws a value that a choice of the type gives.
func (d *conditionalDraw) chosen(typ string, depth int) string {
	return d.null(typ, depth-1)
}

// choice draws a CASE or a function that gives one of its arguments.
func (d *conditionalDraw) choice(typ string, depth int) string {
	switch d.r.IntN(10) {
	case 0, 1:
		texts := []string{d.chosen(typ, depth), d.chosen(typ, depth)}
		for d.r.IntN(3) == 0 {
			texts = append(texts, d.chosen(typ, depth))
		}
		return "coalesce(" + strings.Join(texts, ", ") + ")"
	case 2:
		x := d.chosen(typ, depth)
		return "ifnull(" + x + ", " + d.chosen(typ, depth) + ")"
	case 3:
		x := d.chosen(typ, depth)
		return "nullif(" + x + ", " + d.chosen(typ, depth) + ")"
	case 4, 5:
		text := d.pick("iif", "iif", "if") + "("
		for i := 0; i == 0 || d.r.IntN(3) == 0; i++ {
			if i > 0 {
				text += ", "
			}
			text += d.condition(depth-1) + ", " + d.chosen(typ, depth)
		}
		if d.r.IntN(3) > 0 {
			text += ", " + d.chosen(typ, depth)
		}
		return text + ")"
	}
	text, matched := "case", ""
	if d.r.IntN(3) == 0 {
		matched = d.compared("integer", "integer", "text", "real")
		text += " " + d.null(matched, depth-1)
	}
	for i := 0; i == 0 || d.r.IntN(2) == 0; i++ {
		text += " when "
		if matched != "" {
			text += d.null(matched, min(depth-1, 1))
		} else {
			text += d.condition(depth - 1)
		}
		text += " then " + d.chosen(typ, depth)
	}
	if d.r.IntN(3) > 0 {
		text += " else " + d.chosen(typ, depth)
	}
	return text + " end"
}

// signed is the choice text of the type, now and then with a - before it where it gives numbers.
func (d *conditionalDraw) signed(typ, text string) string {
	if typ != "text" && d.r.IntN(12) == 0 {
		return "-" + text
	}
	return text
}

// until is [conditionalDraw.choice], drawn again until it is one that holds.
func (d *conditionalDraw) until(typ string, depth int, holds func(stmt.Expression) bool) string {
	for {
		text := d.choice(typ, depth)
		s, err := stmt.Check(d.call("select "+text+" from t as x left join t as y on x.k = y.k", true).Src)
		if err != nil {
			panic("stmttest: " + text + ": " + err.Error())
		}
		if holds(s.(*stmt.Select).Results[0].Value.Expression) {
			return text
		}
	}
}

// compared picks one of the types for values that are compared: an integer in place of one that no column
// has, since the model of a join has no REAL.
func (d *conditionalDraw) compared(types ...string) string {
	typ := d.pick(types...)
	if d.columns != nil && len(d.columns[typ]) == 0 {
		return "integer"
	}
	return typ
}

// condition draws a condition as CASE takes one: comparisons, tests for NULL, and IN, joined by AND.
func (d *conditionalDraw) condition(depth int) string {
	var texts []string
	for len(texts) == 0 || d.r.IntN(4) == 0 {
		typ := d.compared("integer", "integer", "integer", "text", "real")
		if columns := d.columns[typ]; len(columns) > 0 && d.r.IntN(8) == 0 {
			texts = append(texts, columns[d.r.IntN(len(columns))]+d.pick(" is null", " is not null"))
			continue
		}
		left := d.operandOrBare(typ, depth)
		switch d.r.IntN(8) {
		case 1:
			texts = append(texts, left+d.pick(" in (", " not in (")+d.null(typ, depth-1)+", "+d.leaf(typ)+")")
		default:
			texts = append(texts, left+d.pick(" = ", " = ", " <> ", " < ", " <= ", " > ", " >= ")+d.operandOrBare(typ, depth))
		}
	}
	return strings.Join(texts, " and ")
}

// operandOrBare is an operand of a comparison: a column more often than another value, so that the
// condition is of the row.
func (d *conditionalDraw) operandOrBare(typ string, depth int) string {
	if columns := d.columns[typ]; len(columns) > 0 && d.r.IntN(2) == 0 {
		return columns[d.r.IntN(len(columns))]
	}
	return d.value(typ, depth)
}

func (d *conditionalDraw) typ() string { return d.pick("integer", "integer", "text", "real") }

func (d *conditionalDraw) down() string { return d.pick("", " asc", " desc") }

func (d *conditionalDraw) call(src string, query bool) Call {
	c := Call{Query: query, Supported: true}
	for i, part := range strings.Split(src, "\x00") {
		if i%2 == 0 {
			c.Src += part
			continue
		}
		at, _ := strconv.Atoi(part)
		c.Src, c.Args = c.Src+"?", append(c.Args, d.args[at])
	}
	return c
}

// where draws a WHERE of a statement on goods, or "".
func (d *conditionalDraw) where(often int) string {
	if d.r.IntN(4) >= often {
		return ""
	}
	typ := d.typ()
	var terms []string
	if d.r.IntN(3) == 0 {
		terms = append(terms, d.pick("k > 2", "g = 1", "g is not null", "h >= 1", "k <= 5"))
	}
	left := d.signed(typ, d.choice(typ, 2))
	switch d.r.IntN(12) {
	case 0, 1:
		terms = append(terms, left+d.pick(" in (", " not in (")+d.leaf(typ)+", "+d.leaf(typ)+")")
	case 2:
		terms = append(terms, d.pick(left+" = null", "null <> "+left, left+" in (null, "+d.leaf(typ)+")"))
	default:
		terms = append(terms, left+d.pick(" = ", " <> ", " < ", " >= ")+d.leaf(typ))
	}
	if d.r.IntN(4) == 0 {
		terms = append(terms, d.pick("k < 6", "h <> 3", "s is null"))
	}
	return " where " + strings.Join(terms, " and ")
}

// query draws a select from goods, or one without a table.
func (d *conditionalDraw) query() Call {
	if d.r.IntN(10) == 0 {
		d.parameters, d.fallible = true, d.r.IntN(3) == 0
		return d.call("select "+d.choice(d.typ(), 3)+", "+d.choice(d.typ(), 2)+" as n", true)
	}
	d.goods()
	if d.r.IntN(5) == 0 {
		// Columns alone, whose rows and whose errors the WHERE decides.
		return d.call("select "+d.pick("*", "k", "k, g")+" from goods"+d.where(4)+d.pick("", "", " order by k", " order by g, k", " order by k desc limit 3"), true)
	}
	typ := d.typ()
	value := d.signed(typ, d.choice(typ, 3))
	if d.r.IntN(8) == 0 {
		// Values of several types.
		other := d.typ()
		value = "case when " + d.condition(1) + " then " + d.leaf(typ) + " else " + d.leaf(other) + " end"
		if d.r.IntN(2) == 0 {
			value = "coalesce(" + d.pick("g", "r", "s") + ", " + d.leaf(other) + ")"
		}
		return d.call("select k, "+value+" as n from goods"+d.where(1)+d.pick("", " order by k", " order by k desc limit 3"), true)
	}
	src := "select k, " + value + " as n"
	if d.r.IntN(3) == 0 {
		src += ", " + d.choice(d.typ(), 2)
	}
	src += " from goods" + d.where(2)
	limit := d.pick("", "", " limit 3", " limit 1")
	switch d.r.IntN(6) {
	case 0:
		src += " order by n" + d.down() + ", k" + d.down() + limit
	case 1:
		src += " order by g" + d.down() + ", k" + d.down() + limit
	case 2:
		src += " order by k" + d.down() + limit
	}
	return d.call(src, true)
}

// groups draws a select of aggregates.
func (d *conditionalDraw) groups() Call {
	d.goods()
	d.parameters = false
	fallible := d.fallible
	aggregate := func() string {
		return d.pick(
			"sum(case when "+d.condition(1)+" then 1 else 0 end)",
			"sum(iif("+d.condition(1)+", h, 0))",
			"count(nullif("+d.pick("g, 1", "s, 'a'", "h, 0")+"))",
			"count(case when "+d.condition(1)+" then 1 end)",
			"sum("+d.choice("integer", 2)+")",
			d.pick("min", "max")+"("+d.choice(d.typ(), 2)+")",
			"avg("+d.choice(d.pick("integer", "real"), 1)+")",
			"coalesce("+d.pick("sum", "max", "min")+"(g), 0)",
			"case when count(*) > 1 then "+d.pick("sum(h)", "max(g)")+" else 0 end",
			"sum(coalesce(g, r))",
			d.pick("sum(coalesce(r, 0)) + 1", "-sum(coalesce(g, r))", "coalesce(sum(coalesce(g, r)), 0)", "case when sum(coalesce(g, r)) is null then 1 else 0 end"),
		)
	}
	d.fallible = false
	where := d.where(2)
	if d.fallible = fallible && where == ""; d.r.IntN(3) == 0 {
		return d.call("select "+aggregate()+", "+aggregate()+" as n from goods"+where, true)
	}
	if d.r.IntN(5) == 0 {
		// A condition that is a grouping term, again inside a choice.
		d.fallible = false
		key := d.pick("g is null", "s is not null", "g > 0", "h = 2", "g in (0, 1)")
		given := d.pick("case when "+key+" then 1 else 0 end", "iif("+key+" and count(*) > 1, 'some', 'few')", "case when count(*) > 9 then 0 when "+key+" then max(h) end")
		return d.call("select "+given+", "+aggregate()+" as n from goods"+where+" group by "+key+d.pick("", " having case when "+key+" then 1 else 2 end = "+d.pick("1", "2")), true)
	}
	key := d.pick("g", "s", d.until(d.typ(), 2, stmt.Expression.HasColumn), d.until(d.typ(), 2, stmt.Expression.HasColumn), "coalesce(g, 0)")
	// The model of groups by computed terms, or in the order of an aggregate, takes no argument that fails,
	// and no sum that may overflow. Those of a join have it.
	order := d.pick("", " order by "+key+d.down(), " order by n"+d.down()+", "+key)
	ordered := strings.HasPrefix(order, " order by n")
	d.fallible = d.fallible && len(key) == 1 && !ordered
	n := aggregate()
	for ordered && strings.Contains(n, "sum(") && !(strings.HasSuffix(n, " then 1 else 0 end)") && strings.Count(n, " then ") == 1) {
		n = aggregate()
	}
	src := "select " + key + ", " + n + " as n from goods" + where + " group by " + key
	if d.r.IntN(3) == 0 && ordered {
		src += " having " + d.pick("coalesce(max(g), 0) > 0", "case when count(*) > 1 then 1 else 0 end = 1", "nullif(count(*), 1) > 0", "iif(max(h) > 1, max(g), 0) >= 0")
	} else if d.r.IntN(3) == 0 {
		src += " having " + d.pick("coalesce(sum(g), 0) > 0", "sum(coalesce(r, g)) is not null", "case when count(*) > 1 then 1 else 0 end = 1", "nullif(count(*), 1) > 0", "iif(max(h) > 1, max(g), 0) >= 0")
	}
	return d.call(src+order, true)
}

// write draws an update, a delete, an insert, or an upsert.
func (d *conditionalDraw) write() Call {
	d.goods()
	key := func() string { return fmt.Sprint(1 + d.r.IntN(9)) }
	assignment := func(excluded bool) string {
		if excluded {
			for _, typ := range []string{"integer", "real", "text"} {
				for _, c := range d.columns[typ] {
					d.columns[typ] = append(d.columns[typ], "excluded."+c)
				}
			}
			return d.pick("g = coalesce(excluded.g, g)", "h = case when excluded.h > h then excluded.h else h end",
				"g = "+d.pick("case when 1 = 1 and 2 = 2 then excluded.g else g end", "iif("+d.pick("1", "2")+" = 2 and 6 / (1 - 1) = 1, excluded.g, k)"), "g = "+d.choice("integer", 2), "s = "+d.choice("text", 2), "r = "+d.choice("real", 2))
		}
		return d.pick("g = "+d.choice("integer", 2), "g = "+d.choice("integer", 2), "h = "+d.choice("integer", 2), "s = "+d.choice("text", 2), "r = "+d.choice("real", 2), "g = nullif(g, 1)")
	}
	switch d.r.IntN(8) {
	case 0:
		return d.call("delete from goods"+d.where(4), false)
	case 1, 2:
		args := []any{int64(1 + d.r.IntN(9)), []any{int64(0), int64(1), nil}[d.r.IntN(3)], int64(d.r.IntN(4)), []any{0.5, 0.0, nil}[d.r.IntN(3)], []any{"a", "b", nil}[d.r.IntN(3)]}
		return Call{Src: "insert into goods values (?, ?, ?, ?, ?, 'x') on conflict (k) do nothing", Args: args, Supported: true}
	case 3, 4:
		src := "insert into goods values (" + key() + ", " + d.pick("1", "null", "2") + ", " + d.pick("0", "1", "3") + ", " + d.pick("0.5", "null") + ", " + d.pick("'a'", "'c'", "null") + ", null) on conflict (k) do update set " + assignment(true)
		if d.r.IntN(3) == 0 {
			src += " where " + d.pick("coalesce(goods.g, 0) <> 1", "h < 3", "case when goods.s is null then 1 else 0 end = 1")
			src = strings.ReplaceAll(src, "goods.", "")
		}
		return d.call(src, false)
	case 5:
		return d.call("update goods set "+assignment(false)+d.where(3), false)
	}
	src := "update goods set " + assignment(false)
	if d.r.IntN(4) == 0 {
		src += ", t = " + d.choice("text", 2)
	}
	return d.call(src+" where k = "+key(), false)
}

// defaults creates a table whose defaults choose, and puts rows into it that leave them out.
func (d *conditionalDraw) defaults() Call {
	d.fallible = d.r.IntN(4) == 0
	// A default that is NULL whatever it chooses has no type, and s4ql refuses it, as it does one that
	// compares arithmetic of NULL with a value of another type than its other operand.
	value := func(typ string, depth int) string {
		for {
			text := d.choice(typ, depth)
			_, err := stmt.Check("create table t (k int primary key, v " + map[string]string{"integer": "int"}[typ] + map[string]string{"real": "real", "text": "text"}[typ] + " default (" + text + ")) strict, without rowid")
			if err == nil || !strings.Contains(err.Error(), "several types") && !strings.Contains(err.Error(), "DEFAULT of another type") {
				return text
			}
		}
	}
	src := "create table if not exists filled (k int primary key, n int default (" + value("integer", d.r.IntN(3)+1) + "), x real default (" + value("real", 2) + "), s text default (" + value("text", d.r.IntN(3)+1) + ")) strict, without rowid"
	for k := range 2 {
		d.s.queue = append(d.s.queue, Call{Src: fmt.Sprintf("insert into filled (k%v) values (%v%v)", []string{"", ", s"}[k], k+1, []string{"", ", null"}[k]), Supported: true})
	}
	d.s.queue = append(d.s.queue, Call{Src: "select * from filled order by k", Query: true, Supported: true}, Call{Src: "drop table if exists filled", Supported: true})
	return d.call(src, false)
}

// join draws a select from owners and parts.
func (d *conditionalDraw) join() Call {
	d.columns = map[string][]string{"integer": {"x.k", "x.p", "x.h", "y.k", "y.g", "y.h", "y.g"}, "text": {"x.s", "y.s"}}
	d.fallible = d.r.IntN(4) == 0
	typ := d.pick("integer", "integer", "text")
	condition := func() string {
		left := d.choice(typ, 2)
		return left + d.pick(" = ", " <> ", " < ", " >= ") + d.leaf(typ)
	}
	src := " from owners as x " + d.pick("left join", "left join", "join") + " parts as y on " + d.pick("y.k = x.p", "y.g = x.p", "y.k = x.k")
	if d.r.IntN(2) == 0 {
		src += " and " + condition()
	}
	if d.r.IntN(3) == 0 {
		src += " where " + condition()
	}
	switch d.r.IntN(5) {
	case 0:
		key := d.pick("x.p", "coalesce(y.g, 0)", d.until("integer", 2, stmt.Expression.HasColumn))
		src += " group by " + key
		if d.r.IntN(3) == 0 {
			src += " having " + d.pick("coalesce(sum(y.h), 0) >= 0", "case when count(y.k) > 0 then 1 else 0 end = 1")
		}
		return d.call("select "+key+", sum(case when y.k is null then 1 else 0 end), "+d.pick("sum(coalesce(y.g, 0))", "count(nullif(y.g, x.p))")+src, true)
	case 1:
		return d.call("select sum(iif(y.g is null, 1, 0)), count(coalesce(y.s, x.s))"+src, true)
	case 2:
		return d.call("select x.k, y.k, "+d.choice(typ, 2)+" as n"+src+" order by n"+d.down()+", x.k, y.k"+d.pick("", " limit 3"), true)
	}
	return d.call("select x.k, y.k, "+d.choice(typ, 3)+src, true)
}

// refused draws a statement that s4ql refuses, whose advice the next call follows.
func (d *conditionalDraw) refused() Call {
	const oneType = "write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"
	// Statements that s4ql refuses with an advice, each with one that follows it.
	refusals := []struct {
		why, src, advice, follows string
		// supported is the [Call.Supported] of src: set where [stmt.Check] takes it, and the types of its
		// columns are why it is refused.
		supported bool
	}{
		{"a condition as a value", "select k, coalesce(g = 1, 0) from goods", "write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END",
			"select k, coalesce(case when g = 1 then 1 when g <> 1 then 0 end, 0) from goods", false},
		{"OR in CASE", "select k, case when g = 1 or h = 2 then 'y' else 'n' end from goods", "write a WHEN for each side, with the same THEN",
			"select k, case when g = 1 then 'y' when h = 2 then 'y' else 'n' end from goods", false},
		{"NOT in CASE", "select k, iif(not h = 2, 1, 0) from goods", "write the opposite condition, such as <> for =", "select k, iif(h <> 2, 1, 0) from goods", false},
		{"BETWEEN in CASE", "select k, iif(h between 1 and 2, 1, 0) from goods", "write >= and <= with AND", "select k, iif(h >= 1 and h <= 2, 1, 0) from goods", false},
		{"NOT BETWEEN in CASE", "select k, iif(h not between 1 and 2, 1, 0) from goods", "write a WHEN with < and a WHEN with >, with the same THEN",
			"select k, case when h < 1 then 1 when h > 2 then 1 else 0 end from goods", false},
		{"a literal before IS in CASE", "select k, iif(1 is not null and g = 1, 1, 0) from goods", "write 1 = 1 if it is true, or 1 = 0 if it is false",
			"select k, iif(1 = 1 and g = 1, 1, 0) from goods", false},
		{"a condition without a comparison", "select k, iif(g, 1, 0) from goods", "write <> 0 after an integer", "select k, iif(g <> 0, 1, 0) from goods", false},
		{"a condition beside the operand of CASE", "select k, case g when g > 1 then 1 else 0 end from goods", "write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END",
			"select k, case g when case when g > 1 then 1 when g <= 1 then 0 end then 1 else 0 end from goods", false},
		{"a subquery in a function", "select k, coalesce(g, (select count(*) from goods where k = 0)) from goods", "run it on its own and pass its value as an argument",
			"select k, coalesce(g, 0) from goods", false},
		{"several types in ORDER BY", "select k, coalesce(r, 0) as n from goods order by n, k", oneType, "select k, coalesce(r, 0.0) as n from goods order by n, k", true},
		{"several types in GROUP BY", "select count(*) from goods group by coalesce(r, 0)", oneType, "select count(*) from goods group by coalesce(r, 0.0)", true},
		{"several types in WHERE", "select k from goods where coalesce(r, 0) > 0.0", oneType, "select k from goods where coalesce(r, 0.0) > 0.0", true},
		{"several types beside NULL", "select k from goods where coalesce(r, 0) = null", oneType, "select k from goods where coalesce(r, 0.0) = null", true},
		{"several types in max", "select max(coalesce(r, 0)) from goods", oneType, "select max(coalesce(r, 0.0)) from goods", true},
		{"several types in SET", "update goods set r = coalesce(r, 0) where k = 2", oneType, "update goods set r = coalesce(r, 0.0) where k = 2", true},
	}
	c := refusals[d.r.IntN(len(refusals))]
	query := strings.HasPrefix(c.src, "select")
	d.s.queue = append(d.s.queue, Call{Src: c.follows, Query: query, Supported: true, Follows: c.why})
	return Call{Src: c.src, Query: query, Supported: c.supported, Refusal: c.why, Advice: c.advice}
}
