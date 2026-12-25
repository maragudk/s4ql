package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// SQLite compares the terms of GROUP BY with the expressions of the other clauses by the columns that their
// names stand for, so `t.n` and `n` are one term. The functions here draw grouped selects that write one
// column in several ways.

// spelledKey is a grouping term: {c} in it stands for the column c, in one of the ways to write it.
type spelledKey struct {
	term string
	// over is an expression over the term, and tests a condition of HAVING on it, or both are "".
	over, tests string
}

// repetition of a term of GROUP BY: none, one that the text of the statement tells, which writes the term as the
// first does, but for the case and the quotes of its names, or one that only the tables tell, which writes a
// column in another way, or is in a GROUP BY with an alias, which can be a column too.
type repetition int

const (
	repeatsNone repetition = iota
	repeatsText
	repeatsColumn
)

// spelledGroups draws the select list and the clauses from GROUP BY on of a select that groups by one or two
// of the keys. spell gives the column of a name as one place writes it. aggregates are the aggregates to
// draw from. repeat says whether GROUP BY has one term twice, which s4ql refuses.
func spelledGroups(r Rand, keys []spelledKey, aggregates []string, spell func(name string) string) (list, tail string, repeat repetition) {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	written := func(text string) string {
		var b strings.Builder
		for {
			before, rest, ok := strings.Cut(text, "{")
			b.WriteString(before)
			if !ok {
				return b.String()
			}
			name, after, _ := strings.Cut(rest, "}")
			b.WriteString(spell(name))
			text = after
		}
	}
	keys = slices.Clone(keys)
	shuffle(r, keys)
	keys = keys[:min(len(keys), 1+r.IntN(2))]
	var items, group, order []string
	for i, k := range keys {
		alias := fmt.Sprint("part", i+1)
		ways, item := []string{"", "", ""}, written(k.term)
		if r.IntN(3) == 0 {
			item += " as " + alias
			ways = append(ways, alias, alias)
		}
		ways = append(ways, fmt.Sprint(len(items)+1))
		items = append(items, item)
		if r.IntN(4) == 0 {
			items = append(items, written(k.term))
		}
		if k.over != "" && r.IntN(3) == 0 {
			items = append(items, written(k.over))
		}
		way := func() string {
			if way := pick(ways...); way != "" {
				return way
			}
			return written(k.term)
		}
		first := way()
		group = append(group, first)
		if r.IntN(16) == 0 && repeat == repeatsNone {
			second := written(k.term)
			group = append(group, second)
			if _, err := strconv.Atoi(first); err == nil {
				first = strings.TrimSuffix(item, " as "+alias)
			}
			bare := func(term string) string { return strings.ToLower(strings.ReplaceAll(term, `"`, "")) }
			if repeat = repeatsColumn; bare(first) == bare(second) {
				repeat = repeatsText
			}
		}
		if r.IntN(4) > 0 {
			order = append(order, way()+pick("", " asc", " desc"))
		}
	}
	if repeat == repeatsText && slices.ContainsFunc(group, func(term string) bool { return strings.HasPrefix(term, "part") }) {
		repeat = repeatsColumn
	}
	items = append(items, written(pick(aggregates...)))
	if r.IntN(3) == 0 {
		items = append(items, written(pick(aggregates...)))
	}
	shuffle(r, order)
	total := len(order) == len(group)
	if r.IntN(4) == 0 {
		order = append(order, written(pick(aggregates...))+pick("", " desc"))
	}
	tail = " group by " + strings.Join(group, ", ")
	switch test := keys[0].tests; r.IntN(4) {
	case 0:
		tail += " having " + written(pick(aggregates...)) + " is not null"
	case 1, 2:
		if test != "" {
			tail += " having " + written(test)
		}
	}
	if len(order) > 0 {
		tail += " order by " + strings.Join(order, ", ")
		if total && r.IntN(4) == 0 {
			tail += fmt.Sprint(" limit ", r.IntN(4))
		}
	}
	return strings.Join(items, ", "), tail, repeat
}

