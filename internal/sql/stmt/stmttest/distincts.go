package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// distinctSequence draws the calls of [Profile.Distinct]: SELECT DISTINCT of the tables items and
// owners, writes to the two, and their setup again now and then. The columns of items hold few values
// and NULL, so that most lists repeat a row, and h holds numbers of both signs, so that a product with
// zero has either sign.
type distinctSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup, and leads the columns of those of items.
	indexes []string
	leads   [][]string
	// queue holds the setup, and the calls that follow the advice of a refusal.
	queue []Call
}

// newDistinctSequence draws the rows and the indexes of the tables.
func newDistinctSequence(r Rand) *distinctSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &distinctSequence{setup: []string{
		"create table if not exists items (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists owners (k int primary key, g int, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
		if table == "items" {
			s.leads = append(s.leads, strings.Split(strings.ReplaceAll(columns, " desc", ""), ", "))
		}
	}
	index("items_g", "items", pick("g", "g, s", "g desc, s", "g, h", "g, k desc"))
	if r.IntN(3) > 0 {
		index("items_h", "items", pick("h", "h, g", "h desc, g desc", "h, s desc"))
	}
	if r.IntN(3) == 0 {
		index("items_s", "items", pick("s", "s desc", "s, g"))
	}
	if r.IntN(2) == 0 {
		index("owners_g", "owners", pick("g", "g desc, s"))
	}
	for k := range 9 + r.IntN(6) {
		// The first two rows repeat each other, and the third has NULL in one column of theirs.
		g, h, text := pick("1", "1", "2", "3", "null"), pick("1", "1", "2", "-1", "-1", "0"), pick("'a'", "'a'", "'b'", "'B'", "null")
		if r.IntN(24) == 0 {
			h = "9223372036854775807"
		}
		switch k {
		case 0, 1:
			g, h, text = "1", "-1", "'a'"
		case 2:
			g, h, text = "1", "1", "null"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into items values (%v, %v, %v, %v) on conflict (k) do nothing", k+1, g, h, text))
	}
	for k := range 3 + r.IntN(3) {
		s.setup = append(s.setup, fmt.Sprintf("insert into owners values (%v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "null"), pick("'a'", "'b'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a SELECT DISTINCT, a write, or the setup.
func (s *distinctSequence) next(r Rand) Call {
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
	case 4, 5:
		return s.refused(r)
	}
	return newDistinctDraw(r, s).call()
}

func (s *distinctSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(15))
	c := Call{Supported: true}
	switch r.IntN(6) {
	case 5:
		// Several rows have the value, so that only DISTINCT leaves one.
		if r.IntN(2) == 0 {
			c.Src = "delete from items where k > 8 and h = (select distinct h from items where h = 2)"
		} else {
			c.Src, c.Args = "update items set g = ? where h = (select distinct h from items where h > 0 order by h desc limit 1)", []any{number(true)}
		}
	case 0, 1:
		c.Src, c.Args = "insert into items values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case 2:
		c.Src, c.Args = "update items set g = ?, s = ? where k = ?", []any{number(true), text, key}
	case 3:
		c.Src, c.Args = "delete from items where k = ?", []any{key}
	default:
		c.Src, c.Args = "insert into owners values (?, ?, ?) on conflict (k) do nothing", []any{key, number(true), text}
	}
	return c
}

// distinctDraw is a SELECT DISTINCT as it is drawn.
type distinctDraw struct {
	r Rand
	s *distinctSequence
	// from is the text after FROM, and i and o are what stands before the columns of items and of
	// owners, which is "" for a statement over items alone.
	from, i, o string
	list       []distinctResult
	where      []joinTerm
	by         []string
	limit      string
	args       []any
}

// distinctResult is a column of the select list. order is how an ORDER BY names it, or "" for one that
// none can name, and keyed is whether it is the primary key of its table or a star with it.
type distinctResult struct {
	text, order string
	args        []any
}

func (d *distinctDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func newDistinctDraw(r Rand, s *distinctSequence) *distinctDraw {
	d := &distinctDraw{r: r, s: s, from: "items"}
	if r.IntN(4) == 0 {
		d.i, d.o = "i.", "o."
		d.from = d.pick("items as i join owners as o on o.k = i.g", "items as i left join owners as o on o.k = i.g", "items as i left join owners as o on o.k = i.g",
			"owners as o join items as i on i.g = o.k", "owners as o left join items as i on i.g = o.k")
	}
	d.results()
	for range []int{0, 0, 0, 1, 1, 2}[r.IntN(6)] {
		d.where = append(d.where, d.condition())
	}
	d.order()
	return d
}

func (d *distinctDraw) joined() bool { return d.o != "" }

func (d *distinctDraw) column() string {
	if d.joined() && d.r.IntN(2) == 0 {
		return d.o + d.pick("g", "g", "s", "k")
	}
	return d.i + d.pick("g", "g", "h", "h", "s", "s", "k")
}

// results draws the select list.
func (d *distinctDraw) results() {
	r := d.r
	add := func(text string, args ...any) {
		order := text
		switch {
		case strings.Contains(text, "?"):
			if order = ""; r.IntN(2) == 0 {
				order = fmt.Sprint("n", len(d.list))
				text += " as " + order
			}
		case strings.Contains(text, " ") && r.IntN(3) == 0:
			order = fmt.Sprint("n", len(d.list))
			text += " as " + order
		}
		d.list = append(d.list, distinctResult{text: text, order: order, args: args})
	}
	switch n := r.IntN(16); {
	case n == 0:
		d.list = append(d.list, distinctResult{text: d.pick("*", map[bool]string{true: "o.*", false: "*"}[d.joined()]), order: map[bool]string{true: "o.k", false: "k"}[d.joined()]})
		if r.IntN(2) == 0 {
			d.list = append(d.list, distinctResult{text: d.i + "g", order: ""})
		}
		return
	case n == 1:
		// A value orders nothing, and only its alias can stand in an ORDER BY.
		value := distinctResult{text: d.pick("1", "null", "'q'", "1 + 1")}
		if r.IntN(2) == 0 {
			value.text, value.order = value.text+" as n", "n"
		}
		d.list = append(d.list, value)
		return
	case n < 6 && !d.joined():
		// The columns that begin an index, in any order, whose key holds equal rows side by side.
		lead := slices.Clone(d.s.leads[r.IntN(len(d.s.leads))])
		lead = lead[:1+r.IntN(len(lead))]
		shuffle(r, lead)
		for _, c := range lead {
			add(c)
		}
		if r.IntN(3) == 0 {
			// The key holds every row apart, so an expression can fail after some rows are given.
			if !slices.Contains(lead, "k") {
				add("k")
			}
			add(d.pick("6 / h", "6 / h", "h * 0.0"))
		}
		return
	}
	i := d.i
	for range 1 + r.IntN(3) {
		switch r.IntN(12) {
		case 0:
			add(d.pick(i+"g + 1", i+"h + 2", i+"k + "+i+"g", i+"g is null", i+"h = 1"))
		case 1, 2:
			// Its zeros have both signs.
			add(i + "h * 0.0")
		case 3:
			add(d.pick("6 / "+i+"h", i+"h * 3"))
		case 4:
			add(d.pick("lower("+i+"s)", i+"s || 'x'", "hex("+i+"s)"))
		case 5:
			if r.IntN(2) == 0 {
				add("?", any(int64(r.IntN(3))))
			} else {
				add(i+"g + ?", any(int64(r.IntN(3))))
			}
		default:
			add(d.column())
		}
	}
}

// condition draws one of WHERE.
func (d *distinctDraw) condition() joinTerm {
	i := d.i
	switch d.r.IntN(12) {
	case 0, 1:
		return joinTerm{text: i + d.pick("g = 1", "g is null", "h = 1", "s = 'a'", "h = -1")}
	case 2:
		return joinTerm{text: i + d.pick("g", "h") + " = ?", args: []any{int64(1 + d.r.IntN(2))}}
	case 3:
		return joinTerm{text: i + d.pick("g is not null", "s is not null", "h > 0", "g >= 1", "h <= 1", "k > 3")}
	case 4:
		return joinTerm{text: i + d.pick("k = 1", "k = 2", "g in (1, 3)", "h <> 0")}
	case 5:
		return joinTerm{text: d.pick("6 / "+i+"h > 0", i+"h + 1 > 0", "6 / "+i+"h < 7")}
	case 6:
		if d.joined() {
			return joinTerm{text: d.o + d.pick("g = 1", "k is null", "s is not null", "g is null")}
		}
		return joinTerm{text: d.pick("1 = 0", "1 = 1")}
	case 7:
		return joinTerm{text: "exists (select distinct " + d.pick("g", "h, s", "*") + " from items where h = " + d.pick("1", "2", "77") + ")"}
	}
	// Several rows have the value, so that only DISTINCT leaves one, or two.
	return joinTerm{text: i + d.pick("g = (select distinct g from items where g = 1)", "h = (select distinct h from items where h = 1)", "h = (select distinct h from items where g = 1 and s = 'a')",
		"g = (select distinct g from items order by g desc limit 1)", "h = (select distinct h from items where h > 0 order by h limit 1)", "g = (select distinct g from items where s is null)")}
}

// order draws the ORDER BY, whose terms the list holds, and a LIMIT where the order is total.
func (d *distinctDraw) order() {
	r := d.r
	var terms []string
	total := true
	for _, c := range d.list {
		if c.order == "" {
			total = total && (!strings.Contains(c.text, " ") || c.text == "1 + 1")
			continue
		}
		if !slices.Contains(terms, c.order) {
			terms = append(terms, c.order)
		}
	}
	shuffle(r, terms)
	if n := r.IntN(8); n < 3 || len(terms) == 0 {
		return
	} else if n == 3 {
		terms = terms[:1+r.IntN(len(terms))]
		total = false
	}
	down := d.pick("", " desc")
	for _, t := range terms {
		if r.IntN(4) == 0 {
			down = d.pick("", " asc", " desc")
		}
		d.by = append(d.by, t+down)
	}
	if star := slices.ContainsFunc(d.list, func(c distinctResult) bool {
		return strings.Contains(c.text, "*") && c.order != "" && c.order[len(c.order)-1] == 'k'
	}); star && d.joined() && d.list[0].text == "*" {
		// * of a join holds two primary keys.
		if d.by = append(d.by, "i.k"); strings.Contains(d.from, "left join") {
			total = true
		}
	}
	if total && r.IntN(5) < 3 {
		d.limit = d.pick("0", "1", "1", "2", "2", "3", "5", "50")
	}
}

func (d *distinctDraw) call() Call {
	c := Call{Query: true, Supported: true}
	var list []string
	for _, r := range d.list {
		list = append(list, r.text)
		c.Args = append(c.Args, r.args...)
	}
	c.Src = "select distinct " + strings.Join(list, ", ") + " from " + d.from
	for i, t := range d.where {
		c.Src += []string{" where ", " and "}[min(i, 1)] + t.text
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
func (s *distinctSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 0", " where g = 1", " where s is not null")
	refuse := func(why, src, advice, follow string) Call {
		if follow != "" {
			s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		}
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	// The pass takes the statements of those that need the table, and the engine refuses them.
	engine := func(why, src, advice, follow string) Call {
		c := refuse(why, src, advice, follow)
		c.Supported = true
		return c
	}
	a, b := pick("g", "s", "h"), pick("k", "g", "h", "s")
	for a == b {
		b = pick("k", "g", "h", "s")
	}
	switch r.IntN(9) {
	case 0:
		return engine("add the term to the list", fmt.Sprintf("select distinct %v from items%v order by %v", a, where, b), "; add "+b+" to the list",
			fmt.Sprintf("select distinct %v, %v from items%v order by %[2]v", a, b, where))
	case 1:
		return engine("group and order by min", fmt.Sprintf("select distinct %v from items%v order by %v", a, where, b), "or write GROUP BY in place of DISTINCT and ORDER BY min("+b+")",
			fmt.Sprintf("select %v from items%v group by %[1]v order by min(%[3]v)", a, where, b))
	case 2:
		return engine("order by the whole list", fmt.Sprintf("select distinct %v, %v from items%v limit 2", a, b, where), "without ORDER BY; add ORDER BY ",
			fmt.Sprintf("select distinct %v, %v from items%v order by %[1]v, %[2]v limit 2", a, b, where))
	case 3:
		b = pick("k * 2", "k + 1")
		return engine("add the rest to the order", fmt.Sprintf("select distinct %v, %v from items%v order by %[1]v limit 3", a, b, where), "under an ORDER BY that can tie; add "+b+" to the ORDER BY",
			fmt.Sprintf("select distinct %v, %v from items%v order by %[1]v, %[2]v limit 3", a, b, where))
	case 4:
		return engine("add the key to the order", fmt.Sprintf("select distinct * from items%v order by %v desc limit 3", where, a), "under an ORDER BY that can tie; add k to the ORDER BY",
			fmt.Sprintf("select distinct * from items%v order by %v desc, k limit 3", where, a))
	case 5:
		return refuse("leave out DISTINCT beside GROUP BY", fmt.Sprintf("select distinct %v, count(*) from items%v group by %[1]v", a, where), "DISTINCT with GROUP BY; leave out DISTINCT",
			fmt.Sprintf("select %v, count(*) from items%v group by %[1]v", a, where))
	case 6:
		return refuse("leave out DISTINCT beside an aggregate", "select distinct count(*) from items"+where, "DISTINCT with an aggregate; leave out DISTINCT", "select count(*) from items"+where)
	case 7:
		return refuse("count the rows of a DISTINCT", "select count(distinct "+a+") from items", "select the values with SELECT DISTINCT where they are not NULL",
			fmt.Sprintf("select distinct %v from items where %[1]v is not null", a))
	}
	return refuse("random bytes in the application", "select distinct randomblob(1) from items"+where, "DISTINCT with randomblob; leave randomblob out", "")
}
