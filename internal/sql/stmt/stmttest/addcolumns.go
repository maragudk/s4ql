package stmttest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// addSequence draws the calls of [Profile.AddColumns]: ALTER TABLE ADD COLUMN on two tables of its own,
// beside every kind of statement that reads and writes the columns that were added. It follows which
// columns each table has as if every statement succeeded and no transaction was rolled back, so most
// statements name columns that are there, and some do not.
type addSequence struct {
	tables [2]*addedTable
	// queue holds the setup, and then the calls that follow the advice of a refusal.
	queue []Call
}

// addedTable is a table of [addSequence].
type addedTable struct {
	name string
	// create is the text of its CREATE TABLE, and of its first index.
	create, index string
	// key and own are the columns that it is created with, own without the key, and added those that
	// were added since.
	key   string
	own   []string
	added []string
}

// addedNames are the names of the columns that are added. The first letter of each says its class, as
// [addDraw.class] reads it.
var addedNames = []string{"n1", "n2", "r1", "s1", "s2", "b1", `"s ""3"`, "N3"}

// addedName matches a name of [addedNames] in a text.
var addedName = regexp.MustCompile(`(^|\W)(` + strings.Join(addedNames, "|") + `)(\W|$)`)

// NamesAdded reports whether src names a column that a sequence of [Profile.AddColumns] adds.
func NamesAdded(src string) bool { return addedName.MatchString(src) }

// addDraw draws the parts of one call. Every part writes its arguments in the order of the text.
type addDraw struct {
	valuesDraw
}

// newAddSequence draws the tables.
func newAddSequence(r Rand) *addSequence {
	d := addDraw{valuesDraw{&timeDraw{r: r}}}
	c := &addedTable{name: "c", key: "k", own: []string{"n", "s"},
		create: "create table if not exists c (k int primary key, n int" + d.pick("", " not null default 4", " default (2 + 3)") + ", s text" + d.pick("", " default 'own'") + ") strict, without rowid",
		index:  "create index if not exists c_n on c (" + d.pick("n", "n desc, s", "s, n") + ")"}
	e := &addedTable{name: "E", key: "s", own: []string{"r"},
		create: "create table if not exists E (s text primary key, r real" + d.pick("", " not null default 0.5") + ") strict, without rowid",
		index:  "create index if not exists e_r on e (r" + d.pick("", " desc") + ")"}
	s := &addSequence{tables: [2]*addedTable{c, e}}
	for _, t := range s.tables {
		s.queue = append(s.queue, Call{Src: t.create, Supported: true})
	}
	for _, t := range s.tables {
		// Again, for a sequence whose first creation failed.
		s.queue = append(s.queue, Call{Src: t.create, Supported: true})
		if d.r.IntN(4) > 0 {
			s.queue = append(s.queue, d.with(func(d addDraw) string { return d.insert(t) }))
		}
		if d.r.IntN(2) == 0 {
			s.queue = append(s.queue, Call{Src: t.index, Supported: true})
		}
	}
	return s
}

// with gives the call of the text that f draws, with the arguments of f alone.
func (d addDraw) with(f func(d addDraw) string) Call {
	d = addDraw{valuesDraw{&timeDraw{r: d.r}}}
	return d.call(f(d))
}

// next call of the sequence.
func (s *addSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := addDraw{valuesDraw{&timeDraw{r: r}}}
	t := s.tables[[]int{0, 0, 1}[r.IntN(3)]]
	switch n := r.IntN(40); {
	case n < 10:
		return d.call(d.add(t))
	case n < 12:
		return s.refused(d, t)
	case n < 19:
		return d.call(d.insert(t))
	case n < 24:
		return d.call(d.update(t))
	case n < 27:
		return d.call(d.remove(t))
	case n < 28:
		return s.emptied(d, t)
	case n < 30:
		return d.call(t.create)
	case n < 31:
		t.added = nil
		s.queue = append(s.queue, Call{Src: t.create, Supported: true})
		return d.call("drop table " + t.name)
	case n < 33:
		if r.IntN(4) == 0 {
			return d.call("drop index if exists " + t.name + "_added")
		}
		c, last := d.column(t), t.own[0]
		if c == last {
			last = t.key
		}
		return d.call("create index if not exists " + t.name + "_added on " + t.name + " (" + c + d.pick("", " desc") + ", " + last + ")")
	}
	return d.call(d.read(t))
}

