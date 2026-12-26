package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// answerSequence draws the calls of [Profile.BodyAnswers]: selects over a common table expression or a subquery
// in FROM whose columns fail for some rows of the table marks, writes to it, and its setup again now and then. The
// column v holds the smallest integer, which abs fails for, zeros, and NULL.
type answerSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	queue   []Call
}

// newAnswerSequence draws the rows and the indexes of the table.
func newAnswerSequence(r Rand) *answerSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &answerSequence{setup: []string{"create table if not exists marks (k int primary key, g int, v int, w int not null) strict, without rowid"}}
	index := func(name, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on marks (%v)", name, columns))
		s.indexes = append(s.indexes, name)
	}
	index("marks_g", pick("g", "g, w", "g desc, k desc"))
	if r.IntN(2) == 0 {
		index("marks_w", pick("w", "w desc, g"))
	}
	for k := range 5 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into marks values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "3", "null"), literalOf(answerValue(r)), 1+r.IntN(6)))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// smallest is the smallest integer, which has no absolute value.
const smallest = -1 << 63

// answerValue draws a value of the column v.
func answerValue(r Rand) any {
	switch n := r.IntN(20); {
	case n < 2:
		return int64(smallest)
	case n < 4:
		return int64(0)
	case n < 7:
		return nil
	}
	return int64(1 + r.IntN(7))
}

func literalOf(v any) string {
	switch v {
	case nil:
		return "null"
	case int64(smallest):
		return "-9223372036854775807 - 1"
	}
	return fmt.Sprint(v)
}

// next call: one of the queue, a select, a write, or the setup.
func (s *answerSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch n := r.IntN(24); {
	case n == 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case n < 5:
		return s.write(r)
	case n < 9:
		return newDrawsDraw(r)
	case n < 14:
		return newAnswerDraw(r, true).groups()
	}
	return newAnswerDraw(r, false).rows()
}

// write draws a write that changes which rows fail.
func (s *answerSequence) write(r Rand) Call {
	key := int64(1 + r.IntN(9))
	c := Call{Supported: true}
	switch r.IntN(5) {
	case 0:
		c.Src, c.Args = "insert into marks values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, int64(1 + r.IntN(3)), answerValue(r), int64(1 + r.IntN(6))}
	case 1:
		c.Src, c.Args = "delete from marks where k = ?", []any{key}
	default:
		c.Src, c.Args = "insert into marks values (?, ?, ?, ?) on conflict (k) do update set v = excluded.v", []any{key, int64(1 + r.IntN(3)), answerValue(r), int64(1 + r.IntN(6))}
	}
	return c
}

// answerDraw is a select over a body as it is drawn.
type answerDraw struct {
	r Rand
	// with are the common table expressions, and from what the outermost select reads.
	with []joinTerm
	from joinTerm
	// written is the value of the column b as the select around the body can write it, or "".
	written string
}

func (d *answerDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *answerDraw) one(n int) bool { return d.r.IntN(n) == 0 }

// computed draws the value of a column of a body: most fail for a row of the table. One that can be a term of
// GROUP BY has no parameter, which could be a real.
func (d *answerDraw) computed(grouped bool) joinTerm {
	switch d.r.IntN(12) {
	case 0, 1, 2, 3:
		return joinTerm{text: "abs(v)"}
	case 4, 5, 6:
		return joinTerm{text: "6 / v"}
	case 7:
		return joinTerm{text: "v - 1"}
	case 8:
		if grouped {
			return joinTerm{text: "v + 2"}
		}
		return joinTerm{text: "v + ?", args: []any{int64(d.r.IntN(3))}}
	case 9:
		return joinTerm{text: "abs(v) + w"}
	case 10:
		return joinTerm{text: "coalesce(v, w)"}
	}
	return joinTerm{text: "w * 2"}
}

// newAnswerDraw draws a body with the columns k, g, w, a, and b, of which the last two are computed.
func newAnswerDraw(r Rand, grouped bool) *answerDraw {
	d := &answerDraw{r: r}
	a, b := d.computed(grouped), d.computed(grouped)
	if d.one(6) {
		b = a
	}
	if grouped && d.one(2) {
		d.written = d.pick("k + 1", "cast(k as int)")
		a, b = joinTerm{text: d.pick("abs(v)", "6 / abs(v)")}, joinTerm{text: d.written}
	}
	body := joinTerm{text: "select k, g, w, " + a.text + " as a, " + b.text + " as b from marks", args: append(slices.Clone(a.args), b.args...)}
	if d.one(5) {
		body.text += d.pick(" where w > 2", " where v is not null", " where k <> 1", " where v <> 0")
	}
	if !grouped && d.one(6) {
		// The second table has at most one row for one of the first.
		body = joinTerm{text: "select m.k as k, m.g as g, m.w as w, " + d.pick("abs(m.v)", "6 / m.v", "abs(o.v)") + " as a, " + d.pick("abs(o.v)", "6 / o.v", "abs(m.v) + o.w") + " as b from marks as m " + d.pick("join", "left join") + " marks as o on o.k = m." + d.pick("g", "w") + d.pick("", " where m.w > 2", " where m.k <> 1")}
	}
	d.reads(body)
	if d.one(5) {
		// A body of a body, whose columns alone are those that a select around it names.
		d.reads(joinTerm{text: "select k, g, w, " + d.pick("coalesce(k, a)", "abs(a)", "a", "b") + " as a, " + d.pick("coalesce(w, b)", "a", "b", "w + 1") + " as b from " + d.from.text, args: d.from.args})
	}
	return d
}

