package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// What a name or a position in ORDER BY and GROUP BY stands for depends on the tables of a select where
// the select list has a * or GROUP BY names an alias. The functions here say it by SQLite's rules.

// resultName is a column of the rows of a select: its name, folded, if it has an alias or a * gives it,
// and either the column of the * or the number, from 1, of its result column.
type resultName struct {
	name   string
	column stmt.Name
	result int
}

// refs gives the names by which the select q refers to its tables.
func refs(q *stmt.Select) []stmt.Name {
	var names []stmt.Name
	for _, table := range append([]stmt.Join{{Table: q.Table, Alias: q.Alias}}, q.Joins...) {
		if table.Alias.Raw != "" {
			table.Table = table.Alias
		}
		names = append(names, table.Table)
	}
	return names
}

// ColumnsOf the tables of a select, for [Named] and [NameKinds].
func ColumnsOf(tables []JoinTable) [][]TableColumn {
	columns := make([][]TableColumn, len(tables))
	for i, t := range tables {
		columns[i] = t.Columns
	}
	return columns
}

// tablesWith gives how many of the tables have a column of the name n.
func tablesWith(tables [][]TableColumn, n stmt.Name) int {
	with := 0
	for _, t := range tables {
		if ColumnOf(t, n) >= 0 {
			with++
		}
	}
	return with
}

// resultNames of the select q of the tables, each given by its columns.
func resultNames(q *stmt.Select, tables [][]TableColumn) []resultName {
	results := q.Results
	if results == nil && q.Columns == nil {
		results = []stmt.ResultColumn{{Star: true}}
	}
	var names []resultName
	for i, r := range results {
		if !r.Star {
			n := resultName{result: i + 1}
			if r.Alias.Raw != "" {
				n.name = r.Alias.Fold()
			}
			names = append(names, n)
			continue
		}
		for side, columns := range tables {
			ref := refs(q)[side]
			if r.StarTable.Raw != "" && r.StarTable.Fold() != ref.Fold() {
				continue
			}
			for _, c := range columns {
				names = append(names, resultName{name: asciiFold(c.Name), column: stmt.Name{Raw: Quote(c.Name), Value: c.Name, Qualifier: ref.Value}})
			}
		}
	}
	return names
}

// Named gives the select q, which SQLite prepares, of the tables, each given by its columns in the order
// of the text, with the terms of ORDER BY and GROUP BY resolved: a position after a *, a name of
// ORDER BY without a table, an alias in GROUP BY, and the grouping term of each term of ORDER BY. A position before a * is as the statement pass has it.
// An alias of a value that is the same for every row stays, since s4ql refuses it.
func Named(q *stmt.Select, tables ...[]TableColumn) *stmt.Select {
	if !q.AliasedGroups() && len(q.OrderBy) == 0 {
		return q
	}
	named := *q
	if len(q.OrderBy) > 0 {
		names := resultNames(q, tables)
		named.OrderBy = slices.Clone(q.OrderBy)
		for i, o := range q.OrderBy {
			at := o.Position - 1
			if o.Position == 0 {
				if o.Expression.Present() || o.Name.Qualifier != "" || o.Result > 0 && (o.Name.Raw == "" || o.Name.Raw[0] >= '0' && o.Name.Raw[0] <= '9') {
					// The position of a result column before the first *, or a term of a [BodyModel].
					continue
				}
				at = slices.IndexFunc(names, func(n resultName) bool { return n.name == o.Name.Fold() })
			}
			if at < 0 || at >= len(names) {
				continue
			}
			o.Position, o.Result = 0, names[at].result
			if o.Result == 0 {
				offset := o.Name.Offset
				o.Name = names[at].column
				o.Name.Offset = offset
			}
			named.OrderBy[i] = o
		}
	}
	if q.GroupBy != nil {
		named.GroupBy = slices.Clone(q.GroupBy)
		for i, e := range q.GroupBy {
			if e.Kind != stmt.ExprColumn || e.Column.Qualifier != "" || tablesWith(tables, e.Column) > 0 {
				continue
			}
			k := slices.IndexFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == e.Column.Fold() })
			if k < 0 {
				continue
			}
			if value := resultValue(q.Results[k]); value.HasColumn() {
				named.GroupBy[i] = value
			}
		}
		named.OrderBy = slices.Clone(named.OrderBy)
		for i, o := range named.OrderBy {
			value := o.Expression
			switch {
			case value.Present():
			case o.Result > 0:
				value = resultValue(q.Results[o.Result-1])
			default:
				value = stmt.Expression{Kind: stmt.ExprColumn, Column: o.Name}
			}
			named.OrderBy[i].Group = 1 + slices.IndexFunc(named.GroupBy, func(e stmt.Expression) bool {
				return located(q, value, tables...).Equal(located(q, e, tables...))
			})
		}
	}
	return &named
}

