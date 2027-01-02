package stmttest

import (
	"fmt"
	"strings"
)

// joinSequence draws the calls of [Profile.Joins]: joins of the tables authors and posts, writes to
// the two, and their setup again now and then, since a transaction can roll back any part of it. A
// row of authors has no post, one, or several, by a key of posts and by a column that both tables
// have, and both columns hold NULL too.
type joinSequence struct {
	setup []string
	// indexes are the names of the indexes of the setup.
	indexes []string
	// queue holds the calls that follow a refusal.
	queue []Call
	// chained makes every join one of three tables or more, with the table notes.
	chained bool
}

// wideText is a text of 640 bytes, twice of which are longer than [LengthLimit].
const wideText = "hex(hex(hex(hex('0123456789012345678901234567890123456789'))))"

// joinSide is a table of a join and the name by which the statement refers to its columns.
type joinSide struct{ table, ref string }

func (s joinSide) column(name string) string { return s.ref + "." + name }

func (s joinSide) from() string {
	if s.ref == s.table {
		return s.table
	}
	return s.table + " as " + s.ref
}

// newJoinSequence draws the rows and the indexes of the tables.
func newJoinSequence(r Rand) *joinSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &joinSequence{setup: []string{
		"create table if not exists authors (k int primary key, g int, h int not null, s text, t text) strict, without rowid",
		"create table if not exists posts (k int primary key, p int, g int, h int not null, s text, t text) strict, without rowid",
	}}
	index := func(name, on string) {
		s.setup = append(s.setup, "create index if not exists "+name+" on "+on)
		s.indexes = append(s.indexes, name)
	}
	index("posts_g", pick("posts (g)", "posts (g, k desc)", "posts (g, h)", "posts (g desc, h desc)", "posts (g, k)"))
	index("posts_p", pick("posts (p)", "posts (p desc, k)", "posts (p, g)", "posts (p, g desc)"))
	if r.IntN(2) == 0 {
		index("posts_s", "posts (s)")
	}
	if r.IntN(3) > 0 {
		index("authors_g", pick("authors (g)", "authors (g desc)", "authors (g, h desc)"))
	}
	small := func() string {
		switch r.IntN(12) {
		case 0:
			return "0"
		case 1:
			return "9223372036854775806"
		}
		return fmt.Sprint(1 + r.IntN(4))
	}
	text := func() string { return pick("'a'", "'b'", "'c'", "'B'", "null") }
	for k := range 4 + r.IntN(3) {
		g := pick("1", "2", "3", "null")
		if k == 0 {
			g = "null"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into authors values (%v, %v, %v, %v, 'x') on conflict (k) do nothing", k+1, g, small(), text()))
	}
	for k := range 7 + r.IntN(4) {
		p, g := fmt.Sprint(1+r.IntN(3)), pick("1", "1", "2", "4", "null")
		switch k {
		case 0:
			p, g = "null", "null"
		case 1:
			p, g = "9", "1"
		}
		s.setup = append(s.setup, fmt.Sprintf("insert into posts values (%v, %v, %v, %v, %v, 'y') on conflict (k) do nothing", k+1, p, g, small(), text()))
	}
	s.setup = append(s.setup, fmt.Sprintf("update posts set t = %v where k = %v", wideText, 1+r.IntN(7)))
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, fmt.Sprintf("update authors set t = %v where k = %v", wideText, 1+r.IntN(4)))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one that follows a refusal, a join, a write, or the setup.
func (s *joinSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	switch r.IntN(24) {
	case 0:
		return s.again()
	case 1, 2, 3, 4:
		return s.write(r)
	case 5, 6:
		if s.chained {
			return newChainDraw(r, s).spelled()
		}
		return newJoinDraw(r, s).spelled()
	}
	if s.chained {
		return newChainDraw(r, s).statement()
	}
	d := newJoinDraw(r, s)
	if r.IntN(10) == 0 {
		return d.turned()
	}
	if r.IntN(3) == 0 {
		return d.named()
	}
	return d.statement()
}

