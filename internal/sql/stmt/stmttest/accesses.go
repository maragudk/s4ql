package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// newAccessSequence draws the tables of [Profile.Accesses]: those of [newLookupSequence], with an index on each that holds
// every column, or every one but the last of the table, and more rows without a value in the columns that take NULL.
func newAccessSequence(r Rand) *keySequence {
	s := newLookupSequence(r)
	s.accesses = true
	s.index("lines_vw", "lines", []string{"v, w", "v desc, w", "v, w desc", "w, v", "w desc, v desc"}[r.IntN(5)])
	s.index("links_vw", "links", []string{"v, w", "v desc", "w desc, v", "w"}[r.IntN(4)])
	s.index("owners_vw", "owners", []string{"v desc, w desc", "w, v desc", "v, w"}[r.IntN(3)])
	for n := range 8 {
		t := s.tables[[]int{0, 0, 1, 2}[n%4]]
		d := &keyDraw{r: r, s: s, t: t}
		var values []string
		for _, c := range t.columns {
			if !slices.Contains(t.key, c.name) && r.IntN(2) == 0 {
				values = append(values, "null")
				continue
			}
			values = append(values, d.literal(c.name))
		}
		s.setup = append(s.setup, "insert into "+t.name+" values ("+strings.Join(values, ", ")+") on conflict ("+strings.Join(t.key, ", ")+") do nothing")
	}
	// Several statements in one call, which leaves most calls of a sequence for the statements.
	s.queue = nil
	for srcs := range slices.Chunk(s.setup, 12) {
		s.queue = append(s.queue, batch(srcs))
	}
	return s
}

// access draws the next call of a sequence of [Profile.Accesses]: the setup again, a write, or a query that the end of a
// key, the ranges of an OR, or an index alone answers, or one that comes close to that.
func (s *keySequence) access(r Rand) Call {
	d := &accessDraw{lookupDraw: &lookupDraw{keyDraw: &keyDraw{r: r, s: s, t: s.tables[[]int{0, 0, 0, 1, 2, 2}[r.IntN(6)]]}}}
	d.where = func(ref string) string { return d.along(ref, true) }
	switch n := r.IntN(40); {
	case n < 2:
		return batch(s.setup)
	case n < 5:
		return d.insert()
	case n < 8:
		d.plainOnly = true
		return d.update()
	case n < 10:
		d.plainOnly = true
		return d.delete()
	case n < 12:
		return d.join()
	case n < 23:
		return d.end()
	case n < 33:
		return d.ranges()
	}
	return d.covered()
}

// accessDraw is a call of [keySequence.access] as it is drawn.
type accessDraw struct {
	*lookupDraw
	// plainOnly is set for conditions that compute no value, those of a write and of a subquery that is computed for a
	// value: the models hold no other.
	plainOnly bool
}

// ask is the query src.
func (d *accessDraw) ask(src string) Call {
	c := d.call(src)
	c.Query = true
	return c
}

// keyed gives the columns of a key of the table, of the primary key or of an index, in its order, without those of the
// primary key that the index does not name.
func (d *accessDraw) keyed() []string {
	columns := slices.Clone(d.t.key)
	if indexed := d.s.indexed[d.t.name]; len(indexed) > 0 && d.r.IntN(4) > 0 {
		columns = strings.Split(indexed[d.r.IntN(len(indexed))], ", ")
	}
	for i := range columns {
		columns[i] = strings.TrimSuffix(columns[i], " desc")
	}
	return columns
}

// equal is a condition that pins the column of the name, to NULL now and then.
func (d *accessDraw) equal(ref, name string) string {
	if !slices.Contains(d.t.key, name) && d.r.IntN(6) == 0 {
		return ref + name + " is null"
	}
	return ref + name + " = " + d.written(d.lookupDraw.value(name))
}

// bound is one that bounds it.
func (d *accessDraw) bound(ref, name string) string {
	return ref + name + d.pick(" > ", " >= ", " < ", " <= ") + d.written(d.lookupDraw.value(name))
}

// side of an OR: what makes a range of the column of the name.
func (d *accessDraw) side(ref, name string, rest []string) string {
	var cs []string
	switch d.r.IntN(12) {
	case 0, 1, 2:
		cs = append(cs, d.equal(ref, name))
	case 3:
		d.plain = true
		cs = append(cs, d.in(ref, name, " in ("))
		d.plain = false
	case 4, 5:
		cs = append(cs, ref+name+d.pick(" > ", " >= ")+d.written(d.lookupDraw.value(name)), ref+name+d.pick(" < ", " <= ")+d.written(d.lookupDraw.value(name)))
	case 6:
		if d.r.IntN(3) == 0 {
			// A side that is never true.
			return ref + name + " = " + d.written(nil)
		}
		fallthrough
	default:
		cs = append(cs, d.bound(ref, name))
	}
	if len(rest) > 0 && d.r.IntN(4) == 0 {
		if d.r.IntN(2) == 0 {
			cs = append(cs, d.equal(ref, rest[0]))
		} else {
			cs = append(cs, d.bound(ref, rest[0]))
		}
	}
	if d.r.IntN(12) == 0 {
		cs = append(cs, ref+d.t.other+d.pick(" <> 2", " is not null"))
	}
	return strings.Join(cs, " and ")
}