// spelledCall of a select, whose GROUP BY repeats a term as repeat says. [stmt.Check] refuses one written as
// the first is, and takes the others.
func spelledCall(src string, repeat repetition) Call {
	c := Call{Src: src, Query: true, Supported: repeat != repeatsText, Names: true}
	if repeat != repeatsNone {
		c.Refusal, c.Advice = "a term of GROUP BY twice", "column named twice in GROUP BY; leave out the later one"
	}
	return c
}

// spelledBatches draws a grouped select of the table batches of [groupSequence] that writes its columns in
// several ways.
func spelledBatches(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	from, refs := "batches", []string{"batches", "Batches", `"batches"`}
	if r.IntN(3) == 0 {
		from, refs = "batches as b1", []string{"b1", "B1"}
	}
	list, tail, repeat := spelledGroups(r, []spelledKey{
		{"{g}", "{g} + 1", "{g} > 1"}, {"{j}", "{j} * 2", "{j} is not null"}, {"{s}", "lower({s})", "{s} <> 'a'"}, {"{h}", "", "{h} is null"},
		{"{g} + 1", "({g} + 1) * 2", "{g} + 1 > 2"}, {"{j} > 2", "", "{j} > 2"}, {"lower({s})", "lower({s}) || 'x'", "lower({s}) <> 'b'"}, {"hex({b})", "", ""},
		{"coalesce({g}, {j})", "coalesce({g}, {j}) - 1", ""}, {"case when {g} > 1 then {s} else 'none' end", "", ""}, {"{g} is null", "", "{g} is null"},
	}, []string{"count(*)", "max({k})", "sum({k})", "count(distinct {v})", "min({v})"}, func(name string) string {
		if name == "b1" {
			return "'none'"
		}
		name = pick(name, name, strings.ToUpper(name), Quote(name))
		if r.IntN(2) == 0 {
			return name
		}
		return pick(refs...) + "." + name
	})
	return spelledCall("select "+list+" from "+from+pick("", "", " where k >= 3", " where v >= -2")+tail, repeat)
}

// begins gives the name as written, or in quotes where it is a word that begins something else in an
// expression or after a parenthesis, such as CAST, or WITH, which begins a common table expression.
func begins(name string) string {
	if _, _, err := parser.Parse("select (" + name + ".k)"); err != nil {
		return Quote(name)
	}
	return name
}

// spelledSelect draws a grouped select of a table of the sequence that writes its columns in several ways.
func (q *Sequence) spelledSelect(r Rand) Call {
	table := q.tables[r.IntN(len(q.tables))]
	var keys []spelledKey
	first := ""
	for _, c := range q.shapeOf(nameOf(table, 0)) {
		name := "{" + c.Name.Fold() + "}"
		if first == "" {
			first = name
		}
		keys = append(keys, spelledKey{name, "", name + " is not null"}, spelledKey{name + " is null", "", name + " is null"})
		switch c.Type {
		case stmt.TypeText:
			keys = append(keys, spelledKey{"lower(" + name + ")", "", "lower(" + name + ") <> 'a'"})
		case stmt.TypeBlob:
			keys = append(keys, spelledKey{"hex(" + name + ")", "", ""})
		}
	}
	from, ref := table, table
	if r.IntN(3) == 0 {
		from, ref = table+" as x9", "x9"
	}
	list, tail, repeat := spelledGroups(r, keys, []string{"count(*)", "count(" + first + ")", "min(" + first + ")", "count(distinct " + first + ")"}, func(name string) string {
		if name = q.spell(r, name); r.IntN(2) == 0 {
			return begins(ref) + "." + name
		}
		return begins(name)
	})
	return spelledCall("select "+list+" from "+from+tail, repeat)
}