// resultValue gives the value of the result column r as an expression, or none for a literal and a
// parameter.
func resultValue(r stmt.ResultColumn) stmt.Expression {
	if r.Column.Raw == "" {
		return r.Value.Expression
	}
	return stmt.Expression{Kind: stmt.ExprColumn, Column: r.Column, Span: stmt.Span{Start: r.Column.Offset, End: r.Column.Offset + len(r.Column.Raw)}}
}

// located gives the expression e with each column written with its table.
func located(q *stmt.Select, e stmt.Expression, tables ...[]TableColumn) stmt.Expression {
	if e.Kind == stmt.ExprColumn && e.Column.Qualifier == "" {
		side := slices.IndexFunc(tables, func(t []TableColumn) bool { return ColumnOf(t, e.Column) >= 0 })
		e.Column.Qualifier = refs(q)[max(side, 0)].Value
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = located(q, o, tables...)
	}
	return e
}

// textClause is a clause of the text of a select, with the offset of its first word.
type textClause struct {
	name  string
	start int
	// terms are those of GROUP BY and of ORDER BY, each the tokens before its direction.
	terms [][]token.Token
}

// clausesOf the first select of src, in the order of the text, without those of its subqueries.
func clausesOf(src string) []textClause {
	var clauses []textClause
	names := map[token.Kind]string{token.Select: "the select list", token.On: "ON", token.Where: "WHERE", token.Group: "GROUP BY", token.Having: "HAVING", token.Order: "ORDER BY", token.Limit: "LIMIT"}
	depth := 0
	for _, t := range token.Tokens(src) {
		switch t.Kind {
		case token.LP:
			depth++
		case token.RP:
			depth--
		}
		if name := names[t.Kind]; depth == 0 && name != "" {
			clauses = append(clauses, textClause{name: name, start: t.Offset, terms: [][]token.Token{nil}})
			continue
		}
		if len(clauses) == 0 || t.Kind == token.By || t.Kind == token.Space || t.Kind == token.Comment {
			continue
		}
		c := &clauses[len(clauses)-1]
		switch {
		case depth == 0 && t.Kind == token.Comma:
			c.terms = append(c.terms, nil)
		case depth == 0 && (t.Kind == token.Asc || t.Kind == token.Desc):
		default:
			last := len(c.terms) - 1
			c.terms[last] = append(c.terms[last], t)
		}
	}
	return clauses
}

