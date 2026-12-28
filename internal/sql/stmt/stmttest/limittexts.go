package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// limitTextSequence draws the calls of [Profile.LimitTexts]: statements whose LIMIT, or whose row_number, the text
// decides or not, on the tables lines and stock. A statement starts as one that is decided, by conditions that pin
// columns of a key or of a unique set of which its order has the rest, or by a list that shows only what the order and
// the pins decide. It is then changed at one place now and then, and where that leaves the rows to tie, the statement is
// one that s4ql refuses, and the one that it started as follows it. The columns have few values, so that rows that tie
// come at every LIMIT, and the column t, which no set holds, tells them apart.
type limitTextSequence struct {
	lines, stock limitTable
	setup        []string
	indexes      []string
	// queue holds the setup, and the calls that follow a refusal.
	queue []Call
}

// limitTable is a table of a [limitTextSequence].
type limitTable struct {
	name    string
	columns []string
	// sets are the primary key and then the unique sets.
	sets [][]string
	// nulls are the columns that take NULL.
	nulls []string
}

// newLimitTextSequence draws the unique sets and the indexes of the tables, and their rows.
func newLimitTextSequence(r Rand) *limitTextSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &limitTextSequence{
		lines: limitTable{name: "lines", columns: []string{"g", "d", "k", "e", "u", "h", "n", "r", "t"}, sets: [][]string{{"g", "d", "k"}, {"g", "u"}, {"e"}}, nulls: []string{"e", "n"}},
		stock: limitTable{name: "stock", columns: []string{"k", "g", "d", "w", "c", "r"}, sets: [][]string{{"k"}, {"g", "k"}, {"c"}}, nulls: []string{"w", "c", "r"}},
	}
	e, c := "", ""
	if r.IntN(3) == 0 {
		s.lines.nulls, e = []string{"n"}, " not null"
	}
	if r.IntN(3) == 0 {
		s.stock.nulls, c = []string{"w", "r"}, " not null"
	}
	more := ""
	if r.IntN(2) == 0 {
		// A set with a column that takes NULL, or with a REAL.
		set := [][]string{{"n", "h"}, {"h", "r"}, {"u", "e"}}[r.IntN(3)]
		s.lines.sets, more = append(s.lines.sets, set), ", unique ("+strings.Join(set, ", ")+")"
	}
	s.setup = []string{
		"create table if not exists lines (g int, d text, k int, e text" + e + " unique, u int not null, h int not null, n int, r real not null, t text not null, primary key (g, d, k), unique (g, u)" + more + ") strict, without rowid",
		"create table if not exists stock (k int primary key, g int not null, d text not null, w int, c text" + c + " unique, r real, unique (g, k)) strict, without rowid",
	}
	for i := range s.lines.sets[1:] {
		// The UNIQUE of the column e comes first, and the second is the primary key.
		s.indexes = append(s.indexes, fmt.Sprint("sqlite_autoindex_lines_", []int{1, 3, 4}[i]))
	}
	s.indexes = append(s.indexes, "sqlite_autoindex_stock_2", "sqlite_autoindex_stock_3")
	if r.IntN(4) > 0 {
		s.indexes = append(s.indexes, "lines_i")
		s.setup = append(s.setup, "create index if not exists lines_i on lines ("+pick("h", "h, n", "g, h", "n desc", "r, h", "d, g", "h desc, d")+")")
	}
	if r.IntN(3) == 0 {
		s.indexes = append(s.indexes, "stock_i")
		s.setup = append(s.setup, "create index if not exists stock_i on stock ("+pick("w", "d, g", "w desc, d", "r")+")")
	}
	for i := range 14 + r.IntN(8) {
		s.setup = append(s.setup, s.line(r, i))
	}
	for i := range 6 + r.IntN(4) {
		s.setup = append(s.setup, s.item(r, 1+i*5%11))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// line writes the insert of a row into lines, whose text t no other row has that i is not of.
func (s *limitTextSequence) line(r Rand, i int) string {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	e := "'" + pick("a", "b", "c", "d", "e", "f", "g", "h", "A", "aa", "ab", "ba", "bb", "") + "'"
	if slices.Contains(s.lines.nulls, "e") && r.IntN(3) == 0 {
		e = "null"
	}
	return fmt.Sprintf("insert into lines values (%v, '%v', %v, %v, %v, %v, %v, %v, 't%v') on conflict do nothing", pick("1", "1", "1", "2", "2", "3"), pick("a", "a", "b"), 1+r.IntN(4),
		e, 1+r.IntN(6), 1+r.IntN(3), pick("1", "2", "2", "3", "null", "null"), pick("0.0", "-0.0", "0.0", "-0.0", "0.5", "1.5"), i)
}

// item writes the insert of a row with the key k into stock.
func (s *limitTextSequence) item(r Rand, k int) string {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	c := "'" + pick("a", "b", "c", "d", "e", "f", "g") + "'"
	if slices.Contains(s.stock.nulls, "c") && r.IntN(3) == 0 {
		c = "null"
	}
	return fmt.Sprintf("insert into stock values (%v, %v, '%v', %v, %v, %v) on conflict do nothing", k, 1+r.IntN(3), pick("a", "b"), pick("1", "2", "2", "null"), c, pick("0.0", "-0.0", "0.5", "null"))
}

// next call: one of the queue, the setup again, a write, or a statement with a LIMIT.
func (s *limitTextSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &limitDraw{r: r, s: s}
	switch n := r.IntN(40); {
	case n == 0:
		return batch(s.setup)
	case n < 5:
		return d.write()
	case n < 15:
		d.form, d.refs = "select", []limitRef{{table: s.lines}}
		if r.IntN(5) == 0 {
			d.refs = []limitRef{{table: s.stock}}
		}
	case n < 21:
		d.join()
	case n < 28:
		d.subquery()
	case n < 32:
		d.body()
	case n < 35:
		d.form, d.refs = d.pick("window", "number"), []limitRef{{table: s.lines}}
	case n < 39:
		d.form, d.distinct, d.refs = "distinct", true, []limitRef{{table: s.lines}}
		if r.IntN(3) == 0 {
			d.join()
			d.form = "distinct"
		}
	default:
		return d.groups()
	}
	return d.call()
}

// limitRef is a table of a FROM, and the prefix that its columns have.
type limitRef struct {
	table  limitTable
	prefix string
}

// holdsReal reports whether the column of the name is a REAL.
func holdsReal(column string) bool { return column == "r" }

// holdsText reports whether the column of the name is a TEXT.
func holdsText(column string) bool { return slices.Contains([]string{"d", "e", "t", "c"}, column) }

// limitTest is a condition on a column of the ref at a position.
type limitTest struct {
	ref    int
	column string
	text   string
	args   []any
	// pins is whether every row that passes has one value in the column, and by names what it has it from.
	pins bool
	by   string
	// on is whether it stands in the ON of the join, and inside whether in the body.
	on, inside bool
}

// limitTerm is a term of the ORDER BY.
type limitTerm struct {
	ref          int
	column, turn string
}

// limitItem is an item of the list, and the columns of the ref that it reads. Bare is whether it is a column alone.
type limitItem struct {
	ref     int
	columns []string
	text    string
	bare    bool
}

// limitDraw is a statement as it is drawn.
type limitDraw struct {
	r    Rand
	s    *limitTextSequence
	form string
	refs []limitRef
	// from is the text of a join up to its ON, and left whether it is a left join.
	from string
	left bool
	// outer are the columns of the statement around a correlated subquery, by the name of the column that they are
	// compared with.
	outer map[string]string
	// shows is the column of the statement around a correlated subquery that the subquery gives in place of one of its own,
	// or "".
	shows string
	// one is whether the list has one column, of integers unless shows is set.
	one, distinct bool
	// loose is whether every LIMIT does, that of an EXISTS.
	loose bool
	// head and tail stand around the select, and shown are the columns that a body shows, or nil without one.
	head, tail string
	exec       bool
	shown      []string
	around     string
	maximum    string

	tests []limitTest
	order []limitTerm
	list  []limitItem
}

func (d *limitDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// value of the column, as a literal and as an argument.
func (d *limitDraw) value(column string) (string, any) {
	switch column {
	case "d":
		v := d.pick("a", "a", "b")
		return "'" + v + "'", v
	case "e", "c", "t":
		v := d.pick("a", "b", "c", "d", "e", "A")
		return "'" + v + "'", v
	case "r":
		v := []float64{0, 0, 0.5}[d.r.IntN(3)]
		return map[float64]string{0: d.pick("0.0", "-0.0"), 0.5: "0.5"}[v], v
	}
	v := 1 + d.r.IntN(3)
	return fmt.Sprint(v), int64(v)
}

// pin draws a condition that pins the column of the ref i.
func (d *limitDraw) pin(i int, column string) limitTest {
	name := d.refs[i].prefix + column
	literal, value := d.value(column)
	t := limitTest{ref: i, column: column, pins: true}
	outer := d.outer[column]
	switch n := d.r.IntN(12); {
	case outer != "" && n < 9:
		t.text, t.by = name+" = "+outer, "a column of the statement around it"
	case n < 3:
		t.text, t.by = name+" = "+literal, "a literal"
	case n < 4:
		t.text, t.by = literal+" = "+name, "a literal"
	case n < 9:
		t.text, t.args, t.by = name+" = ?", []any{value}, "a parameter"
	case n < 10 && column == "d" && d.head == "":
		t.text, t.by = name+" = lower('"+d.pick("A", "B")+"')", "an expression"
	case n < 10 && d.head == "" && slices.Contains([]string{"g", "k", "u", "h", "n", "w"}, column):
		t.text, t.args, t.by = name+" = ? + 1", []any{value.(int64) - 1}, "an expression"
	case n < 12 && column == "g" && d.shown == nil && d.head == "":
		t.text, t.by = name+" = (select "+d.pick("min(k)", "max(g)")+" from stock)", "a subquery"
	default:
		t.text, t.by = name+" = "+literal, "a literal"
	}
	t.on = d.from != "" && d.r.IntN(3) == 0
	if t.on && d.left {
		t.pins = false
	}
	return t
}

// loosen gives a condition on the column of t that pins nothing, and what the one that pins has that it lacks.
func (d *limitDraw) loosen(t limitTest) (limitTest, string) {
	name := d.refs[t.ref].prefix + t.column
	literal, _ := d.value(t.column)
	free := limitTest{ref: t.ref, column: t.column, on: t.on && !d.left}
	switch n := d.r.IntN(12); {
	case n < 2, n >= 4 && d.exec && strings.HasSuffix(d.head, " = ("):
		// The rules of the scalar subquery of a write know no OR.
		free.text = name + " in (" + literal + ")"
		return free, "compare with = in place of IN"
	case n < 6 && slices.Contains(d.refs[t.ref].table.nulls, t.column):
		free.text = name + " is null"
		return free, "compare with = in place of IS NULL"
	case n < 4:
		free.text = name + " >= " + literal + " and " + name + " <= " + literal
		return free, "compare with = in place of a range"
	case n < 6 && !holdsReal(t.column) && d.head == "":
		other := map[string]string{"g": "k", "k": "g", "u": "k", "h": "g", "n": "h", "e": "d", "c": "d", "w": "g"}[t.column]
		if t.column == "d" {
			other = map[string]string{"lines": "e", "stock": "c"}[d.refs[t.ref].table.name]
		}
		if d.shown == nil || slices.Contains(d.shown, other) {
			free.text = name + " = " + d.refs[t.ref].prefix + other
			return free, "compare with a value in place of a column"
		}
	case n < 8 && d.shown != nil:
		free.text, free.inside = t.column+" = "+literal, true
		return free, "pin around the body in place of in it"
	case n < 9 && d.left:
		free.text, free.on = name+" = "+literal, true
		return free, "pin in WHERE in place of the ON of a left join"
	}
	other, _ := d.value(t.column)
	free.text = "(" + name + " = " + literal + " or " + name + " = " + other + ")"
	if d.r.IntN(2) == 0 {
		column := d.columns(t.ref)[d.r.IntN(len(d.columns(t.ref)))]
		other, _ = d.value(column)
		free.text = "(" + name + " = " + literal + " or " + d.refs[t.ref].prefix + column + " = " + other + ")"
	}
	return free, "pin outside of an OR"
}

// columns gives the columns of the ref i that the statement can name.
func (d *limitDraw) columns(i int) []string {
	if d.shown != nil {
		return d.shown
	}
	return d.refs[i].table.columns
}

// join has the two tables, in either order.
func (d *limitDraw) join() {
	d.form, d.left = "join", d.r.IntN(2) == 0
	left := map[bool]string{true: " left"}[d.left]
	d.refs = []limitRef{{d.s.lines, "l."}, {d.s.stock, "s."}}
	d.from = "lines as l" + left + " join stock as s on s.g = l.g"
	if d.r.IntN(2) == 0 {
		d.refs = []limitRef{{d.s.stock, "s."}, {d.s.lines, "l."}}
		d.from = "stock as s" + left + " join lines as l on l.g = s.g" + d.pick("", " and l.d = s.d")
	}
}

// subquery has a statement around it: one of IN, a scalar one, a correlated one, or EXISTS.
func (d *limitDraw) subquery() {
	d.form, d.one, d.refs, d.maximum = "subquery", true, []limitRef{{table: d.s.lines}}, "1"
	switch n := d.r.IntN(12); {
	case n < 4:
		d.form, d.maximum = "subquery of IN", ""
		d.head = d.pick("select k, d from stock where k in (", "select k, w from stock where g in (", "update stock set w = 2 where k in (", "delete from stock where k in (")
	case n < 7:
		d.head = d.pick("select k, d from stock where k = (", "select k, w from stock where g = (", "update stock set w = 2 where k = (")
	case n < 11:
		d.form, d.one, d.outer, d.tail = "correlated subquery", true, map[string]string{"g": "s.g", "d": "s.d", "h": "s.k"}, ") as x from stock as s order by s.k"
		d.head = "select s.k, ("
		d.refs[0].prefix = "l."
	default:
		d.form, d.outer, d.loose, d.maximum = "EXISTS", map[string]string{"g": "s.g"}, true, ""
		d.head, d.tail = "select s.k from stock as s where "+d.pick("", "not ")+"exists (", ") order by s.k"
		d.refs[0].prefix = "l."
	}
	if d.tail == "" {
		d.tail = ")"
	}
	if d.exec = !strings.HasPrefix(d.head, "select"); !d.exec && d.tail == ")" {
		d.tail += " order by k"
	}
}

// body is a common table expression or a subquery in FROM of lines that shows some columns.
func (d *limitDraw) body() {
	d.form, d.refs = "body", []limitRef{{table: d.s.lines}}
	d.shown = []string{"t"}
	for _, name := range d.s.lines.columns {
		if name != "t" && d.r.IntN(4) > 0 {
			d.shown = append(d.shown, name)
		}
	}
	more := d.pick("", "", ", count(*) over () as total")
	d.around = d.pick("select %[1]v from (select "+strings.Join(d.shown, ", ")+more+" from lines%[2]v) as x%[3]v", "with x as (select "+strings.Join(d.shown, ", ")+more+" from lines%[2]v) select %[1]v from x%[3]v")
	d.distinct = d.r.IntN(5) == 0
}

// decide draws the conditions, the order, and the list of a statement whose rows do not tie or show the same.
func (d *limitDraw) decide() {
	byList := d.r.IntN(5) < 2 && d.form != "window" && d.form != "number" && d.shown == nil
	for i, ref := range d.refs {
		var sets [][]string
		for _, set := range ref.table.sets {
			if !slices.ContainsFunc(set, func(c string) bool { return !slices.Contains(d.columns(i), c) }) {
				sets = append(sets, set)
			}
		}
		if byList || sets == nil && !d.distinct {
			// Some columns are pinned or ordered, and the list has no other.
			for _, column := range d.columns(i) {
				// A REAL comes more often, which decides nothing that shows it.
				least := 0
				if holdsReal(column) {
					least = 3
				}
				switch n := d.r.IntN(12); {
				case column == "t":
				case n < 1+least/2:
					d.tests = append(d.tests, d.pin(i, column))
				case n < 3+least:
					d.order = append(d.order, limitTerm{i, column, ""})
				}
			}
			continue
		}
		if sets == nil {
			continue
		}
		// The key most often, which has the most columns to leave one of.
		set := sets[0]
		if d.r.IntN(2) == 0 {
			set = sets[d.r.IntN(len(sets))]
		}
		share := 1 + d.r.IntN(3)
		for _, column := range set {
			if d.r.IntN(4) < share || slices.Contains(ref.table.nulls, column) {
				d.tests = append(d.tests, d.pin(i, column))
			} else {
				d.order = append(d.order, limitTerm{i, column, ""})
			}
		}
	}
	for i := range d.refs {
		if d.r.IntN(5) == 0 {
			column := d.columns(i)[d.r.IntN(len(d.columns(i)))]
			if !slices.ContainsFunc(d.order, func(t limitTerm) bool { return t.ref == i && t.column == column }) {
				d.order = append(d.order, limitTerm{i, column, ""})
			}
		}
	}
	if d.form == "number" && len(d.order) == 0 {
		// A row_number needs an order, whatever the conditions pin.
		d.order = append(d.order, limitTerm{0, "h", ""})
	}
	shuffle(d.r, d.order)
	shuffle(d.r, d.tests)
	for i := range d.order {
		d.order[i].turn = d.pick("", "", " desc")
	}
	d.lists(byList)
	d.listOrder()
}

// listOrder has a SELECT DISTINCT list what its order has, without which s4ql refuses it.
func (d *limitDraw) listOrder() {
	for _, t := range d.order {
		if d.distinct && !slices.ContainsFunc(d.list, func(it limitItem) bool { return it.bare && it.ref == t.ref && it.columns[0] == t.column }) {
			d.list = append(d.list, limitItem{ref: t.ref, columns: []string{t.column}, text: d.refs[t.ref].prefix + t.column, bare: true})
		}
	}
}

// lists draws the list: of what the order and the pins decide if fixed, or of any columns.
func (d *limitDraw) lists(fixed bool) {
	for i := range d.refs {
		var columns []string
		for _, column := range d.columns(i) {
			if !fixed && (!d.one || !holdsText(column) && !holdsReal(column)) || fixed && d.decides(i, column) && (!d.one || !holdsText(column)) {
				columns = append(columns, column)
			}
		}
		if len(columns) == 0 {
			continue
		}
		shuffle(d.r, columns)
		if d.one {
			columns = columns[:1]
		} else {
			columns = columns[:1+d.r.IntN(min(len(columns), 3))]
		}
		if !fixed && !d.one && d.refs[i].table.name == "lines" && !slices.Contains(columns, "t") && !d.distinct {
			columns = append(columns, "t")
		}
		for _, column := range columns {
			d.list = append(d.list, d.item(i, column))
		}
	}
	switch {
	case len(d.list) > 0:
	case d.one:
		// A scalar subquery gives a column, which the order then has.
		d.order = append(d.order, limitTerm{0, "h", ""})
		d.list = append(d.list, limitItem{columns: []string{"h"}, text: d.refs[0].prefix + "h", bare: true})
	default:
		d.list = append(d.list, limitItem{text: d.pick("1", "'x'", "null", "2 + 3")})
	}
}

// item of the list that reads the column of the ref i, most often the column itself.
func (d *limitDraw) item(i int, column string) limitItem {
	name := d.refs[i].prefix + column
	it := limitItem{ref: i, columns: []string{column}, text: name, bare: true}
	if d.one || d.r.IntN(4) > 0 {
		return it
	}
	it.bare = false
	switch column {
	case "d", "e", "c", "t":
		it.text = d.pick(name+" || '?'", name+" is null", name+" || '!'")
		if d.form == "select" || d.form == "join" {
			it.text = d.pick("upper("+name+")", it.text)
		}
	case "r":
		it.text = d.pick(name+" + 0.0", name+" * 2.0")
	default:
		it.text = d.pick(name+" * 2", name+" is null", "-"+name)
		if d.form == "select" || d.form == "join" {
			it.text = d.pick("coalesce("+name+", 0)", it.text, it.text)
		}
	}
	return it
}

// pinned reports whether a condition pins the column of the ref i.
func (d *limitDraw) pinned(i int, column string) bool {
	return slices.ContainsFunc(d.tests, func(t limitTest) bool { return t.pins && t.ref == i && t.column == column })
}

// ordered reports whether the order has the column of the ref i.
func (d *limitDraw) ordered(i int, column string) bool {
	return slices.ContainsFunc(d.order, func(t limitTerm) bool { return t.ref == i && t.column == column })
}

// decides reports whether rows that tie show the same in the column of the ref i, since the order has it or a condition
// pins it.
func (d *limitDraw) decides(i int, column string) bool {
	return !holdsReal(column) && (d.pinned(i, column) || d.ordered(i, column))
}

// apart reports whether the order and the pins tell the rows of the ref i apart, and names what does.
func (d *limitDraw) apart(i int) string {
	shows := func(set []string) bool {
		return d.shown == nil || !slices.ContainsFunc(set, func(column string) bool { return !slices.Contains(d.shown, column) })
	}
	if !slices.ContainsFunc(d.refs[i].table.sets, func(set []string) bool {
		return shows(set) && !slices.ContainsFunc(set, func(column string) bool { return slices.Contains(d.refs[i].table.nulls, column) })
	}) {
		// A set that takes NULL counts for a body only beside one that tells all of its rows apart.
		return ""
	}
	best := ""
	for at, set := range d.refs[i].table.sets {
		pins := 0
		if !shows(set) || slices.ContainsFunc(set, func(column string) bool {
			if d.pinned(i, column) {
				pins++
				return false
			}
			return !d.ordered(i, column) || slices.Contains(d.refs[i].table.nulls, column)
		}) {
			continue
		}
		what := map[bool]string{true: "a key", false: "a unique set"}[at == 0]
		switch pins {
		case 0:
			return "an order"
		case len(set):
			best = "a pin of " + what
		default:
			best = "a pin of a part of " + what
		}
	}
	return best
}

// decided names what decides the statement, or is "" for one that can tie rows that show other values.
func (d *limitDraw) decided() string {
	if d.loose {
		return "no value of a row"
	}
	why := ""
	for i := range d.refs {
		how := d.apart(i)
		if how == "" {
			if d.form == "window" || d.form == "number" || d.shown != nil && !d.distinct {
				return ""
			}
			for _, it := range d.list {
				if it.ref == i && slices.ContainsFunc(it.columns, func(column string) bool {
					return (!it.bare || !d.distinct || !d.ordered(i, column)) && (d.shown != nil || !d.decides(i, column))
				}) {
					return ""
				}
			}
			how = "a list"
			if d.shows != "" {
				how = "a column of the statement around it"
			}
		}
		if d.distinct && d.shown == nil && d.zeros() {
			return ""
		}
		if why == "" || why == "an order" || how == "a list" {
			why = how
		}
	}
	return why
}

// zeros reports whether the DISTINCT lists a REAL of rows that tie, so that 0.0 or -0.0 shows by which of the equal rows
// comes first, and needs the pins or what they fix, so that it is no order that names every column of the list or holds
// what tells the rows of the others apart.
func (d *limitDraw) zeros() bool {
	real, pins := false, false
	for _, it := range d.list {
		if len(it.columns) == 0 {
			continue
		}
		how := d.apart(it.ref)
		real = real || how == "" && slices.ContainsFunc(it.columns, holdsReal)
		pins = pins || how != "an order" && (!it.bare || !d.ordered(it.ref, it.columns[0]))
	}
	return real && pins
}

// loosened changes the statement at one place, so that its rows may tie, and says what the one before has.
func (d *limitDraw) loosened() string {
	for i := range d.refs {
		if !d.one && slices.Contains(d.columns(i), "r") && (d.pinned(i, "r") || d.ordered(i, "r")) && d.r.IntN(2) == 0 {
			d.list = append(slices.Clone(d.list), d.item(i, "r"))
			return "list no REAL"
		}
	}
	switch n := d.r.IntN(6); {
	case n < 3 && len(d.tests) > 0:
		i := d.r.IntN(len(d.tests))
		why := ""
		d.tests = slices.Clone(d.tests)
		if d.tests[i], why = d.loosen(d.tests[i]); why != "" {
			return why
		}
	case n < 5 && len(d.order) > 0 && (d.form != "number" || len(d.order) != 1):
		i := d.r.IntN(len(d.order))
		d.order = slices.Delete(slices.Clone(d.order), i, i+1)
		return "add the rest of a key or a unique set to the order"
	}
	i := d.r.IntN(len(d.refs))
	column := d.pick("t", "k", d.columns(i)[d.r.IntN(len(d.columns(i)))])
	if !slices.Contains(d.columns(i), column) || d.one && (holdsReal(column) || holdsText(column)) {
		column = "h"
	}
	if !slices.Contains(d.columns(i), column) {
		return ""
	}
	if d.one {
		d.list = nil
	}
	d.list = append(slices.Clone(d.list), d.item(i, column))
	return "list what the order or a condition decides"
}

// call of the statement: as it is decided, or one that can tie, whose call then comes next.
func (d *limitDraw) call() Call {
	d.decide()
	limit := d.limit()
	c := d.written(limit)
	if d.r.IntN(5) < 2 {
		return c
	}
	other := *d
	why := other.loosened()
	if why == "" || c.Decided == "" {
		return c
	}
	refused := other.written(limit)
	if refused.Decided != "" {
		return refused
	}
	refused.Refusal = d.form + ": " + why
	c.Follows = refused.Refusal
	d.s.queue = append(d.s.queue, c)
	if d.form == "correlated subquery" {
		d.s.queue = append(d.s.queue, other.showing(len(refused.Src)).written(limit))
	}
	return refused
}

// showing gives the correlated subquery with a column of the statement around it in place of its own list, which is
// the same in all of its rows, so that any order decides it. n chooses the column and the place of the subquery, and
// nothing is drawn, so that the sequence goes on as without it.
func (d limitDraw) showing(n int) *limitDraw {
	d.shows = []string{"s.w", "s.g", "s.c"}[n%3]
	switch n / 3 % 4 {
	case 0:
		d.shows, d.head, d.tail = "s.w", "select s.k, s.w from stock as s where s.k >= (", ") order by s.k"
	case 1:
		d.shows, d.head, d.tail = "s.g", "select s.k, s.w from stock as s where s.k in (", ") order by s.k"
	}
	d.list = []limitItem{{text: d.shows, bare: true}}
	return &d
}

// limit draws the count, as a literal or, below 0, for an argument of the number before it.
func (d *limitDraw) limit() int {
	n := []int{0, 1, 1, 2, 2, 3, 3, 5, 50}[d.r.IntN(9)]
	if d.maximum != "" {
		n = 1
	}
	if d.r.IntN(3) == 0 {
		return -1 - n
	}
	return n
}

// written gives the call of the statement as it is, and says in Decided what decides it.
func (d *limitDraw) written(limit int) Call {
	c := Call{Supported: true, Query: !d.exec}
	conditions := func(before string, on, inside bool) string {
		var texts []string
		for _, t := range d.tests {
			if t.on == on && t.inside == inside {
				texts, c.Args = append(texts, t.text), append(c.Args, t.args...)
			}
		}
		if texts == nil {
			return ""
		}
		return before + strings.Join(texts, " and ")
	}
	var list, terms []string
	for _, it := range d.list {
		list = append(list, it.text)
	}
	for _, t := range d.order {
		terms = append(terms, d.refs[t.ref].prefix+t.column+t.turn)
	}
	order := orderBy(terms)
	switch d.form {
	case "window":
		list = append(list, "count(*) over () as total")
	case "number":
		// The order is that of the number, which a list has where nothing else does.
		list, order = append(list, "row_number() over ("+strings.TrimSpace(order)+") as rn"), ""
	}
	items := strings.Join(list, ", ")
	if d.distinct {
		items = "distinct " + items
	}
	end := func(where string) string {
		if d.form == "number" {
			return where
		}
		if limit < 0 {
			c.Args = append(c.Args, int64(-1-limit))
			return where + order + " limit ?"
		}
		return where + order + " limit " + fmt.Sprint(limit)
	}
	switch {
	case d.shown != nil:
		in := conditions(" where ", false, true)
		c.Src = fmt.Sprintf(d.around, items, in, end(conditions(" where ", false, false)))
	case d.from != "":
		on := conditions(" and ", true, false)
		c.Src = "select " + items + " from " + d.from + on + end(conditions(" where ", false, false))
	default:
		from := d.refs[0].table.name
		if prefix := d.refs[0].prefix; prefix != "" {
			from += " as " + strings.TrimSuffix(prefix, ".")
		}
		c.Src = d.head + "select " + items + " from " + from + end(conditions(" where ", false, false)) + d.tail
	}
	if why := d.decided(); why != "" {
		c.Decided = d.form + ": " + why
	}
	return c
}

// groups draws a select of groups, whose LIMIT needs each of them in the order, and counts no pin.
func (d *limitDraw) groups() Call {
	refused := Call{Src: "select g, d, count(*) as n from lines where g = " + fmt.Sprint(1+d.r.IntN(3)) + " group by g, d order by d limit 1", Query: true, Supported: true, Refusal: "groups: order by every group"}
	follow := refused
	follow.Src, follow.Refusal, follow.Follows = strings.Replace(refused.Src, "order by d", "order by d, g", 1), "", refused.Refusal
	d.s.queue = append(d.s.queue, follow)
	return refused
}

// write draws a change of a few rows, or the rows of lines again.
func (d *limitDraw) write() Call {
	c := Call{Supported: true}
	switch d.r.IntN(6) {
	case 0:
		c.Src = "delete from lines where k = " + fmt.Sprint(1+d.r.IntN(4))
	case 1:
		c.Src = "update lines set n = " + d.pick("1", "2", "null") + " where g = 1 and d = " + d.pick("'a'", "'b'") + " and k = " + fmt.Sprint(1+d.r.IntN(4))
	case 2:
		c.Src = "delete from stock where k = " + fmt.Sprint(1+d.r.IntN(11))
	case 3:
		c.Src = d.s.item(d.r, 1+d.r.IntN(11))
	default:
		c.Src = d.s.line(d.r, 30+d.r.IntN(30))
	}
	return c
}
