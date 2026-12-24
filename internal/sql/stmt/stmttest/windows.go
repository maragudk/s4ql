package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// windowSequence draws the calls of [Profile.Windows]: count(*) over () and row_number() over the tables
// laps and crews, writes to the two, and their setup again now and then. The columns of laps hold few
// values and NULL, so that most partitions have several rows, and most terms of a window tie.
type windowSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the setup, and the calls that follow the advice of a refusal.
	queue []Call
}

// newWindowSequence draws the rows and the indexes of the tables.
func newWindowSequence(r Rand) *windowSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &windowSequence{setup: []string{
		"create table if not exists laps (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists crews (k int primary key, g int, s text) strict, without rowid",
	}}
	index := func(name, table, columns string) {
		s.setup = append(s.setup, fmt.Sprintf("create index if not exists %v on %v (%v)", name, table, columns))
		s.indexes = append(s.indexes, name)
	}
	index("laps_g", "laps", pick("g", "g, h desc", "g desc, s", "g, k desc"))
	if r.IntN(2) == 0 {
		index("laps_h", "laps", pick("h", "h desc, g", "h, s"))
	}
	if r.IntN(3) == 0 {
		index("laps_s", "laps", pick("s", "s desc, h"))
	}
	// The keys do not come in the order of any other column.
	for i := range 11 + r.IntN(8) {
		g, h, text := pick("1", "1", "1", "2", "2", "3", "null", "null"), fmt.Sprint(r.IntN(6)-1), pick("'a'", "'a'", "'b'", "'B'", "'c'", "null")
		if r.IntN(40) == 0 {
			h = "9223372036854775807"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into laps values (%v, %v, %v, %v) on conflict (k) do nothing", 1+i*7%19, g, h, text))
	}
	for k := range 3 + r.IntN(3) {
		s.setup = append(s.setup, fmt.Sprintf("insert into crews values (%v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "null"), pick("'a'", "'b'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one of the queue, a select, a write, or the setup.
func (s *windowSequence) next(r Rand) Call {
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
	case 1, 2:
		return s.write(r)
	case 3, 4:
		return s.refused(r)
	}
	return newWindowDraw(r).call()
}

func (s *windowSequence) write(r Rand) Call {
	number := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(r.IntN(4))
	}
	text := []any{"a", "a", "b", nil}[r.IntN(4)]
	key := int64(1 + r.IntN(19))
	c := Call{Supported: true}
	switch r.IntN(5) {
	case 0, 1:
		c.Src, c.Args = "insert into laps values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case 2:
		c.Src, c.Args = "update laps set g = ?, s = ? where k = ?", []any{number(true), text, key}
	case 3:
		c.Src, c.Args = "delete from laps where k = ?", []any{key}
	default:
		c.Src, c.Args = "insert into crews values (?, ?, ?) on conflict (k) do nothing", []any{key, number(true), text}
	}
	return c
}

// windowDraw is a select with a window function as it is drawn.
type windowDraw struct {
	r Rand
	// from is the text after FROM, and i and o are what stands before the columns of laps and of
	// crews, which is "" for a statement over laps alone.
	from, i, o string
	// keys are the primary keys of the tables.
	keys   []string
	list   []joinTerm
	where  []joinTerm
	group  []string
	having string
	by     []string
	// total is whether the ORDER BY leaves no two rows tied.
	total bool
	limit string
}

func (d *windowDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

func newWindowDraw(r Rand) *windowDraw {
	d := &windowDraw{r: r, from: "laps", keys: []string{"k"}}
	if r.IntN(4) == 0 {
		d.i, d.o, d.keys = "i.", "o.", []string{"i.k", "o.k"}
		d.from = d.pick("laps as i join crews as o on o.k = i.g", "laps as i left join crews as o on o.k = i.g", "laps as i left join crews as o on o.k = i.h",
			"crews as o join laps as i on i.g = o.k", "crews as o left join laps as i on i.g = o.k")
	}
	for range []int{0, 0, 0, 1, 1, 2}[r.IntN(6)] {
		d.where = append(d.where, d.condition())
	}
	if r.IntN(7) == 0 {
		d.groups()
	} else {
		d.rows()
	}
	return d
}

// condition draws one of WHERE.
func (d *windowDraw) condition() joinTerm {
	i := d.i
	switch d.r.IntN(12) {
	case 0, 1:
		return joinTerm{text: i + d.pick("g = 1", "g is null", "h = 1", "s = 'a'", "g > 1")}
	case 2, 3:
		return joinTerm{text: i + d.pick("g", "h") + " = ?", args: []any{int64(1 + d.r.IntN(2))}}
	case 4, 5, 6:
		return joinTerm{text: i + d.pick("g is not null", "s is not null", "h > 0", "h <= 2", "k > 3", "h <> 0")}
	case 7:
		return joinTerm{text: i + d.pick("k = 1", "k = 2", "g in (1, 3)", "k > 90")}
	case 8:
		return joinTerm{text: d.pick("6 / "+i+"h > 0", i+"h + 1 > 0")}
	case 9:
		if d.o != "" {
			return joinTerm{text: d.o + d.pick("g = 1", "k is null", "s is not null", "g is null")}
		}
		return joinTerm{text: d.pick("1 = 0", "1 = 1")}
	}
	return joinTerm{text: i + d.pick("k > (select count(*) from crews)", "h <= (select max(g) from crews)", "k <> (select min(k) from laps)")}
}

// term draws a term of a window, or of the select list.
func (d *windowDraw) term() joinTerm {
	i := d.i
	switch d.r.IntN(16) {
	case 0:
		return joinTerm{text: "lower(" + i + "s)"}
	case 1:
		// Its zeros have both signs.
		return joinTerm{text: "(" + i + "h - 1) * 0.0"}
	case 2:
		return joinTerm{text: d.pick(i+"h > 1", i+"g is null", i+"g + 1", i+"h * 3", i+"s || 'x'")}
	case 3:
		return joinTerm{text: i + "g + ?", args: []any{int64(d.r.IntN(3))}}
	case 4:
		if d.r.IntN(2) == 0 {
			// It fails for some rows.
			return joinTerm{text: d.pick("6 / "+i+"h", i+"h + 1")}
		}
	case 5, 6, 7:
		if d.o != "" {
			return joinTerm{text: d.o + d.pick("k", "g", "s")}
		}
	}
	return joinTerm{text: i + d.pick("g", "g", "h", "s")}
}

// window draws a row_number. plain reports whether each term of its PARTITION BY is a column.
func (d *windowDraw) window() (w joinTerm, partition []string, plain bool) {
	var parts, order []string
	plain = true
	// By nothing, one term, or two.
	for range []int{0, 0, 1, 1, 1, 2}[d.r.IntN(6)] {
		t := d.term()
		if !slices.Contains(partition, t.text) {
			partition, w.args = append(partition, t.text), append(w.args, t.args...)
			plain = plain && !strings.ContainsAny(t.text, " (")
		}
	}
	if partition != nil {
		parts = append(parts, "partition by "+strings.Join(partition, ", "))
	}
	for range []int{0, 1, 1, 2}[d.r.IntN(4)] {
		t := d.term()
		order, w.args = append(order, t.text+d.pick("", " asc", " desc", " desc")), append(w.args, t.args...)
	}
	down := d.pick("", " desc")
	for _, k := range d.keys {
		order = append(order, k+down)
	}
	parts = append(parts, "order by "+strings.Join(order, ", "))
	w.text = "row_number() over (" + strings.Join(parts, " ") + ")"
	return w, partition, plain
}

// rows draws the select list and the order of a statement over rows.
func (d *windowDraw) rows() {
	r := d.r
	// The key says which row has a number.
	d.list = append(d.list, joinTerm{text: d.keys[0]})
	aliases := []string{}
	for n := range r.IntN(3) {
		t := d.term()
		if slices.ContainsFunc(d.list, func(o joinTerm) bool { return o.text == t.text }) {
			continue
		}
		if strings.ContainsAny(t.text, " (") {
			alias := fmt.Sprint("x", n+1)
			t.text += " as " + alias
			aliases = append(aliases, alias)
		}
		d.list = append(d.list, t)
	}
	// number is the alias of a row_number with a PARTITION BY of the columns partition, or "".
	number := ""
	var partition, order []string
	var windows []joinTerm
	if r.IntN(3) == 0 {
		windows = append(windows, joinTerm{text: "count(*) over ()"})
	}
	if windows == nil || r.IntN(3) == 0 {
		w, by, plain := d.window()
		_, terms, _ := strings.Cut(strings.TrimSuffix(w.text, ")"), "order by ")
		for _, t := range strings.Split(terms, ", ") {
			name, _, _ := strings.Cut(t, " ")
			// An ORDER BY takes an expression by its alias alone, and no column twice.
			if !strings.ContainsAny(t, "(?*/+|>") && !strings.Contains(t, " is null") && !slices.ContainsFunc(order, func(o string) bool { return strings.HasPrefix(o+" ", name+" ") }) {
				order = append(order, t)
			}
		}
		windows = append(windows, w)
		switch r.IntN(6) {
		case 0:
			windows = append(windows, w)
		case 1, 2:
			other, _, _ := d.window()
			windows = append(windows, other)
		}
		if r.IntN(3) > 0 {
			windows[slices.IndexFunc(windows, func(o joinTerm) bool { return o.text == w.text })].text += " as n1"
			if number = "n1"; plain {
				partition = by
			} else {
				partition = []string{""}
			}
		}
	}
	for _, w := range windows {
		d.list = slices.Insert(d.list, r.IntN(len(d.list)+1), w)
	}
	keys := slices.Clone(d.keys)
	for i := range keys {
		keys[i] += d.pick("", "", " desc")
	}
	switch n := r.IntN(12); {
	case n < 2:
		return
	case n < 5 && number != "":
		d.by, d.total = []string{number + d.pick("", "", " desc")}, partition == nil
		if partition != nil && partition[0] != "" && r.IntN(3) > 0 {
			d.by, d.total = append(d.by, partition...), true
			shuffle(r, d.by)
		}
	case n < 7 && order != nil:
		// The order of the window without its partitions.
		d.by, d.total = order, true
	case n < 8 && len(aliases) > 0:
		d.by, d.total = append([]string{aliases[r.IntN(len(aliases))] + d.pick("", " desc")}, keys...), true
	case n < 10:
		d.by, d.total = append([]string{d.i + d.pick("g", "h", "s") + d.pick("", " desc")}, keys...), true
	case n < 11:
		d.by, d.total = keys, true
	default:
		d.by = []string{d.i + d.pick("g", "h", "s") + d.pick("", " desc")}
	}
	if d.total && r.IntN(2) == 0 {
		d.limit = d.pick("0", "1", "1", "2", "2", "3", "4", "50")
	}
}

// groups draws the select list and the order of a statement over groups.
func (d *windowDraw) groups() {
	r := d.r
	terms := []string{d.i + "g", d.i + "g", d.i + "s", d.i + "h", d.i + "h > 0", "lower(" + d.i + "s)"}
	if d.o != "" {
		terms = append(terms, d.o+"k", d.o+"g", d.o+"s")
	}
	d.group = []string{d.pick(terms...)}
	if other := d.pick(terms...); r.IntN(3) == 0 && other != d.group[0] {
		d.group = append(d.group, other)
	}
	for _, g := range d.group {
		if r.IntN(5) > 0 {
			d.list = append(d.list, joinTerm{text: g})
		}
	}
	for range r.IntN(3) {
		d.list = append(d.list, joinTerm{text: d.pick("count(*)", "sum("+d.i+"h)", "max("+d.i+"s)", "min("+d.i+"k)", "count(distinct "+d.i+"s)")})
	}
	for range 1 + r.IntN(5)/4 {
		d.list = slices.Insert(d.list, r.IntN(len(d.list)+1), joinTerm{text: "count(*) over ()"})
	}
	if r.IntN(3) == 0 {
		d.having = d.pick("count(*) > 1", "count(*) > 2", "min("+d.i+"h) < 1", "max("+d.i+"s) is not null", "6 / min("+d.i+"h) > 0", "1 = 0")
	}
	if r.IntN(4) == 0 {
		return
	}
	by := slices.Clone(d.group)
	shuffle(r, by)
	if d.total = r.IntN(4) > 0; !d.total {
		by = by[:1]
		d.total = len(d.group) == 1
	}
	if r.IntN(5) == 0 {
		by = slices.Insert(by, 0, "count(*)")
	}
	for i := range by {
		by[i] += d.pick("", " desc")
	}
	d.by = by
	if d.total && r.IntN(2) == 0 {
		d.limit = d.pick("0", "1", "1", "2", "2", "3", "50")
	}
}

func (d *windowDraw) call() Call {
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
	if d.having != "" {
		c.Src += " having " + d.having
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
func (s *windowSequence) refused(r Rand) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	where := pick("", "", " where h > 0", " where g = 1", " where s is not null")
	refuse := func(why, src, advice, follow string) Call {
		s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	x, y := pick("g", "h", "s"), pick("g", "h", "s")
	const alone = "; select the rows with the terms of the window in ORDER BY, and compute the value in the application"
	switch r.IntN(15) {
	case 0:
		f := pick("lag(k)", "rank()", "dense_rank()", "ntile(3)", "first_value(k)")
		return refuse("compute another window function in the application", fmt.Sprintf("select k, %v over (order by %v, k) from laps%v order by %[2]v, k", f, x, where), "count(*) over ()"+alone, fmt.Sprintf("select k, %v from laps%v order by %[1]v, k", x, where))
	case 1:
		return refuse("compute a running sum in the application", fmt.Sprintf("select k, sum(h) over (order by %v, k) from laps%v order by %[1]v, k", x, where), "count(*) over ()"+alone, fmt.Sprintf("select k, h from laps%v order by %v, k", where, x))
	case 2:
		return refuse("select an aggregate over a partition with GROUP BY", fmt.Sprintf("select k, max(h) over (partition by %v) from laps%v order by k", x, where), "aggregate over a window; select it in a statement of its own", fmt.Sprintf("select %v, max(h) from laps%v group by %[1]v", x, where))
	case 3:
		return refuse("write the window in OVER", fmt.Sprintf("select k, row_number() over w from laps%v window w as (partition by %v order by k) order by k", where, x), "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER", fmt.Sprintf("select k, row_number() over (partition by %v order by k) from laps%v order by k", x, where))
	case 4:
		return refuse("leave out the frame", fmt.Sprintf("select k, row_number() over (order by %v desc, k rows 1 preceding) from laps%v order by k", x, where), "window frame of row_number; leave it out", fmt.Sprintf("select k, row_number() over (order by %v desc, k) from laps%v order by k", x, where))
	case 5:
		return refuse("give the window an ORDER BY", "select k, row_number() over () from laps"+where+" order by k", "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key", "select k, row_number() over (order by k) from laps"+where+" order by k")
	case 6:
		return refuse("end the ORDER BY of the window with the key", fmt.Sprintf("select k, row_number() over (partition by %v order by %v desc) from laps%v order by k", x, y, where), "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", fmt.Sprintf("select k, row_number() over (partition by %v order by %v desc, k) from laps%v order by k", x, y, where))
	case 7:
		return refuse("end the ORDER BY of the window with both keys", fmt.Sprintf("select i.k, row_number() over (order by i.%v) from laps as i join crews as o on o.k = i.g", x), "row_number under an ORDER BY that can tie; add i.k, o.k to the ORDER BY of its window", fmt.Sprintf("select i.k, row_number() over (order by i.%v, i.k, o.k) from laps as i join crews as o on o.k = i.g", x))
	case 8:
		return refuse("put NULL last with a term", fmt.Sprintf("select k, row_number() over (order by %v nulls last, k) from laps%v order by k", x, where), "IS NULL of it for NULLS LAST", fmt.Sprintf("select k, row_number() over (order by %v is null, %[1]v, k) from laps%v order by k", x, where))
	case 9:
		return refuse("compute with the number in the application", fmt.Sprintf("select k, row_number() over (order by %v, k) - 1 from laps%v order by k", x, where), "window function in an expression; select it as a column of its own", fmt.Sprintf("select k, row_number() over (order by %v, k) from laps%v order by k", x, where))
	case 10:
		return refuse("order by the alias of the number", fmt.Sprintf("select k from laps%v order by row_number() over (order by %v, k)", where, x), "window function in ORDER BY; select it with an alias, and order by the alias", fmt.Sprintf("select k, row_number() over (order by %v, k) as n1 from laps%v order by n1", x, where))
	case 11:
		return refuse("leave the count out of ORDER BY", "select k, count(*) over () as c from laps"+where+" order by c, k", "ORDER BY the alias of count(*) over (); leave it out", "select k, count(*) over () as c from laps"+where+" order by k")
	case 12:
		return refuse("number the groups in the application", fmt.Sprintf("select %v, row_number() over (order by %[1]v) from laps%v group by %[1]v order by %[1]v", x, where), "row_number with GROUP BY; put the terms of its window in ORDER BY", fmt.Sprintf("select %v from laps%v group by %[1]v order by %[1]v", x, where))
	case 13:
		return refuse("count in a statement of its own", fmt.Sprintf("select distinct %v, count(*) over () from laps%v", x, where), "DISTINCT with count(*) over (); leave out the count", fmt.Sprintf("select distinct %v from laps%v", x, where))
	}
	return refuse("leave out DISTINCT before a number", fmt.Sprintf("select distinct %v, row_number() over (order by k) from laps%v", x, where), "DISTINCT with row_number; leave out DISTINCT", fmt.Sprintf("select %v, row_number() over (order by k) from laps%v", x, where))
}