// NameKinds says what the ORDER BY and the GROUP BY of the select q of src, which ran, of the tables,
// each given by its columns, reach of names and positions.
func NameKinds(src string, q *stmt.Select, tables ...[]TableColumn) []string {
	var kinds []string
	named := Named(q, tables...)
	names := resultNames(q, tables)
	starAt := slices.IndexFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Star })
	columns := func(n stmt.Name) int { return tablesWith(tables, n) }
	for _, c := range clausesOf(src) {
		if c.name != "GROUP BY" && c.name != "ORDER BY" {
			continue
		}
		for i, term := range c.terms {
			if len(term) != 1 {
				continue
			}
			if term[0].Kind == token.Integer {
				kind := c.name + " a position"
				switch {
				case c.name == "GROUP BY":
					if named.GroupBy[i].Kind != stmt.ExprColumn {
						kind += " of an expression"
					}
				case named.OrderBy[i].Result == 0 && q.Columns == nil:
					kind += " of a column of *"
				case starAt >= 0 && named.OrderBy[i].Result > starAt+1:
					kind += " after *"
				case named.OrderBy[i].Result > 0 && named.Results[named.OrderBy[i].Result-1].Column.Raw == "":
					kind += " of an expression"
				}
				kinds = append(kinds, kind)
				continue
			}
			name := stmt.Name{Value: strings.Trim(term[0].Text(src), `"`)}
			var given []resultName
			for _, n := range names {
				if n.name == name.Fold() {
					given = append(given, n)
				}
			}
			own := func(n resultName) bool {
				// The result column is the column of its name.
				return n.result == 0 || q.Results[n.result-1].Column.Fold() == name.Fold()
			}
			switch {
			case len(given) == 0 && columns(name) == 1 && len(tables) > 1:
				kinds = append(kinds, c.name+" a bare column of one table")
			case len(given) == 0:
			case c.name == "GROUP BY" && columns(name) == 0:
				kinds = append(kinds, c.name+" an alias")
			case c.name == "GROUP BY" && !own(given[0]):
				kinds = append(kinds, c.name+" a column before an alias")
			case c.name == "ORDER BY" && given[0].result == 0 && len(given) > 1:
				kinds = append(kinds, c.name+" a column of * before an alias")
			case c.name == "ORDER BY" && given[0].result > starAt+1 && starAt >= 0:
				kinds = append(kinds, c.name+" an alias after *")
			case c.name == "ORDER BY" && columns(name) > 0 && !own(given[0]):
				kinds = append(kinds, c.name+" an alias before a column")
			}
		}
	}
	return append(kinds, spellingKinds(q, named, tables...)...)
}

// spellingKinds says in which clauses of the select q, of the tables, a term of GROUP BY stands with another
// writing of its columns: one with its table that GROUP BY writes without, or the other way around. named is
// what [Named] gives for q.
func spellingKinds(q, named *stmt.Select, tables ...[]TableColumn) []string {
	var other func(e stmt.Expression) bool // Whether e or a part of it is a term of GROUP BY in another writing.
	other = func(e stmt.Expression) bool {
		return slices.ContainsFunc(named.GroupBy, func(term stmt.Expression) bool {
			return !e.Equal(term) && located(q, e, tables...).Equal(located(q, term, tables...))
		}) || e.Kind != stmt.ExprAggregate && slices.ContainsFunc(e.Operands, other)
	}
	var results, order []stmt.Expression
	for _, r := range q.Results {
		if !r.Star {
			results = append(results, resultValue(r))
		}
	}
	for _, o := range q.OrderBy {
		if o.Expression.Present() {
			order = append(order, o.Expression)
		} else if o.Result == 0 && o.Position == 0 {
			order = append(order, stmt.Expression{Kind: stmt.ExprColumn, Column: o.Name})
		}
	}
	of := " for one table"
	if len(tables) > 1 {
		of = " for a join"
	}
	var kinds []string
	for _, c := range []struct {
		name string
		es   []stmt.Expression
	}{{"the select list", results}, {"HAVING", q.Having}, {"ORDER BY", order}} {
		if slices.ContainsFunc(c.es, other) {
			kinds = append(kinds, c.name+" a grouping term in another writing"+of)
		}
	}
	return kinds
}

// NameErrorKind says what the error message of SQLite, at the offset of the text src, that comes before the
// select runs, reaches of names and positions, or gives "".
func NameErrorKind(src, message string, offset int) string {
	what := ""
	switch {
	case strings.Contains(message, "ambiguous column name"):
		what = "an ambiguous name"
	case strings.Contains(message, "no such column"):
		what = "a missing name"
	case strings.Contains(message, "BY term out of range"):
		return "error: a position out of range in " + strings.Fields(message[strings.Index(message, " term")-8:])[0] + " BY"
	case strings.Contains(message, "not allowed in the GROUP BY"):
		return "error: an aggregate in GROUP BY"
	default:
		return ""
	}
	in := "the select list"
	if offset < 0 {
		// SQLite keeps no offset for the names of ON alone.
		in = "ON"
	}
	for _, c := range clausesOf(src) {
		if c.start <= offset {
			in = c.name
		}
	}
	return "error: " + what + " in " + in
}

