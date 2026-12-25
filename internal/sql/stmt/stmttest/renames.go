package stmttest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// renameSequence draws the calls of [Profile.Renames]: ALTER TABLE RENAME COLUMN and RENAME TO on three tables
// of its own, whose columns have every role that a name can have: in the primary key, in a unique constraint
// and a unique index, in an index, with a default, in a foreign key, and in the columns that one references.
// Between the renames come writes and reads by the new names and by the old, and other changes of the schema. It
// follows the names as if every statement succeeded and no transaction was rolled back. A rename back to the
// first name, which many are, makes that true again. A fourth table, [renameSequence.alone], needs none of that.
type renameSequence struct {
	tables []*renamedTable
	// queue holds the calls that come next.
	queue []Call
}

// renamedTable is a table of a [renameSequence].
type renamedTable struct {
	// name is the first name of the table, now the one that it has, and old the one before.
	name, now, old string
	columns        []*renamedColumn
	// key and references are the parts of its CREATE TABLE after its columns.
	key, references string
	indexes         []string
	// renamed is the column that the last rename gave another name, or nil.
	renamed *renamedColumn
}

// renamedColumn is a column of a [renamedTable], with its names as those of the table.
type renamedColumn struct {
	name, now, old string
	// class is n for an integer and s for a text. Every name that a column can have is of one class in every
	// table, and so is every place in the tables of five columns, so that a value fits also where a name is not
	// of the column that the sequence follows.
	class byte
	// rest is what follows the type of the column in the CREATE TABLE.
	rest string
}

// renamedName matches a name in a text that only a rename of a sequence of [Profile.Renames] gives.
var renamedName = regexp.MustCompile(`(?i)\w_2\b| 3"|"select"|"it""s"|"æ"`)

// NamesRenamed reports whether src has a name that only a rename of [Profile.Renames] gives.
func NamesRenamed(src string) bool { return renamedName.MatchString(src) }

// newRenameSequence draws the tables: the parent p, the child c, and e, which references itself.
func newRenameSequence(r Rand) *renameSequence {
	d := renameDraw{valuesDraw{&timeDraw{r: r}}}
	action := func() string { return d.pick("", " on delete cascade", " on delete set null") }
	column := func(name string, class byte, rest string) *renamedColumn {
		return &renamedColumn{name: name, now: name, old: name, class: class, rest: rest}
	}
	constraint := r.IntN(2) == 0
	p := &renamedTable{name: "p", columns: []*renamedColumn{
		column("id", 'n', d.pick(" primary key", " primary key", " not null primary key")),
		column("u", 's', map[bool]string{true: " unique"}[constraint]),
		column("n", 'n', d.pick("", " not null default 4", " default (2 + 3)")),
		column("v", 'n', d.pick("", " default 5", " default (- 3 * 2)")),
	}, indexes: []string{"create index if not exists p_n on p (" + d.pick("n", "n desc, u", "v, n") + ")"}}
	if !constraint {
		p.indexes = append([]string{"create unique index if not exists p_u on p (u)"}, p.indexes...)
	}
	c := &renamedTable{name: "c", columns: []*renamedColumn{
		column("k", 'n', " primary key"),
		column("a", 'n', " references p (id)"+action()),
		column("b", 's', d.pick(" references p (u)"+action(), " references p (u)"+action(), " unique")),
		column("n", 'n', d.pick("", " default 7", " unique")),
		column("t", 's', d.pick("", " default 'own'", " default ('a' || 'b')")),
	}, indexes: []string{"create index if not exists c_a on c (" + d.pick("a", "b, a", "a desc, t") + ")"}}
	e := &renamedTable{name: "E", columns: []*renamedColumn{
		column("x", 'n', ""), column("ux", 'n', ""), column("y", 's', ""), column("n", 'n', d.pick(" not null default 1", "")), column("uy", 's', d.pick("", " default 'y1'")),
	}, key: ", primary key (" + d.pick("x, y", "y, x") + ")" + d.pick("", ", unique (n, ux)"),
		references: ", foreign key (ux, uy) references E (x, y)" + d.pick("", " on delete cascade", " on delete set null"),
		indexes:    []string{"create index if not exists e_n on e (" + d.pick("n", "uy, n") + ")"}}
	if strings.HasSuffix(e.key, "ux)") {
		// SET NULL takes no column of a unique set.
		e.references = strings.TrimSuffix(e.references, " on delete set null")
	}
	s := &renameSequence{tables: []*renamedTable{p, c, e}}
	var setup []string
	for _, t := range s.tables {
		t.now, t.old = t.name, t.name
		setup = append(setup, t.create())
		if r.IntN(3) > 0 {
			setup = append(setup, t.indexes...)
		}
	}
	s.queue = append(s.queue, batch(setup))
	for _, t := range s.tables {
		s.queue = append(s.queue, d.with(func(d renameDraw) string { return d.rows(t) }))
	}
	return s
}

