package stmttest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// uniqueOrderSequence draws the calls of [Profile.UniqueOrders]: statements that need an order that ties no two
// rows, on the tables people and rooms, which have unique sets of columns beside the primary key. A set is a
// constraint or a unique index, of one column or of two, and holds a column that takes NULL or none. The columns
// have few values and many NULLs, so that an order that lacks a column of a set, or whose set takes NULL, does tie rows.
type uniqueOrderSequence struct {
	tables [2]orderedTable
	setup  []string
	// indexes are the names of the indexes of the setup, and of those of the constraints.
	indexes []string
	// queue holds the setup, the calls that follow a refusal, and those after a DROP INDEX.
	queue []Call
}

// orderedTable is a table of a [uniqueOrderSequence]: people, with the key k, or k and l, the text e, and the integers n, a, b,
// c, and o, or rooms, with the key k, the integers p, a k of people, and w, and the text d.
type orderedTable struct {
	name    string
	columns []string
	key     []string
	// notNull are the columns outside the key that take no NULL.
	notNull []string
	sets    []orderedSet
}

// orderedSet is a unique set of columns beside the key, with the name of its index if CREATE UNIQUE INDEX made it.
type orderedSet struct {
	columns []string
	index   string
	create  string
}

// newUniqueOrderSequence draws the tables, their unique sets and other indexes, and their rows.
func newUniqueOrderSequence(r Rand) *uniqueOrderSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &uniqueOrderSequence{}
	people := orderedTable{name: "people", key: []string{"k"}, columns: []string{"k", "e", "n", "a", "b", "c", "o"}, notNull: []string{"a", "b"}}
	if r.IntN(3) == 0 {
		people.key, people.columns = []string{"k", "l"}, append(people.columns, "l")
	}
	rooms := orderedTable{name: "rooms", key: []string{"k"}, columns: []string{"k", "p", "d", "w"}, notNull: []string{"p"}}
	if r.IntN(6) > 0 {
		people.notNull = append(people.notNull, "e")
	}
	if r.IntN(6) == 0 {
		people.notNull = append(people.notNull, "n")
	}
	if r.IntN(6) > 0 {
		rooms.notNull = append(rooms.notNull, "d")
	}
	pools := [][][]string{{{"e"}, {"e"}, {"n"}, {"n"}, {"a", "b"}, {"b", "a"}, {"b", "c"}, {"c", "a"}, {"e", "n"}, {"a", "k"}}, {{"d"}, {"d"}, {"w"}, {"p", "d"}, {"p", "w"}}}
	for i, t := range []*orderedTable{&people, &rooms} {
		pool := pools[i]
		shuffle(r, pool)
		n := 2 - i + r.IntN(3-i)
		for _, set := range pool {
			if len(t.sets) < n && !slices.ContainsFunc(t.sets, func(other orderedSet) bool { return slices.Equal(other.columns, set) }) {
				t.sets = append(t.sets, orderedSet{columns: set})
			}
		}
		shuffle(r, t.columns)
		s.tables[i] = s.table(r, *t)
	}
	index := func(name, columns string) {
		s.setup = append(s.setup, "create index if not exists "+name+" on "+strings.Split(name, "_")[0]+" ("+columns+")")
		s.indexes = append(s.indexes, name)
	}
	// An index that is not unique, also on the columns of a set.
	if r.IntN(3) > 0 {
		index("people_i", pick("a", "o", "n", "e", "c, o", "b, a", "n desc", "o, e"))
	}
	if r.IntN(3) == 0 {
		index("rooms_i", pick("w", "d", "w desc, d", "p"))
	}
	for i := range 12 + r.IntN(5) {
		// The keys come in the order of no other column.
		s.setup = append(s.setup, s.row(r, 0, 1+i*7%17)+" on conflict do nothing")
	}
	for i := range 6 + r.IntN(5) {
		s.setup = append(s.setup, s.row(r, 1, 1+i*5%11)+" on conflict do nothing")
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// table writes the statements that create the table t and its unique indexes, and gives it with their names.
func (s *uniqueOrderSequence) table(r Rand, t orderedTable) orderedTable {
	own := map[string]string{}
	after := []string{"primary key (" + strings.Join(t.key, ", ") + ")"}
	var indexes []string
	constraints := 1
	if t.name == "rooms" {
		// Its index serves the joins, and no roll back takes it away without the table.
		after = append(after, "unique (p, k)")
		constraints++
	}
	for i, set := range t.sets {
		columns := strings.Join(set.columns, ", ")
		switch {
		case r.IntN(2) == 0:
			if r.IntN(3) == 0 {
				columns = strings.Join(set.columns, " desc, ") + " desc"
			}
			t.sets[i].index = fmt.Sprint(t.name, "_u", i)
			t.sets[i].create = "create unique index if not exists " + t.sets[i].index + " on " + t.name + " (" + columns + ")"
			indexes = append(indexes, t.sets[i].create)
			s.indexes = append(s.indexes, t.sets[i].index)
		case len(set.columns) == 1 && r.IntN(2) == 0:
			own[columns] = " unique"
			constraints++
		default:
			after = append(after, "unique ("+columns+")")
			constraints++
		}
	}
	for n := range constraints {
		s.indexes = append(s.indexes, fmt.Sprint("sqlite_autoindex_", t.name, "_", n+1))
	}
	shuffle(r, after)
	var texts []string
	for _, name := range t.columns {
		text := name + map[bool]string{true: " text", false: " int"}[name == "e" || name == "d"]
		if slices.Contains(t.notNull, name) {
			text += " not null"
		}
		texts = append(texts, text+own[name])
	}
	s.setup = append(s.setup, "create table if not exists "+t.name+" ("+strings.Join(append(texts, after...), ", ")+") strict, without rowid")
	s.setup = append(s.setup, indexes...)
	return t
}

// row writes the insert of a row with the key k into the table at i, without a value of its clause of ON CONFLICT.
func (s *uniqueOrderSequence) row(r Rand, i, k int) string {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	t := s.tables[i]
	var values []string
	for _, name := range t.columns {
		value := ""
		switch name {
		case "k":
			value = fmt.Sprint(k)
		case "l":
			value = pick("1", "2")
		case "e", "d":
			value = pick("'a'", "'b'", "'B'", "'c'", "'d'", "'e'", "'f'", "''", "'aa'", "'ab'", "'g'", "'h'")
		case "p":
			value = fmt.Sprint(1 + r.IntN(8))
		case "n", "w":
			value = fmt.Sprint(r.IntN(9) - 1)
		case "a":
			value = fmt.Sprint(1 + r.IntN(4))
		default:
			value = fmt.Sprint(1 + r.IntN(5))
		}
		if !t.takes(name) || r.IntN(5) > 2 {
			values = append(values, value)
			continue
		}
		values = append(values, "null")
	}
	return "insert into " + t.name + " values (" + strings.Join(values, ", ") + ")"
}

// takes reports whether the column of the name takes NULL.
func (t orderedTable) takes(name string) bool {
	return !slices.Contains(t.key, name) && !slices.Contains(t.notNull, name)
}

// whole reports whether no column of the set takes NULL.
func (t orderedTable) whole(set orderedSet) bool { return !slices.ContainsFunc(set.columns, t.takes) }

// next call: one of the queue, the setup again, a write, a DROP INDEX with what comes after it, or a statement
// that needs an order.
func (s *uniqueOrderSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &uniqueOrderDraw{r: r, s: s}
	switch n := r.IntN(40); {
	case n == 0:
		return batch(s.setup)
	case n < 4:
		return d.write()
	case n < 7:
		return d.dropped()
	case n < 13:
		return d.ordered(s.plain(d))
	case n < 19:
		return d.ordered(s.join(d))
	case n < 23:
		return d.ordered(s.subquery(d))
	case n < 29:
		return d.ordered(s.body(d))
	case n < 34:
		return d.ordered(s.window(d))
	case n < 38:
		return d.ordered(s.distinct(d))
	}
	return d.compound()
}

// uniqueOrderDraw is a call as it is drawn.
type uniqueOrderDraw struct {
	r Rand
	s *uniqueOrderSequence
	// sets is whether the order has a unique set of each table of a join, as [uniqueOrderDraw.whole] draws it.
	sets bool
}

func (d *uniqueOrderDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// orderedFrom is one table of the rows that a statement orders: the texts that name its columns, by the name of
// the column, of those that the rows show, and the items that a list of a body needs to show the others.
type orderedFrom struct {
	table  orderedTable
	names  map[string]string
	hidden map[string]string
}

// orderedForm is a statement that is written with an order.
type orderedForm struct {
	// kind names it.
	kind string
	from []orderedFrom
	// has are the texts that tell rows apart beside those of the order, those of a PARTITION BY and of the columns that a
	// condition pins.
	has []string
	// list are the texts of the columns that the list of a select of tables has, or nil for others. A LIMIT also runs
	// where the order or a condition has each.
	list []string
	// distinct is whether only the columns of a SELECT DISTINCT, which the rows show, have to be ordered.
	distinct bool
	// write gives the text with the terms of the order, and with more items in the list of its body.
	write func(by, more []string) string
	args  []any
	exec  bool
}

// all gives the columns of the table under their names after the prefix.
func (t orderedTable) all(prefix string, hidden ...string) orderedFrom {
	f := orderedFrom{table: t, names: map[string]string{}}
	for _, name := range t.columns {
		if !slices.Contains(hidden, name) {
			f.names[name] = prefix + name
		}
	}
	return f
}

// written gives the texts of the columns, or false if the rows do not show one of them.
func (f orderedFrom) written(columns []string) ([]string, bool) {
	var texts []string
	for _, name := range columns {
		if f.names[name] == "" {
			return nil, false
		}
		texts = append(texts, f.names[name])
	}
	return texts, true
}

// tells reports whether the terms by tell the rows of the table apart, without the unique indexes for which
// dropped, unless it is nil, is true.
func (f orderedFrom) tells(by []string, dropped func(index string) bool) bool {
	holds := func(columns []string) bool {
		texts, ok := f.written(columns)
		return ok && !slices.ContainsFunc(texts, func(text string) bool { return !slices.Contains(by, text) })
	}
	return holds(f.table.key) || slices.ContainsFunc(f.table.sets, func(set orderedSet) bool {
		return (set.index == "" || dropped == nil || !dropped(set.index)) && f.table.whole(set) && holds(set.columns)
	})
}

// terms draws the columns of the table that the order has: those of a unique set, some of them, others, or none.
func (d *uniqueOrderDraw) terms(f orderedFrom) []string {
	var shown []string
	for _, name := range f.table.columns {
		if f.names[name] != "" {
			shown = append(shown, name)
		}
	}
	if shown == nil {
		return nil
	}
	var sets [][]string
	// part are the columns shown of a set of which a body hides another.
	var part []string
	for _, set := range f.table.sets {
		if _, ok := f.written(set.columns); !ok && f.table.whole(set) {
			part = slices.DeleteFunc(slices.Clone(set.columns), func(name string) bool { return f.names[name] == "" })
		}
		if _, ok := f.written(set.columns); ok {
			sets = append(sets, set.columns)
			if f.table.whole(set) {
				sets = append(sets, set.columns, set.columns)
			}
		}
	}
	var by []string
	switch n := d.r.IntN(12); {
	case len(part) > 0 && n%2 == 0:
		by = part
	case n < 7 && sets != nil:
		by = slices.Clone(sets[d.r.IntN(len(sets))])
	case n < 9 && sets != nil:
		by = slices.Clone(sets[d.r.IntN(len(sets))])[:1]
	case n < 10:
		if _, ok := f.written(f.table.key); ok {
			by = slices.Clone(f.table.key)
			by = by[:len(by)-d.r.IntN(2)]
		}
	}
	if other := shown[d.r.IntN(len(shown))]; !slices.Contains(by, other) && (by == nil || d.r.IntN(3) == 0) {
		by = append(by, other)
	}
	shuffle(d.r, by)
	texts, _ := f.written(by)
	return texts
}

// whole draws the columns of a unique set of the table that no row has NULL in, or what [uniqueOrderDraw.terms] draws where the rows
// show none.
func (d *uniqueOrderDraw) whole(f orderedFrom) []string {
	sets := slices.DeleteFunc(slices.Clone(f.table.sets), func(set orderedSet) bool {
		_, ok := f.written(set.columns)
		return !ok || !f.table.whole(set)
	})
	if len(sets) == 0 {
		return d.terms(f)
	}
	by, _ := f.written(sets[d.r.IntN(len(sets))].columns)
	shuffle(d.r, by)
	return by
}

// call of the form with the terms by, each of which can be descending.
func (d *uniqueOrderDraw) call(form orderedForm, by, more []string, directions map[string]string) Call {
	var terms []string
	for _, term := range by {
		terms = append(terms, term+directions[term])
	}
	return Call{Src: form.write(terms, more), Args: form.args, Supported: true, Query: !form.exec}
}

// ordered draws the order of the form. One that can tie is refused, whose call then comes next, or has what it lacks.
func (d *uniqueOrderDraw) ordered(form orderedForm) Call {
	var by []string
	terms := d.terms
	if d.sets {
		terms = d.whole
	}
	for _, f := range form.from {
		by = append(by, terms(f)...)
	}
	held := func() []string { return append(slices.Clone(form.has), by...) }
	if len(by) == 0 && form.kind == "window" {
		// A row_number needs an order.
		by = append(by, shownNames(form.from)[0])
	}
	shuffle(d.r, by)
	directions := map[string]string{}
	turn := func(terms []string) {
		for _, term := range terms {
			if _, ok := directions[term]; !ok {
				directions[term] = d.pick("", "", " desc")
			}
		}
	}
	turn(by)
	why, tied := "", false
	var more []string
	full := slices.Clone(by)
	add := func(terms []string) {
		for _, term := range terms {
			if !slices.Contains(full, term) {
				full = append(full, term)
			}
		}
	}
	indexes := func(string) bool { return true }
	for _, f := range form.from {
		var missing []string
		for _, name := range shownNames([]orderedFrom{f}) {
			if !slices.Contains(held(), name) {
				missing = append(missing, name)
			}
		}
		if f.tells(held(), nil) || form.distinct && missing == nil {
			continue
		}
		if form.list != nil && !slices.ContainsFunc(form.list, func(text string) bool {
			return slices.Contains(slices.Collect(maps.Values(f.names)), text) && !slices.Contains(held(), text)
		}) {
			continue
		}
		tied = true
		// The key, or a set that has no NULL and that no DROP INDEX takes away.
		var fix, items []string
		for _, name := range f.table.key {
			text := f.names[name]
			if item := f.hidden[name]; item != "" {
				items, text = append(items, item), item[strings.LastIndex(item, " ")+1:]
			}
			fix = append(fix, text)
		}
		why = "add the primary key to the order"
		for _, set := range f.table.sets {
			texts, ok := f.written(set.columns)
			if !ok {
				continue
			}
			has := !slices.ContainsFunc(texts, func(text string) bool { return !slices.Contains(held(), text) })
			switch whole := f.table.whole(set); {
			case has && !whole:
				why = "add the primary key after a unique column that takes NULL"
			case whole && set.index == "" && why == "add the primary key to the order" && (items != nil || d.r.IntN(2) == 0):
				why, fix, items = "add the columns of a unique set without NULL to the order", texts, nil
			}
		}
		if form.distinct && slices.Contains(fix, "") {
			why, fix = "add the other columns of a SELECT DISTINCT to the order", missing
		}
		add(fix)
		more = append(more, items...)
	}
	if !tied {
		turn(by)
		return d.call(form, by, nil, directions)
	}
	// A call between can drop an index that another table needs, for which the key comes too.
	for _, f := range form.from {
		if f.tells(append(slices.Clone(form.has), full...), indexes) {
			continue
		}
		for _, name := range f.table.key {
			text := f.names[name]
			if item := f.hidden[name]; item != "" {
				text = item[strings.LastIndex(item, " ")+1:]
				if !slices.Contains(more, item) {
					more = append(more, item)
				}
			}
			if text != "" {
				add([]string{text})
			}
		}
		if form.distinct {
			add(shownNames([]orderedFrom{f}))
		}
	}
	turn(full)
	c := d.call(form, full, more, directions)
	if d.r.IntN(2) == 0 {
		return c
	}
	c.Follows = form.kind + ": " + why
	refused := d.call(form, by, nil, directions)
	// The models know what the refusal names.
	refused.Refusal = c.Follows
	d.s.queue = append(d.s.queue, c)
	return refused
}

// orderBy writes the terms, or nothing for none.
func orderBy(by []string) string {
	if len(by) == 0 {
		return ""
	}
	return " order by " + strings.Join(by, ", ")
}

// limit draws a LIMIT, with an argument now and then.
func (d *uniqueOrderDraw) limit(args *[]any) string {
	if d.r.IntN(4) == 0 {
		*args = append(*args, int64(d.r.IntN(6)))
		return " limit ?"
	}
	return " limit " + d.pick("1", "2", "2", "3", "3", "5", "50", "0")
}

// where draws a condition on people with the prefix before the names of its columns, or none, and gives the text of the
// column that it pins, or "".
func (d *uniqueOrderDraw) where(prefix string, args *[]any) (where, pin string) {
	switch d.r.IntN(6) {
	case 0:
		*args = append(*args, int64(1+d.r.IntN(4)))
		return " where " + prefix + "a >= ?", ""
	case 1:
		where = " where " + prefix + d.pick("n is null", "c is null", "a = 2", "k > 4", "e > 'a'", "o = 3")
		if column, _, ok := strings.Cut(where, " = "); ok {
			pin = strings.TrimPrefix(column, " where ")
		}
	}
	return where, pin
}

// shows gives the texts of the columns of a list, or nil for that of every column.
func shows(list string) []string {
	if list == "*" {
		return nil
	}
	return strings.Split(list, ", ")
}

// list draws a select list of the columns, some of them in another order, with the prefix before each.
func (d *uniqueOrderDraw) list(columns []string, prefix string) string {
	names := slices.Clone(columns)
	shuffle(d.r, names)
	names = names[:1+d.r.IntN(len(names))]
	return prefix + strings.Join(names, ", "+prefix)
}

// plain draws a select of a table under a LIMIT.
func (s *uniqueOrderSequence) plain(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "select"}
	if d.r.IntN(5) == 0 {
		t := s.tables[1]
		list, limit := d.pick("*", d.list(t.columns, "")), d.limit(&form.args)
		form.from, form.list = []orderedFrom{t.all("")}, shows(list)
		form.write = func(by, _ []string) string { return "select " + list + " from rooms" + orderBy(by) + limit }
		return form
	}
	t := s.tables[0]
	list, from, prefix := d.pick("*", d.list(t.columns, "")), "people", ""
	form.from = []orderedFrom{t.all("")}
	switch d.r.IntN(6) {
	case 0:
		// The alias of an expression has the name of a column, which the order then does not have.
		hidden := d.pick("e", "a", "n")
		list = map[string]string{"e": "lower(e) as e", "a": "a * 0 as a", "n": "coalesce(n, 0) as n"}[hidden] + ", k"
		form.from = []orderedFrom{t.all("", hidden)}
		hiding := form
		hiding.args = nil
		where, pin := d.where("", &hiding.args)
		if pin != "" {
			where = ""
		}
		limit := d.limit(&hiding.args)
		hiding.write = func(by, _ []string) string {
			return "select " + list + " from people" + where + orderBy(append([]string{hidden}, by...)) + limit
		}
		return hiding
	case 1:
		list, from, prefix = d.list(t.columns, "x."), "people as x", "x."
		form.from = []orderedFrom{t.all(prefix)}
	}
	where, pin := d.where(prefix, &form.args)
	form.has, form.list = []string{pin}, shows(list)
	limit := d.limit(&form.args)
	form.write = func(by, _ []string) string { return "select " + list + " from " + from + where + orderBy(by) + limit }
	return form
}

// joined draws a FROM of the two tables, or of people twice.
func (s *uniqueOrderSequence) joined(d *uniqueOrderDraw) (string, []orderedFrom) {
	if d.sets || d.r.IntN(4) == 0 {
		// The set of rooms does not tell the rows of people without one apart, so the order needs the index of each set.
		d.sets = true
		return "people as p left join rooms as r on r.p = p.k", []orderedFrom{s.tables[0].all("p."), s.tables[1].all("r.")}
	}
	left := d.pick("", " left")
	switch d.r.IntN(5) {
	case 0:
		return "rooms as r" + left + " join people as p on p.k = r.p", []orderedFrom{s.tables[1].all("r."), s.tables[0].all("p.")}
	case 1:
		return "people as p" + left + " join people as r on r.k = p.o", []orderedFrom{s.tables[0].all("p."), s.tables[0].all("r.")}
	}
	return "people as p" + left + " join rooms as r on r.p = p.k", []orderedFrom{s.tables[0].all("p."), s.tables[1].all("r.")}
}

// join draws a join under a LIMIT.
func (s *uniqueOrderSequence) join(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "join"}
	from, tables := s.joined(d)
	form.from = tables
	list := "p.k, r.k, " + d.pick("p.e", "p.n, p.a", "p.a, p.b, p.c")
	where, pin := d.where("p.", &form.args)
	form.has, form.list = []string{pin}, shows(list)
	limit := d.limit(&form.args)
	form.write = func(by, _ []string) string { return "select " + list + " from " + from + where + orderBy(by) + limit }
	return form
}