// class of the column c of t: n for an integer, r for a real, s for a text, and b for a blob.
func (d addDraw) class(c string) string {
	switch c := strings.ToLower(strings.Trim(c, `"`)); c {
	case "k":
		return "n"
	default:
		return c[:1]
	}
}

// column of t that was added, or now and then another, or one that was not added yet.
func (d addDraw) column(t *addedTable) string {
	switch n := d.r.IntN(24); {
	case n == 0:
		return addedNames[d.r.IntN(len(addedNames))]
	case n > 3 && len(t.added) > 0:
		return t.added[d.r.IntN(len(t.added))]
	}
	return t.own[d.r.IntN(len(t.own))]
}

// constant of the class, as a default takes it, and never NULL.
func (d addDraw) constant(class string) string {
	switch class {
	case "n":
		return d.pick("0", "7", "-3", "9223372036854775807", "(5)")
	case "r":
		return d.pick("0.5", "-0.0", "1e300", "(2.5)")
	case "b":
		return d.pick("x'00ff'", "x''", "X'aB'")
	}
	return d.pick("'dflt'", "''", "'it''s'", "'Æ☃'", "('par')")
}

// expression of the class, as a default takes it, and no constant for SQLite.
func (d addDraw) expression(class string) string {
	switch class {
	case "n":
		return d.pick("(1 + 2)", "(coalesce(null, 4))", "(unixepoch())", "(- 3 * 2)")
	case "r":
		return d.pick("(1.0 / 4)", "(julianday())")
	case "b":
		return "(randomblob(4))"
	}
	return d.pick("current_timestamp", "current_date", "(strftime('%Y-%m-%dT%H:%M:%fZ'))", "('id_' || lower(hex(randomblob(4))))", "('a' || 'b')")
}

// add a column to t, with each form of a default, with NOT NULL and without. One in eight has a name
// that the table has, a key, or a default that is not constant.
func (d addDraw) add(t *addedTable) string {
	var free []string
	for _, name := range addedNames {
		if !slices.Contains(t.added, name) {
			free = append(free, name)
		}
	}
	name := ""
	if len(free) == 0 || d.r.IntN(16) == 0 {
		name = d.pick(append([]string{t.key, strings.ToUpper(t.own[0])}, t.added...)...)
	} else {
		name = free[d.r.IntN(len(free))]
	}
	class := d.class(name)
	src := "alter table " + d.pick(t.name, strings.ToLower(t.name), `"`+t.name+`"`) + d.pick(" add column ", " add ", " ADD COLUMN ") + name + " " +
		map[string]string{"n": d.pick("int", "integer"), "r": "real", "s": "text", "b": "blob"}[class]
	takes := true
	var parts []string
	switch d.r.IntN(12) {
	case 0, 1:
	case 2, 3, 4:
		parts = []string{"default " + d.constant(class)}
	case 5, 6, 7:
		parts = []string{"not null", "default " + d.constant(class)}
	case 8:
		parts, takes = []string{"not null"}, false
	case 9:
		parts, takes = []string{"default " + d.pick("null", "(null)")}, true
		if d.r.IntN(2) == 0 {
			parts, takes = append(parts, "not null"), false
		}
	default:
		parts, takes = []string{"default " + d.expression(class)}, false
		if d.r.IntN(2) == 0 {
			parts = append(parts, "not null")
		}
	}
	if d.r.IntN(24) == 0 {
		parts, takes = append(parts, "primary key"), false
	} else if d.r.IntN(24) == 0 {
		parts, takes = []string{"default (" + t.own[0] + ")"}, false
	}
	if len(parts) > 1 && d.r.IntN(2) == 0 {
		slices.Reverse(parts)
	}
	if len(parts) > 0 {
		src += " " + strings.Join(parts, " ")
	}
	if takes || d.r.IntN(2) == 0 {
		// A column that only an empty table takes is there half the time, as far as the sequence knows.
		if slices.Contains(free, name) {
			t.added = append(t.added, name)
		}
	}
	return src
}