// create is the CREATE TABLE of the table under its first names.
func (t *renamedTable) create() string {
	var columns []string
	for _, c := range t.columns {
		columns = append(columns, c.name+" "+map[byte]string{'n': "int", 's': "text"}[c.class]+c.rest)
	}
	return "create table if not exists " + t.name + " (" + strings.Join(columns, ", ") + t.key + t.references + ") strict, without rowid"
}

// fresh sets the names of the table to its first ones.
func (t *renamedTable) fresh() {
	t.now, t.old = t.name, t.name
	for _, c := range t.columns {
		c.now, c.old = c.name, c.name
	}
}

// renameDraw draws the parts of one call. Every part writes its arguments in the order of the text.
type renameDraw struct {
	valuesDraw
}

// with gives the call of the text that f draws, with the arguments of f alone.
func (d renameDraw) with(f func(d renameDraw) string) Call {
	d = renameDraw{valuesDraw{&timeDraw{r: d.r}}}
	return d.call(f(d))
}

// next call of the sequence.
func (s *renameSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := renameDraw{valuesDraw{&timeDraw{r: r}}}
	t := s.tables[r.IntN(len(s.tables))]
	if r.IntN(10) == 0 {
		return s.again(d, t)
	}
	switch n := r.IntN(51); {
	case n >= 48:
		return s.alone(d)
	case n < 8:
		rename := d.call(d.renameColumn(t))
		if c := t.renamed; c != nil && r.IntN(3) > 0 {
			s.queue = append(s.queue, d.with(func(d renameDraw) string { return d.use(t, c) }))
		}
		return rename
	case n < 13:
		return d.call(s.renameTable(d, t))
	case n < 17:
		return s.exchange(d, t)
	case n < 18:
		return s.reused(d, t)
	case n < 20:
		return d.schema(t)
	case n < 27:
		return d.call(d.insert(t))
	case n < 31:
		return d.call(d.update(t))
	case n < 35:
		return d.call(d.remove(t))
	}
	return d.call(d.read(s, t))
}

// of gives the name of the table in a statement: the one that it has, and now and then the one before.
func (d renameDraw) of(t *renamedTable) string {
	if d.r.IntN(12) == 0 {
		return t.old
	}
	return t.now
}

// column of the table, by the name that it has, and now and then by the one before.
func (d renameDraw) column(t *renamedTable) (*renamedColumn, string) {
	c := t.columns[d.r.IntN(len(t.columns))]
	if d.r.IntN(16) == 0 {
		return c, c.old
	}
	return c, c.now
}

// other name for the one that starts as name: another case, a name of its own, one that is quoted, one of
// odd, or a first name of another, others, which it often still has.
func (d renameDraw) other(name string, odd, others []string) string {
	switch d.r.IntN(8) {
	case 0:
		return map[bool]string{true: strings.ToLower(name), false: strings.ToUpper(name)}[name != strings.ToLower(name)]
	case 1, 2, 3:
		return name + "_2"
	case 4:
		return `"` + name + ` 3"`
	case 5:
		return d.pick(odd...)
	}
	return others[d.r.IntN(len(others))]
}

// renameColumn renames a column of the table, back to its first name if it has another, more often than not.
func (d renameDraw) renameColumn(t *renamedTable) string {
	c, from := d.column(t)
	for _, o := range t.columns {
		if o.now != o.name && d.r.IntN(2) == 0 {
			c, from = o, o.now
		}
	}
	to := c.name
	if c.now == c.name || d.r.IntN(4) == 0 {
		var others []string
		for _, o := range t.columns {
			if o.class == c.class {
				others = append(others, o.name)
			}
		}
		to = d.other(c.name, map[byte][]string{'n': {`"select"`, `"it""s"`}, 's': {`"æ"`}}[c.class], others)
	}
	t.renamed = nil
	src := "alter table " + d.of(t) + " rename " + d.pick("", "column ", "column ") + from + " to " + to
	if !slices.ContainsFunc(t.columns, func(o *renamedColumn) bool { return o != c && foldName(o.now) == foldName(to) }) {
		c.old, c.now, t.renamed = c.now, to, c
	}
	return src
}