// subquery draws a statement whose scalar subquery, or whose subquery of IN, has a LIMIT.
func (s *uniqueOrderSequence) subquery(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "subquery"}
	in := d.pick(" = ", " in ", " in ")
	head := d.pick("select k, d from rooms where p", "select k, d from rooms where p", "select k, d from rooms where p", "update rooms set w = null where p", "delete from rooms where p")
	form.exec = !strings.HasPrefix(head, "select")
	tail := ""
	if !form.exec {
		tail = d.pick("", " order by k limit 2", " order by k")
	}
	limit, column, from := " limit 1", "", "people"
	form.from = []orderedFrom{s.tables[0].all("")}
	if in == " in " && !form.exec && d.r.IntN(2) == 0 {
		// [JoinModel] judges the subquery of a select, and nothing the join in one of a write.
		column = "p."
		from, form.from = s.joined(d)
	}
	where, pin := d.where(column, &form.args)
	form.has, form.list = []string{pin}, []string{column + "k"}
	if in == " in " {
		limit = d.limit(&form.args)
	}
	form.write = func(by, _ []string) string {
		return head + in + "(select " + column + "k from " + from + where + orderBy(by) + limit + ")" + tail
	}
	return form
}

// inner draws a common table expression or a subquery in FROM of people, or, for the form of a body or of a window,
// of a join, with some of its columns, and gives what writes the select with the list around it, with more items in
// its own. It gives the form its rows, and says there whether they are those of a SELECT DISTINCT.
func (s *uniqueOrderSequence) inner(d *uniqueOrderDraw, form *orderedForm) (write func(list, tail string, more []string) string) {
	from, tables, prefixes := "people", []orderedFrom{s.tables[0].all("")}, []string{""}
	args, rows := &form.args, []orderedFrom(nil)
	if form.distinct = d.r.IntN(5) == 0; !form.distinct && form.kind != "distinct" && d.r.IntN(4) == 0 {
		from, tables = s.joined(d)
		prefixes = []string{from[strings.Index(from, " as ")+4:][:1] + "_", "p_"}
		if prefixes[0] == "p_" {
			prefixes[1] = "r_"
		}
	}
	var list []string
	for i, f := range tables {
		shown := orderedFrom{table: f.table, names: map[string]string{}, hidden: map[string]string{}}
		for _, name := range f.table.columns {
			item := name
			if prefixes[i] != "" {
				item = f.names[name] + " as " + prefixes[i] + name
			}
			if d.r.IntN(3) == 0 && (i > 0 || len(shown.names) > 0) {
				if !form.distinct {
					shown.hidden[name] = item
				}
				continue
			}
			list, shown.names[name] = append(list, item), prefixes[i]+name
		}
		rows = append(rows, shown)
	}
	shuffle(d.r, list)
	total := []string{", count(*) over () as total", ", 1 as one", "", ""}[d.r.IntN(4)]
	sel := "select "
	if form.distinct {
		sel, total = "select distinct ", ""
	}
	where, inside := "", ""
	if len(tables) == 1 {
		where, _ = d.where("", args)
	}
	if total == "" && !form.distinct && d.r.IntN(2) == 0 {
		// The body has the first rows by its keys, or by unique sets that no DROP INDEX takes away.
		var by []string
		for _, f := range tables {
			terms := d.terms(f)
			if d.r.IntN(2) == 0 || !f.tells(terms, func(string) bool { return true }) {
				terms, _ = f.written(f.table.key)
			}
			by = append(by, terms...)
		}
		inside = orderBy(by) + d.limit(args)
	}
	form.from = rows
	around := d.pick("select %[1]v from (%[2]v) as x%[3]v", "with x as (%[2]v) select %[1]v from x%[3]v")
	return func(outer, tail string, more []string) string {
		body := sel + strings.Join(append(slices.Clone(list), more...), ", ") + total + " from " + from + where + inside
		return fmt.Sprintf(around, outer, body, tail)
	}
}