// reads has the next select read the body, as a common table expression or as a subquery.
func (d *answerDraw) reads(body joinTerm) {
	name := fmt.Sprint("x", len(d.with)+1)
	switch d.r.IntN(4) {
	case 0:
		d.from = joinTerm{text: "(" + body.text + ")", args: body.args}
		return
	case 1:
		d.from = joinTerm{text: "(" + body.text + ") as " + name, args: body.args}
		return
	}
	d.with = append(d.with, joinTerm{text: name + " as (" + body.text + ")", args: body.args})
	d.from = joinTerm{text: fmt.Sprint("x", len(d.with))}
}

// guarded draws an expression that reads a computed column for some rows, or for none.
func (d *answerDraw) guarded() string {
	c := d.pick("a", "a", "b")
	return d.pick("coalesce(k, "+c+")", "coalesce(k, "+c+")", "coalesce(g, "+c+")", "iif(k > 3, k, "+c+")", "case when k < 3 then "+c+" else 0 end", "nullif("+c+", 1)", "coalesce(k, a, b)", c+" + 1")
}

// call writes the select with the head before its FROM and the tail after it, as it is or as the body of a
// select that reads its rows.
func (d *answerDraw) call(head, tail string) Call {
	c := Call{Query: true, Supported: true, Carries: true}
	for i, t := range d.with {
		c.Src += []string{"with ", ", "}[min(i, 1)] + t.text
		c.Args = append(c.Args, t.args...)
	}
	if d.with != nil {
		c.Src += " "
	}
	c.Src += head + " from " + d.from.text + tail
	c.Args = append(c.Args, d.from.args...)
	return c
}

// rows draws a select that gives the rows of the body.
func (d *answerDraw) rows() Call {
	list := []string{"k"}
	add := func(e string) string {
		name := fmt.Sprint("c", len(list))
		list = append(list, e+" as "+name)
		return name
	}
	named := ""
	switch n := d.r.IntN(10); {
	case n < 6:
		named = add(d.guarded())
	case n < 8:
		list = append(list, d.pick("a", "b"))
	case n == 8:
		// Neither of the two is named, but in a window alone.
	default:
		list = append(list, "a")
		add(d.guarded())
	}
	number := ""
	numbered := func() {
		number = add("row_number() over (" + d.pick("", "partition by g ", "partition by w ", "partition by "+d.guarded()+" ") + "order by " + d.pick("", "w, ", "g desc, ", "cast(w as int), ") + "k)")
	}
	switch n := d.r.IntN(12); {
	case n < 6:
		add("count(*) over ()")
	case n < 8:
		numbered()
	case n < 9:
		add("count(*) over ()")
		numbered()
	case n < 11:
		// SQLite computes the terms of each window but the last for the next one.
		numbered()
		if last := list[len(list)-1]; strings.Contains(last, " as int)") {
			// SQLite compares the type of a CAST by its text, so this is another window.
			before, _, _ := strings.Cut(last, " as c")
			add(strings.Replace(before, " as int)", d.pick(" as integer)", " as int)"), 1))
		} else if d.one(2) {
			numbered()
		} else {
			add("count(*) over ()")
		}
	}
	tail := ""
	if d.one(3) {
		tail = d.pick(" where k > 3", " where w > 3", " where g is not null", " where k <> 2", " where k > 90", " where a > 1", " where g = 1 or w > 4")
	}
	limit := d.pick("", " limit 1", " limit 2", " limit 3", " limit 0")
	if !strings.Contains(strings.Join(list, ", "), " over (") {
		// SQLite can compute the values of a row that the LIMIT leaves out, and s4ql computes none of them.
		limit = ""
	}
	switch n := d.r.IntN(10); {
	case n < 4:
	case n < 6:
		tail += " order by k" + d.pick("", " desc") + limit
	case n < 8:
		tail += " order by " + d.pick("a", "b") + d.pick("", " desc") + ", k" + limit
	case n == 8 && named != "":
		tail += " order by " + named + ", k" + limit
	case number != "":
		tail += " order by " + number + ", k" + limit
	}
	return d.call("select "+strings.Join(list, ", "), tail)
}

