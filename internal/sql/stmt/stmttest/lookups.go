package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// newLookupSequence draws the tables of [Profile.Lookups]: those of [newKeySequence], with more rows and an
// index more of the table whose key is one column.
func newLookupSequence(r Rand) *keySequence {
	s := newKeySequence(r)
	s.lookups = true
	added := len(s.setup)
	s.index("owners_v", "owners", []string{"v", "v desc", "v, w desc", "v desc, w"}[r.IntN(4)])
	if r.IntN(2) == 0 {
		s.index("owners_w", "owners", []string{"w", "w desc, v", "w, v desc"}[r.IntN(3)])
	}
	for k := range 9 {
		d := &keyDraw{r: r, s: s, t: s.tables[2]}
		s.setup = append(s.setup, fmt.Sprintf("insert into owners (k, v, w) values (%v, %v, %v) on conflict (k) do nothing", k+4, d.literal("v"), d.literal("w")))
	}
	for _, src := range s.setup[added:] {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// lookup draws the next call of a sequence of [Profile.Lookups]: the setup again, a write, or a query, whose
// WHERE has an IN of a list.
func (s *keySequence) lookup(r Rand) Call {
	d := &lookupDraw{keyDraw: &keyDraw{r: r, s: s, t: s.tables[[]int{0, 0, 1, 2, 2}[r.IntN(5)]]}}
	d.where = d.conditions
	switch n := r.IntN(40); {
	case n < 3:
		return batch(s.setup)
	case n < 5:
		return d.insert()
	case n < 11:
		return d.update()
	case n < 13:
		return d.delete()
	case n < 18:
		return d.join()
	case n < 21:
		return d.nested()
	case n < 27:
		return d.along()
	case n < 29:
		d.t = s.tables[2]
		return d.rows()
	}
	return d.query()
}

// lookupDraw is a call with an IN of a list as it is drawn.
type lookupDraw struct {
	*keyDraw
	// plain is set for conditions of a subquery that is computed for a value, which compute none.
	plain bool
}

// value of the column of the name for a list: one of its values, or now and then one that no row has.
func (d *lookupDraw) value(name string) any {
	text := d.t.isText(name)
	switch {
	case d.r.IntN(10) == 0:
		return map[bool]any{true: "zz", false: int64(-5)}[text]
	case d.t.name == "owners" && name == "k":
		return int64(1 + d.r.IntN(13))
	}
	for {
		if v := d.draw(name); v != nil {
			return v
		}
	}
}

// in is an IN of a list, or a NOT IN, of the column of the name: of one value or of many, in any order, with
// values that come twice, NULL, and constants that are computed.
func (d *lookupDraw) in(ref, name, op string) string {
	var list []string
	var before []any
	for range []int{1, 2, 2, 3, 3, 4, 5, 8, 20}[d.r.IntN(9)] {
		v := d.value(name)
		switch d.r.IntN(12) {
		case 0:
			v = nil
		case 1, 2:
			if len(before) > 0 {
				v = before[d.r.IntN(len(before))]
			}
		case 3:
			if d.plain {
				break
			}
			if n, ok := v.(int64); ok {
				list = append(list, fmt.Sprintf("%v + 1", n-1))
				continue
			}
		}
		before = append(before, v)
		list = append(list, d.written(v))
	}
	return ref + name + op + strings.Join(list, ", ") + ")"
}

// conditions of a WHERE on the table t, whose columns have the prefix ref: an IN of a list on a column of the
// key or of an index, beside = before it and = or a range after it, and other conditions.
func (d *lookupDraw) conditions(ref string) string {
	key := d.t.key
	equal := func(name string) string { return ref + name + " = " + d.written(d.value(name)) }
	bound := func(name string) string {
		return ref + name + d.pick(" > ", " >= ", " < ", " <= ") + d.written(d.value(name))
	}
	const in, notIn = " in (", " not in ("
	var cs []string
	on := key[0]
	switch n := d.r.IntN(16); {
	case n < 6:
		// The key: = on the columns before that of IN, and = or a range on the one after it.
		at := d.r.IntN(len(key))
		for _, name := range key[:at] {
			cs = append(cs, equal(name))
		}
		on = key[at]
		cs = append(cs, d.in(ref, on, in))
		if at+1 < len(key) && d.r.IntN(3) > 0 {
			if d.r.IntN(2) == 0 {
				cs = append(cs, equal(key[at+1]))
			} else {
				cs = append(cs, bound(key[at+1]))
			}
		}
	case n < 10:
		// An index.
		on = d.pick(d.t.other, d.t.other, d.t.text)
		cs = append(cs, d.in(ref, on, in))
		switch d.r.IntN(4) {
		case 0:
			cs = append(cs, equal(d.t.part()))
		case 1:
			cs = append(cs, bound(d.t.text))
		case 2:
			cs = append(cs, equal(d.pick(d.t.text, d.t.other)))
		}
	case n == 10:
		// Two INs, of which one serves.
		cs = append(cs, d.in(ref, on, in), d.in(ref, d.pick(d.t.part(), d.t.other), in))
	case n >= 14:
		// Two INs on one column, of which the first serves and the second leaves some of its rows out.
		on = d.pick(on, on, d.t.other)
		cs = append(cs, d.in(ref, on, in), d.in(ref, on, in))
	case n == 11:
		// A condition more on the column of IN.
		cs = append(cs, d.in(ref, on, in))
		if d.r.IntN(2) == 0 {
			cs = append(cs, bound(on))
		} else {
			cs = append(cs, equal(on))
		}
	case n == 12:
		cs = append(cs, d.in(ref, on, in), d.in(ref, d.pick(on, d.t.other), notIn))
	default:
		// The error of a row, which the rows that IN leaves out do not give where IN comes first.
		cs = append(cs, d.in(ref, d.pick(on, d.t.other), in))
		if !d.plain {
			cs = append(cs, "6 / "+ref+d.t.other+" > 1")
		}
	}
	if d.r.IntN(6) == 0 {
		cs = append(cs, ref+d.t.other+d.pick(" > 0", " is null", " is not null", " <> 2"))
	}
	if len(d.args) == 0 && d.r.IntN(3) == 0 {
		// The arguments are in the order of the text.
		shuffle(d.r, cs)
	}
	return strings.Join(cs, " and ")
}

// insert one row or several, where an upsert has IN in the WHERE of its update.
func (d *lookupDraw) insert() Call {
	if d.t.name != "owners" {
		return d.keyDraw.insert()
	}
	src := "insert into owners (k, v, w) values "
	for i := range 1 + d.r.IntN(3) {
		src += []string{"", ", "}[min(i, 1)] + "(" + d.written(int64(1+d.r.IntN(13))) + ", " + d.keyDraw.value("v") + ", " + d.keyDraw.value("w") + ")"
	}
	src += " on conflict (k) do update set v = excluded.v where " + d.in("", d.pick("k", "v"), " in (")
	return d.returning(d.call(src))
}

// update the column that IN looks up, so that a row moves to a value of the list or away from it, or others.
func (d *lookupDraw) update() Call {
	if d.t.name != "owners" && d.r.IntN(2) == 0 {
		return d.keyDraw.update()
	}
	on := d.pick(d.integer(), d.t.other)
	src := "update " + d.t.name + " set " + on + " = " + on + d.pick(" + 1", " - 1", " + 10", " * -1")
	if d.r.IntN(5) == 0 {
		src = "update " + d.t.name + " set " + d.t.other + " = " + d.pick("null", "2", d.integer())
	}
	if d.r.IntN(3) > 0 {
		return d.returning(d.call(src + " where " + d.in("", on, " in (")))
	}
	return d.returning(d.call(src + " where " + d.conditions("")))
}

// along draws a select in the order of a key of the table t, of the primary key or of an index, or in its
// reverse, with an IN of a list on a column of that key, and = on those before it.
func (d *lookupDraw) along() Call {
	columns := slices.Clone(d.t.key)
	if indexed := d.s.indexed[d.t.name]; len(indexed) > 0 && d.r.IntN(4) > 0 {
		columns = strings.Split(indexed[d.r.IntN(len(indexed))], ", ")
	}
	var names []string
	for _, c := range columns {
		names = append(names, strings.TrimSuffix(c, " desc"))
	}
	at := 0
	if len(names) > 1 && d.r.IntN(4) == 0 {
		at = 1
	}
	var cs []string
	if at == 1 {
		cs = append(cs, names[0]+" = "+d.written(d.value(names[0])))
	}
	cs = append(cs, d.in("", names[at], " in ("))
	for _, name := range d.t.key {
		if !slices.Contains(names, name) {
			columns = append(columns, name)
		}
	}
	reverse := d.r.IntN(2) == 0
	var terms []string
	for _, c := range columns {
		name, descending := strings.CutSuffix(c, " desc")
		if descending != reverse {
			name += " desc"
		}
		terms = append(terms, name)
	}
	src := "select " + d.pick("*", strings.Join(d.t.key, ", ")) + " from " + d.t.name + " where " + strings.Join(cs, " and ") + " order by " + strings.Join(terms, ", ")
	if d.r.IntN(3) == 0 {
		src += fmt.Sprint(" limit ", 1+d.r.IntN(5))
	}
	c := d.call(src)
	c.Query = true
	return c
}

// rows draws a select of the rows of several whole keys of the table t, whose key is one column, in the order of another
// column, which needs a sort.
func (d *lookupDraw) rows() Call {
	key := d.t.key[0]
	var list []string
	for range 4 + d.r.IntN(5) {
		list = append(list, d.written(d.value(key)))
	}
	c := d.call("select * from " + d.t.name + " where " + key + " in (" + strings.Join(list, ", ") + ") order by " + d.pick(d.t.other, d.t.text) + d.down() + ", " + key + d.down())
	c.Query = true
	return c
}

// nested draws an IN of a list in a subquery or beside one.
func (d *lookupDraw) nested() Call {
	t := d.t
	key := strings.Join(t.key, ", ")
	var src string
	switch d.r.IntN(3) {
	case 0:
		d.plain = true
		src = "select " + key + " from " + t.name + " where " + t.other + " = (select max(" + t.other + ") from " + t.name + " where " + d.conditions("") + ")"
	case 1:
		src = "select " + key + " from " + t.name + " where " + d.conditions("") + " and " + t.other + " <= (select max(" + t.other + ") from " + t.name + ")"
	default:
		d.plain = true
		src = "select " + key + ", (select count(*) from " + t.name + " where " + d.conditions("") + ") as n from " + t.name + " where "
		d.plain = false
		src += d.in("", t.key[0], " in (")
	}
	c := d.call(src + " order by " + strings.Join(d.order(""), ", "))
	c.Query = true
	return c
}

// LookupKinds names what the statement s, whose event is event and which failed if failed, reached of an IN of
// a list that serves an access, or nothing for a statement without an IN of a list on a column in its WHERE.
func LookupKinds(s stmt.Statement, args []any, event map[string]string, failed bool) []string {
	where, _ := whereOf(s)
	// in is the first IN, which is the one that serves where one does, unless another is on another column.
	var in *stmt.Condition
	several := false
	for i, c := range where {
		switch {
		case c.Operator != stmt.OpIn || c.Column.Raw == "" || c.Value.Subquery != 0:
		case in == nil:
			in = &where[i]
		default:
			several = several || c.Column.Fold() != in.Column.Fold()
		}
	}
	if in == nil {
		return nil
	}
	what := "select"
	sel, _ := s.(*stmt.Select)
	switch s := s.(type) {
	case *stmt.Update:
		what = "update"
		if !several && slices.ContainsFunc(s.Set, func(a stmt.Assignment) bool { return a.Column.Fold() == in.Column.Fold() }) {
			what = "update of the column of IN"
		}
	case *stmt.Delete:
		what = "delete"
	case *stmt.Select:
		if s.Joins != nil {
			what = "join"
		}
	}
	n := event["statement.in.lookups"]
	if n == "" {
		return []string{what + " whose IN looks nothing up"}
	}
	number := "many values"
	switch {
	case n == "0":
		number = "no value"
	case n == "1":
		number = "one value"
	case len(n) == 1 && n < "7":
		number = "several values"
	}
	by := map[bool]string{true: "an index", false: "the primary key"}[event["statement.index"] != ""]
	kinds := []string{what + " by " + number + " of " + by + map[bool]string{true: " that fails"}[failed]}
	null, twice, turned, parameter, literal := false, false, false, false, false
	var before []any
	for _, e := range in.List {
		if several || e.Expression.Present() {
			continue
		}
		parameter, literal = parameter || e.Parameter > 0, literal || e.Parameter == 0
		v := BoundValue(e, args)
		if v == nil {
			null = true
			continue
		}
		for _, b := range before {
			m := compareValues(b, v)
			twice, turned = twice || m == 0, turned || m > 0
		}
		before = append(before, v)
	}
	for _, k := range []struct {
		holds bool
		kind  string
	}{{null, "NULL"}, {twice, "a value twice"}, {turned, "its values out of order"}, {parameter && literal, "literals and arguments"}} {
		if k.holds {
			kinds = append(kinds, "list with "+k.kind)
		}
	}
	if sel != nil && sel.OrderBy != nil && !failed && event["statement.order"] != "" {
		kind := "order " + event["statement.order"]
		if sel.OrderBy[0].Descending {
			kind += ", descending first"
		}
		if sel.Limited() {
			kind += ", with LIMIT"
		}
		kinds = append(kinds, kind)
	}
	return kinds
}
