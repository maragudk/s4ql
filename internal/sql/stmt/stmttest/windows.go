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
	// pair is whether the primary keys have two columns, m and k of laps and k and m of crews, and not k
	// alone.
	pair bool
}

// newWindowSequence draws the rows and the indexes of the tables.
func newWindowSequence(r Rand) *windowSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &windowSequence{pair: r.IntN(2) == 0, setup: []string{
		"create table if not exists laps (k int primary key, g int, h int not null, s text) strict, without rowid",
		"create table if not exists crews (k int primary key, g int, s text) strict, without rowid",
	}}
	if s.pair {
		s.setup = []string{
			"create table if not exists laps (k int, g int, h int not null, s text, m int, primary key (m, k)) strict, without rowid",
			"create table if not exists crews (k int, g int, s text, m int, primary key (k, m)) strict, without rowid",
		}
	}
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
		key := i * 7 % 19
		if s.pair {
			// Most k have two laps.
			s.setup = append(s.setup, fmt.Sprintf("insert into laps values (%v, %v, %v, %v, %v) on conflict (k, m) do nothing", 1+key/2, g, h, text, 2-key%2))
			continue
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into laps values (%v, %v, %v, %v) on conflict (k) do nothing", 1+key, g, h, text))
	}
	for k := range 3 + r.IntN(3) {
		values := fmt.Sprintf("%v, %v, %v", k+1, pick("1", "1", "2", "null"), pick("'a'", "'b'", "null"))
		if s.pair {
			// One or two crews of each k.
			for m := range 1 + r.IntN(2) {
				s.setup = append(s.setup, fmt.Sprintf("insert into crews values (%v, %v) on conflict (k, m) do nothing", values, 2-m))
			}
			continue
		}
		s.setup = append(s.setup, "insert into crews values ("+values+") on conflict (k) do nothing")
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
	switch r.IntN(36) {
	case 0:
		batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
		for range s.setup {
			batch.Supports = append(batch.Supports, true)
		}
		return batch
	case 1, 2:
		return s.write(r)
	case 3, 4, 15:
		return s.refused(r)
	case 5, 6, 7, 8, 9, 10, 11, 12, 13, 14:
		return newWindowBody(r, s.pair)
	}
	return newWindowDraw(r, s.pair).call()
}