// groups draws a select that gives groups of the rows of the body, whose list names a column of the body beside
// the terms of GROUP BY.
func (d *answerDraw) groups() Call {
	term := d.pick("coalesce(g, a)", "coalesce(g, a)", "coalesce(w, a)", "coalesce(g, w, b)", "iif(k > 3, 1, a)")
	list := []string{term + " as c"}
	if d.one(5) {
		// The term names a column that is computed for each row, and the list names none.
		list = []string{"g"}
		term = "g, " + term
	} else {
		term = d.pick("c", "1")
	}
	if d.written != "" && !d.one(4) {
		// SQLite keeps the value of b apart from the same expression in the list, so the last of them decides the row.
		list = append(list, "min("+d.pick(d.written, d.written, "b", "cast(k as integer)")+")", "max(k)", "min(b)")
	} else {
		list = append(list, d.aggregates()...)
	}
	if !d.one(6) {
		list = append(list, "count(*) over () as n")
	}
	tail := d.pick("", "", "", " where k > 2", " where w > 2") + " group by " + term
	tail += d.pick("", "", "", " having max(k) > 4", " having count(*) > 1", " having min(k) < 3")
	if d.one(3) && len(term) == 1 {
		tail += " order by c" + d.pick("", " desc") + d.pick("", " limit 1", " limit 2")
	}
	return d.call("select "+strings.Join(list, ", "), tail)
}

// aggregates draws one or two calls of aggregates, with no two alike.
func (d *answerDraw) aggregates() []string {
	list := []string{d.pick("min(k)", "min(k)", "max(k)", "max(k)", "min(w)", "count(*)"), d.pick("", "", "count(w)", "sum(w)", "max(k)", "count(coalesce(k, b))")}
	return slices.DeleteFunc(slices.Compact(list), func(e string) bool { return e == "" })
}

// newDrawsDraw draws a select with two aggregates of randomblob over the columns a and b of a body. Its rows
// show what they drew by its length, and by whether the two are equal.
func newDrawsDraw(r Rand) Call {
	d := &answerDraw{r: r}
	a := d.pick("k", "k", "w", "k + 1", "3")
	b := d.pick(a, a, a, "k", "w", "1 + k", "k + 1", "4")
	body := "select " + a + " as a, " + b + " as b, k as c, g from marks"
	switch d.r.IntN(12) {
	case 0:
		body = "select distinct " + strings.TrimPrefix(body, "select ")
	case 1:
		body += " order by k limit 4"
	case 2:
		body = "select max(k) as a, max(k) as b, max(w) as c, g from marks group by g"
	case 3:
		body += " union all " + body
	case 4:
		body = strings.Replace(body, ", g from", ", g, count(*) over () as n from", 1)
	case 5, 6:
		body += d.pick(" where w > 2", " where k > 90")
	}
	d.reads(joinTerm{text: body})
	if d.one(4) {
		d.reads(joinTerm{text: "select " + d.pick("a, b", "b as a, a as b", "a, a as b", "a + 1 as a, b + 1 as b") + ", c, g from " + d.from.text})
	}
	f, g := d.pick("min", "min", "max", "count(distinct"), ""
	if g = f; d.one(4) {
		g = d.pick("min", "max")
	}
	aggregate := func(f, column string) string {
		if strings.HasSuffix(f, "distinct") {
			return f + " randomblob(" + column + "))"
		}
		return f + "(randomblob(" + column + "))"
	}
	of := "a"
	if d.one(6) {
		// The same expression as a column of the body can have, which is another one for SQLite.
		of = "c + 1"
	}
	x, y := aggregate(f, of), aggregate(g, "b")
	if (f == "min" || f == "max") && (g == "min" || g == "max") {
		if d.one(3) {
			x, y = "length("+x+")", "length("+y+")"
		} else if d.one(2) {
			x, y = x+" = "+y, "count(*)"
		} else {
			x, y = "hex("+x+")", "hex("+y+")"
		}
	}
	list, tail := x+", "+y, ""
	forms := 6
	if f != g && !strings.HasPrefix(f, "m") {
		// A number and a blob are not compared.
		forms = 5
	}
	switch d.r.IntN(forms) {
	case 0:
		list, tail = "g, "+list, " group by g"
	case 5:
		list, tail = "g", " group by g having "+x+" <= "+y
		if y == "count(*)" {
			tail = " group by g having " + x
		}
	}
	c := d.call("select "+list, tail)
	c.Carries, c.Draws = false, true
	if s, err := stmt.Check(c.Src); err == nil {
		if sel, ok := s.(*stmt.Select); ok && SharesDraw(sel) >= 0 {
			c.Supported, c.Refusal = false, "two aggregates of randomblob that SQLite computes once"
			c.Advice = "duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names"
		}
	}
	return c
}

