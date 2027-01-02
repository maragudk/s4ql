package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// selectedSequence draws the calls of [Profile.InsertSelects]: inserts of the rows of a select between the tables posts,
// copies, and totals, into the table that the select reads too, writes to the three, and their setup again now and
// then. The columns hold few values and NULL, so that rows of one statement meet each other and rows that the table
// has, and h holds zeros, so that a division fails on some rows.
type selectedSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow a refusal.
	queue []Call
}

// newSelectedSequence draws the rows and the indexes of the tables.
func newSelectedSequence(r Rand) *selectedSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &selectedSequence{setup: []string{
		"create table if not exists posts (k int primary key, g int, h int not null default 7, s text default 'd') strict, without rowid",
		"create table if not exists copies (k int primary key, g int default 5, h int not null default (2 * 3), s text default ('d' || 'x'), u int unique) strict, without rowid",
		"create table if not exists totals (g int, s text, n int not null default 1, m int, primary key (g, s)) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("posts_g", "posts", pick("g", "g, s", "g desc, h", "g, k desc"))
	index("copies_g", "copies", pick("g", "g desc", "h, g"))
	for k := range 5 + r.IntN(5) {
		h := pick("1", "1", "2", "3", "-1", "4")
		if r.IntN(7) == 0 {
			h = "0"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into posts values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "3", "null"), h, pick("'a'", "'a'", "'b'", "'B'", "null")))
	}
	for k := range r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into copies values (%v, %v, %v, %v, %v) on conflict do nothing", 2*k+1, pick("1", "2", "null"), pick("1", "2", "5"), pick("'a'", "'c'", "null"), pick("null", "2", "3", "11")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, an insert of the rows of a select, a write, or the setup.
func (s *selectedSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(26) {
	case 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case 1, 2, 3, 4, 5:
		return s.write(r)
	case 6:
		return s.refused(r)
	case 24, 25:
		return s.failing(r)
	}
	c, grows := DrawInsertSelect(r)
	if grows != "" {
		s.queue = append(s.queue, Call{Src: "delete from " + grows + " where k > 14 or k < -2", Supported: true})
	}
	return c
}

// failing draws an insert whose select fails at one of the rows that it reads, mostly after others.
func (s *selectedSequence) failing(r Rand) Call {
	s.queue = append(s.queue, Call{Src: "delete from copies where k > 14 or k < -2", Supported: true})
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	return Call{Src: fmt.Sprintf("insert into copies (k, %v) select k + %v, 6 / (k - %v) from posts order by k%v", pick("g", "h"), 20+r.IntN(3), 2+r.IntN(4), pick("", " desc")) +
		pick("", " on conflict (k) do nothing"), Supported: true}
}

func (s *selectedSequence) write(r Rand) Call {
	key := int64(1 + r.IntN(12))
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	c := Call{Supported: true}
	switch r.IntN(8) {
	case 0, 1:
		c.Src, c.Args = "insert into posts values (?, ?, ?, ?) on conflict (k) do update set g = excluded.g, h = excluded.h, s = excluded.s", []any{key, number(true), number(false), text}
	case 2:
		c.Src, c.Args = "update copies set g = ?, s = ? where k = ?", []any{number(true), text, key}
	case 3:
		c.Src = "delete from totals"
	case 4, 5:
		c.Src = "delete from copies"
	default:
		c.Src, c.Args = "delete from copies where k > ?", []any{key}
	}
	return c
}

// selectedClass is the class of the values of a column of a target, or what a result column gives.
type selectedClass struct {
	text, null bool
	// key is whether no two rows of the target have one value there.
	key bool
}

// selectedTarget is a table that an insert writes.
type selectedTarget struct {
	name    string
	columns []string
	classes []selectedClass
	// sets are its unique sets, the key first.
	sets []string
}

// selectedSource is what the select of an insert reads.
type selectedSource struct {
	joinTerm
	// with is a common table expression before it, or none.
	with joinTerm
	// key are its columns that tell its rows apart, and ints and texts its other columns.
	key         []string
	ints, texts []string
	// zero is a column that can be 0, or "".
	zero string
}

// selectedDraw draws one insert.
type selectedDraw struct {
	r Rand
	// target is the table that it writes, conflict its ON CONFLICT, or none, and returning whether it has a RETURNING.
	target    selectedTarget
	conflict  joinTerm
	returning bool
}

func (d *selectedDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *selectedDraw) one(n int) bool { return d.r.IntN(n) == 0 }