// use the column of the table that was just renamed as what its role makes it: with its default in an insert
// that leaves it out, as the target of a conflict, or in the condition that an index serves.
func (d renameDraw) use(t *renamedTable, c *renamedColumn) string {
	first, last := t.columns[0], t.columns[1]
	if t.key != "" {
		last = t.columns[2]
	}
	switch unique := strings.HasSuffix(c.rest, " unique"); {
	case unique && d.r.IntN(2) == 0:
		return "insert into " + t.now + " (" + first.now + ", " + c.now + ") values (" + d.param(int64(20+d.r.IntN(20))) + ", " + d.value(c, 1+d.r.IntN(5)) + ") on conflict (" + c.now + ") do nothing"
	case c != first && c != last && d.r.IntN(2) == 0:
		return "insert into " + t.now + " (" + first.now + ", " + last.now + ") values (" + d.param(int64(20+d.r.IntN(20))) + ", " + d.value(last, map[bool]int{true: 1 + d.r.IntN(4), false: 6 + d.r.IntN(30)}[t.name == "c"]) + ") returning *"
	}
	return "select * from " + t.now + " where " + c.now + " = " + d.value(c, 1+d.r.IntN(5))
}

// foldName of a name as a text writes it, as SQLite compares it with another.
func foldName(written string) string { return strings.ToLower(strings.Trim(written, `"`)) }

// renameTable renames the table, back to its first name if it has another, more often than not.
func (s *renameSequence) renameTable(d renameDraw, t *renamedTable) string {
	to := t.name
	if t.now == t.name || d.r.IntN(4) == 0 {
		to = d.other(t.name, []string{`"select"`, `"it""s"`, `"æ"`}, []string{"p", "c", "E", "p_n", "c_a"})
	}
	src := "alter table " + d.of(t) + " rename to " + to
	if !slices.ContainsFunc(s.tables, func(o *renamedTable) bool { return foldName(o.now) == foldName(to) }) && !strings.HasPrefix(to, "p_n") && to != "c_a" {
		t.old, t.now = t.now, to
	}
	return src
}

// exchange gives two columns of one class of the table, or two tables, each other's names, by three renames,
// mostly in one text. Any other order of them gives other names. A read or a write follows.
func (s *renameSequence) exchange(d renameDraw, t *renamedTable) Call {
	var a, b *string
	var rename string
	if d.r.IntN(3) == 0 {
		o := s.tables[d.r.IntN(len(s.tables))]
		if o == t {
			o = s.tables[0]
		}
		a, b, rename = &t.now, &o.now, "alter table %v rename to %v"
	} else {
		i := d.r.IntN(len(t.columns))
		c, o := t.columns[i], t.columns[d.r.IntN(len(t.columns))]
		if o.class != c.class {
			o = c
		}
		a, b, rename = &c.now, &o.now, "alter table "+t.now+" rename column %v to %v"
	}
	if a == b {
		return d.call(d.read(s, t))
	}
	renames := []string{fmt.Sprintf(rename, *a, "middle"), fmt.Sprintf(rename, *b, *a), fmt.Sprintf(rename, "middle", *b)}
	calls := []Call{batch(renames)}
	if d.r.IntN(4) == 0 {
		calls = []Call{d.call(renames[0]), d.call(renames[1]), d.call(renames[2])}
	}
	*a, *b = *b, *a
	calls = append(calls, d.with(func(d renameDraw) string { return d.insert(t) }), d.with(func(d renameDraw) string { return d.read(s, t) }))
	s.queue = append(s.queue, calls[1:]...)
	return calls[0]
}

// reused renames the table away and creates another under its first name, with rows.
func (s *renameSequence) reused(d renameDraw, t *renamedTable) Call {
	rename := "alter table " + t.now + " rename to " + t.name + "_2"
	t.fresh()
	s.queue = append(s.queue, d.with(func(d renameDraw) string { return d.rows(t) }), d.call("select * from "+t.name+"_2"),
		d.with(func(d renameDraw) string { return d.read(s, t) }))
	return batch([]string{rename, t.create()})
}