// again runs the setup in one text.
func (s *joinSequence) again() Call {
	batch := Call{Src: strings.Join(s.setup, "; "), Statements: len(s.setup), Each: true}
	for range s.setup {
		batch.Supports = append(batch.Supports, true)
	}
	return batch
}

func (s *joinSequence) write(r Rand) Call {
	any64 := func(null bool) any {
		if null && r.IntN(3) == 0 {
			return nil
		}
		return int64(1 + r.IntN(4))
	}
	key := func() any { return int64(1 + r.IntN(12)) }
	c := Call{Supported: true}
	if s.chained && r.IntN(3) == 0 {
		switch r.IntN(4) {
		case 0:
			c.Src, c.Args = "delete from notes where k = ?", []any{key()}
		case 1:
			c.Src, c.Args = "update notes set p = ?, g = ? where k = ?", []any{any64(true), any64(true), key()}
		default:
			c.Src, c.Args = "insert into notes values (?, ?, ?, ?, 'a', 'z') on conflict (k) do nothing", []any{key(), any64(true), any64(true), any64(false)}
		}
		return c
	}
	switch r.IntN(7) {
	case 0, 1:
		c.Src, c.Args = "insert into posts values (?, ?, ?, ?, 'a', 'y') on conflict (k) do nothing", []any{key(), any64(true), any64(true), any64(false)}
	case 2:
		c.Src, c.Args = "insert into authors values (?, ?, ?, 'b', null) on conflict (k) do nothing", []any{key(), any64(true), any64(false)}
	case 3:
		c.Src, c.Args = "update posts set g = ?, h = ? where k = ?", []any{any64(true), any64(false), key()}
	case 4:
		c.Src, c.Args = "update authors set g = ? where k = ?", []any{any64(true), key()}
	case 5:
		c.Src, c.Args = "update posts set p = ? where k = ?", []any{any64(true), key()}
	default:
		c.Src, c.Args = "delete from "+[]string{"authors", "posts"}[r.IntN(2)]+" where k = ?", []any{key()}
	}
	return c
}

// joinDraw is a join as it is drawn.
type joinDraw struct {
	r    Rand
	s    *joinSequence
	op   string // join, inner join, cross join, or left join
	a, b joinSide
	// tables are all those of a join of three tables or more, of which a and b are two, or nil.
	tables []joinSide
	// on and where hold conditions, each with the arguments of its parameters.
	on, where []joinTerm
	list      string
	tail      string
}

type joinTerm struct {
	text string
	args []any
}

func newJoinDraw(r Rand, s *joinSequence) *joinDraw {
	d := &joinDraw{r: r, s: s, op: "left join"}
	if r.IntN(9) < 4 {
		d.op = d.pick("join", "join", "inner join", "cross join")
	}
	tables := [][2]string{{"authors", "posts"}, {"authors", "posts"}, {"authors", "posts"}, {"posts", "authors"}, {"posts", "posts"}, {"authors", "authors"}}[r.IntN(6)]
	d.a, d.b = joinSide{tables[0], tables[0]}, joinSide{tables[1], tables[1]}
	if tables[0] == tables[1] || r.IntN(3) > 0 {
		d.a.ref, d.b.ref = "x", "y"
	}
	return d
}