// DrawInsertSelect draws an insert of the rows of a select on the tables of the profile [InsertSelect], and the name of
// the table that it can make grow without a bound, or "".
func DrawInsertSelect(r Rand) (Call, string) {
	d := &selectedDraw{r: r}
	targets := []selectedTarget{
		{"posts", []string{"k", "g", "h", "s"}, []selectedClass{{key: true}, {null: true}, {}, {text: true, null: true}}, []string{"k"}},
		{"copies", []string{"k", "g", "h", "s", "u"}, []selectedClass{{key: true}, {null: true}, {}, {text: true, null: true}, {null: true, key: true}}, []string{"k", "u"}},
		{"totals", []string{"g", "s", "n", "m"}, []selectedClass{{}, {text: true}, {}, {null: true}}, []string{"g, s"}},
	}
	d.target = targets[[]int{0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 2, 2}[r.IntN(13)]]
	columns, classes := slices.Clone(d.target.columns), slices.Clone(d.target.classes)
	list := ""
	if !d.one(3) {
		// The columns in another order, and some of them left out.
		for i := len(columns) - 1; i > 0; i-- {
			j := r.IntN(i + 1)
			columns[i], columns[j], classes[i], classes[j] = columns[j], columns[i], classes[j], classes[i]
		}
		for i := len(columns) - 1; i >= 0; i-- {
			if len(columns) > 1 && (!slices.Contains(strings.Split(d.target.sets[0], ", "), columns[i]) && d.one(3) || d.one(60)) {
				columns, classes = slices.Delete(columns, i, i+1), slices.Delete(classes, i, i+1)
			}
		}
		list = " (" + strings.Join(columns, ", ") + ")"
	}
	d.conflict, d.returning = d.conflicts(), d.one(2)
	with, sel, open := d.selects(classes)
	c := Call{Supported: true}
	head := "insert into " + d.target.name + list + " "
	if with.text != "" && d.one(2) {
		head = with.text + " " + head
	} else if with.text != "" {
		head += with.text + " "
	}
	c.Src, c.Args = head+sel.text, slices.Concat(with.args, sel.args)
	if open && (d.conflict.text != "" && !d.one(24) || d.one(8)) {
		c.Src += " where true"
	} else if open && d.conflict.text != "" {
		// SQLite reads the ON as that of a join.
		c.Supported = false
	}
	c.Src, c.Args = c.Src+d.conflict.text, append(c.Args, d.conflict.args...)
	if d.returning {
		c.Query = true
		c.Src += " returning " + map[string]string{
			"posts":  d.pick("*", "k, g, s", "k, h + 1 as n", "k"),
			"copies": d.pick("*", "k, g, u", "k, h + 1 as n", "k, coalesce(s, 'q')"),
			"totals": d.pick("*", "g, s, n", "n + 1, s"),
		}[d.target.name]
	}
	grows := ""
	if d.target.name != "totals" {
		grows = d.target.name
	}
	return c, grows
}

// conflicts draws the ON CONFLICT, or none.
func (d *selectedDraw) conflicts() joinTerm {
	if !d.one(2) {
		return joinTerm{}
	}
	set := d.target.sets[0]
	if len(d.target.sets) > 1 && d.one(4) {
		set = d.target.sets[1]
	}
	if d.one(3) {
		return joinTerm{text: d.pick(" on conflict", " on conflict ("+set+")", " on conflict ("+set+")", " on conflict ("+set+")") + " do nothing"}
	}
	var sets []string
	where := ""
	if d.target.name == "totals" {
		sets = []string{"n = n + excluded.n", "m = excluded.m", "n = excluded.n"}
		where = d.pick("excluded.n > 1", "m is not null", "n < excluded.n")
	} else {
		sets = []string{"g = excluded.g", "h = h + excluded.h", "s = excluded.s", "g = excluded.k", "h = excluded.h", "s = s || excluded.s", "g = 6 / excluded.h", "g = ?"}
		where = d.pick("excluded.h > 1", "g is not null", "h < excluded.h", "excluded.s <> 'a'")
	}
	first := sets[d.r.IntN(len(sets))]
	t := joinTerm{text: " on conflict (" + set + ") do update set " + first}.with(int64(d.r.IntN(5)))
	if second := sets[d.r.IntN(3)]; second[:1] != first[:1] && d.one(2) {
		t.text += ", " + second
	}
	if d.one(3) {
		t.text += " where " + where
	}
	return t
}

