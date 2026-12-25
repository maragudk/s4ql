package stmttest

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// snapshotSequence draws the calls of [Profile.Snapshots]: statements that leave a database with every form of a
// schema and every kind of value, which a snapshot has to say: keys of one column and of several, in another
// order than the columns; constraints of uniqueness before and after the key; indexes, unique and not, in
// another order than that of their names; defaults that are constants and that are computed; columns that are
// added to a table with rows; foreign keys that are written on a column and after the columns; tables without
// rows, and one with many; and drops. The setup comes again now and then, since a transaction can roll back any
// part of it, and a table can be dropped.
type snapshotSequence struct {
	stock *snapshotTable
	setup []string
	// queue holds the calls that come next.
	queue []Call
}

// snapshotTable is the table of a [snapshotSequence] whose columns are drawn.
type snapshotTable struct {
	columns []string
	key     []string
	unique  [][]string
	notNull []string
	// defaults of the columns that have one, as text.
	defaults map[string]string
	// added are the columns that an ALTER TABLE adds, which the table may not have yet.
	added []string
}

// snapshotTypes of the columns of the table stock, by their names. The key is of the first four.
var snapshotTypes = map[string]string{"k": "int", "l": "text", "m": "blob", "o": "integer", "a": "int", "b": "integer", "c": "real", "d": "text", "e": "blob", "f": "text"}

// snapshotAdded are the types of the columns that an ALTER TABLE can add to it.
var snapshotAdded = []string{"int", "real", "text", "blob", "integer"}

// keyed reports whether the column of the name is in the key or in a set of unique columns.
func (t *snapshotTable) keyed(name string) bool {
	return slices.Contains(t.key, name) || slices.ContainsFunc(t.unique, func(set []string) bool { return slices.Contains(set, name) })
}

// newSnapshotSequence draws the tables and their first rows.
func newSnapshotSequence(r Rand) *snapshotSequence {
	t := &snapshotTable{columns: []string{"k", "l", "m", "o", "a", "b", "c", "d", "e", "f"}, defaults: map[string]string{}}
	s := &snapshotSequence{stock: t}
	t.key = []string{"k", "l", "m", "o"}
	shuffle(r, t.key)
	t.key = t.key[:1+r.IntN(3)]
	shuffle(r, t.columns)
	for _, set := range [][]string{{"a"}, {"d"}, {"b", "a"}, {"c", "e"}} {
		if r.IntN(3) == 0 {
			t.unique = append(t.unique, set)
		}
	}
	shuffle(r, t.unique)
	d := &snapshotDraw{r: r, s: s}
	var texts, constraints []string
	key := " primary key"
	if len(t.key) > 1 || r.IntN(2) == 0 {
		constraints, key = append(constraints, "primary key ("+strings.Join(t.key, ", ")+")"), ""
	}
	own := map[string]bool{}
	for _, set := range t.unique {
		if len(set) == 1 && r.IntN(2) == 0 {
			own[set[0]] = true
			continue
		}
		constraints = append(constraints, "unique ("+strings.Join(set, ", ")+")")
	}
	shuffle(r, constraints)
	for _, name := range t.columns {
		text := name + " " + snapshotTypes[name]
		if !slices.Contains(t.key, name) && r.IntN(3) == 0 {
			t.notNull = append(t.notNull, name)
			text += " not null"
		}
		if r.IntN(2) == 0 {
			t.defaults[name] = d.dflt(name)
			text += " default " + t.defaults[name]
		}
		if t.key[0] == name {
			text += key
		}
		if own[name] {
			text += " unique"
		}
		texts = append(texts, text)
	}
	s.setup = append(s.setup, "create table if not exists stock ("+strings.Join(append(texts, constraints...), ", ")+") strict, without rowid")

	s.setup = append(s.setup, "create table if not exists bins (n int primary key, t text unique, v int) strict, without rowid")
	action := func() string { return []string{"", " on delete cascade", " on delete set null"}[r.IntN(3)] }
	moves := []string{"id int primary key", "bin int", "tag text", "up int", "v int"}
	for i, ref := range []string{"bins (n)", "bins (t)", "moves (id)"} {
		// Each on its column, after the columns, or not at all.
		switch text := " references " + ref + action(); r.IntN(5) {
		case 0:
		case 1, 2:
			moves[1+i] += text
		default:
			moves = append(moves, "foreign key ("+strings.Fields(moves[1+i])[0]+")"+text)
		}
	}
	// The names of the indexes are in another order than that of their creation.
	s.setup = append(s.setup,
		"create table if not exists moves ("+strings.Join(moves, ", ")+") strict, without rowid",
		"create table if not exists bulk (g int, h int, s text default 'none', w int, primary key (h, g)) strict, without rowid",
		"create index if not exists bulk_z on bulk (w)",
		"create index if not exists bulk_a on bulk (w desc, s)",
		"create table if not exists blank (x blob primary key, y real default 1.0) strict, without rowid")
	s.queue = []Call{batch(s.setup)}
	for range 3 {
		s.queue = append(s.queue, (&snapshotDraw{r: r, s: s}).insertStock())
	}
	s.queue = append(s.queue, (&snapshotDraw{r: r, s: s}).insertBins(), (&snapshotDraw{r: r, s: s}).insertBulk())
	return s
}