// shown gives the names of the columns that the rows show, in an order that a seed repeats.
func shownNames(rows []orderedFrom) []string {
	var names []string
	for _, f := range rows {
		for _, name := range f.table.columns {
			if text := f.names[name]; text != "" {
				names = append(names, text)
			}
		}
	}
	return names
}

// body draws a select over a body under a LIMIT.
func (s *uniqueOrderSequence) body(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "body"}
	write := s.inner(d, &form)
	list, limit := d.list(shownNames(form.from), ""), d.limit(&form.args)
	form.write = func(by, more []string) string { return write(list, orderBy(by)+limit, more) }
	return form
}

// window draws a select with a row_number over a table, a join, or a body.
func (s *uniqueOrderSequence) window(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "window"}
	partition := ""
	part := func(term string) {
		if d.r.IntN(2) == 0 {
			partition, form.has = "partition by "+term, []string{term}
		}
	}
	number := func(by []string) string {
		return "row_number() over (" + strings.TrimSpace(partition+orderBy(by)) + ") as rn"
	}
	switch d.r.IntN(7) {
	case 0, 5, 6:
		d.sets = d.r.IntN(3) > 0
		from, rows := s.joined(d)
		form.from = rows
		part(d.pick("p.a", "p.c", "r.k"))
		form.write = func(by, _ []string) string { return "select p.k, r.k, " + number(by) + " from " + from }
		return form
	case 1:
		write := s.inner(d, &form)
		names := shownNames(form.from)
		list := d.list(names, "")
		part(names[d.r.IntN(len(names))])
		form.write = func(by, more []string) string { return write(list+", "+number(by), "", more) }
		return form
	}
	t := s.tables[0]
	form.from = []orderedFrom{t.all("")}
	part(d.pick("a", "a", "b", "b", "c", "n", "o"))
	list := d.list(t.columns, "")
	where, pin := d.where("", &form.args)
	form.has = append(form.has, pin)
	tail := d.pick("", "", " order by k limit 3")
	if len(t.key) > 1 {
		tail = ""
	}
	form.write = func(by, _ []string) string {
		return "select " + list + ", " + number(by) + " from people" + where + tail
	}
	return form
}