// alone makes a table that no other statement names, with an index, a unique set, and a default, and renames it
// or one of its columns, all in one text, which runs whatever the names of the other tables are. Two of
// the three statements that need the index, the unique set, and the default by the new name follow.
func (s *renameSequence) alone(d renameDraw) Call {
	names := []string{"w", "k", "u", "n", "v"}
	at := []int{0, 0, 1, 2, 3, 4, 4}[d.r.IntN(7)]
	unique := d.r.IntN(2) == 0
	create := "create table w (k int primary key, u text" + map[bool]string{true: " unique"}[unique] + ", n int, v int default " + d.pick("5", "(2 + 3)") + ") strict, without rowid"
	setup := []string{"drop table if exists w", "drop table if exists w_2", create, "create index w_n on w (n)"}
	if !unique {
		setup = append(setup, "create unique index w_u on w (u)")
	}
	setup = append(setup, "insert into w values (1, 'y1', 1, 1), (2, 'y2', 2, 2), (3, 'y3', 3, null)")
	was := names[at]
	names[at] = was + "_2"
	if at == 0 {
		setup = append(setup, "alter table w rename to w_2")
	} else {
		setup = append(setup, "alter table w rename "+d.pick("", "column ")+was+" to "+names[at])
	}
	table, k, u, n := names[0], names[1], names[2], names[3]
	uses := []Call{
		d.with(func(d renameDraw) string {
			return "insert into " + table + " (" + k + ", " + u + ") values (" + d.param(int64(4)) + ", 'y4') returning *"
		}),
		d.with(func(d renameDraw) string {
			return "insert into " + table + " (" + k + ", " + u + ") values (5, " + d.param("y"+d.pick("1", "2")) + ") on conflict (" + u + ") do nothing"
		}),
		d.with(func(d renameDraw) string {
			return "select * from " + table + " where " + n + " = " + d.param(int64(1+d.r.IntN(4)))
		}),
	}
	// The statement that needs the renamed column comes first.
	first := map[int]int{2: 1, 3: 2, 4: 0}[at]
	if at < 2 {
		first = d.r.IntN(len(uses))
	}
	s.queue = append(s.queue, uses[first], uses[(first+1)%len(uses)])
	return batch(setup)
}

// again gives the parent and the table with their rows, under their first names, where a call before did not
// succeed or a rename has moved them away.
func (s *renameSequence) again(d renameDraw, t *renamedTable) Call {
	var setup []string
	for _, o := range s.tables {
		if o == t || o == s.tables[0] {
			o.fresh()
			setup = append(append(setup, o.create()), o.indexes[len(o.indexes)-1])
			s.queue = append(s.queue, d.with(func(d renameDraw) string { return d.rows(o) }))
		}
	}
	return batch(setup)
}

// schema draws another change of the schema: the setup of the table again, an index under the names that the
// columns have, its drop, that of the table, or two columns that are added.
func (d renameDraw) schema(t *renamedTable) Call {
	switch d.r.IntN(7) {
	case 0:
		src := t.create()
		t.fresh()
		return d.call(src)
	case 1:
		return d.call(d.pick(t.indexes...))
	case 2:
		return d.call("drop index if exists " + strings.ToLower(t.name) + d.pick("_n", "_a", "_new"))
	case 3:
		return d.call("drop table " + d.of(t))
	case 4:
		// Two columns, so that p, which has four, never has five, whose places have other classes.
		add := "alter table " + d.of(t) + " add column "
		return batch([]string{add + d.pick("z", "z", t.columns[0].name) + " int" + d.pick("", " default 3"), add + "zz int"})
	}
	c, name := d.column(t)
	o, last := d.column(t)
	if c == o || foldName(name) == foldName(last) {
		return d.call("create index if not exists " + t.name + "_new on " + d.of(t) + " (" + name + ")")
	}
	return d.call("create index if not exists " + t.name + "_new on " + d.of(t) + " (" + name + d.pick("", " desc") + ", " + last + ")")
}

// put a value for the column, of its class and one of a few, or NULL now and then.
func (d renameDraw) put(c *renamedColumn) string {
	if d.r.IntN(10) == 0 {
		return "null"
	}
	return d.value(c, 1+d.r.IntN(5))
}

// value number n of the class of the column.
func (d renameDraw) value(c *renamedColumn, n int) string {
	if c.class == 'n' {
		if d.r.IntN(2) == 0 {
			return fmt.Sprint(n)
		}
		return d.param(int64(n))
	}
	if d.r.IntN(2) == 0 {
		return fmt.Sprintf("'y%v'", n)
	}
	return d.param(fmt.Sprint("y", n))
}

// rows of the setup, which reference each other by number.
func (d renameDraw) rows(t *renamedTable) string {
	var names, rows []string
	for _, c := range t.columns {
		names = append(names, c.name)
	}
	for n := range 4 {
		var values []string
		for _, c := range t.columns {
			values = append(values, map[byte]string{'n': fmt.Sprint(n + 1), 's': fmt.Sprintf("'y%v'", n+1)}[c.class])
		}
		rows = append(rows, "("+strings.Join(values, ", ")+")")
	}
	return "insert into " + t.name + " (" + strings.Join(names, ", ") + ") values " + strings.Join(rows, ", ") + " on conflict do nothing"
}