// next call: one from the queue, the setup again, a write, a change of the schema, or a query.
func (s *snapshotSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &snapshotDraw{r: r, s: s}
	switch n := r.IntN(60); {
	case n < 3:
		return batch(s.setup)
	case n < 13:
		return d.insertStock()
	case n < 16:
		return d.insertBins()
	case n < 22:
		return d.insertMoves()
	case n < 27:
		return d.insertBulk()
	case n < 32:
		return d.update()
	case n < 37:
		return d.delete()
	case n < 42:
		return d.addColumn()
	case n < 47:
		return d.createIndex()
	case n < 49:
		return d.call("drop index if exists " + d.pick("s1", "s2", "s3", "s4", "bulk_z", "bulk_a"))
	case n < 51:
		return d.call("drop table if exists " + d.pick("blank", "moves", "stock", "bulk"))
	}
	return d.query()
}

// snapshotDraw is a call as it is drawn.
type snapshotDraw struct {
	r Rand
	s *snapshotSequence
	// args are the arguments of the parameters so far, in the order of the text.
	args []any
}

func (d *snapshotDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func (d *snapshotDraw) call(src string) Call { return Call{Src: src, Args: d.args, Supported: true} }

func (d *snapshotDraw) written(v any) string {
	if d.r.IntN(2) == 0 {
		return valueSQL(v)
	}
	d.args = append(d.args, v)
	return "?"
}

// value of the type: an edge of it, or one of a few.
func (d *snapshotDraw) value(typ string) any {
	n := d.r.IntN(12)
	switch typ {
	case "int", "integer":
		return []int64{0, 1, 2, 3, 4, 5, 6, 7, -1, math.MaxInt64, -math.MaxInt64, 1 << 40}[n]
	case "real":
		return []float64{0, 1, 2, -3, 0.5, 0.1, 1e300, 5e-324, 1 << 53, -2.5, 100, 7}[n]
	case "text":
		return []string{"", "a", "A", "b", "ab", "it's", "é", "日本", " ", strings.Repeat("long ", 9), "0", "null"}[n]
	}
	return [][]byte{{}, {0}, {0, 0}, {0, 1}, {1, 0}, {255}, []byte("a"), []byte("it's"), {1, 2, 3}, make([]byte, 30), {0xc3}, {7}}[n]
}

// dflt draws the default of the column of the name: a constant, or a computed value.
func (d *snapshotDraw) dflt(name string) string {
	switch typ := snapshotTypes[name]; {
	case d.r.IntN(2) == 0:
		return valueSQL(d.value(typ))
	case typ == "text":
		return d.pick("('a' || 'b')", "(lower('ABC'))", "(hex(x'00ff') || lower('Z'))")
	case typ == "real":
		return d.pick("(1.5 + 2.5)", "(0.5 - 1.0)")
	case typ == "blob":
		return "x'0001'"
	}
	return d.pick("(1 + 2)", "(3 - 10)", "(2 * (3 - 1))")
}

// insertStock writes one row or two, whose columns without a value have their defaults, or an upsert.
func (d *snapshotDraw) insertStock() Call {
	t := d.s.stock
	var names []string
	for _, name := range t.columns {
		_, dflt := t.defaults[name]
		needed := slices.Contains(t.key, name) || slices.Contains(t.notNull, name)
		if needed && !dflt || d.r.IntN(4) > 0 {
			names = append(names, name)
		}
	}
	if names == nil {
		names = t.key
	}
	var rows []string
	for range 1 + d.r.IntN(3) {
		var values []string
		for _, name := range names {
			v := d.value(snapshotTypes[name])
			if !slices.Contains(t.key, name) && !slices.Contains(t.notNull, name) && d.r.IntN(4) == 0 {
				v = nil
			}
			values = append(values, d.written(v))
		}
		rows = append(rows, "("+strings.Join(values, ", ")+")")
	}
	src := "insert into stock (" + strings.Join(names, ", ") + ") values " + strings.Join(rows, ", ")
	if len(rows) > 1 || d.r.IntN(2) == 0 {
		src += " on conflict do nothing"
	} else if i := slices.IndexFunc(names, func(name string) bool { return !t.keyed(name) }); i >= 0 && d.r.IntN(2) == 0 {
		src += " on conflict (" + strings.Join(t.key, ", ") + ") do update set " + names[i] + " = excluded." + names[i]
	}
	return d.call(src)
}

func (d *snapshotDraw) insertBins() Call {
	var rows []string
	for range 3 + d.r.IntN(6) {
		n := d.r.IntN(12)
		rows = append(rows, fmt.Sprintf("(%v, %v, %v)", d.written(int64(n)), d.written(string(rune('a'+n))), d.written(int64(d.r.IntN(3)))))
	}
	return d.call("insert into bins (n, t, v) values " + strings.Join(rows, ", ") + " on conflict do nothing")
}

// insertMoves writes a row whose references find their parents more often than not.
func (d *snapshotDraw) insertMoves() Call {
	id := int64(d.r.IntN(30))
	reference := func(v any) string {
		if d.r.IntN(2) == 0 {
			v = nil
		}
		return d.written(v)
	}
	n := d.r.IntN(12)
	values := []string{d.written(id), reference(int64(n)), reference(string(rune('a' + d.r.IntN(12)))), reference([]int64{id, id - 1, id - 2}[d.r.IntN(3)]), d.written(int64(d.r.IntN(5)))}
	return d.call("insert into moves (id, bin, tag, up, v) values (" + strings.Join(values, ", ") + ") on conflict do nothing")
}

// insertBulk writes many rows, whose keys come in another order than they are written in.
func (d *snapshotDraw) insertBulk() Call {
	var rows []string
	first, step := d.r.IntN(200), 1+d.r.IntN(7)
	for i := range 10 + d.r.IntN(30) {
		s := "'none'"
		if d.r.IntN(3) > 0 {
			s = valueSQL(d.value("text"))
		}
		rows = append(rows, fmt.Sprintf("(%v, %v, %v, %v)", i%3, (first+i*step)%101, s, d.r.IntN(4)))
	}
	return d.call("insert into bulk (g, h, s, w) values " + strings.Join(rows, ", ") + " on conflict do nothing")
}

// update a column that is in no key.
func (d *snapshotDraw) update() Call {
	t := d.s.stock
	var free []string
	for _, name := range t.columns {
		if !t.keyed(name) {
			free = append(free, name)
		}
	}
	switch n := d.r.IntN(6); {
	case n < 3 && len(free) > 0:
		name := free[d.r.IntN(len(free))]
		src := "update stock set " + name + " = " + d.written(d.value(snapshotTypes[name]))
		return d.call(src + " where " + t.key[0] + " " + d.pick("=", ">=") + " " + d.written(d.value(snapshotTypes[t.key[0]])))
	case n < 4 && len(t.added) > 0:
		name := t.added[d.r.IntN(len(t.added))]
		return d.call("update stock set " + name + " = " + d.written(d.value(addedType(name))) + " where " + t.key[0] + " <= " + d.written(d.value(snapshotTypes[t.key[0]])))
	case n < 5:
		return d.call("update bulk set w = w + 1 where h < " + d.written(int64(d.r.IntN(100))))
	}
	return d.call("update moves set v = v + 1 where id > " + d.written(int64(d.r.IntN(30))))
}

func (d *snapshotDraw) delete() Call {
	t := d.s.stock
	switch d.r.IntN(5) {
	case 0:
		return d.call("delete from stock where " + t.key[0] + " = " + d.written(d.value(snapshotTypes[t.key[0]])))
	case 1:
		return d.call("delete from bins where n = " + d.written(int64(d.r.IntN(12))))
	case 2:
		return d.call("delete from moves where id = " + d.written(int64(d.r.IntN(30))))
	case 3:
		return d.call("delete from bulk where h > " + d.written(int64(20+d.r.IntN(100))))
	}
	return d.call("delete from " + d.pick("blank", "stock", "bulk", "moves"))
}

// addedType is the type of an added column, which its name says.
func addedType(name string) string { return snapshotAdded[(name[1]-'0')%byte(len(snapshotAdded))] }

// addColumn to stock or to blank, mostly with a default, which the rows that are there have from then on.
func (d *snapshotDraw) addColumn() Call {
	t := d.s.stock
	name := fmt.Sprint("z", d.r.IntN(8))
	text := " add column " + name + " " + addedType(name)
	switch d.r.IntN(5) {
	case 0:
	case 1:
		text += " default null"
	case 2:
		text += " not null default " + valueSQL(d.value(addedType(name)))
	default:
		text += " default " + valueSQL(d.value(addedType(name)))
	}
	table := d.pick("stock", "stock", "stock", "blank", "bulk")
	if table == "stock" && !slices.Contains(t.added, name) {
		t.added = append(t.added, name)
	}
	return d.call("alter table " + table + text)
}

// createIndex on stock, whose name says nothing of its place among the others.
func (d *snapshotDraw) createIndex() Call {
	t := d.s.stock
	names := slices.Clone(append(slices.Clone(t.columns), t.added...))
	shuffle(d.r, names)
	names = names[:1+d.r.IntN(3)]
	for i := range names {
		names[i] += d.pick("", "", " desc")
	}
	return d.call("create " + d.pick("", "", "unique ") + "index " + d.pick("", "if not exists ") + d.pick("s1", "s2", "s3", "s4") + " on stock (" + strings.Join(names, ", ") + ")")
}

// query a table, by a column that an index serves, or whole.
func (d *snapshotDraw) query() Call {
	t := d.s.stock
	c := Call{}
	switch d.r.IntN(6) {
	case 0:
		c = d.call("select * from stock order by " + strings.Join(t.key, ", "))
	case 1:
		name := t.columns[d.r.IntN(len(t.columns))]
		c = d.call("select * from stock where " + name + " " + d.pick("=", ">", "<=") + " " + d.written(d.value(snapshotTypes[name])))
	case 2:
		c = d.call("select h, g, s from bulk where w = " + d.written(int64(d.r.IntN(5))) + " order by h, g limit " + fmt.Sprint(1+d.r.IntN(9)))
	case 3:
		// Its rows tie, and come in the order of the index that the model of the plan chooses.
		c = d.call("select w, h, g from bulk order by w" + d.pick("", " desc"))
	case 4:
		c = d.call("select count(*) from " + d.pick("stock", "bins", "moves", "bulk", "blank"))
	default:
		c = d.call("select id, bin, tag, up, v from moves order by id")
	}
	c.Query = true
	return c
}