// aliasedGroupRefusal gives s4ql's "not supported" for the term name of the GROUP BY of the select q, an alias
// that is no column of its table, of a value that is the same for every row, or of a call of randomblob.
func aliasedGroupRefusal(q *stmt.Select, name stmt.Name) []string {
	k := slices.IndexFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == name.Fold() })
	if k < 0 || q.Results[k].Column.Raw != "" {
		return nil
	}
	what := "value in GROUP BY; "
	const one = "leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING"
	var single func(e stmt.Expression) bool // Whether a column of e is in no aggregate.
	single = func(e stmt.Expression) bool {
		return e.Kind == stmt.ExprColumn || e.Kind != stmt.ExprAggregate && slices.ContainsFunc(e.Operands, single)
	}
	switch e := q.Results[k].Value.Expression; {
	case e.HasAggregate():
		return nil
	case e.Random():
		what = "randomblob in GROUP BY; group the rows in the application"
	case e.HasColumn():
		return nil
	case len(q.GroupBy) > 1:
		what += "leave out the term, which groups nothing"
	case q.Having != nil, slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool {
		return r.Star || r.Column.Raw != "" || single(r.Value.Expression)
	}):
		what += "read the rows of the group in a statement of their own, and compute it in the application"
	case slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.HasAggregate() }):
		what += one
	default:
		what += "add count(*) to the select list, " + one
	}
	return []string{fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, name.Offset)}
}

// namedGroups draws selects of the table batches of [groupSequence] whose GROUP BY and ORDER BY name
// their terms by the alias and by the position of a result column, among them aliases that are other
// columns of the table, which GROUP BY passes over and ORDER BY does not, and SQLite's errors.
func namedGroups(r Rand) []Call {
	var calls []Call
	choose := func(options ...string) string { return options[r.IntN(len(options))] }
	dir := func() string { return choose("", " asc", " desc", " desc") }
	add := func(src string) {
		calls = append(calls, Call{Src: src, Query: true, Supported: true, Names: true})
	}
	limit := func(total bool) string {
		if !total || r.IntN(3) > 0 {
			return ""
		}
		return fmt.Sprint(" limit ", r.IntN(4))
	}
	where := func() string { return choose("", "", " where k >= 3", " where g >= 1", " where v >= -2") }
	having := func() string { return choose("", "", "", " having count(*) > 1", " having max(k) > 3") }
	for range 8 {
		key, other := choose("g + 1", "lower(s)", "j > 2", "h is null", "g", "j", "s", "hex(b)"), choose("", "", "v", "i")
		alias, agg := choose("part", "one", "n"), choose("count(*)", "max(k)", "sum(k)")
		list := []string{key + " as " + alias, agg + " as score"}
		if other != "" {
			list = append(list, other)
		}
		shuffle(r, list)
		// term names the result column of text in one of the ways.
		term := func(text string, ways ...string) string {
			at := 1 + slices.IndexFunc(list, func(item string) bool { return item == text || strings.HasPrefix(item, text+" as ") })
			switch way := choose(ways...); way {
			case "":
				return text
			case "position":
				return fmt.Sprint(at)
			default:
				return way
			}
		}
		group := []string{term(key, alias, alias, "position", "position")}
		order := []string{term(key, alias, "position", "") + dir()}
		if other != "" {
			group = append(group, term(other, "", "position"))
			order = append(order, term(other, "", "position")+dir())
			shuffle(r, group)
			shuffle(r, order)
		}
		order = order[:r.IntN(len(order)+1)]
		total := len(order) == len(group)
		if r.IntN(3) == 0 {
			order = append(order, term(agg, "score", "position")+dir())
			shuffle(r, order)
		}
		src := "select " + strings.Join(list, ", ") + " from batches" + where() + " group by " + strings.Join(group, ", ") + having()
		if len(order) > 0 {
			src += " order by " + strings.Join(order, ", ")
		}
		add(src + limit(total))
	}
	// The name of each term is a column and the alias of another result column.
	agg := choose("count(*)", "max(k)", "sum(k)", "min(k)")
	key := choose("g", "j", "s")
	add("select " + agg + " as " + key + ", " + key + " as part, sum(k) from batches" + where() + " group by " + key + having() + " order by " + key + dir() + ", part")
	add("select " + agg + " as " + key + ", count(i) from batches group by " + key + choose("", " order by 1"+dir()))
	add("select g as j, j as g, " + agg + " from batches group by g, j order by " + choose("j", "g", "1", "2") + dir())
	// Without GROUP BY: a position, a value that is one for every row, and the columns of a *.
	add("select k, " + choose("g + 1", "lower(s)", "v") + " as n, j from batches" + where() + " order by " + choose("2", "3", "n") + dir() + ", " + choose("1", "k") + dir() + limit(true))
	add("select v as k, k as v, " + choose("2", "3") + " as n from batches order by " + choose("k", "1") + dir() + ", " + choose("v", "2") + limit(true))
	// No index has v or i first, so both readings of these two sort, and the rows alone tell them apart.
	add("select v as i, i as v, k from batches order by i" + dir() + ", v" + dir() + ", k" + limit(true))
	add("select 2 as n, v, k, i from batches order by n" + dir() + ", " + choose("i", "4") + dir() + ", 3" + limit(true))
	add("select v + 1 as g, *, g + 1 as part from batches order by " + choose("g", "3", "11", "11", "part", "part") + dir() + ", " + choose("2", "k") + limit(true))
	// SQLite's errors, before any row.
	bad := choose("0", "-1", "4", "9", "70000")
	add("select g, " + agg + ", " + choose("3", "'a'") + " from batches group by " + choose(bad, "g, "+bad, bad+", g", "2", "g, 2") + choose("", " order by 1", " order by "+bad))
	outside := choose(bad, "g, "+bad, bad+", g")
	add("select g, " + agg + " from batches group by " + outside + " order by " + choose("0", "3", "1, 4", "70000"))
	add("select g, k from batches order by " + choose("0", "-2", "3", "70000", "k, 3", "3, nope", "nope, 3", "0, nope"))
	for range 6 {
		calls = append(calls, spelledBatches(r))
	}
	return calls
}