// or of ranges of the column of the name, some of which overlap, and now and then with a side that makes none.
func (d *accessDraw) or(ref, name string, rest []string) string {
	sides := make([]string, 2+d.r.IntN(3))
	for i := range sides {
		if i > 0 && i == len(sides)-1 && d.r.IntN(10) == 0 {
			sides[i] = ref + d.t.other + d.pick(" <> 2", " is not null", " = "+ref+d.integer())
			if d.plainOnly {
				sides[i] = ref + d.t.other + " <> 2"
			}
			break
		}
		sides[i] = d.side(ref, name, rest)
	}
	return "(" + strings.Join(sides, " or ") + ")"
}

// along gives conditions of a WHERE that a key serves: = on its first columns, and an OR of ranges of the next, a range, or
// nothing. ors is whether most of them have an OR.
func (d *accessDraw) along(ref string, ors bool) string {
	key := d.keyed()
	at := 0
	if len(key) > 1 {
		at = d.r.IntN(2)
	}
	var cs []string
	for _, name := range key[:at] {
		cs = append(cs, d.equal(ref, name))
	}
	switch n := d.r.IntN(8); {
	case ors && n < 6:
		cs = append(cs, d.or(ref, key[at], key[at+1:]))
	case n < 7:
		cs = append(cs, d.bound(ref, key[at]))
	default:
		cs = append(cs, d.equal(ref, key[at]))
	}
	if d.r.IntN(8) == 0 {
		cs = append(cs, d.pick("6 / "+ref+d.t.other+" > 1", ref+d.t.other+" is not null", ref+d.t.text+" <> 'a'"))
	}
	return strings.Join(cs, " and ")
}

// end draws a select of the min or the max of a column that a key has after those that the conditions pin.
func (d *accessDraw) end() Call {
	key := d.keyed()
	at := 0
	if len(key) > 1 {
		at = d.r.IntN(len(key))
	}
	t := d.t
	// conditions of the select on the table with the prefix ref.
	conditions := func(ref string) string {
		var cs []string
		for _, name := range key[:at] {
			cs = append(cs, d.equal(ref, name))
		}
		switch d.r.IntN(12) {
		case 0, 1:
			cs = append(cs, d.bound(ref, key[at]))
		case 2:
			cs = append(cs, ref+key[at]+" is not null")
		case 3:
			cs = append(cs, d.or(ref, key[at], key[at+1:]))
		case 4:
			// The first rows of the key do not pass.
			cs = append(cs, ref+t.other+d.pick(" > 1", " <> 2", " is null"))
		case 5:
			if d.plainOnly {
				cs = append(cs, ref+t.text+" > 'a'")
				break
			}
			cs = append(cs, "6 / "+ref+t.other+" > 1")
		case 6:
			d.plain = true
			cs = append(cs, d.in(ref, key[at], " in ("))
			d.plain = false
		}
		if len(cs) == 0 {
			return ""
		}
		return " where " + strings.Join(cs, " and ")
	}
	call := d.pick("min(", "max(") + key[at] + ")"
	switch d.r.IntN(10) {
	case 0:
		d.plainOnly = true
		return d.ask("select " + strings.Join(t.key, ", ") + " from " + t.name + " where " + key[at] + " = (select " + call + " from " + t.name + conditions("") + ") order by " + strings.Join(d.order(""), ", "))
	case 1:
		// Beside another aggregate every row counts.
		return d.ask("select " + call + d.pick(", count(*)", ", min("+t.other+")", ", max("+t.text+")") + " from " + t.name + conditions(""))
	case 2:
		return d.ask("select " + call + " from " + t.name + conditions("") + " group by " + t.key[0] + " order by " + t.key[0])
	case 3:
		return d.ask("select " + d.pick(call+" is null", "coalesce("+call+", 7)", call+", "+call) + " from " + t.name + conditions(""))
	case 4:
		return d.ask("select " + call + " from " + t.name + conditions("") + " having " + call + d.pick(" is not null", " is null"))
	case 5:
		// The names of the table with an alias.
		return d.ask("select " + strings.Replace(call, "(", "(x.", 1) + " from " + t.name + " as x" + conditions("x."))
	}
	return d.ask("select " + call + " from " + t.name + conditions(""))
}

// placed is an order in which a key gives the rows, or its reverse, with the primary key after it.
func (d *accessDraw) placed() string {
	columns := slices.Clone(d.t.key)
	if indexed := d.s.indexed[d.t.name]; len(indexed) > 0 && d.r.IntN(3) > 0 {
		columns = strings.Split(indexed[d.r.IntN(len(indexed))], ", ")
	}
	reverse := d.r.IntN(2) == 0
	var terms, names []string
	for _, c := range slices.Concat(columns, d.t.key) {
		name, descending := strings.CutSuffix(c, " desc")
		if slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
		if descending != reverse {
			name += " desc"
		}
		terms = append(terms, name)
	}
	return strings.Join(terms, ", ")
}

