package stmttest

import (
	"fmt"
	"slices"
	"strings"
)

// newChainSequence draws the tables of [newJoinSequence] and a third one, notes. A row of posts has no
// note, one, or several, by the key of posts and by a column that all three tables have.
func newChainSequence(r Rand) *joinSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := newJoinSequence(r)
	s.chained = true
	setup := []string{"create table if not exists notes (k int primary key, p int, g int, h int not null, s text, t text) strict, without rowid"}
	for _, index := range [][2]string{{"notes_p", pick("notes (p)", "notes (p, k)", "notes (p, h)")}, {"notes_g", pick("notes (g)", "notes (g, k desc)", "notes (g desc)")}} {
		setup = append(setup, "create index if not exists "+index[0]+" on "+index[1])
		s.indexes = append(s.indexes, index[0])
	}
	for k := range 6 + r.IntN(4) {
		p, g := fmt.Sprint(1+r.IntN(6)), pick("1", "2", "3", "null")
		if k == 0 {
			p, g = "null", "1"
		}
		h, text := pick("0", "1", "2", "3", "4", "4", "9223372036854775806"), pick("'a'", "'b'", "'c'", "null")
		setup = append(setup, fmt.Sprintf("insert into notes values (%v, %v, %v, %v, %v, 'z') on conflict (k) do nothing", k+1, p, g, h, text))
	}
	setup = append(setup, fmt.Sprintf("update notes set t = %v where k = %v", wideText, 1+r.IntN(6)))
	for _, src := range setup {
		s.setup, s.queue = append(s.setup, src), append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// chainDraw is a join of three tables or more as it is drawn.
type chainDraw struct {
	r      Rand
	s      *joinSequence
	tables []joinSide
	// ops and on are the join of each table and the conditions of its ON. The first table has none.
	ops        []string
	on         [][]joinTerm
	where      []joinTerm
	list, tail string
}

func newChainDraw(r Rand, s *joinSequence) *chainDraw {
	d := &chainDraw{r: r, s: s}
	n := []int{3, 3, 3, 3, 3, 3, 3, 4, 4, 5}[r.IntN(10)]
	names := [][]string{{"authors", "posts", "notes"}, {"authors", "posts", "notes"}, {"authors", "posts", "posts"}, {"posts", "authors", "notes"}, {"posts", "notes", "authors"}, {"authors", "posts", "authors"}, {"notes", "posts", "authors"}, {"notes", "notes", "posts"}}[r.IntN(8)]
	for len(names) < n {
		names = append(names, d.pick("authors", "posts", "notes"))
	}
	own := r.IntN(3) == 0
	for i, name := range names {
		own = own && !slices.Contains(names[:i], name)
	}
	for i, name := range names {
		side := joinSide{name, name}
		if !own {
			side.ref = string("xyzwv"[i])
		}
		op := "left join"
		if r.IntN(2) == 0 {
			op = d.pick("join", "join", "inner join", "cross join")
		}
		d.tables, d.ops, d.on = append(d.tables, side), append(d.ops, op), append(d.on, nil)
	}
	return d
}

func (d *chainDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// pair gives the join of the tables a and b alone, which draws conditions on the two.
func (d *chainDraw) pair(a, b int) *joinDraw {
	return &joinDraw{r: d.r, s: d.s, op: d.ops[b], a: d.tables[a], b: d.tables[b]}
}

// earlier draws a table before the table i, mostly the one right before it.
func (d *chainDraw) earlier(i int) int {
	if d.r.IntN(2) == 0 {
		return i - 1
	}
	return d.r.IntN(i)
}

// two draws a pair of tables of the first n.
func (d *chainDraw) two(n int) *joinDraw {
	b := 1 + d.r.IntN(n-1)
	return d.pair(d.r.IntN(b), b)
}

// three draws a condition on the table i and two tables before it.
func (d *chainDraw) three(i int) joinTerm {
	of, c := d.two(i), d.tables[i]
	a, b := of.a.column("h"), of.b.column(d.pick("h", "k"))
	return joinTerm{text: d.pick(c.column("h")+" <> "+a+" + "+b, c.column("h")+" in ("+a+", "+b+")", c.column("k")+" + "+b+" > "+a)}
}

// call gives the statement. nested puts the second join in parentheses.
func (d *chainDraw) call(nested bool) Call {
	c := Call{Query: true, Supported: !nested}
	conditions := func(word string, terms []joinTerm) string {
		text := ""
		for i, t := range terms {
			text += []string{word, " and "}[min(i, 1)] + t.text
			c.Args = append(c.Args, t.args...)
		}
		return text
	}
	c.Src = "select " + d.list + " from " + d.tables[0].from()
	for i, t := range d.tables[1:] {
		i++
		if nested && i == 1 {
			c.Src += " " + d.ops[1] + " (" + t.from() + " " + d.ops[2] + " " + d.tables[2].from() + conditions(" on ", d.on[2]) + ")" + conditions(" on ", d.on[1])
			continue
		} else if nested && i == 2 {
			continue
		}
		c.Src += " " + d.ops[i] + " " + t.from() + conditions(" on ", d.on[i])
	}
	c.Src += conditions(" where ", d.where) + d.tail
	return c
}

// statement draws a join that s4ql supports, or one that it refuses, which the next calls follow.
func (d *chainDraw) statement() Call {
	switch d.r.IntN(21) {
	case 0, 1:
		d.delivered()
	case 2, 3:
		d.guarded()
	case 4, 5:
		d.untold()
	default:
		d.compose()
		if d.r.IntN(5) == 0 {
			return d.refused()
		}
	}
	if d.r.IntN(4) == 0 {
		return d.named()
	}
	return d.call(false)
}

// compose draws the conditions, the select list, and the order of the rows.
func (d *chainDraw) compose() {
	last := len(d.tables) - 1
	for i := 1; i <= last; i++ {
		of := d.pair(d.earlier(i), i)
		d.on[i] = []joinTerm{of.lookup()}
		if b := d.tables[i]; i > 1 && b.table != "authors" && d.r.IntN(4) == 0 {
			// By a column of each of two tables.
			second := d.pick("g", "h")
			d.on[i] = []joinTerm{{text: of.equal(b.column("p"), of.a.column("k")) + " and " + of.equal(b.column(second), d.tables[(d.r.IntN(i)+1)%i].column(second))}}
		}
		for range []int{0, 0, 0, 1, 1}[d.r.IntN(5)] {
			switch {
			case i > 1 && d.r.IntN(6) == 0:
				d.on[i] = append(d.on[i], d.three(i))
			case i > 1 && d.r.IntN(3) == 0:
				// On tables before the join alone.
				d.on[i] = append(d.on[i], d.two(i).condition(false))
			default:
				d.on[i] = append(d.on[i], d.pair(d.earlier(i), i).condition(of.left()))
			}
		}
		shuffle(d.r, d.on[i])
		if !of.left() && d.r.IntN(10) == 0 {
			// WHERE, or a later ON of an inner join, serves the lookup of an inner join too.
			d.where = append(d.where, d.on[i]...)
			d.on[i] = []joinTerm{d.pair(d.earlier(i), i).condition(false)}
		}
	}
	for range []int{0, 0, 0, 1, 1, 2}[d.r.IntN(6)] {
		if d.r.IntN(8) == 0 {
			d.where = append(d.where, d.three(last))
			continue
		}
		d.where = append(d.where, d.two(last+1).condition(false))
	}
	if d.r.IntN(5) == 0 {
		// Conditions on one table in two places, of which one can guard an error of the other.
		m := d.r.IntN(last + 1)
		h := d.tables[m].column("h")
		for _, text := range []string{h + d.pick(" in (1, 2, 3, 4)", " > 0"), d.pick("6 / "+h, h+" * 3") + " > 0"} {
			if at := m + d.r.IntN(last+2-m); at > last {
				d.where = append(d.where, joinTerm{text: text})
			} else {
				at = max(at, 1)
				d.on[at] = append(d.on[at], joinTerm{text: text})
			}
		}
	}
	d.output()
}

// ofThree puts the tables authors, posts, and notes into the chain, as x, y, and z, each after the first joined by op.
func (d *chainDraw) ofThree(op func() string) {
	d.tables = []joinSide{{"authors", "x"}, {"posts", "y"}, {"notes", "z"}}
	d.ops, d.on, d.where = []string{"", op(), op()}, make([][]joinTerm, 3), nil
}

// delivered draws a join whose loops give the rows in the order of its keys: each table after the first finds several
// rows by an index, whose ends are in the order of their keys, and each key has a direction of its own.
func (d *chainDraw) delivered() {
	d.ofThree(func() string { return d.pick("join", "left join") })
	y, z := d.pick("p", "p", "g"), d.pick("p", "p", "g")
	from := map[string]string{"p": "k", "g": "g"}
	d.on[1] = []joinTerm{{text: d.pair(0, 1).equal(d.tables[1].column(y), d.tables[0].column(from[y]))}}
	d.on[2] = []joinTerm{{text: d.pair(0, 2).equal(d.tables[2].column(z), d.tables[0].column(from[z]))}}
	way := d.pick("", " desc")
	other := map[string]string{"": " desc", " desc": ""}[way]
	if d.r.IntN(4) == 0 {
		other = way
	}
	d.list = strings.Join(d.keys(), ", ")
	d.tail = " order by x.k" + d.pick("", " desc") + ", y.k" + way + ", z.k" + other
}

// guarded draws an inner join whose ON of the last table has a condition on an earlier one that fails for some of its rows,
// which a condition of an earlier ON leaves out.
func (d *chainDraw) guarded() {
	d.ofThree(func() string { return d.pick("join", "inner join") })
	h := d.tables[d.r.IntN(2)].column("h")
	guard, fails := h+d.pick(" in (1, 2, 3, 4)", " <> 0"), "6 / "+h
	if d.r.IntN(2) == 0 {
		guard, fails = h+d.pick(" in (0, 1, 2, 3, 4)", " < 5"), h+" * 3"
	}
	d.on[1] = []joinTerm{{text: d.pair(0, 1).equal("y.p", "x.k")}, {text: guard}}
	d.on[2] = []joinTerm{{text: d.pair(0, 2).equal("z.k", d.pick("x.k", "y.k", "y.p"))}, {text: fails + " > 0"}}
	d.list = strings.Join(d.keys(), ", ")
	d.tail = " order by " + d.list
}

// untold draws a join with a LIMIT and an ORDER BY of the column alone by which its left join finds a row, which then fixes the key of the table
// before it. s4ql takes no column of a left join for fixed while rows before it can tie, and refuses the join unless it gets more terms.
func (d *chainDraw) untold() {
	d.ofThree(func() string { return "left join" })
	of := d.pair(0, 1)
	d.on[1] = []joinTerm{{text: of.equal("y.k", "x.g")}}
	d.on[2] = []joinTerm{{text: of.equal("z.k", d.pick("x.k", "y.g", "y.k"))}}
	d.where = []joinTerm{{text: of.equal("x.k", "y."+d.pick("p", "g", "h"))}}
	d.list, d.tail = "x.g, y.k, z.k", " order by x.g"+d.pick("", " desc")+d.pick(" limit 3", " limit 9")
}

// keys gives the primary keys of the tables.
func (d *chainDraw) keys() []string {
	var keys []string
	for _, t := range d.tables {
		keys = append(keys, t.column("k"))
	}
	return keys
}

// output draws the select list, with GROUP BY, HAVING, ORDER BY, and LIMIT.
func (d *chainDraw) output() {
	keys, one, other := d.keys(), d.tables[d.r.IntN(len(d.tables))], d.tables[d.r.IntN(len(d.tables))]
	last := d.tables[len(d.tables)-1]
	down := func() string { return d.pick("", "", " asc", " desc", " desc") }
	ordered := func(terms []string) string {
		var b strings.Builder
		for i, t := range terms {
			b.WriteString([]string{" order by ", ", "}[min(i, 1)] + t + down())
		}
		return b.String()
	}
	limit := func() string {
		if d.r.IntN(3) > 0 {
			return ""
		}
		return fmt.Sprint(" limit ", []int{0, 1, 2, 3, 3, 5, 9, 20}[d.r.IntN(8)])
	}
	switch d.r.IntN(12) {
	case 0:
		d.list = d.pick("count(*), count("+last.column("k")+"), sum("+one.column("h")+"), min("+other.column("s")+")", "max("+one.column("k")+")", "sum("+one.column("h")+" + "+other.column("k")+"), avg("+last.column("k")+")")
		return
	case 1, 2:
		terms := []string{one.column(d.pick("k", "g", "s"))}
		if term := other.column(d.pick("g", "h")); d.r.IntN(2) == 0 && term != terms[0] {
			terms = append(terms, term)
		}
		d.list = strings.Join(terms, ", ") + ", " + d.pick("count(*), count("+last.column("k")+")", "sum("+last.column("h")+")", "count(*), max("+other.column("k")+")") + " as n"
		d.tail = " group by " + strings.Join(terms, ", ")
		if d.r.IntN(3) == 0 {
			d.tail += " having " + d.pick("count(*) > 1", "count("+last.column("k")+") = 0", "1 = 0")
		}
		switch d.r.IntN(3) {
		case 0:
			d.tail += ordered(terms) + d.pick("", " limit 1", " limit 3")
		case 1:
			d.tail += ordered([]string{"n"})
		}
		return
	}
	all := strings.Join(keys, ", ")
	d.list = d.pick("*", all, all, all, all+", "+one.column("s"), one.ref+".*, "+all, all+", "+one.column("h")+" is null", one.column("k")+" + "+other.column("k")+" as n, "+all,
		all+", 6 / "+one.column("h")+" as n", all+", hex("+one.column("t")+")", all+", "+last.column("t"), one.column("k"))
	switch d.r.IntN(14) {
	case 0, 1:
		d.tail = ordered(keys[:1+d.r.IntN(len(keys)-1)])
	case 2, 3:
		d.tail = ordered(keys) + limit()
	case 4:
		shuffle(d.r, keys)
		d.tail = ordered(keys) + limit()
	case 5, 6:
		d.tail = ordered(append([]string{one.column(d.pick("g", "h", "s"))}, keys...)) + limit()
	case 7:
		d.tail = ordered([]string{one.column(d.pick("g", "s", "k"))})
	case 8:
		if strings.Contains(d.list, "as n") {
			d.tail = ordered(append([]string{"n"}, keys...)) + limit()
		}
	}
}

// refused turns the join into one that s4ql refuses, and puts the calls that follow it in the queue.
func (d *chainDraw) refused() Call {
	last := len(d.tables) - 1
	refuse := func(c Call, why, form string) Call {
		c.Refusal, c.Form = why, form
		return c
	}
	then := func(why string, d *chainDraw) {
		c := d.call(false)
		c.Follows = why
		d.s.queue = append(d.s.queue, c)
	}
	// The first table finds every other one by its primary key, so that the tables after it can change places,
	// and no join needs an index.
	d.where = nil
	for i := 1; i <= last; i++ {
		d.on[i] = []joinTerm{{text: d.pair(0, i).equal(d.tables[i].column("k"), d.tables[0].column(d.pick("k", "k", "g", "h")))}}
	}
	copied := func() *chainDraw {
		other := *d
		other.tables, other.ops, other.on = slices.Clone(d.tables), slices.Clone(d.ops), slices.Clone(d.on)
		return &other
	}
	swap := func(d *chainDraw, a, b int) {
		d.tables[a], d.tables[b] = d.tables[b], d.tables[a]
		if a > 0 {
			d.ops[a], d.ops[b], d.on[a], d.on[b] = d.ops[b], d.ops[a], d.on[b], d.on[a]
		}
	}
	first, second, end := d.tables[0], d.tables[1], d.tables[last]
	term := func(text string) joinTerm { return joinTerm{text: text} }
	inner := func() string { return d.pick("join", "inner join", "cross join") }
	of := d.pair(0, last)
	switch d.r.IntN(12) {
	case 0:
		const why = "chain: " + followsIndex
		d.on[last] = []joinTerm{term(of.equal(end.column("h"), d.tables[d.r.IntN(last)].column("k")))}
		d.s.queue = append(d.s.queue, Call{Src: "create index if not exists " + end.table + "_h on " + end.table + " (h)", Supported: true})
		then(followsIndex, d)
		d.s.queue = append(d.s.queue, Call{Src: "drop index if exists " + end.table + "_h", Supported: true})
		return refuse(d.call(false), why, withoutLookup(d.ops[last]))
	case 1:
		const why = "chain: write the first two tables in the other order"
		d.ops[1], d.on[1] = inner(), []joinTerm{term(of.equal(second.column("h"), first.column("k")))}
		other := copied()
		swap(other, 0, 1)
		then(why, other)
		return refuse(d.call(false), why, "join without a lookup on …")
	case 2:
		const why = "chain: move the condition into WHERE"
		third := d.tables[2]
		d.ops[1] = inner()
		moved := term(d.pick(second.column("h")+" <= "+third.column("h"), third.column("k")+" is null", third.column("h")+" > 1", second.column("k")+" <> "+third.column("k")))
		other := copied()
		other.where = []joinTerm{moved}
		then(why, other)
		d.on[1] = append(slices.Clip(d.on[1]), moved)
		return refuse(d.call(false), why, "ON that names …, a table after its join")
	case 3:
		const why = "chain: join the later table first"
		third := d.tables[2]
		if d.r.IntN(2) == 0 {
			// The table finds its rows by the later one alone.
			d.ops[1], d.on[1] = inner(), []joinTerm{term(of.equal(second.column("k"), third.column(d.pick("k", "g", "h"))))}
			other := copied()
			swap(other, 1, 2)
			then("chain: join the later table of an inner ON first", other)
			return refuse(d.call(false), "chain: join the later table of an inner ON first", "ON that names …, a table after its join")
		}
		d.ops[1] = "left join"
		d.on[1] = append(slices.Clip(d.on[1]), term(second.column("h")+d.pick(" <= ", " <> ", " >= ")+third.column("h")))
		other := copied()
		swap(other, 1, 2)
		then(why, other)
		return refuse(d.call(false), why, "ON of a left join that names …, a table after its join")
	case 4, 5:
		why := "chain: move the equality of WHERE into ON, or write JOIN"
		equality := term(of.equal(second.column("k"), first.column("k")))
		d.ops[1], d.on[1] = "left join", []joinTerm{term(first.column("h") + " > 0")}
		own, same := copied(), copied()
		own.on[1] = append(slices.Clip(own.on[1]), equality)
		same.ops[1] = "join"
		if d.r.IntN(2) == 0 {
			why = "chain: move the equality of a later ON into its own, or write JOIN"
			d.ops[2] = inner()
			own.ops[2], same.ops[2] = d.ops[2], d.ops[2]
			d.on[2] = append(slices.Clip(d.on[2]), equality)
			same.on[2] = d.on[2]
		} else {
			d.where = []joinTerm{equality}
			same.where = d.where
		}
		then("chain: move the equality into its own ON", own)
		then("chain: write JOIN for the same rows", same)
		return refuse(d.call(false), why, withoutLookup(d.ops[1]))
	case 6:
		const why = "chain: pin the first column of a key"
		by := d.tables[d.r.IntN(last)]
		d.on[last] = []joinTerm{term(end.column("k") + d.pick(" > ", " <= ") + by.column("k"))}
		other := copied()
		other.on[last] = append([]joinTerm{term(end.column("k") + " = " + by.column("g"))}, d.on[last]...)
		then(why, other)
		return refuse(d.call(false), why, withoutLookup(d.ops[last]))
	case 7:
		const why = "chain: compare the key with a column alone"
		d.on[last] = []joinTerm{term(of.equal(end.column("k"), first.column("k")+" + "+second.column("k")))}
		other := copied()
		other.on[last] = []joinTerm{term(end.column("k") + " = " + second.column("h"))}
		then(why, other)
		return refuse(d.call(false), why, withoutLookup(d.ops[last]))
	case 8:
		const why = "chain: join the first tables alone"
		d.tables, d.ops, d.on = nil, nil, nil
		for i := range 9 {
			d.tables, d.ops, d.on = append(d.tables, joinSide{"authors", fmt.Sprint("t", i+1)}), append(d.ops, d.pick("join", "left join")), append(d.on, nil)
			if i > 0 {
				d.on[i] = []joinTerm{term(d.tables[i].column("k") + " = " + d.tables[d.r.IntN(i)].column(d.pick("k", "k", "g")))}
			}
		}
		d.list = d.tables[0].column("k") + ", " + d.tables[7].column("k")
		d.tail = " order by " + strings.Join(d.keys()[:8], ", ")
		other := copied()
		other.tables = d.tables[:8]
		then(why, other)
		c := refuse(d.call(false), why, "join of more than 8 tables")
		c.Supported = false
		return c
	case 9:
		const why = "chain: write the tables without parentheses"
		d.ops[1] = "join"
		d.on[2] = []joinTerm{term(d.pair(1, 2).equal(d.tables[2].column("k"), second.column(d.pick("k", "g", "h"))))}
		then(why, d)
		return refuse(d.call(true), why, "join in parentheses")
	case 10:
		d.ops[last] = "right join"
		c := refuse(d.call(false), "chain: RIGHT join", "RIGHT join after another join")
		c.Supported = false
		return c
	}
	const why = "chain: order by every key"
	keys := d.keys()
	d.list = strings.Join(keys, ", ")
	d.tail = d.pick("", " order by "+keys[0], " order by "+keys[0]+", "+keys[1], " order by "+keys[last]+" desc, "+keys[0]) + " limit 3"
	other := copied()
	other.tail = " order by " + strings.Join(keys, ", ") + " limit 3"
	then(why, other)
	return refuse(d.call(false), why, "LIMIT on a join without ORDER BY on all primary keys")
}