// namedResults gives the text of each column of the rows of the join, with each * in the place of its
// columns.
func (d *joinDraw) namedResults() []string {
	var columns []string
	for _, item := range strings.Split(d.list, ", ") {
		for _, side := range d.sides() {
			if item != "*" && item != side.ref+".*" {
				continue
			}
			names := []string{"k", "g", "h", "s", "t"}
			if side.table != "authors" {
				names = slices.Insert(names, 1, "p")
			}
			for _, name := range names {
				columns = append(columns, side.column(name))
			}
		}
		if !strings.HasSuffix(item, "*") || strings.HasSuffix(item, " *") {
			columns = append(columns, item)
		}
	}
	return columns
}

// named draws a join, or a select of posts alone, whose terms go by a position, an alias, or a bare name.
func (d *joinDraw) named() Call {
	if d.r.IntN(5) == 0 {
		return d.alone()
	}
	d.compose()
	d.positions()
	if d.r.IntN(2) == 0 {
		d.bare(d.on, d.where)
	}
	if d.r.IntN(4) == 0 {
		d.misname()
	}
	c := d.call()
	c.Names = true
	return c
}

// sides gives the tables of the join.
func (d *joinDraw) sides() []joinSide {
	if d.tables != nil {
		return d.tables
	}
	return []joinSide{d.a, d.b}
}

// bare writes the column p without its table, in the clauses of conditions, the select list, and the tail,
// if only one table has it: every table but authors does.
func (d *joinDraw) bare(clauses ...[]joinTerm) {
	with := slices.DeleteFunc(slices.Clone(d.sides()), func(side joinSide) bool { return side.table == "authors" })
	if len(with) != 1 {
		return
	}
	bare := func(text string) string { return strings.ReplaceAll(text, with[0].column("p"), "p") }
	for _, terms := range clauses {
		for i := range terms {
			terms[i].text = bare(terms[i].text)
		}
	}
	d.list, d.tail = bare(d.list), bare(d.tail)
}