// put a value for the column c, of its class: NULL now and then, and otherwise a literal or a
// parameter of a few values, those of a default among them.
func (d addDraw) put(c string) string {
	switch d.r.IntN(20) {
	case 0:
		return "null"
	case 1:
		return d.param(nil)
	}
	if d.r.IntN(3) == 0 {
		return strings.Trim(d.constant(d.class(c)), "()")
	}
	switch d.class(c) {
	case "n":
		return d.param(int64(d.r.IntN(9)))
	case "r":
		return d.param(float64(d.r.IntN(6)) / 2)
	case "b":
		return d.param([]byte{byte(d.r.IntN(3))})
	}
	return d.param(d.pick("dflt", "a", "B", ""))
}

// keyOf a row of t, one of a few.
func (d addDraw) keyOf(t *addedTable) string {
	if d.class(t.key) == "n" {
		return d.param(int64(1 + d.r.IntN(12)))
	}
	return d.param(fmt.Sprint("e", d.r.IntN(10)))
}

// insert into t of one to three rows: without a list, for every column that it has, or with one that
// leaves some out, now and then with ON CONFLICT and with RETURNING.
func (d addDraw) insert(t *addedTable) string {
	all := slices.Concat(t.own, t.added)
	columns, list := all, ""
	if d.r.IntN(3) > 0 {
		columns = slices.DeleteFunc(slices.Clone(all), func(string) bool { return d.r.IntN(2) == 0 })
		list = " (" + strings.Join(append([]string{t.key}, columns...), ", ") + ")"
	}
	rows := make([]string, []int{1, 1, 2, 3}[d.r.IntN(4)])
	for i := range rows {
		row := []string{d.keyOf(t)}
		for _, c := range columns {
			row = append(row, d.put(c))
		}
		rows[i] = "(" + strings.Join(row, ", ") + ")"
	}
	src := "insert into " + t.name + list + " values " + strings.Join(rows, ", ")
	switch c := d.column(t); d.r.IntN(5) {
	case 0:
		src += " on conflict (" + t.key + ") do nothing"
	case 1, 2:
		src += " on conflict (" + t.key + ") do update set " + c + " = " + d.pick("excluded."+c, "excluded."+c, c)
		if other := d.column(t); other != c {
			src += ", " + other + " = " + d.put(other)
		}
	}
	return src + d.returning(t)
}

// returning is a RETURNING clause of t, or nothing.
func (d addDraw) returning(t *addedTable) string {
	return d.pick("", "", "", " returning *", " returning "+t.key+", "+d.column(t))
}

// where a column of t that was added has a value, that of its default among them, or a key is in a range.
func (d addDraw) where(t *addedTable) string {
	c := d.column(t)
	switch d.r.IntN(6) {
	case 0:
		return " where " + c + d.pick(" is null", " is not null")
	case 1:
		return " where " + t.key + d.pick(" = ", " > ", " <= ") + d.keyOf(t)
	case 2:
		return " where " + t.key + " > " + d.keyOf(t) + " and " + c + d.pick(" = ", " <> ") + d.put(c)
	}
	return " where " + c + d.pick(" = ", " = ", " <> ", " >= ") + d.put(c)
}

// update a column of t that was added, by a value, by another column, or by itself.
func (d addDraw) update(t *addedTable) string {
	c := d.column(t)
	value := ""
	switch class := d.class(c); {
	case class == "n" && d.r.IntN(3) == 0:
		value = c + " + " + d.param(int64(1))
	case class == "s" && d.r.IntN(3) == 0:
		value = c + " || " + d.param("+")
	default:
		value = d.put(c)
	}
	src := "update " + t.name + " set " + c + " = " + value
	if d.r.IntN(3) > 0 {
		src += d.where(t)
	}
	return src + d.returning(t)
}

// remove rows of t.
func (d addDraw) remove(t *addedTable) string {
	return "delete from " + t.name + d.where(t) + d.returning(t)
}

