package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// countDistinctSequence draws the calls of [Profile.CountDistinct]: count(distinct x) over the tables
// sales and shops, writes to the two, and their setup again now and then. The columns of sales hold few
// values and NULL, so that most groups repeat a value, side by side and apart, and h holds numbers of both
// signs, so that a product with zero has either sign.
type countDistinctSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow the advice of a refusal.
	queue []Call
}

// newCountDistinctSequence draws the rows and the indexes of the tables.
func newCountDistinctSequence(r Rand) *countDistinctSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &countDistinctSequence{setup: []string{
		"create table if not exists sales (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists shops (k int primary key, g int, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("sales_g", "sales", pick("g", "g, s", "g desc, s", "g, h", "g, k desc"))
	if r.IntN(3) > 0 {
		index("sales_h", "sales", pick("h", "h, g", "h desc, g desc", "h, s desc"))
	}
	if r.IntN(3) == 0 {
		index("sales_s", "sales", pick("s", "s desc", "s, g"))
	}
	if r.IntN(2) == 0 {
		index("shops_g", "shops", pick("g", "g desc, s"))
	}
	for k := range 12 + r.IntN(8) {
		g, h, text := pick("1", "1", "1", "2", "2", "3", "null"), fmt.Sprint(r.IntN(10)-3), pick("'a'", "'a'", "'b'", "'B'", "'c'", "null")
		if r.IntN(24) == 0 {
			h = "9223372036854775807"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into sales values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, g, h, text))
	}
	for k := range 3 + r.IntN(3) {
		s.setup = append(s.setup, fmt.Sprintf("insert into shops values (%v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "null"), pick("'a'", "'b'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a select, a write, or the setup.
func (s *countDistinctSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(24) {
	case 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case 1, 2, 3:
		return s.write(r)
	case 4:
		return s.refused(r)
	}
	return newCountDistinctDraw(r).call()
}

func (s *countDistinctSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(19))
	c := Call{Supported: true}
	switch r.IntN(6) {
	case 5:
		if r.IntN(2) == 0 {
			c.Src = "delete from sales where k = (select count(distinct h) from sales where h > 0)"
		} else {
			c.Src, c.Args = "update sales set g = ? where h = (select count(distinct g) from sales)", []any{number(true)}
		}
	case 0, 1:
		c.Src, c.Args = "insert into sales values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case 2:
		c.Src, c.Args = "update sales set g = ?, s = ? where k = ?", []any{number(true), text, key}
	case 3:
		c.Src, c.Args = "delete from sales where k = ?", []any{key}
	default:
		c.Src, c.Args = "insert into shops values (?, ?, ?) on conflict (k) do nothing", []any{key, number(true), text}
	}
	return c
}

// countDistinctDraw is a select with a count(distinct x) as it is drawn.
type countDistinctDraw struct {
	r Rand
	// from is the text after FROM, and i and o are what stands before the columns of sales and of
	// shops, which is "" for a statement over sales alone.
	from, i, o string
	list       []joinTerm
	where      []joinTerm
	group      []string
	having     []joinTerm
	by         []string
	limit      string
}

func (d *countDistinctDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func newCountDistinctDraw(r Rand) *countDistinctDraw {
	d := &countDistinctDraw{r: r, from: "sales"}
	if r.IntN(4) == 0 {
		d.i, d.o = "i.", "o."
		d.from = d.pick("sales as i join shops as o on o.k = i.g", "sales as i left join shops as o on o.k = i.g", "sales as i left join shops as o on o.k = i.g",
			"shops as o join sales as i on i.g = o.k", "shops as o left join sales as i on i.g = o.k")
	}
	if r.IntN(5) < 3 {
		d.groups()
	}
	for range []int{0, 0, 0, 1, 1, 2}[r.IntN(6)] {
		d.where = append(d.where, d.condition())
	}
	for range 1 + r.IntN(3) {
		d.list = append(d.list, d.value())
	}
	// One of the list, of HAVING, or of ORDER BY has the count(distinct x).
	place := max(0, r.IntN(6)-3)
	if d.group == nil {
		// The one row takes HAVING too, and computes no term of ORDER BY.
		place = max(0, r.IntN(12)-9)
		if r.IntN(12) == 0 {
			d.having = append(d.having, joinTerm{text: d.pick("count(*) > 2", "1 = 0", "min("+d.i+"h) < 2")})
		}
	} else {
		if r.IntN(3) == 0 {
			key := d.group[0]
			if !strings.Contains(key, ">") {
				key += " is not null"
			}
			d.having = append(d.having, joinTerm{text: d.pick("count(*) > 1", "count(*) > 2", key, "min("+d.i+"h) < 2")})
		}
	}
	switch place {
	case 1:
		c := d.count()
		c.text += d.pick(" > 1", " > 2", " = 1", " <> 2", " < count(*)", " = count("+d.i+"g)", " >= 0")
		d.having = append(d.having, c)
		shuffle(r, d.having)
	case 0, 2:
		c := d.count()
		if place == 2 && c.args != nil {
			// The parameter would come after those of the select list.
			c = joinTerm{text: "count(distinct " + d.i + "s)"}
		}
		switch r.IntN(8) {
		case 0:
			c.text += d.pick(" + 1", " * 2", " - count(*)", " + min("+d.i+"h) * 0")
		case 1:
			// It fails for a group with one or with two values.
			c.text = "6 / (" + c.text + d.pick(" - 1)", " - 2)")
		}
		if place == 0 {
			d.list = slices.Insert(d.list, r.IntN(len(d.list)+1), c)
		} else {
			d.by = append(d.by, c.text)
			switch r.IntN(8) {
			case 0:
				// It is the term of ORDER BY too, or fails beside it.
				d.list = append(d.list, c)
			case 1:
				d.list = append(d.list, joinTerm{text: "6 / (count(*) - 2)"})
			}
		}
	}
	if place == 0 && r.IntN(3) == 0 || d.group == nil && !slices.ContainsFunc(d.list, func(t joinTerm) bool { return strings.Contains(t.text, "(") }) {
		// Without GROUP BY the list has an aggregate, which HAVING and ORDER BY need.
		d.list = append(d.list, d.count())
	}
	d.order()
	return d
}

func (d *countDistinctDraw) joined() bool { return d.o != "" }

// groups draws the terms of GROUP BY, and puts most of them in the select list.
func (d *countDistinctDraw) groups() {
	terms := []string{d.i + "g", d.i + "g", d.i + "g", d.i + "s", d.i + "h", d.i + "h > 0", d.i + "g + 1", "lower(" + d.i + "s)"}
	if d.joined() {
		terms = append(terms, d.o+"k", d.o+"g", d.o+"s")
	}
	d.group = []string{d.pick(terms...)}
	if other := d.pick(terms...); d.r.IntN(4) == 0 && other != d.group[0] {
		d.group = append(d.group, other)
	}
	for _, g := range d.group {
		if d.r.IntN(5) > 0 {
			d.list = append(d.list, joinTerm{text: g})
		}
	}
}

// count draws a count(distinct x).
func (d *countDistinctDraw) count() joinTerm {
	i := d.i
	c := joinTerm{}
	switch d.r.IntN(16) {
	case 0, 1:
		c.text = i + "k"
	case 2, 3:
		// Its zeros have both signs.
		c.text = i + "h * 0.0"
	case 4:
		c.text = d.pick(i+"h * 3", i+"g + 1", i+"k + "+i+"g", i+"h + 0")
	case 5:
		// It fails for some rows, which repeat a value otherwise.
		c.text = d.pick("6 / "+i+"h", i+"h + 1")
	case 6:
		c.text = d.pick("lower("+i+"s)", i+"s || 'x'", "hex("+i+"s)")
	case 7:
		c.text = d.pick("1", "'q'", "null", "1.5")
	case 8:
		c.text, c.args = d.pick("?", i+"g + ?"), []any{int64(d.r.IntN(3))}
	default:
		c.text = i + d.pick("g", "h", "h", "s")
		if d.joined() && d.r.IntN(2) == 0 {
			c.text = d.o + d.pick("k", "g", "s")
		}
	}
	c.text = "count(distinct " + c.text + ")"
	return c
}

// value draws what stands beside the count(distinct x).
func (d *countDistinctDraw) value() joinTerm {
	return joinTerm{text: d.pick("count(*)", "count("+d.i+"g)", "count("+d.i+"s)", "count("+d.i+"h * 0.0)", "min("+d.i+"h)", "max("+d.i+"s)", "sum("+d.i+"k)", "avg("+d.i+"g)", "1", "max("+d.i+"k) - min("+d.i+"k)")}
}

// condition draws one of WHERE.
func (d *countDistinctDraw) condition() joinTerm {
	i := d.i
	switch d.r.IntN(12) {
	case 0, 1:
		return joinTerm{text: i + d.pick("g = 1", "g is null", "h = 1", "s = 'a'", "h > 0")}
	case 2:
		return joinTerm{text: i + d.pick("g", "h") + " = ?", args: []any{int64(1 + d.r.IntN(2))}}
	case 3, 4:
		return joinTerm{text: i + d.pick("g is not null", "s is not null", "h > 0", "g >= 1", "h <= 1", "k > 3")}
	case 5:
		return joinTerm{text: i + d.pick("k = 1", "k = 2", "g in (1, 3)", "h <> 0")}
	case 6:
		return joinTerm{text: d.pick("6 / "+i+"h > 0", i+"h + 1 > 0", "6 / "+i+"h < 7")}
	case 7:
		if d.joined() {
			return joinTerm{text: d.o + d.pick("g = 1", "k is null", "s is not null", "g is null")}
		}
		return joinTerm{text: d.pick("1 = 0", "1 = 1")}
	}
	// The count of the rows is another number, which finds other rows.
	return joinTerm{text: i + d.pick("k > (select count(distinct g) from sales)", "h < (select count(distinct s) from sales where g = 1)", "h = (select count(distinct g) from sales where g is null)", "k <> (select count(distinct h) from sales)",
		"h <= (select count(distinct g) from shops)")}
}

// order draws the ORDER BY and, where it is total, a LIMIT.
func (d *countDistinctDraw) order() {
	r := d.r
	ranked := d.by != nil
	for i := range d.by {
		d.by[i] += d.pick("", " desc")
	}
	if d.group == nil {
		return
	}
	terms := slices.Clone(d.group)
	shuffle(r, terms)
	n := r.IntN(4)
	if n == 1 {
		terms = terms[:r.IntN(len(terms)+1)]
	}
	if n == 0 && !ranked {
		return
	}
	down := d.pick("", " desc")
	for _, t := range terms {
		if r.IntN(4) == 0 {
			down = d.pick("", " asc", " desc")
		}
		d.by = append(d.by, t+down)
	}
	if len(terms) < len(d.group) || r.IntN(2) == 0 {
		return
	}
	if ranked && slices.ContainsFunc(d.list, func(t joinTerm) bool { return strings.Contains(t.text, "/ (") }) {
		// Which groups fail then depends on those that a sort keeps.
		return
	}
	d.limit = d.pick("0", "1", "1", "2", "2", "3", "50")
}

func (d *countDistinctDraw) call() Call {
	c := Call{Query: true, Supported: true}
	var list []string
	for _, t := range d.list {
		list = append(list, t.text)
		c.Args = append(c.Args, t.args...)
	}
	c.Src = "select " + strings.Join(list, ", ") + " from " + d.from
	for i, t := range d.where {
		c.Src += []string{" where ", " and "}[min(i, 1)] + t.text
		c.Args = append(c.Args, t.args...)
	}
	if d.group != nil {
		c.Src += " group by " + strings.Join(d.group, ", ")
	}
	for i, t := range d.having {
		c.Src += []string{" having ", " and "}[min(i, 1)] + t.text
		c.Args = append(c.Args, t.args...)
	}
	if d.by != nil {
		c.Src += " order by " + strings.Join(d.by, ", ")
	}
	if d.limit != "" {
		c.Src += " limit " + d.limit
	}
	return c
}

// refused draws a statement that s4ql refuses with advice, and puts the one that the advice leads to in
// the queue.
func (s *countDistinctSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 0", " where g = 1", " where s is not null")
	refuse := func(why, src, advice, follow string) Call {
		s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	x := pick("g", "h", "s")
	n := pick("g", "h", "k")
	const read = "select the values with SELECT DISTINCT, beside any GROUP BY terms, and "
	switch r.IntN(7) {
	case 0:
		return refuse("add the values", "select sum(distinct "+n+") from sales"+where, "DISTINCT in sum or avg; "+read, "select distinct "+n+" from sales"+where)
	case 1:
		return refuse("average the values of a group", "select s, avg(distinct "+n+") from sales"+where+" group by s", "DISTINCT in sum or avg; "+read, "select distinct s, "+n+" from sales"+where)
	case 2:
		return refuse("add the values of total", "select total(distinct "+n+") from sales"+where, "DISTINCT in total; "+read, "select distinct "+n+" from sales"+where)
	case 3:
		return refuse("join the values", "select g, group_concat(distinct s) from sales"+where+" group by g", "DISTINCT in group_concat or string_agg; "+read, "select distinct g, s from sales"+where)
	case 4:
		f := pick("min", "max")
		return refuse("leave out DISTINCT in min and max", fmt.Sprintf("select %v(distinct %v), count(distinct %[2]v) from sales%v", f, x, where), "DISTINCT in a call; leave out DISTINCT", fmt.Sprintf("select %v(%v), count(distinct %[2]v) from sales%v", f, x, where))
	case 5:
		return refuse("leave out DISTINCT before a count", "select distinct count(distinct "+x+") from sales"+where, "DISTINCT with an aggregate; leave out DISTINCT", "select count(distinct "+x+") from sales"+where)
	}
	return refuse("leave out DISTINCT before a count of groups", fmt.Sprintf("select distinct %v, count(distinct h) from sales%v group by %[1]v", x, where), "DISTINCT with GROUP BY; leave out DISTINCT", fmt.Sprintf("select %v, count(distinct h) from sales%v group by %[1]v", x, where))
}