// named writes the names and the positions of the join as [joinDraw.named] does. A wrong name can stand in
// two ONs.
func (d *chainDraw) named() Call {
	last := len(d.tables) - 1
	at := 1 + d.r.IntN(last)
	j := d.pair(0, at)
	j.tables, j.on, j.where, j.list, j.tail = d.tables, d.on[at], d.where, d.list, d.tail
	j.positions()
	if d.r.IntN(2) == 0 {
		j.bare(append(slices.Clone(d.on), d.where)...)
	}
	if d.r.IntN(3) == 0 {
		j.misname()
		if other := 1 + d.r.IntN(last); other != at {
			d.on[other] = append(slices.Clone(d.on[other]), joinTerm{text: d.pick("lost", "h", "g") + d.pick(" is null", " is null", " = 1")})
		}
	}
	d.on[at], d.where, d.list, d.tail = j.on, j.where, j.list, j.tail
	c := d.call(false)
	c.Names = true
	return c
}

// positions writes terms of GROUP BY and ORDER BY by the alias and by the position of a result column.
func (d *joinDraw) positions() {
	head, order, _ := strings.Cut(d.tail, " order by ")
	order, limit, limited := strings.Cut(order, " limit ")
	if limited {
		limit = " limit " + limit
	}
	group, having, _ := strings.Cut(strings.TrimPrefix(head, " group by "), " having ")
	if having != "" {
		having = " having " + having
	}
	if strings.HasPrefix(head, " group by ") {
		items := strings.Split(d.list, ", ")
		terms := strings.Split(group, ", ")
		for i, term := range terms {
			if d.r.IntN(4) == 0 {
				continue
			}
			by := fmt.Sprint(i + 1)
			if d.r.IntN(2) == 0 {
				by = fmt.Sprint("part", i+1)
				items[i] = term + " as " + by
			}
			terms[i] = by
			if d.r.IntN(2) == 0 {
				orders := strings.Split(order, ", ")
				for j, o := range orders {
					if text, down := directed(o); text == term {
						orders[j] = by + down
					}
				}
				order = strings.Join(orders, ", ")
			}
		}
		if d.r.IntN(5) == 0 && d.a.table != d.b.table {
			// GROUP BY takes the column of posts before the alias of an aggregate, and ORDER BY the alias.
			items, terms, having = []string{"count(*) as p", "sum(" + d.a.column("k") + ")"}, []string{"p"}, ""
			order, limit = d.pick("", "p", "p desc", "1 desc", "2"), ""
		}
		d.list, group = strings.Join(items, ", "), " group by "+strings.Join(terms, ", ")
	} else if !d.totals() {
		group = head
		results := d.namedResults()
		if d.r.IntN(4) == 0 {
			// An alias that is a column of both tables, which ORDER BY takes before them.
			name := d.pick("g", "h", "s")
			value := d.pick(d.b.column("h")+" + 1", d.a.column("h"), d.b.column("g"))
			d.list += ", " + value + " as " + name
			results = d.namedResults()
			orders := []string{d.pick(name, fmt.Sprint(len(results))) + d.pick("", " desc")}
			for _, o := range strings.Split(order, ", ") {
				if text, _ := directed(o); o != "" && text != value {
					orders = append(orders, o)
				}
			}
			order = strings.Join(orders, ", ")
			if strings.Count(order, ".") < 2 {
				limit = ""
			}
		}
		if order != "" {
			orders := strings.Split(order, ", ")
			for i, o := range orders {
				text, down := directed(o)
				at := slices.IndexFunc(results, func(column string) bool { return column == text || strings.HasSuffix(column, " as "+text) })
				if at >= 0 && d.r.IntN(3) > 0 {
					orders[i] = fmt.Sprint(at+1) + down
				}
			}
			order = strings.Join(orders, ", ")
		}
	}
	d.tail = group + having
	if order != "" {
		d.tail += " order by " + order
	}
	d.tail += limit
}