// limit of a select, now and then.
func (d *accessDraw) limit() string {
	if d.r.IntN(3) > 0 {
		return ""
	}
	return fmt.Sprint(" limit ", 1+d.r.IntN(5))
}

// ranges draws a select with an OR of ranges of a key, in the order of that key, of another, or in none that a key has.
func (d *accessDraw) ranges() Call {
	t := d.t
	key := strings.Join(t.key, ", ")
	where := " from " + t.name + " where " + d.along("", true)
	switch d.r.IntN(8) {
	case 0:
		return d.ask("select " + d.pick("count(*)", "count(*), min("+t.other+")", "sum("+t.other+")") + where)
	case 1:
		by := d.pick(t.key[0], t.other, t.text)
		return d.ask("select " + by + ", count(*)" + where + " group by " + by + " order by " + by)
	case 2:
		by := d.pick(t.key[0], t.other, t.text)
		return d.ask("select distinct " + by + where + " order by " + by + d.down())
	case 3:
		return d.ask("select " + key + where + " order by " + d.pick(t.other, t.text) + d.down() + ", " + strings.Join(d.order(""), ", ") + d.limit())
	}
	return d.ask("select " + d.pick("*", key, t.other+", "+key, key+", "+t.text) + where + " order by " + d.placed() + d.limit())
}

// covered draws a select of columns that an index has, or of those and one that it lacks.
func (d *accessDraw) covered() Call {
	t := d.t
	columns := slices.Clone(t.key)
	if indexed := d.s.indexed[t.name]; len(indexed) > 0 {
		columns = strings.Split(indexed[d.r.IntN(len(indexed))], ", ")
	}
	for i := range columns {
		columns[i] = strings.TrimSuffix(columns[i], " desc")
	}
	where := ""
	switch d.r.IntN(4) {
	case 0, 1:
		where = " where " + d.equal("", columns[0])
	case 2:
		where = " where " + d.bound("", columns[0])
	}
	from := " from " + t.name + where
	list := slices.Clone(columns)
	if d.r.IntN(2) == 0 {
		list = append(list, t.key[d.r.IntN(len(t.key))])
	}
	shuffle(d.r, list)
	if d.r.IntN(3) == 0 {
		// A column that the index can lack, at one of the places that a statement has for it.
		lacks := t.columns[d.r.IntN(len(t.columns))].name
		switch d.r.IntN(4) {
		case 0:
			list = append(list, lacks)
		case 1:
			if where != "" {
				from += " and " + lacks + " is not null"
			}
		case 2:
			order := slices.DeleteFunc(d.order(""), func(term string) bool { return strings.TrimSuffix(term, " desc") == lacks })
			return d.ask("select " + strings.Join(list, ", ") + from + " order by " + strings.Join(append([]string{lacks + d.down()}, order...), ", ") + d.limit())
		default:
			return d.ask("select " + columns[0] + ", max(" + lacks + ")" + from + " group by " + columns[0] + " order by " + columns[0])
		}
	}
	switch d.r.IntN(8) {
	case 0:
		return d.ask("select count(*), count(" + columns[0] + ")" + from)
	case 1:
		return d.ask("select " + columns[0] + ", count(*)" + from + " group by " + columns[0] + " order by " + columns[0] + d.down())
	case 2:
		return d.ask("select distinct " + columns[0] + from + " order by " + columns[0])
	}
	return d.ask("select " + strings.Join(list, ", ") + from + " order by " + d.placed() + d.limit())
}

// AccessKinds names what a statement of the profile [Access] reached, whose event is event and which failed if failed: how it
// read each of its tables, and in which order.
func AccessKinds(s stmt.Statement, event map[string]string, failed bool) []string {
	what := "select"
	switch s := s.(type) {
	case *stmt.Update:
		what = "update"
	case *stmt.Delete:
		what = "delete"
	case *stmt.Insert:
		return nil
	case *stmt.Select:
		switch {
		case s.Joins != nil:
			what = "join"
		case s.Limited():
			what = "select with LIMIT"
		}
	}
	if failed {
		what += " that fails"
	}
	var kinds []string
	for _, read := range strings.Split(event["statement.reads"], ",") {
		parts := strings.Fields(read)
		if len(parts) < 2 {
			continue
		}
		kind := what + " by " + parts[1]
		if len(parts) > 2 {
			kind += map[bool]string{true: " of the primary key", false: " of an index"}[parts[2] == "primary_key"]
		}
		if len(parts) > 3 {
			kind += " that covers"
		}
		if order := event["statement.order"]; order != "" {
			kind += ", " + order
		}
		kinds = append(kinds, kind)
	}
	return kinds
}