// SharesDraw gives the offset of the first aggregate with randomblob of the select q that SQLite computes with
// an earlier one, since the two are equal once the values of the bodies of q stand in place of their names, or -1. SQLite
// writes a body so into the select around it unless the body has no table, DISTINCT, GROUP BY, an aggregate, a
// window function, or a LIMIT, or is a compound.
func SharesDraw(q *stmt.Select) int {
	if q.Body == nil {
		return -1
	}
	from := writtenColumns(q.Body)
	var seen []stmt.Expression
	for _, e := range aggregatesOf(q, func(stmt.Aggregate) bool { return true }) {
		if !drawsRandom(e) {
			continue
		}
		w := writtenBy(e, from)
		if slices.ContainsFunc(seen, w.Same) {
			return e.Span.Start
		}
		seen = append(seen, w)
	}
	return -1
}

func drawsRandom(e stmt.Expression) bool {
	return e.Function == stmt.FuncRandomblob || slices.ContainsFunc(e.Operands, drawsRandom)
}

// writtenColumns gives the value that SQLite writes for each name of the body b, or none if it runs b alone.
func writtenColumns(b *stmt.Body) map[string]stmt.Expression {
	s := b.Select
	if !s.HasTable() && s.Body == nil || s.Compound || s.Distinct || s.Limited() || s.GroupBy != nil || s.HasAggregate() || HasWindow(s) {
		return nil
	}
	var from map[string]stmt.Expression
	if s.Body != nil {
		from = writtenColumns(s.Body)
	}
	columns := map[string]stmt.Expression{}
	results := s.Results
	for _, n := range s.Columns {
		results = append(results, stmt.ResultColumn{Column: n})
	}
	for i, r := range results {
		name, e := r.Text, r.Value.Expression
		switch {
		case r.Column.Raw != "":
			name, e = r.Column.Value, stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column}
		case r.Value.Parameter > 0:
			e = stmt.Expression{Kind: stmt.ExprParameter, Parameter: r.Value.Parameter}
		case !e.Present():
			e = stmt.Expression{Kind: stmt.ExprValue, Value: r.Value.Value, Spelling: r.Value.Spelling}
		}
		if r.Alias.Raw != "" {
			name = r.Alias.Value
		}
		if b.Columns != nil {
			name = b.Columns[i].Value
		}
		columns[asciiFold(name)] = writtenBy(e, from)
	}
	return columns
}

// writtenBy gives e with the values from in place of the names of its columns.
func writtenBy(e stmt.Expression, from map[string]stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		if v, ok := from[asciiFold(e.Column.Value)]; ok && v.Present() {
			// SQLite marks a value that is no column, so that it is not the same expression written around the body.
			v.FromBody = v.Kind != stmt.ExprColumn
			return v
		}
		return e
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = writtenBy(o, from)
	}
	return e
}

// CountAnswer counts under kinds what the select q of a call that [Call.Carries] reached: where it names the
// computed columns a and b of its body, whether it has a window function, and the start of the error err that it gave, or "".
func CountAnswer(q *stmt.Select, err string, count func(kind string)) {
	var named func(e stmt.Expression) bool
	named = func(e stmt.Expression) bool {
		if e.Kind == stmt.ExprAggregate || e.Kind == stmt.ExprWindow {
			return false
		}
		return e.Column.Value == "a" || e.Column.Value == "b" || slices.ContainsFunc(e.Operands, named)
	}
	where := "no computed column"
	for _, o := range q.OrderBy {
		if o.Name.Value == "a" || o.Name.Value == "b" {
			where = "one in the ORDER BY"
		}
	}
	results := q.Results
	for _, n := range q.Columns {
		results = append(results, stmt.ResultColumn{Column: n})
	}
	for _, r := range results {
		switch {
		case named(r.Value.Expression):
			where = "one inside an expression"
		case r.Column.Value == "a" || r.Column.Value == "b":
			where = "one alone in the list"
		default:
			continue
		}
		break
	}
	for _, w := range windowsAround(q) {
		if where == "no computed column" && slices.ContainsFunc(w.Operands, named) {
			where = "one in a window around another"
		}
	}
	over := " of each row"
	if q.GroupBy != nil {
		over = " of each group"
	}
	form := where + over
	if !HasWindow(q) {
		form += " without a window function"
	}
	failure, _, _ := strings.Cut(err, " in ")
	failure, _, _ = strings.Cut(failure, " (at ")
	if failure == "" {
		failure = "no error"
	}
	count("computed columns: " + form + ": " + failure)
	if HasWindow(q) && q.Limited() {
		count("computed columns under a LIMIT: " + failure)
	}
	if HasWindow(q) && q.Having != nil {
		count("computed columns under a HAVING: " + failure)
	}
}