// source draws what the select reads: a table, often the one that the insert writes, a join, or a body.
func (d *selectedDraw) source() selectedSource {
	table := d.pick("posts", "posts", "posts", "copies", "copies", "totals", d.target.name, d.target.name)
	plain := func(name, prefix string) selectedSource {
		s := selectedSource{joinTerm: joinTerm{text: name}, key: []string{prefix + "k"}, ints: []string{prefix + "g", prefix + "h"}, texts: []string{prefix + "s"}, zero: prefix + "h"}
		if name == "totals" {
			s.key, s.ints, s.zero = []string{prefix + "g", prefix + "s"}, []string{prefix + "n", prefix + "n", prefix + "m"}, ""
		}
		return s
	}
	switch d.r.IntN(10) {
	case 0, 1:
		// A join, of which the target can be one side.
		s := plain("posts", "p.")
		other := d.pick("copies", "posts", "copies")
		s.text = "posts as p " + d.pick("join ", "join ", "left join ") + other + " as c on c.k = p." + d.pick("g", "k", "h")
		if d.one(3) {
			s.text += " and c.h > 1"
		}
		s.key, s.ints, s.texts = []string{"p.k", "c.k"}, append(s.ints, "c.g", "c.k"), append(s.texts, "c.s")
		return s
	case 2, 3, 4:
		if table == "totals" {
			break
		}
		// A body, which can read the target.
		body := joinTerm{text: "select k, g, h, s from " + table}
		switch d.r.IntN(5) {
		case 0:
			body.text += " where h > ?"
			body.args = []any{int64(d.r.IntN(3))}
		case 1:
			body.text += " order by k" + d.pick("", " desc") + " limit " + d.pick("1", "3", "5")
		case 2:
			body.text = "select max(k) as k, g, count(*) as h, min(s) as s from " + table + " group by g"
		case 3:
			body.text += " where g is not null"
		}
		s := plain(table, "")
		if d.one(3) {
			s.joinTerm = joinTerm{text: "(" + body.text + ") as x", args: body.args}
			return s
		}
		s.joinTerm, s.with = joinTerm{text: "x"}, joinTerm{text: "with x as (" + body.text + ")", args: body.args}
		return s
	}
	s := plain(table, "")
	if d.one(5) {
		s = plain(table, "o.")
		s.text += " as o"
	}
	return s
}

// value draws an expression of the class over s.
func (d *selectedDraw) value(s selectedSource, c selectedClass) joinTerm {
	of := func(names []string) string { return names[d.r.IntN(len(names))] }
	key := s.key[0]
	switch {
	case c.key && d.conflict.text == "" && !d.one(3):
		// Most of these rows meet none of the table.
		return joinTerm{text: key + d.pick(" + 10", " + 20", " + ?")}.with(int64(10 + d.r.IntN(9)))
	case c.key && c.null:
		return joinTerm{text: d.pick("null", key, key, key+" + ?", s.ints[0])}.with(int64(d.r.IntN(12)))
	case c.key:
		return joinTerm{text: d.pick(key, key, key, key, key+" + ?", key+" + ?", key+" + 10", "-"+key, "12 - "+key, s.ints[1], "coalesce("+s.ints[0]+", 0)")}.with(int64(d.r.IntN(12)))
	case c.text:
		n := of(s.texts)
		options := []string{"coalesce(" + n + ", 'n')", "'q'", "coalesce(" + n + ", '') || 'x'", "case when " + s.ints[1] + " > 1 then 'p' else 'r' end"}
		if c.null || d.one(8) {
			options = append(options, n, n, n, "lower("+n+")", "null")
		}
		return joinTerm{text: options[d.r.IntN(len(options))]}
	}
	n := of(s.ints)
	switch {
	case s.zero != "" && d.one(16):
		return joinTerm{text: "6 / " + s.zero}
	case d.one(90):
		return joinTerm{text: key + " * 4611686018427387904"}
	}
	options := []string{"coalesce(" + n + ", 0)", s.ints[1], s.ints[1] + " * 3", "?", "case when " + s.ints[1] + " > 1 then " + key + " else 1 end", "2"}
	if c.null || d.one(8) {
		options = append(options, n, n, n+" + 1", "null")
	}
	return joinTerm{text: options[d.r.IntN(len(options))]}.with(int64(d.r.IntN(4)))
}

// condition of WHERE over s, with a subquery of a correlated EXISTS or of IN only where the select reads tables alone and gives
// their rows or groups, which are the selects of which the model holds them.
func (d *selectedDraw) condition(s selectedSource, alone bool) joinTerm {
	key := s.key[0]
	if alone && len(s.key) == 1 && d.one(4) {
		// The rows that the target does not have, or those that it has.
		other := d.pick("copies", "posts", d.target.name)
		if other != "totals" {
			name := key
			if !strings.Contains(name, ".") {
				name = strings.Fields(s.text)[0] + "." + name
			}
			return joinTerm{text: d.pick("not ", "not ", "") + "exists (select * from " + other + " as e where e.k = " + name + d.pick("", " and e.h > 1") + ")"}
		}
	}
	if alone && d.one(6) {
		return joinTerm{text: key + d.pick(" not in", " in") + " (select k from " + d.pick("copies", "posts") + ")"}
	}
	return joinTerm{text: d.pick(key+" > ?", key+" < ?", s.ints[1]+" > 1", s.ints[0]+" is not null", s.texts[0]+" = 'a'",
		key+" <= (select max(k) from "+d.pick("copies", "posts")+")", s.ints[1]+" <> ?", "1 = 0")}.with(int64(d.r.IntN(9)))
}