// distinct draws a SELECT DISTINCT of a table, of a join, or of a body under a LIMIT.
func (s *uniqueOrderSequence) distinct(d *uniqueOrderDraw) orderedForm {
	form := orderedForm{kind: "distinct"}
	from, rows := "people", []orderedFrom{s.tables[0].all("")}
	where, pin, test := "", "", false
	var write func(list, tail string, more []string) string
	switch d.r.IntN(6) {
	case 0, 5:
		from, rows = s.joined(d)
	case 1:
		write = s.inner(d, &form)
		rows = form.from
		rows[0].hidden = nil
		// All columns of a DISTINCT tell its rows apart, also for the test of one of them.
		test = form.distinct && d.r.IntN(2) == 0
	default:
		where, pin = d.where("", &form.args)
		form.has = []string{pin}
	}
	for i := range rows {
		if test {
			break
		}
		names := shownNames(rows[i : i+1])
		shuffle(d.r, names)
		for _, name := range names[min(len(names), 2+d.r.IntN(min(max(len(names)-2, 1), 3))):] {
			maps.DeleteFunc(rows[i].names, func(_, text string) bool { return text == name })
		}
	}
	form.from = rows
	columns := shownNames(rows)
	shuffle(d.r, columns)
	if pin != "" && !slices.Contains(columns, pin) {
		// A column that the list lacks could complete a set, which the form does not see.
		where, form.has = "", nil
	}
	form.distinct = true
	limit := d.limit(&form.args)
	form.write = func(by, _ []string) string {
		if write != nil {
			list := columns
			if test {
				list = append(slices.Clone(columns), columns[0]+" is null as z")
			}
			return write("distinct "+strings.Join(list, ", "), orderBy(by)+limit, nil)
		}
		return "select distinct " + strings.Join(columns, ", ") + " from " + from + where + orderBy(by) + limit
	}
	return form
}