// emptied deletes the rows of t, and then adds a column that only a table without rows takes, which
// s4ql refuses in the transaction that deleted them. A constant default follows, as the refusal says.
func (s *addSequence) emptied(d addDraw, t *addedTable) Call {
	name := addedNames[d.r.IntN(len(addedNames))]
	class := d.class(name)
	typ := " " + map[string]string{"n": "int", "r": "real", "s": "text", "b": "blob"}[class]
	add := "alter table " + t.name + " add column " + name + typ
	s.queue = append(s.queue,
		Call{Src: add + d.pick(" not null", " default "+d.expression(class), " not null default "+d.expression(class)), Supported: true})
	if d.r.IntN(2) == 0 {
		s.queue = append(s.queue, Call{Src: add + " not null default " + d.constant(class), Supported: true, Follows: "give the column a constant default"})
	}
	s.queue = append(s.queue, d.with(func(d addDraw) string { return d.insert(t) }))
	if !slices.Contains(t.added, name) {
		t.added = append(t.added, name)
	}
	return d.call("delete from " + t.name)
}

// read rows of t: every column, one that was added, by it, in its order, and aggregates of it.
func (d addDraw) read(t *addedTable) string {
	c := d.column(t)
	switch d.r.IntN(7) {
	case 0, 1:
		return "select * from " + t.name
	case 2:
		return "select * from " + t.name + d.where(t)
	case 3:
		return "select " + c + ", " + t.key + " from " + t.name + d.where(t)
	case 4:
		return "select * from " + t.name + " order by " + c + d.pick("", " desc") + ", " + t.key + d.pick("", " limit 3")
	case 5:
		return "select count(*), count(" + c + "), min(" + c + "), max(" + c + ") from " + t.name
	}
	return "select " + c + ", count(*) from " + t.name + " group by " + c + " order by " + c
}

// refused gives a form of ALTER TABLE that s4ql refuses with advice, and puts the calls that follow it
// in the queue where they need no rows of the table.
func (s *addSequence) refused(d addDraw, t *addedTable) Call {
	refuse := func(src, why, advice string, then ...string) Call {
		for _, text := range then {
			s.queue = append(s.queue, Call{Src: text, Supported: true, Follows: why})
		}
		c := d.call(src)
		c.Supported, c.Refusal, c.Advice = false, why, advice
		return c
	}
	table, c := "alter table "+t.name, d.column(t)
	const rebuild = "; in one transaction, create a second table like it but without its foreign keys, copy the rows there with INSERT INTO ... SELECT, drop the table, create it "
	switch d.r.IntN(9) {
	case 0:
		return refuse(table+" rename to other", "make the table under the new name", "ALTER TABLE RENAME TO; in one transaction, create the table under the new name")
	case 1:
		return refuse(table+" rename "+d.pick("", "column ")+c+" to other", "make the table with the new name of the column", "ALTER TABLE RENAME COLUMN"+rebuild+"with the new name of the column")
	case 2:
		// The drop of a column runs, unless something holds it, so the call does not say that it does.
		c := d.call(table + " drop " + d.pick("", "column ") + c)
		c.Supported = false
		return c
	case 3:
		return refuse(table+" alter "+c+" set not null", "make the table with NOT NULL", "ALTER TABLE ALTER COLUMN SET NOT NULL"+rebuild+"with NOT NULL")
	case 4:
		return refuse(table+" alter column "+c+" drop not null", "make the table without NOT NULL", "ALTER TABLE ALTER COLUMN DROP NOT NULL"+rebuild+"without NOT NULL")
	case 5:
		return refuse(table+" add check ("+c+" is not null)", "check the values in the application", "ALTER TABLE ADD CHECK; check the values in the application, those of the rows that the table has and those of each later write")
	case 6:
		return refuse(table+" drop constraint nope", "drop no constraint", "ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name")
	case 7:
		return refuse(table+" add n2 int unique", "add the column without UNIQUE", "UNIQUE on an added column; add the column without it", table+" add n2 int")
	}
	return refuse(table+" add n1 int -- why", "put the comment after a semicolon", "comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon", table+" add n1 int; -- why")
}