// order is the text of an ORDER BY of the terms, each up or down.
func (d *selectedDraw) order(terms []string) string {
	text := " order by "
	for i, t := range terms {
		text += []string{"", ", "}[min(i, 1)] + t + d.pick("", "", " desc")
	}
	return text
}

// selects draws a select of the classes, with the common table expression before it, and reports whether its text ends with
// what it reads.
func (d *selectedDraw) selects(classes []selectedClass) (with, sel joinTerm, open bool) {
	kind := d.r.IntN(20)
	if kind == 0 {
		// Without FROM.
		sel.text = "select "
		for i, c := range classes {
			sel.text += []string{"", ", "}[min(i, 1)]
			switch {
			case c.text:
				sel.text += d.pick("'a'", "'z'", "?")
				if strings.HasSuffix(sel.text, "?") {
					sel.args = append(sel.args, "a")
				}
			default:
				sel.text += "?"
				sel.args = append(sel.args, int64(d.r.IntN(15)))
			}
		}
		return with, sel, false
	}
	if kind < 3 {
		return with, d.compound(classes), false
	}
	s := d.source()
	add := func(between string, t joinTerm) {
		sel.text, sel.args = sel.text+between+t.text, append(sel.args, t.args...)
	}
	open = true
	var group, order []string
	limit := ""
	sel.text = "select "
	switch {
	case kind < 5:
		// Groups.
		group = []string{s.ints[0]}
		if d.one(2) {
			group = append(group, s.texts[0])
		}
		for i, c := range classes {
			t := joinTerm{text: d.pick("count(*)", "max("+s.key[0]+")", "min("+s.ints[1]+")", "sum("+s.ints[1]+")", "coalesce("+group[0]+", 0)")}
			switch {
			case c.key && !c.null:
				t.text = d.pick("max(", "min(") + s.key[0] + ")"
			case c.text && len(group) > 1:
				t.text = d.pick(group[1], "coalesce("+group[1]+", '')", "coalesce(max("+s.texts[0]+"), 'm')")
			case c.text:
				t.text = d.pick("coalesce(min("+s.texts[0]+"), 'm')", "min("+s.texts[0]+")", "'g'")
			case c.null:
				t.text = d.pick(group[0], t.text)
			}
			add([]string{"", ", "}[min(i, 1)], t)
		}
		order = group
	case kind < 7:
		// DISTINCT of columns.
		sel.text += "distinct "
		for i, c := range classes {
			t := joinTerm{text: s.ints[1]}
			switch {
			case c.text:
				t.text = s.texts[0]
			case c.null:
				t.text = d.pick(s.ints[0], s.ints[1], s.key[0])
			case c.key:
				t.text = d.pick(s.ints[1], s.key[0])
			}
			if !slices.Contains(order, t.text) {
				order = append(order, t.text)
			}
			add([]string{"", ", "}[min(i, 1)], t)
		}
	default:
		// The rows, one time in nine beside a number of them.
		numbered := -1
		if d.one(9) {
			numbered = d.r.IntN(len(classes))
		}
		for i, c := range classes {
			t := d.value(s, c)
			for numbered >= 0 && (strings.Contains(t.text, "coalesce") || strings.Contains(t.text, "case")) {
				// The model of window functions holds neither beside one.
				t = d.value(s, c)
			}
			if i == numbered && !c.text {
				t = joinTerm{text: d.pick("row_number() over (order by "+strings.Join(s.key, ", ")+")", "count(*) over ()")}
			}
			add([]string{"", ", "}[min(i, 1)], t)
		}
		order = s.key
	}
	add(" from ", s.joinTerm)
	if !d.one(3) {
		alone := s.with.text == "" && !strings.HasPrefix(s.text, "(") && !strings.Contains(sel.text, "distinct") && !strings.Contains(sel.text, " over (")
		add(" where ", d.condition(s, alone))
		if d.one(4) {
			add(" and ", d.condition(s, alone))
		}
		open = false
	}
	if group != nil {
		add(" group by ", joinTerm{text: strings.Join(group, ", ")})
		if open = false; d.one(4) {
			sel.text += " having count(*) > 1"
		}
	}
	// Rows that meet need an order that decides between them, and those of RETURNING one that decides between all.
	if d.returning && !d.one(12) || !d.returning && d.one(2) || d.conflict.text != "" && d.one(2) {
		open = false
		if kind >= 7 && d.one(3) {
			first := d.pick(s.ints[0], s.texts[0], s.ints[1])
			order = append([]string{first}, slices.DeleteFunc(slices.Clone(order), func(n string) bool { return n == first })...)
		}
		sel.text += d.order(order)
		if d.one(3) {
			limit = d.pick("1", "2", "3", "4", "50", "0")
			sel.text += " limit " + limit
		}
	}
	return s.with, sel, open
}