// compound draws selects joined by UNION, of which one is over a body whose order needs a unique set or the key.
func (d *uniqueOrderDraw) compound() Call {
	var c Call
	arm := func(i int, column string) string {
		f := d.s.tables[i].all("")
		by := d.terms(f)
		if !f.tells(by, nil) {
			for _, name := range f.table.key {
				if !slices.Contains(by, name) {
					by = append(by, name)
				}
			}
		}
		return "select " + column + " from (select " + column + " from " + f.table.name + orderBy(by) + d.limit(&c.Args) + ")"
	}
	first := arm(0, d.pick("k", "n", "c"))
	c.Src = first + d.pick(" union all ", " union ") + arm(1, d.pick("k", "p", "w")) + d.pick("", " order by 1 limit 4", " order by 1")
	c.Supported, c.Query = true, true
	return c
}

// dropped draws a statement whose order holds a unique set without NULL, the DROP INDEX of the set, the statement again, the same with the
// key, which runs, and the CREATE INDEX that brings it back, now and then with an index that is not unique in between.
func (d *uniqueOrderDraw) dropped() Call {
	i := d.r.IntN(2)
	t := d.s.tables[i]
	var sets []orderedSet
	for _, set := range t.sets {
		if set.index != "" && t.whole(set) {
			sets = append(sets, set)
		}
	}
	if sets == nil {
		return d.write()
	}
	set := sets[d.r.IntN(len(sets))]
	queue := func(c Call) {
		c.Supported = true
		d.s.queue = append(d.s.queue, c)
	}
	drop := Call{Src: "drop index if exists " + set.index, Supported: true}
	again := d.r.IntN(3) == 0
	queue(drop)
	if again {
		queue(Call{Src: strings.Replace(set.create, "create unique index", "create index", 1)})
	}
	f, by := t.all(""), strings.Join(set.columns, ", ")
	key := strings.Join(t.key, ", ")
	write := func(by string) string { return "select * from " + t.name + " order by " + by + " limit 3" }
	if d.r.IntN(3) == 0 {
		write = func(by string) string {
			return "select " + key + ", row_number() over (order by " + by + ") as rn from " + t.name
		}
	}
	refused := Call{Src: write(by), Query: true}
	if !f.tells(set.columns, func(index string) bool { return index == set.index }) {
		refused.Refusal, refused.Form = followsDropped, "LIMIT under an ORDER BY that can tie"
		if strings.Contains(refused.Src, "row_number") {
			refused.Form = "row_number under an ORDER BY that can tie"
		}
	}
	queue(refused)
	if refused.Refusal != "" {
		with := by
		for _, name := range t.key {
			if !slices.Contains(set.columns, name) {
				with += ", " + name
			}
		}
		queue(Call{Src: write(with), Query: true, Follows: followsDropped})
	}
	if again {
		queue(drop)
	}
	queue(Call{Src: set.create})
	queue(Call{Src: write(by), Query: true})
	return Call{Src: write(by), Query: true, Supported: true}
}

// write draws a write of a table, which can meet a unique set, or a DELETE of some rows with the setup after it.
func (d *uniqueOrderDraw) write() Call {
	i := d.r.IntN(2)
	t := d.s.tables[i]
	switch d.r.IntN(5) {
	case 0:
		return Call{Src: "delete from " + t.name + " where k > " + d.pick("4", "8", "12"), Supported: true}
	case 1:
		var free []string
		for _, name := range t.columns {
			if t.takes(name) {
				free = append(free, name)
			}
		}
		if free != nil {
			return Call{Src: "update " + t.name + " set " + free[d.r.IntN(len(free))] + " = null where k < " + d.pick("4", "8"), Supported: true}
		}
	}
	return Call{Src: d.s.row(d.r, i, 1+d.r.IntN(20)) + d.pick(" on conflict do nothing", " on conflict do nothing", ""), Supported: true}
}