// insert rows into the table: with a list that leaves some columns out, or without one, and now and then with
// ON CONFLICT and with RETURNING.
func (d renameDraw) insert(t *renamedTable) string {
	columns, list := t.columns, ""
	if d.r.IntN(3) > 0 {
		columns = nil
		var names []string
		for i, c := range t.columns {
			name := c.now
			if d.r.IntN(40) == 0 {
				name = c.old
			}
			if (i < 2 || d.r.IntN(2) == 0) && !slices.ContainsFunc(names, func(other string) bool { return foldName(other) == foldName(name) }) {
				columns, names = append(columns, c), append(names, name)
			}
		}
		list = " (" + strings.Join(names, ", ") + ")"
	}
	rows := make([]string, 1+d.r.IntN(2))
	for i := range rows {
		var values []string
		for j, c := range columns {
			if j == 0 {
				values = append(values, d.param(int64(1+d.r.IntN(12))))
				continue
			}
			if c.name == "u" || c.name == "y" || strings.HasSuffix(c.rest, " unique") {
				// Mostly a value that no row has.
				values = append(values, d.value(c, 3+d.r.IntN(30)))
				continue
			}
			values = append(values, d.put(c))
		}
		rows[i] = "(" + strings.Join(values, ", ") + ")"
	}
	src := "insert into " + d.of(t) + list + " values " + strings.Join(rows, ", ")
	switch c, name := d.column(t); d.r.IntN(5) {
	case 0:
		src += " on conflict do nothing"
	case 1, 2:
		target := t.columns[0].now
		if t.key != "" {
			target += ", " + t.columns[2].now
		} else if d.r.IntN(3) == 0 {
			target = t.columns[1].now
		}
		if slices.ContainsFunc(strings.Split(target, ", "), func(of string) bool { return foldName(of) == foldName(name) }) {
			// s4ql refuses it, and the profile of upserts has it.
			break
		}
		value := "excluded." + name
		if d.r.IntN(3) == 0 {
			value = d.put(c)
		}
		src += " on conflict (" + target + ") do update set " + name + " = " + value
	}
	return src + d.returning(t)
}

// returning is a RETURNING clause of the table, or nothing.
func (d renameDraw) returning(t *renamedTable) string {
	_, name := d.column(t)
	return d.pick("", "", "", " returning *", " returning "+name)
}

// where a column of the table has a value.
func (d renameDraw) where(t *renamedTable) string {
	c, name := d.column(t)
	if d.r.IntN(8) == 0 {
		return " where " + name + d.pick(" is null", " is not null")
	}
	return " where " + name + d.pick(" = ", " = ", " >= ") + d.put(c)
}

// update a column of the table.
func (d renameDraw) update(t *renamedTable) string {
	c, name := d.column(t)
	src := "update " + d.of(t) + " set " + name + " = "
	if c.class == 'n' && d.r.IntN(3) == 0 {
		// Of the rows of one value, so that no order of the rows decides whether a unique set breaks.
		return src + name + " + " + d.param(int64(10)) + " where " + name + " = " + d.put(c) + d.returning(t)
	}
	return src + d.put(c) + d.where(t) + d.returning(t)
}

// remove rows of the table.
func (d renameDraw) remove(t *renamedTable) string {
	return "delete from " + d.of(t) + d.where(t) + d.returning(t)
}

// read rows of the table, or of the child and its parent.
func (d renameDraw) read(s *renameSequence, t *renamedTable) string {
	c, name := d.column(t)
	switch d.r.IntN(7) {
	case 0, 1:
		return "select * from " + d.of(t)
	case 2:
		return "select " + name + ", " + t.columns[0].now + " from " + d.of(t) + d.where(t)
	case 3:
		order := name + d.pick("", " desc")
		for _, last := range []string{t.columns[0].now, t.columns[2].now} {
			if foldName(last) != foldName(name) {
				order += ", " + last
			}
		}
		return "select * from " + d.of(t) + " order by " + order
	case 4:
		return "select count(*), max(" + name + ") from " + d.of(t) + " where " + name + d.pick(" > ", " <= ") + d.put(c)
	case 5:
		p, c := s.tables[0], s.tables[1]
		return "select x." + c.columns[0].now + ", y." + p.columns[2].now + " from " + d.of(c) + " as x " + d.pick("join ", "left join ") + d.of(p) + " as y on y." +
			d.pick(p.columns[0].now+" = x."+c.columns[1].now, p.columns[1].now+" = x."+c.columns[2].now)
	}
	return "select * from " + d.of(t) + d.where(t)
}