// compound draws two or three selects joined by UNION or UNION ALL, in the order of all of their columns or in none. Most are in
// none only where the order shows nowhere.
func (d *selectedDraw) compound(classes []selectedClass) joinTerm {
	var t joinTerm
	arms := 2 + d.r.IntN(2)
	for arm := range arms {
		s := d.source()
		for s.with.text != "" {
			s = d.source()
		}
		if arm > 0 {
			t.text += d.pick(" union ", " union all ", " union all ")
		}
		for i, c := range classes {
			v := d.value(s, c)
			t.text, t.args = t.text+[]string{"select ", ", "}[min(i, 1)]+v.text, append(t.args, v.args...)
			if arm == 0 {
				t.text += fmt.Sprint(" as n", i)
			}
		}
		t.text, t.args = t.text+" from "+s.text, append(t.args, s.args...)
		where := d.condition(s, false)
		t.text, t.args = t.text+" where "+where.text, append(t.args, where.args...)
	}
	if (d.conflict.text != "" || d.returning) && !d.one(12) || d.one(2) {
		var order []string
		for i := range classes {
			order = append(order, fmt.Sprint("n", i))
		}
		t.text += d.order(order)
		if d.one(2) {
			t.text += " limit " + d.pick("1", "3", "5")
		}
	}
	return t
}

// refused draws an insert of the rows of a select that s4ql refuses, and puts one that it runs in the queue.
func (s *selectedSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("where true", "where h > 1", "where g is not null")
	refuse := func(why, src, form, follow string, supported bool) Call {
		s.queue = append(s.queue, Call{Src: follow, Supported: true, Follows: why})
		return Call{Src: src, Refusal: why, Form: form, Supported: supported}
	}
	switch r.IntN(6) {
	case 0:
		return refuse("cast a number for a column of text", "insert into copies (k, s) select k, h from posts "+where+" on conflict do nothing", "result column … of the SELECT, of …, for the column … of type …",
			"insert into copies (k, s) select k, cast(h as text) from posts "+where+" on conflict do nothing", true)
	case 1:
		return refuse("cast in the list around a window function", "insert into copies (k, s) select k, row_number() over (order by k) from posts "+where+" on conflict do nothing", "result column … of the SELECT, of …, for the column … of type …",
			"insert into copies (k, s) select k, cast(x as text) from (select k, row_number() over (order by k) as x from posts "+strings.TrimPrefix(where, "where true")+") as q where 1 = 1 on conflict do nothing", true)
	case 2:
		return refuse("order the rows of a LIMIT", "insert into copies (k, g) select k, g from posts "+where+" limit 2 on conflict do nothing", "LIMIT without ORDER BY",
			"insert into copies (k, g) select k, g from posts "+where+" order by k limit 2 on conflict do nothing", true)
	case 3:
		return refuse("write VALUES in a compound as SELECT", "insert into copies (k, h) values (3, 1) union all select k, h from posts where k > 4 on conflict do nothing", "VALUES in a compound SELECT",
			"insert into copies (k, h) select 3, 1 union all select k, h from posts where k > 4 order by 1, 2 on conflict do nothing", false)
	case 4:
		return refuse("write ON CONFLICT DO NOTHING for OR IGNORE", "insert or ignore into copies (k, h) select k, h from posts "+where, "INSERT OR IGNORE",
			"insert into copies (k, h) select k, h from posts "+where+" on conflict do nothing", false)
	}
	return refuse("move the order out of the body", "insert into copies (k, h) select * from (select k, h from posts "+strings.TrimPrefix(where, "where true")+" order by h, k) as x where true on conflict do nothing", "ORDER BY without LIMIT in a CTE or a subquery in FROM",
		"insert into copies (k, h) select * from (select k, h from posts "+strings.TrimPrefix(where, "where true")+") as x where true order by h, k on conflict do nothing", false)
}