// newWindowBody draws a select over a common table expression or a subquery in FROM where one of the two has
// a window function: the latest rows of each group, the page of a list with its total, or the numbers of
// the rows of a body.
func newWindowBody(r Rand, pair bool) Call {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	keys := []string{"k"}
	if pair {
		keys = []string{"m", "k"}
	}
	c := Call{Query: true, Supported: true}
	where := func() string {
		switch r.IntN(6) {
		case 0:
			c.Args = append(c.Args, int64(r.IntN(3)))
			return " where h > ?"
		case 1:
			return " where " + pick("g is not null", "s = 'a'", "k > 3", "h <> 0", "g = 1 or s is null", "k > 90")
		}
		return ""
	}
	// ordered is an ORDER BY of the terms and then of keys, which tells the rows apart.
	ordered := func(keys []string, terms ...string) string {
		var by []string
		for _, t := range append(terms, keys...) {
			by = append(by, t+pick("", "", " desc"))
		}
		return " order by " + strings.Join(by, ", ")
	}
	limit := func() string {
		if r.IntN(2) == 0 {
			return " limit " + pick("1", "2", "2", "3", "5", "50", "0")
		}
		return ""
	}
	// ranked is a body with a window function over a table, a join, or the first rows of the table.
	// partition is the column that divides its numbers.
	partition := pick("g", "g", "g", "s", "h")
	ranked := func(from string) string {
		list, by := append(slices.Clone(keys), "g", "h", "s"), ""
		if order := pick("h", "h", "s", "h * 2", "g"); order != partition {
			by = order + pick(" desc", " desc", "") + ", "
		}
		part := "partition by " + partition + " "
		if r.IntN(8) == 0 {
			part = ""
		}
		number := "row_number() over (" + part + "order by " + by + strings.Join(keys, pick("", " desc")+", ") + ") as rn"
		switch r.IntN(6) {
		case 0:
			list = append(list, "count(*) over () as total")
		case 1:
			list = append(list, pick("6 / h as q", "h + 1 as q", "lower(s) as q"))
		}
		list = slices.Insert(list, r.IntN(len(list)+1), number)
		return "select " + strings.Join(list, ", ") + " from " + from
	}
	// over writes the select around body: head before the name of its rows and tail after it, as a common
	// table expression or a subquery.
	over := func(body, head, tail string) string {
		switch r.IntN(4) {
		case 0:
			return head + " from (" + body + ")" + tail
		case 1:
			return head + " from (" + body + ") as x" + tail
		}
		return "with x as (" + body + ") " + head + " from x" + tail
	}
	latest := func() string {
		op := pick("rn = 1", "rn = 1", "rn = 1", "rn <= 2", "rn <= 3", "rn > 1", "rn = ?")
		if op == "rn = ?" {
			c.Args = append(c.Args, int64(1+r.IntN(2)))
		}
		if r.IntN(4) == 0 {
			op += " and " + pick(partition+" is not null", "h > 0", "k > 2", "s = 'a'")
		}
		return " where " + op
	}
	key := strings.Join(keys, ", ")
	switch n := r.IntN(16); {
	case n < 5:
		// The first rows of each group.
		body := ranked("laps" + where())
		head, tail := pick("select "+key+", g, h, rn", "select *", "select "+key+", "+partition, "select h, s, "+key), latest()
		switch r.IntN(5) {
		case 0:
		case 1:
			tail += " order by " + pick("g", "h desc", "rn")
		default:
			tail += ordered(keys, pick("g", "h", "rn", "s")) + limit()
		}
		c.Src = over(body, head, tail)
	case n < 7:
		// The first rows of each group, grouped, aggregated, or without duplicates.
		body := ranked("laps" + where())
		tail := pick("", latest())
		if !strings.Contains(tail, "?") {
			c.Args = c.Args[:strings.Count(body, "?")]
		}
		switch r.IntN(4) {
		case 0:
			c.Src = over(body, "select "+pick("count(*), min(h)", "max(rn), count(s)", "sum(rn)"), tail)
		case 1:
			c.Src = over(body, "select rn, count(*), max(h)", tail+" group by rn order by rn"+pick("", " desc")+limit())
		case 2:
			c.Src = over(body, "select "+partition+", max(rn), count(*)"+pick("", ", count(*) over ()"), tail+" group by "+partition+" order by "+partition+limit())
		default:
			c.Src = over(body, "select distinct rn", tail+" order by rn"+pick("", " desc")+limit())
		}
	case n < 10:
		// A page with its total.
		body := "select " + key + ", g, h, count(*) over () as total from laps" + where()
		tail := pick("", "", " where h > 0", " where g = 1", " where total > 3")
		switch r.IntN(6) {
		case 0:
		case 1:
			tail += " order by " + pick("g", "h")
		default:
			tail += ordered(keys, pick("h", "g")) + " limit " + pick("1", "2", "3", "3", "5")
		}
		c.Src = over(body, pick("select "+key+", h, total", "select *", "select total, "+key), tail)
	case n < 11 && r.IntN(2) == 0:
		// A page of the groups with their number.
		body := "select " + partition + " as v, count(*) as n, max(h) as top, count(*) over () as total from laps" + where() + " group by " + partition + pick("", " having count(*) > 1")
		c.Src = over(body, "select v, top, total", pick("", " where n > 1", " where top > 1")+pick("", ordered([]string{"v"}, pick("n", "top"))+limit()))
	case n < 11:
		// The first pairs of a join.
		both := []string{"k", "o"}
		list, by := "i.k as k, o.k as o", "i.k, o.k"
		if pair {
			both, list, by = []string{"k", "m", "o", "p"}, "i.k as k, i.m as m, o.k as o, o.m as p", "i.k, i.m, o.k, o.m"
		}
		body := fmt.Sprintf("select %v, i.h as h, i.s as s, row_number() over (partition by %v order by i.h desc, %v) as rn from %v", list, pick("o.k", "o.g", "i.k"), by,
			pick("laps as i join crews as o on o.k = i.g", "laps as i left join crews as o on o.k = i.g"))
		partition = "h"
		c.Src = over(body, "select "+strings.Join(both, ", ")+", h, rn", latest()+ordered(both)+limit())
	case n < 13:
		// The groups by their size, or by another value.
		body := "select " + partition + " as v, count(*) as n, max(h) as top from laps" + where() + " group by " + partition + pick("", "", " having count(*) > 1")
		list := pick("n", "top", "n, top")
		number := "row_number() over (order by " + strings.ReplaceAll(list, ", ", " desc, ") + pick("", " desc") + ", v) as pos"
		list = "v, n, " + number + pick("", "", ", count(*) over () as total")
		c.Src = over(body, "select "+list, pick("", " where n > 1", " where top > 0")+pick("", " order by pos", " order by pos desc", " order by v")+limit())
		if !strings.Contains(c.Src, "order by pos") && !strings.Contains(c.Src, "order by v") {
			// A LIMIT needs an order.
			c.Src = strings.TrimRight(strings.Split(c.Src, " limit ")[0], " ")
		}
	case n < 15:
		// The first rows of each group among the last ones, or the first rows by the key among those.
		if r.IntN(3) == 0 {
			c.Src = over(ranked("laps"+where())+ordered(keys)+" limit "+pick("4", "9"), "select "+key+", rn", latest()+pick("", ordered(keys)+limit()))
			break
		}
		recent := "select * from laps" + where() + ordered(keys, "h") + " limit " + pick("4", "6", "9")
		tail := latest() + pick("", ordered(keys, "g")+limit(), " order by h")
		if r.IntN(2) == 0 {
			c.Src = "with y as (" + recent + "), x as (" + ranked("y") + ") select " + key + ", g, rn from x" + tail
		} else {
			c.Src = over(ranked("("+recent+")"), "select "+key+", rn, h", tail)
		}
	default:
		// The number and the count of the rows of a plain body, some of which its select leaves out.
		if r.IntN(3) == 0 {
			// The expression of a body is the partition, whose alias and number order the rows.
			body := "select " + key + ", h * 2 as g, h from laps" + where() + pick("", ordered(keys)+" limit 9")
			c.Src = over(body, fmt.Sprintf("select %v%v, row_number() over (partition by g order by h, %v) as rn", key, pick(", g", ""), key), " order by g"+pick("", " desc")+", rn"+limit())
			break
		}
		body := "select " + key + ", g, h from laps" + where()
		c.Src = over(body, fmt.Sprintf("select %v, count(*) over () as total, row_number() over (partition by g order by h, %v) as rn", key, key), pick("", " where h > 0")+pick("", ordered(keys)+limit(), " order by h"))
	}
	return c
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
	switch n := r.IntN(5); {
	case n < 2 && s.pair:
		c.Src, c.Args = "insert into laps values (?, ?, ?, ?, ?) on conflict (m, k) do nothing", []any{key, number(true), number(false), text, 1 + number(false).(int64)%2}
	case n < 2:
		c.Src, c.Args = "insert into laps values (?, ?, ?, ?) on conflict (k) do nothing", []any{key, number(true), number(false), text}
	case n == 2:
		c.Src, c.Args = "update laps set g = ?, s = ? where k = ?", []any{number(true), text, key}
	case n == 3:
		c.Src, c.Args = "delete from laps where k = ?", []any{key}
	case s.pair:
		c.Src, c.Args = "insert into crews values (?, ?, ?, ?) on conflict (k, m) do nothing", []any{key, number(true), text, number(false)}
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

// newWindowDraw draws a select, where pair is whether the primary keys have two columns.
func newWindowDraw(r Rand, pair bool) *windowDraw {
	d := &windowDraw{r: r, from: "laps", keys: []string{"k"}}
	if pair {
		d.keys = []string{"m", "k"}
	}
	if r.IntN(4) == 0 {
		d.i, d.o, d.keys = "i.", "o.", []string{"i.k", "o.k"}
		if pair {
			d.keys = []string{"i.m", "i.k", "o.k", "o.m"}
		}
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
	for range []int{0, 1, 1, 2}[d.r.IntN(4)] {
		t := d.term()
		order, w.args = append(order, t.text+d.pick("", " asc", " desc", " desc")), append(w.args, t.args...)
	}
	down := d.pick("", " desc")
	for i, k := range d.keys {
		if (order != nil || i < len(d.keys)-1) && d.r.IntN(8) == 0 {
			// The partition holds this part of the key.
			if !slices.Contains(partition, k) {
				partition = append(partition, k)
			}
			continue
		}
		if d.r.IntN(4) == 0 {
			down = d.pick("", " desc")
		}
		order = append(order, k+down)
	}
	if partition != nil {
		parts = append(parts, "partition by "+strings.Join(partition, ", "))
	}
	parts = append(parts, "order by "+strings.Join(order, ", "))
	w.text = "row_number() over (" + strings.Join(parts, " ") + ")"
	return w, partition, plain
}

// rows draws the select list and the order of a statement over rows.
func (d *windowDraw) rows() {
	r := d.r
	// The keys say which row has a number.
	keys := d.keys
	if d.o != "" && d.r.IntN(2) == 0 {
		keys = keys[:len(keys)/2]
	}
	for _, k := range keys {
		d.list = append(d.list, joinTerm{text: k})
	}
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
		for _, k := range d.keys {
			if !slices.ContainsFunc(order, func(o string) bool { return strings.HasPrefix(o+" ", k+" ") }) {
				order = append(order, k)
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
	keys = slices.Clone(d.keys)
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

// width is the number of the columns of the table.
func (d *windowDraw) width(table string) int {
	n := map[string]int{"laps": 4, "crews": 3}[table]
	if slices.Contains(d.keys, d.i+"m") {
		n++
	}
	return n
}

// positions writes some of the terms of ORDER BY or GROUP BY that the select list has as their positions in
// it, which comes after before columns.
func (d *windowDraw) positions(terms []string, before int) {
	for i, term := range terms {
		text := strings.TrimSuffix(strings.TrimSuffix(term, " desc"), " asc")
		at := slices.IndexFunc(d.list, func(t joinTerm) bool { return t.text == text || strings.HasSuffix(t.text, " as "+text) })
		if at >= 0 && d.r.IntN(4) == 0 {
			terms[i] = fmt.Sprint(before+at+1) + strings.TrimPrefix(term, text)
		}
	}
}

func (d *windowDraw) call() Call {
	c := Call{Query: true, Supported: true}
	var list []string
	for _, t := range d.list {
		list = append(list, t.text)
		c.Args = append(c.Args, t.args...)
	}
	before, star := 0, ""
	if d.group == nil && d.r.IntN(8) == 0 {
		star = "*"
		if before = d.width("laps"); d.o != "" {
			before += d.width("crews")
			if d.r.IntN(2) == 0 {
				star, before = "o.*", d.width("crews")
			}
		}
		if d.r.IntN(3) == 0 {
			list, star = append(list, star), ""
			before = 0
		}
	}
	d.positions(d.group, 0)
	d.positions(d.by, before)
	if star != "" {
		// Only the tables tell which result column a term after the * is.
		list = slices.Insert(list, 0, star)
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
	// key is the primary key of laps, which stands for $key in a statement and in its advice.
	key := "k"
	if s.pair {
		key = "m, k"
	}
	refuse := func(why, src, advice, follow string) Call {
		src, advice, follow = strings.ReplaceAll(src, "$key", key), strings.ReplaceAll(advice, "$key", key), strings.ReplaceAll(follow, "$key", key)
		s.queue = append(s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why})
		return Call{Src: src, Query: true, Refusal: why, Advice: advice}
	}
	x, y := pick("g", "h", "s"), pick("g", "h", "s")
	const alone = "; select the rows with the terms of the window in ORDER BY, and compute the value in the application"
	switch r.IntN(22) {
	case 18:
		return refuse("end the ORDER BY of a window over a body with its key", fmt.Sprintf("select n, row_number() over (order by n) from (select %v, count(*) as n from laps%v group by %[1]v)", x, where), "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; order its window by "+x+" too", fmt.Sprintf("select n, row_number() over (order by n, %v) from (select %[1]v, count(*) as n from laps%v group by %[1]v)", x, where))
	case 19:
		return refuse("list the key of a body for a window over it", fmt.Sprintf("with x as (select count(*) as n from laps%v group by %v) select n, row_number() over (order by n) from x", where, x), "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; add "+x+" to its list, and order its window by it too", fmt.Sprintf("with x as (select %v, count(*) as n from laps%v group by %[1]v) select n, row_number() over (order by n, %[1]v) from x", x, where))
	case 20:
		return refuse("filter around a number", fmt.Sprintf("select k from laps where row_number() over (partition by %v order by $key) = 1", x), "window function outside the select list; select it, with an alias, beside the primary key", fmt.Sprintf("select k from (select $key, row_number() over (partition by %v order by $key) as rn from laps) where rn = 1 order by $key", x))
	case 21:
		return refuse("run a subquery of IN with a number first", fmt.Sprintf("select k from laps where k in (select row_number() over (order by %v, $key) from laps) order by $key", x), "window function in a subquery of IN; first run the subquery as a statement of its own", fmt.Sprintf("select row_number() over (order by %v, $key) from laps", x))
	case 0:
		f := pick("lag(k)", "rank()", "dense_rank()", "ntile(3)", "first_value(k)")
		return refuse("compute another window function in the application", fmt.Sprintf("select k, %v over (order by %v, $key) from laps%v order by %[2]v, k", f, x, where), "count(*) over ()"+alone, fmt.Sprintf("select k, %v from laps%v order by %[1]v, $key", x, where))
	case 1:
		return refuse("compute a running sum in the application", fmt.Sprintf("select k, sum(h) over (order by %v, $key) from laps%v order by %[1]v, $key", x, where), "count(*) over ()"+alone, fmt.Sprintf("select k, h from laps%v order by %v, $key", where, x))
	case 2:
		return refuse("select an aggregate over a partition with GROUP BY", fmt.Sprintf("select k, max(h) over (partition by %v) from laps%v order by $key", x, where), "aggregate over a window; select it in a statement of its own", fmt.Sprintf("select %v, max(h) from laps%v group by %[1]v", x, where))
	case 3:
		return refuse("write the window in OVER", fmt.Sprintf("select k, row_number() over w from laps%v window w as (partition by %v order by $key) order by $key", where, x), "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER", fmt.Sprintf("select k, row_number() over (partition by %v order by $key) from laps%v order by $key", x, where))
	case 4:
		return refuse("leave out the frame", fmt.Sprintf("select k, row_number() over (order by %v desc, $key rows 1 preceding) from laps%v order by $key", x, where), "window frame of row_number; leave it out", fmt.Sprintf("select k, row_number() over (order by %v desc, $key) from laps%v order by $key", x, where))
	case 5:
		return refuse("give the window an ORDER BY", "select k, row_number() over () from laps"+where+" order by $key", "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key", "select k, row_number() over (order by $key) from laps"+where+" order by $key")
	case 6:
		return refuse("end the ORDER BY of the window with the key", fmt.Sprintf("select k, row_number() over (partition by %v order by %v desc) from laps%v order by $key", x, y, where), "row_number under an ORDER BY that can tie; add $key to the ORDER BY of its window", fmt.Sprintf("select k, row_number() over (partition by %v order by %v desc, $key) from laps%v order by $key", x, y, where))
	case 7:
		terms, missing := "i."+x, "i.k, o.k"
		if s.pair {
			terms, missing = "i."+x+", i.k", "i.m, o.k, o.m"
			if r.IntN(2) == 0 {
				terms, missing = "i.m, o.k, i.k", "o.m"
			}
		}
		return refuse("end the ORDER BY of the window with every column of the keys", fmt.Sprintf("select i.k, row_number() over (order by %v) from laps as i join crews as o on o.k = i.g", terms), "row_number under an ORDER BY that can tie; add "+missing+" to the ORDER BY of its window", fmt.Sprintf("select i.k, %v, row_number() over (order by %v, %[1]v) from laps as i join crews as o on o.k = i.g", missing, terms))
	case 8:
		return refuse("put NULL last with a term", fmt.Sprintf("select k, row_number() over (order by %v nulls last, $key) from laps%v order by $key", x, where), "IS NULL of it for NULLS LAST", fmt.Sprintf("select k, row_number() over (order by %v is null, %[1]v, $key) from laps%v order by $key", x, where))
	case 9:
		return refuse("compute with the number around it", fmt.Sprintf("select k, row_number() over (order by %v, $key) - 1 from laps%v order by $key", x, where), "window function in an expression; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, in a subquery in FROM", fmt.Sprintf("select k, rn - 1 from (select $key, row_number() over (order by %v, $key) as rn from laps%v) order by $key", x, where))
	case 10:
		return refuse("order by the alias of the number", fmt.Sprintf("select k from laps%v order by row_number() over (order by %v, $key)", where, x), "window function in ORDER BY; select it with an alias, and order by the alias", fmt.Sprintf("select k, row_number() over (order by %v, $key) as n1 from laps%v order by n1", x, where))
	case 11:
		return refuse("leave the count out of ORDER BY", "select k, count(*) over () as c from laps"+where+" order by c, $key", "count(*) over () in ORDER BY; leave it out", "select k, count(*) over () as c from laps"+where+" order by $key")
	case 12:
		if r.IntN(2) == 0 {
			return refuse("number the groups, and compute with the number, around them", fmt.Sprintf("select %v, row_number() over (order by %[1]v) - 1 from laps%v group by %[1]v order by %[1]v limit 2", x, where), "row_number with GROUP BY; put the SELECT, without what reads the window function, ORDER BY, and LIMIT, in a subquery in FROM", fmt.Sprintf("select %v, rn - 1 from (select %[1]v, row_number() over (order by %[1]v) as rn from (select %[1]v from laps%v group by %[1]v)) order by %[1]v limit 2", x, where))
		}
		return refuse("number the groups around them", fmt.Sprintf("select %v, row_number() over (order by %[1]v) from laps%v group by %[1]v order by %[1]v", x, where), "row_number with GROUP BY; put the SELECT, without the window function, ORDER BY, and LIMIT, in a subquery in FROM", fmt.Sprintf("select %v, row_number() over (order by %[1]v) from (select %[1]v from laps%v group by %[1]v) order by %[1]v", x, where))
	case 13:
		return refuse("drop the duplicates around a count", fmt.Sprintf("select distinct %v, count(*) over () from laps%v", x, where), "DISTINCT with a window function; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, in a subquery in FROM", fmt.Sprintf("select distinct %v, total from (select %[1]v, count(*) over () as total from laps%v)", x, where))
	case 14:
		return refuse("end the ORDER BY of a LIMIT with the key", fmt.Sprintf("select k, row_number() over (order by %v, $key) from laps%v order by %[1]v limit 2", x, where), "LIMIT under an ORDER BY that can tie; add the columns of a unique key of laps to the ORDER BY, such as its primary key $key", fmt.Sprintf("select k, row_number() over (order by %v, $key) from laps%v order by %[1]v, $key limit 2", x, where))
	case 15, 16:
		if s.pair {
			// The ORDER BY has one column of the key.
			have, missing := "k", "m"
			if r.IntN(2) == 0 {
				have, missing = missing, have
			}
			if r.IntN(2) == 0 {
				return refuse("end the ORDER BY of the window with the rest of the key", fmt.Sprintf("select k, m, row_number() over (partition by %v order by %v) from laps%v", x, have, where), "row_number under an ORDER BY that can tie; add "+missing+" to the ORDER BY of its window", fmt.Sprintf("select k, m, row_number() over (partition by %v order by %v, %v) from laps%v", x, have, missing, where))
			}
			return refuse("end the ORDER BY of a LIMIT with the rest of the key", fmt.Sprintf("select k, count(*) over () from laps%v order by %v limit 3", where, have), "LIMIT under an ORDER BY that can tie; add "+missing+" to the ORDER BY, so that it holds the primary key m, k of laps", fmt.Sprintf("select k, count(*) over () from laps%v order by %v, %v limit 3", where, have, missing))
		}
	}
	return refuse("leave out DISTINCT before a number", fmt.Sprintf("select distinct %v, row_number() over (order by $key) from laps%v", x, where), "DISTINCT with row_number; leave out DISTINCT", fmt.Sprintf("select %v, row_number() over (order by $key) from laps%v", x, where))
}