func (d *joinDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// left reports whether the join is a left join.
func (d *joinDraw) left() bool { return d.op == "left join" }

func (d *joinDraw) call() Call {
	src := "select " + d.list + " from " + d.a.from() + " " + d.op + " " + d.b.from()
	c := Call{Query: true, Supported: true}
	for i, terms := range [][]joinTerm{d.on, d.where} {
		for j, t := range terms {
			src += []string{[]string{" on ", " where "}[i], " and "}[min(j, 1)] + t.text
			c.Args = append(c.Args, t.args...)
		}
	}
	c.Src = src + d.tail
	return c
}

// statement draws a join that s4ql supports, or one that it refuses, which the next calls follow.
func (d *joinDraw) statement() Call {
	d.compose()
	if d.r.IntN(7) == 0 {
		return d.refused()
	}
	return d.call()
}

// compose draws the conditions, the select list, and the order of the rows.
func (d *joinDraw) compose() {
	d.on = []joinTerm{d.lookup()}
	for range []int{0, 0, 1, 1, 1, 2}[d.r.IntN(6)] {
		d.on = append(d.on, d.condition(d.left()))
	}
	shuffle(d.r, d.on)
	for range []int{0, 0, 0, 1, 1, 2}[d.r.IntN(6)] {
		d.where = append(d.where, d.condition(false))
	}
	if !d.left() && d.r.IntN(5) == 0 {
		// WHERE serves the lookup of an inner join too.
		d.on, d.where = []joinTerm{d.condition(false)}, append(d.where, d.lookup())
	}
	if d.r.IntN(7) == 0 {
		// A left join tests ON first, and an inner join WHERE, so one guards an error of the other.
		h := d.b.column("h")
		guard, fails := joinTerm{text: h + " in (1, 2, 3, 4)"}, joinTerm{text: d.pick("6 / "+h, h+" * 3") + " > 0"}
		if !d.left() {
			guard, fails = fails, guard
		}
		d.on, d.where = append(d.on, guard), append(d.where, fails)
	}
	d.output()
}

// equal writes an equality of two operands with either one first.
func (d *joinDraw) equal(a, b string) string {
	if d.r.IntN(3) == 0 {
		a, b = b, a
	}
	return a + " = " + b
}

// lookup draws a condition that a key or an index of the right table serves.
func (d *joinDraw) lookup() joinTerm {
	a, b := d.a, d.b
	from := func(columns ...string) string { return a.column(d.pick(columns...)) }
	number := []string{"g", "g", "h", "k"}
	if a.table != "authors" {
		number = append(number, "p", "p", "p")
	}
	switch d.r.IntN(12) {
	case 0:
		return joinTerm{text: d.equal(b.column("k"), "?"), args: []any{int64(1 + d.r.IntN(9))}}
	case 1:
		return joinTerm{text: d.equal(b.column("k"), "(select "+d.pick("max(k)", "min(k)", "count(*)")+" from authors where k < "+d.pick("4", "1", "9")+")")}
	case 2:
		if b.table != "authors" {
			return joinTerm{text: d.pick(b.column("p")+" is null", b.column("g")+" is null", d.equal(b.column("g"), "1"))}
		}
	case 3:
		return joinTerm{text: d.equal(b.column("s"), a.column("s"))}
	case 4, 5:
		return joinTerm{text: d.equal(b.column("k"), from(number...))}
	case 6:
		if b.table != "authors" {
			second := d.pick(b.column("k")+" > "+a.column("k"), b.column("k")+" <= 5", d.equal(b.column("h"), a.column("h")), d.equal(b.column("h"), "3"))
			if d.r.IntN(3) == 0 {
				return joinTerm{text: d.equal(b.column("p"), a.column("k")) + " and " + d.equal(b.column("g"), d.pick(a.column("g"), "1"))}
			}
			return joinTerm{text: d.equal(b.column("g"), a.column("g")) + " and " + second}
		}
	case 7, 8:
		return joinTerm{text: d.equal(b.column("g"), a.column("g"))}
	}
	if b.table != "authors" {
		return joinTerm{text: d.equal(b.column("p"), a.column("k"))}
	}
	return joinTerm{text: d.equal(b.column("k"), from(number...))}
}

// condition draws one that filters, in ON of a left join if on: on the left table, on the right one,
// on both, or between values.
func (d *joinDraw) condition(on bool) joinTerm {
	a, b := d.a, d.b
	switch d.r.IntN(12) {
	case 0, 1:
		return joinTerm{text: d.pick(a.column("h")+" > 2", a.column("g")+" is not null", a.column("k")+" <= 3", a.column("g")+" = 1", a.column("g")+" >= 1", a.column("s")+" <> 'a'", a.column("k")+" in (1, 2, 4)")}
	case 2:
		return joinTerm{text: a.column("k") + d.pick(" >= ", " <> ", " < ") + "?", args: []any{int64(1 + d.r.IntN(6))}}
	case 3, 4:
		if on {
			return joinTerm{text: d.pick(b.column("h")+" >= 2", b.column("s")+" is not null", b.column("s")+" is null", b.column("k")+" > 4", b.column("h")+" in (1, 3, "+a.column("h")+")")}
		}
		return joinTerm{text: d.pick(b.column("k")+" is null", b.column("h")+" is null", b.column("s")+" is null", b.column("k")+" is not null", b.column("h")+" >= 2", b.column("k")+" > 3")}
	case 5:
		return joinTerm{text: d.pick(b.column("h")+" <> "+a.column("h"), b.column("k")+" > "+a.column("k"), a.column("h")+" <= "+b.column("h"), b.column("h")+" + "+a.column("k")+" > 4")}
	case 6:
		return joinTerm{text: d.pick("1 = 0", "null = 1", "1 = 1", "2 > 1")}
	case 7:
		switch d.r.IntN(5) {
		case 0:
			// A constant that can fail, before any row.
			return joinTerm{text: d.pick("6 / ? > 0", a.column("h")+" > 6 / ?", b.column("k")+" > 6 / ?"), args: []any{int64(d.r.IntN(2))}}
		case 1:
			// Often a subquery of two rows.
			return joinTerm{text: a.column("k") + " >= (select k from posts where h = " + d.pick("1", "2", "3") + ")"}
		}
		return joinTerm{text: "? = ?", args: []any{int64(1), []any{int64(1), int64(1), int64(2), nil}[d.r.IntN(4)]}}
	case 8:
		return joinTerm{text: d.pick("(select count(*) from posts) > ", "(select max(h) from authors where k > 1) <> ", "(select max(k) from posts where k > 90) > ") + d.pick("0", "3", "30")}
	case 9:
		return joinTerm{text: "exists (select * from posts where h = " + d.pick("1", "2", "77") + ")"}
	case 10:
		return joinTerm{text: d.pick("6 / "+b.column("h")+" > 0", "6 / "+a.column("h")+" > 0", b.column("h")+" + 2 > 0", "hex("+b.column("t")+") <> 'q'", a.column("h")+" * 3 > 0")}
	}
	return joinTerm{text: d.pick(b.column("s")+" <> "+a.column("s"), "lower("+b.column("s")+") = 'b'", a.column("k")+" = (select max(k) from authors)", b.column("k")+" = "+a.column("h"))}
}

// output draws the select list, with GROUP BY, HAVING, ORDER BY, and LIMIT.
func (d *joinDraw) output() {
	a, b := d.a, d.b
	ak, bk := a.column("k"), b.column("k")
	down := func() string { return d.pick("", "", " asc", " desc", " desc") }
	switch d.r.IntN(12) {
	case 0:
		d.list = d.pick("count(*), count("+bk+"), sum("+b.column("h")+"), min("+b.column("s")+"), max("+b.column("g")+")",
			"max("+bk+")", "sum("+a.column("h")+"), avg("+bk+")", "count("+b.column("t")+"), sum("+b.column("h")+" + 1)")
		return
	case 1, 2:
		term := d.pick(ak, a.column("g"), b.column("g"), b.column("s"), ak+" + "+bk, b.column("k")+" is null")
		terms := []string{term}
		if other := a.column("s"); d.r.IntN(3) == 0 {
			terms = append(terms, other)
		}
		d.list = strings.Join(terms, ", ") + ", " + d.pick("count(*), count("+bk+")", "sum("+b.column("h")+")", "count(*), max("+b.column("h")+")") + " as n"
		d.tail = " group by " + strings.Join(terms, ", ")
		if d.r.IntN(3) == 0 {
			d.tail += " having " + d.pick("count(*) > 1", "count("+bk+") = 0", "max("+b.column("h")+") is not null", "1 = 0")
		}
		switch d.r.IntN(4) {
		case 0:
			for i := range terms {
				terms[i] += down()
			}
			d.tail += " order by " + strings.Join(terms, ", ") + d.pick("", " limit 1", " limit 3", " limit 0")
		case 1:
			d.tail += " order by " + d.pick("count(*)", "n") + down()
		case 2:
			d.tail += " order by " + terms[0] + down()
		}
		return
	}
	d.list = d.pick("*", ak+", "+bk, ak+", "+bk, ak+", "+bk+", "+b.column("s"), a.ref+".*, "+bk, bk+", "+b.ref+".*, "+ak+" as outer_k", ak+", "+b.column("h")+" is null, "+bk+" as n",
		ak+" + "+bk+" as n, "+ak+", "+bk, ak+", "+bk+", 6 / "+b.column("h")+" as n", ak+", "+bk+", "+b.column("h")+" + 2 as n", ak+", "+bk+", hex("+b.column("t")+")", ak+", "+bk+", "+b.column("t"))
	limit := func() string {
		if d.r.IntN(3) > 0 {
			return ""
		}
		return fmt.Sprint(" limit ", []int{0, 1, 2, 3, 3, 5, 9, 20}[d.r.IntN(8)])
	}
	switch d.r.IntN(12) {
	case 0:
		d.tail = " order by " + ak + down()
	case 1, 2:
		d.tail = " order by " + ak + down() + ", " + bk + down() + limit()
	case 3:
		d.tail = " order by " + bk + down() + ", " + ak + down() + limit()
	case 4, 5:
		d.tail = " order by " + d.pick(b.column("g"), b.column("h"), a.column("g"), b.column("s"), a.column("s")) + down() + ", " + ak + down() + ", " + bk + down() + limit()
	case 6:
		d.tail = " order by " + d.pick(b.column("g"), b.column("s"), a.column("g"), bk) + down()
	case 7:
		if strings.Contains(d.list, "as n") {
			d.tail = " order by n" + down()
			if !strings.Contains(d.list, bk+" as n") {
				d.tail += ", " + ak + down() + ", " + bk + limit()
			}
		}
	}
}

// turned draws a join whose two tables are read by a key and an index in two directions, two in three with a LIMIT that ends it
// before the rows of the inner table do.
func (d *joinDraw) turned() Call {
	d.a, d.b, d.op, d.where = joinSide{"posts", "x"}, joinSide{"posts", "y"}, d.pick("join", "left join"), nil
	d.on = []joinTerm{{text: d.pick(d.equal("y.g", "x.g"), d.equal("y.p", "x.p"))}}
	d.list = "x.k, y.k"
	d.tail = d.pick(" order by x.k, y.k desc", " order by x.k desc, y.k") + d.pick("", " limit 2", " limit 4")
	return d.call()
}

// withoutLookup is the form that a join of the operator op is refused as where no key and no index finds its rows.
func withoutLookup(op string) string {
	if strings.HasPrefix(op, "left") {
		return "left join without a lookup on …"
	}
	return "join without a lookup on …"
}

// followsIndex is the one refusal that a join follows which needs a call before it, which can fail. [Call.Lookup] says
// so of any other.
const followsIndex = "create an index"

// followsDropped is the one refusal of a statement that needs an index that a call before it drops, which a
// roll back can bring back.
const followsDropped = "name the primary key once a unique index is dropped"

// JudgeRefusal checks that s4ql refuses the statement of the call c with the name of its Form, if its Refusal is not
// "", and that it does not refuse a statement that follows a refusal. refused is the message of the refusal, or ""
// for another outcome. It counts the refusal with count, unless count is nil, and gives what differs, or
// "".
func (c Call) JudgeRefusal(refused string, count func(kind string)) string {
	switch {
	case c.Unserved(refused):
		return ""
	case c.Decided != "" && refused != "":
		return fmt.Sprintf("the engine refuses the statement, which %v decides, with %q", c.Decided, refused)
	case c.Follows != "" && c.Follows != followsIndex && refused != "":
		return fmt.Sprintf("the engine refuses the statement that follows the refusal %q with %q", c.Follows, refused)
	case c.Refusal == "", c.Refusal == followsDropped && refused == "":
		return ""
	case refused == "" || c.Form != "" && RefusedForm(refused) != c.Form:
		return fmt.Sprintf("the engine refuses the statement with %q, and the form is %q", refused, c.Form)
	case count != nil:
		count("refused: " + c.Refusal)
	}
	return ""
}

// Unserved reports whether refused is the message of a refusal of the join of the call c for want of its index
// [Call.Lookup], and not the refusal that the call is drawn for. [JoinModel] says whether the index is missing.
func (c Call) Unserved(refused string) bool {
	return c.Lookup != "" && RefusedForm(refused) != c.Form && strings.Contains(refused, " join without a lookup on "+strings.SplitN(c.Lookup, "(", 2)[0]+" ")
}

// refused turns the join into one that s4ql refuses, and puts the calls that follow it in the queue.
func (d *joinDraw) refused() Call {
	a, b := d.a, d.b
	refuse := func(why, form string) Call {
		c := d.call()
		c.Refusal, c.Form = why, form
		return c
	}
	then := func(why string, d *joinDraw) {
		c := d.call()
		c.Follows = why
		d.s.queue = append(d.s.queue, c)
	}
	on := func(text string) []joinTerm { return []joinTerm{{text: text}} }
	d.where = nil
	other := *d
	switch d.r.IntN(8) {
	case 0:
		const why = followsIndex
		d.on = on(d.equal(b.column("h"), a.column("k")))
		d.s.queue = append(d.s.queue, Call{Src: "create index if not exists " + b.table + "_h on " + b.table + " (h)", Supported: true})
		then(why, d)
		d.s.queue = append(d.s.queue, Call{Src: "drop index if exists " + b.table + "_h", Supported: true})
		return refuse(why, withoutLookup(d.op))
	case 1:
		const why = "write the tables in the other order"
		if d.left() {
			d.op = d.pick("join", "cross join")
		}
		d.on = on(d.equal(b.column("h"), a.column("k")))
		other = *d
		other.a, other.b = b, a
		then(why, &other)
		return refuse(why, "join without a lookup on …")
	case 2:
		const why = "swap the tables and write LEFT JOIN"
		d.op, d.on = "right join", on(d.equal(a.column("k"), b.column("k")))
		other = *d
		other.a, other.b, other.op = b, a, "left join"
		then(why, &other)
		c := refuse(why, "RIGHT join")
		c.Supported = false
		return c
	case 3:
		d.op = d.pick("full join", "full outer join")
		c := refuse("FULL join", "FULL join")
		c.Supported = false
		return c
	case 4:
		d.op, d.on, d.where = "left join", on(a.column("h")+" > 0"), on(d.equal(b.column("k"), a.column("k")))
		other = *d
		other.on, other.where = append(other.where, other.on...), nil
		then("move the equality into ON", &other)
		inner := *d
		inner.op = "join"
		then("write JOIN for the same rows", &inner)
		return refuse("move the equality into ON, or write JOIN", "left join without a lookup on …")
	case 5:
		const why = "pin the first column of a key"
		d.on = on(b.column("k") + d.pick(" > ", " <= ") + a.column("k"))
		other.on = append(on(b.column("k")+" = "+a.column("g")), d.on...)
		then(why, &other)
		return refuse(why, withoutLookup(d.op))
	case 6:
		const why = "compare the key with a column alone"
		d.on = on(d.equal(b.column("k"), a.column("k")+" + 1"))
		other.on = on(b.column("k") + " = " + a.column("h"))
		then(why, &other)
		return refuse(why, withoutLookup(d.op))
	}
	const why = "order by both keys"
	d.on = on(d.equal(b.column("k"), a.column("h")))
	d.list = a.column("k") + ", " + b.column("k")
	d.tail = d.pick("", " order by "+a.column("k"), " order by "+b.column("k")+" desc") + " limit 3"
	other = *d
	other.tail = " order by " + a.column("k") + ", " + b.column("k") + " limit 3"
	then(why, &other)
	return refuse(why, "LIMIT on a join without ORDER BY on all primary keys")
}