// misname puts names that both tables have, or none, or positions that no result column has, in one, two,
// or three clauses of the join, so that SQLite's error says which clause it reads first.
func (d *joinDraw) misname() {
	names := []string{"k", "g", "h", "s", "nope", "missing", d.b.ref + ".gone", "other.k"}
	shuffle(d.r, names)
	next := func() string {
		name := names[0]
		names = names[1:]
		return name
	}
	put := func(terms []joinTerm) []joinTerm {
		text := next() + d.pick(" = 1", " is null", " > 2")
		if d.r.IntN(3) == 0 {
			// SQLite ends its walk over the names at the operator in the parentheses once one is wrong.
			text = "(" + text + " and " + next() + d.pick(" = 1", " is not null") + ")"
		}
		return slices.Insert(slices.Clone(terms), d.r.IntN(len(terms)+1), joinTerm{text: text})
	}
	if d.r.IntN(4) == 0 {
		// A wrong name in a test for NULL leaves the walk going, up to the AND of the ON, where the
		// other name would take its place.
		d.where = append(slices.Clone(d.where), joinTerm{text: next() + " is null"})
		d.on = slices.Insert(slices.Clone(d.on), 0, joinTerm{text: next() + " is null"})
		return
	}
	grouped, totals := strings.Contains(d.tail, " group by "), d.totals()
	clauses := []func(){
		func() { d.on = put(d.on) },
		func() { d.where = put(d.where) },
		func() {
			if !grouped && !totals {
				d.list += ", " + next()
			} else {
				d.list += ", max(" + next() + ")"
			}
		},
		func() {
			if totals {
				return
			}
			by := d.pick(next(), next(), "0", "99", "70000")
			switch {
			case grouped:
				// The statement pass refuses a name there that is no grouping term.
				by = d.pick("0", "99", "70000")
			case strings.Contains(d.list, " as "+by):
				by = "lost"
			}
			if head, order, ok := strings.Cut(d.tail, " order by "); ok {
				d.tail = head + " order by " + d.pick(by+", "+order, order[:len(order)-len(limitOf(order))]+", "+by+limitOf(order))
			} else {
				d.tail += " order by " + by
			}
		},
		func() {
			if head, rest, ok := strings.Cut(d.tail, " group by "); ok {
				d.tail = head + " group by " + d.pick(next(), "0", "99") + ", " + rest
			}
		},
	}
	shuffle(d.r, clauses)
	for _, clause := range clauses[:1+d.r.IntN(3)] {
		clause()
	}
}

// totals reports whether the join gives one row of aggregates.
func (d *joinDraw) totals() bool {
	name, _, call := strings.Cut(d.list, "(")
	return call && d.tail == "" && slices.Contains([]string{"count", "max", "sum"}, name)
}

// directed gives the term o of an ORDER BY without its direction, and its direction.
func directed(o string) (term, down string) {
	for _, down := range []string{" asc", " desc"} {
		if term, ok := strings.CutSuffix(o, down); ok {
			return term, down
		}
	}
	return o, ""
}

// limitOf gives the LIMIT at the end of the text of an ORDER BY, or "".
func limitOf(order string) string {
	if at := strings.Index(order, " limit "); at >= 0 {
		return order[at:]
	}
	return ""
}

// alone draws a select of posts alone whose ORDER BY names the columns of a * and what stands around
// it.
func (d *joinDraw) alone() Call {
	d.a = joinSide{"posts", "posts"}
	if d.r.IntN(2) == 0 {
		d.a.ref = "x"
	}
	down := func() string { return d.pick("", " asc", " desc", " desc") }
	list := d.pick("*", "*, h + 2 as n", "*, h as g", "*, g as h", "h as k, *", "g as h, *, k as n", "h + 1 as g, *", "k, h as g, g as h")
	d.list = list
	results := d.namedResults()
	key := 1 + slices.IndexFunc(results, func(column string) bool { return column == d.a.column("k") || column == "k" })
	by := []string{d.pick(fmt.Sprint(1+d.r.IntN(len(results))), "g", "h", "g", "n") + down()}
	if alias, ok := strings.CutPrefix(list, "*, "); ok && d.r.IntN(2) == 0 {
		// A column of the * can have the name of the alias, and comes first.
		by[0] = alias[strings.LastIndex(alias, " ")+1:] + down()
	}
	if by[0][0] == 'n' && !strings.Contains(list, " as n") {
		by[0] = "p" + down()
	}
	limit := ""
	if d.r.IntN(4) > 0 && !strings.HasPrefix(by[0], fmt.Sprint(key)) {
		by = append(by, fmt.Sprint(key)+down())
		limit = d.pick("", "", " limit 1", " limit 3", " limit 20")
	}
	c := Call{Src: "select " + list + " from " + d.a.from() + d.pick("", "", " where "+d.a.column("h")+" > 1", " where p is not null") + " order by " + strings.Join(by, ", ") + limit, Query: true, Supported: true, Names: true}
	return c
}