// spelledJoin draws a grouped join of posts and one or two authors, of which posts alone has the column p,
// that writes p with its table and without. A bare name of a column that both have is SQLite's error. join
// gives the call, whose tables are joined by their primary keys if keyed, so that no index is missing.
func spelledJoin(r Rand, sides []joinSide, join func(list, tail string, keyed bool) Call, queue *[]Call) Call {
	posts := slices.IndexFunc(sides, func(s joinSide) bool { return s.table == "posts" })
	other := sides[(posts+1)%len(sides)]
	if r.IntN(12) == 0 {
		// The column of the other table is another one, also where the two have one name.
		const why = "group by the column of each table"
		c := join(other.column("g")+", count(*)", " group by "+sides[posts].column("g"), true)
		c.Supported, c.Refusal, c.Advice = false, "a column of the other table", "column outside GROUP BY"
		then := join(other.column("g")+", count(*)", " group by "+sides[posts].column("g")+", "+other.column("g"), true)
		then.Follows = why
		*queue = append(*queue, then)
		return c
	}
	if r.IntN(12) == 0 {
		// GROUP BY takes the column of posts before the alias of an aggregate.
		p := sides[posts].column("p")
		return spelledCall(join("count(*) as p, "+p+" + 1", " group by p"+[]string{"", " having " + p + " > 1", " order by " + p, " order by p desc, " + p}[r.IntN(4)], false).Src, repeatsNone)
	}
	bare := r.IntN(16) == 0
	list, tail, repeat := spelledGroups(r, []spelledKey{
		{"{p}", "{p} + 1", "{p} > 1"}, {"{p} + 1", "({p} + 1) * 2", "{p} + 1 > 2"}, {"{p} * 3", "", "{p} * 3 > 3"},
		{"{p} is null", "", "{p} is null"}, {"{g}", "{g} + 1", "{g} is not null"}, {"{p} + {g}", "", ""},
	}, []string{"count(*)", "count({p})", "max({p})", "sum({p})", "count(distinct {p})"}, func(name string) string {
		switch {
		case name == "g" && !bare:
			return other.column(name)
		case r.IntN(2) == 0:
			return name
		}
		return sides[posts].column(name)
	})
	return spelledCall(join(list, tail, false).Src, repeat)
}

// spelled is [spelledJoin] of a join of two tables.
func (d *joinDraw) spelled() Call {
	d.a, d.b = joinSide{"authors", "x"}, joinSide{"posts", "y"}
	if d.r.IntN(2) == 0 {
		d.a.ref, d.b.ref = d.a.table, d.b.table
	}
	d.on = []joinTerm{{text: d.equal(d.b.column(d.pick("p", "g")), d.a.column("k"))}}
	return spelledJoin(d.r, []joinSide{d.a, d.b}, func(list, tail string, keyed bool) Call {
		if keyed {
			d.on = []joinTerm{{text: d.equal(d.b.column("k"), d.a.column("k"))}}
		}
		d.list, d.tail = list, tail
		return d.call()
	}, &d.s.queue)
}

// spelled is [spelledJoin] of a join of three tables.
func (d *chainDraw) spelled() Call {
	d.tables = []joinSide{{"authors", "x"}, {"posts", "y"}, {"authors", "z"}}
	d.ops = []string{"", d.pick("join", "left join"), d.pick("join", "left join")}
	d.on = [][]joinTerm{nil, {{text: d.pair(0, 1).equal(d.tables[1].column("p"), d.tables[0].column("k"))}}, {{text: d.pair(0, 2).equal(d.tables[2].column("k"), d.tables[1].column(d.pick("g", "p", "h")))}}}
	return spelledJoin(d.r, d.tables, func(list, tail string, keyed bool) Call {
		if keyed {
			d.on = [][]joinTerm{nil, {{text: d.pair(0, 1).equal(d.tables[1].column("k"), d.tables[0].column("k"))}}, {{text: d.pair(0, 2).equal(d.tables[2].column("k"), d.tables[1].column("k"))}}}
		}
		d.list, d.tail = list, tail
		return d.call(false)
	}, &d.s.queue)
}
