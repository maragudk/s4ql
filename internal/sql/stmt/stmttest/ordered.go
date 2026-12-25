package stmttest

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// orderedSequence draws the calls of [Profile.Orders]: statements whose rows come in an order that s4ql promises, over
// several rows, in every direction, and whose errors come after rows. They are the writes with RETURNING of each form
// of a condition, the selects and the groups that fail at a later row, and the joins and the correlated subqueries over
// tables with columns of every type.
type orderedSequence struct {
	setup []string
	// queue holds the calls that come next.
	queue []Call
}

// newOrderedSequence draws the rows of the tables. items has six rows or more, so that the most writes change several,
// and notes, whose item is the key of one of items, has several for some.
func newOrderedSequence(r Rand) *orderedSequence {
	pick := func(options ...string) string { return options[r.IntN(len(options))] }
	s := &orderedSequence{setup: []string{
		"create table if not exists items (k int primary key, g int, h int not null, s text, r real, b blob) strict, without rowid",
		"create table if not exists notes (k int primary key, item int, n int not null, r real, b blob) strict, without rowid",
		"create index if not exists notes_item on notes (item)",
	}}
	if r.IntN(2) == 0 {
		s.setup = append(s.setup, "create index if not exists items_g on items ("+pick("g", "g desc", "g, h", "h desc", "s", "g desc, k")+")")
	}
	real := func() string { return pick("0.5", "1.5", "2.0", "-1.0", "null") }
	for k := range 6 + r.IntN(3) {
		s.setup = append(s.setup, fmt.Sprintf("insert into items values (%v, %v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "1", "2", "2", "3", "null"),
			1+r.IntN(5), pick("'ab'", "'b'", "'abc'", "'c'", "null"), real(), pick("x''", "x'00'", "x'61'", "null")))
	}
	for k := range 6 + r.IntN(4) {
		s.setup = append(s.setup, fmt.Sprintf("insert into notes values (%v, %v, %v, %v, %v) on conflict (k) do nothing", k+1, pick("1", "2", "2", "3", "5", "null"),
			1+r.IntN(4), real(), pick("x'01'", "x'02'", "null")))
	}
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
	return s
}

// next call: one from the queue, the rows of the tables again, or a drawn statement.
func (s *orderedSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &orderedDraw{r: r, s: s}
	switch n := r.IntN(40); {
	case n < 2:
		s.queue = append(s.queue, Call{Src: "delete from items where k > 0", Supported: true})
		for _, src := range s.setup {
			s.queue = append(s.queue, Call{Src: src, Supported: true})
		}
		return s.next(r)
	case n < 14:
		return d.returning()
	case n < 22:
		return d.failing()
	case n < 32:
		return d.groups()
	case n < 38:
		return d.typed()
	}
	return d.refused()
}

// orderedDraw draws one statement.
type orderedDraw struct {
	r    Rand
	s    *orderedSequence
	args []any
}

func (d *orderedDraw) pick(options ...string) string { return options[d.r.IntN(len(options))] }

// number gives an integer below n from least, as a literal or as an argument.
func (d *orderedDraw) number(least, n int) string {
	v := least + d.r.IntN(n)
	if d.r.IntN(3) == 0 {
		d.args = append(d.args, int64(v))
		return "?"
	}
	return fmt.Sprint(v)
}

// call of the text src with the arguments drawn, which s4ql supports.
func (d *orderedDraw) call(src string, query bool) Call {
	return Call{Src: src, Args: d.args, Query: query, Supported: true}
}

// condition of a write of items, which most often holds for several rows and leaves some.
func (d *orderedDraw) condition() string {
	switch d.r.IntN(9) {
	case 0:
		return "(g = " + d.number(1, 3) + " or k = " + d.number(1, 8) + ")"
	case 1:
		return "(h > " + d.number(2, 3) + " or s = 'b' and k < " + d.number(4, 5) + ")"
	case 2:
		return "s " + d.pick("like '%b%'", "like 'a%'", "not like 'a%'", "like '%c'")
	case 3:
		return "k " + d.pick("in", "in", "not in") + " (select item from notes where item > " + d.number(0, 3) + ")"
	case 4:
		return d.pick("", "", "not ") + "exists (select 1 from notes where notes.item = items.k and notes.n > " + d.number(0, 3) + ")"
	case 5:
		return "h >= (select min(n) from notes where notes.item = items.k)"
	case 6:
		return "k + h > " + d.number(4, 5)
	case 7:
		return "g " + d.pick("= ", ">= ", "<> ") + d.number(1, 3)
	}
	return "k " + d.pick("> ", ">= ") + d.number(1, 4)
}

// returning is a write of items with RETURNING, of several rows. An insert has the keys in no order, and those of the
// rows that are there change these.
func (d *orderedDraw) returning() Call {
	list := " returning " + d.pick("k", "k, h", "h, k", "*", "g, k", "k, r, b")
	switch d.r.IntN(8) {
	case 0, 1:
		first := 20 + d.r.IntN(10)
		var rows []string
		for i, at := range []int{0, 3, 1, 2}[:3+d.r.IntN(2)] {
			rows = append(rows, fmt.Sprintf("(%v, %v, %v)", first+at, d.pick("1", "2", "null"), 1+(i+first)%4))
		}
		src := "insert into items (k, g, h) values " + strings.Join(rows, ", ")
		if d.r.IntN(2) == 0 {
			src += " on conflict (k) do " + d.pick("update set h = excluded.h", "update set h = h + 1", "nothing")
		} else {
			d.s.queue = append(d.s.queue, Call{Src: "delete from items where k > 8", Supported: true})
			src = strings.ReplaceAll(src, "("+fmt.Sprint(first)[:1], "(4")
		}
		return d.call(src+list, true)
	case 2, 3:
		return d.call("delete from items where "+d.condition()+list, true)
	}
	set := d.pick("h = h + 1", "g = h", "h = 3", "s = 'b'", "r = 1.5", "g = 2, h = 4", "k = k + 40", "h = (select count(*) from notes where notes.item = items.k)")
	return d.call("update items set "+set+" where "+d.condition()+list, true)
}

// failure is an operation on items that fails for the row or the rows with a value of it, a middle one of several.
func (d *orderedDraw) failure() string {
	switch d.r.IntN(5) {
	case 0:
		return "h / (k - " + d.number(2, 6) + ")"
	case 1:
		return "10 / (h - " + d.number(1, 5) + ")"
	case 2:
		return "g / (k - " + d.number(3, 4) + ")"
	case 3:
		return "k + " + fmt.Sprint(int64(9223372036854775807)-int64(2+d.r.IntN(5)))
	}
	return "k * h / (g - " + d.number(1, 3) + ")"
}

// failing is a select that most often fails at a later row.
func (d *orderedDraw) failing() Call {
	list, where := d.pick("k", "k, h", "k, h, s", "k, r"), ""
	if d.r.IntN(4) == 0 {
		where = d.failure() + d.pick(" <> 99", " > -99") + " and " + d.condition()
	} else {
		where = d.pick("", "", "k > 1 and ", "g is not null and ", "h < 5 and ") + d.failure() + d.pick(" <> 99", " > -99", " < 4", " >= 0")
	}
	order := d.pick("", "", "", " order by k", " order by k desc", " order by h, k", " order by k limit 3", " order by k desc limit 2")
	return d.call("select "+list+" from items where "+where+order, true)
}

// groups is a select of the groups of items whose result column most often fails for one of several.
func (d *orderedDraw) groups() Call {
	key := d.pick("g", "g", "g", "h", "s", "g, h", "g + 1", "h % 3")
	if strings.Contains(key, "%") {
		key = "h / 2"
	}
	list := key
	aggregate := d.pick("count(*)", "sum(k)", "max(h)", "min(k)", "sum(h)", "count(g)")
	value := d.pick(
		"10 / ("+aggregate+" - "+fmt.Sprint(1+d.r.IntN(4))+")", "10 / ("+aggregate+" - "+fmt.Sprint(2+d.r.IntN(8))+")",
		aggregate+" / ("+aggregate+" - "+fmt.Sprint(2+d.r.IntN(6))+")", aggregate+" + 9223372036854775804", "min(k) / (max(h) - "+fmt.Sprint(3+d.r.IntN(3))+")")
	src := "select " + list + ", " + value + d.pick("", " as v") + ", " + aggregate + " from items"
	src += d.pick("", "", " where k > 1", " where h < 5", " where g is not null") + " group by " + key
	if d.r.IntN(4) == 0 {
		src += " having " + d.pick("count(*) > 1", "max(h) > 2", "min(k) < 5")
	}
	// Under a limit the ORDER BY has every term.
	terms := strings.Split(key, ", ")
	for i := range terms {
		terms[i] += d.pick("", " desc")
	}
	order := strings.Join(terms, ", ")
	switch d.r.IntN(6) {
	case 0, 1:
		src += " order by " + order
	case 2:
		src += " order by " + order + " limit " + fmt.Sprint(1+d.r.IntN(3))
	case 3:
		src += " order by " + aggregate + d.pick("", " desc") + ", " + order
	case 4:
		if d.r.IntN(2) == 0 {
			src += " order by " + aggregate + d.pick("", " desc") + ", " + order + " limit " + fmt.Sprint(1+d.r.IntN(3))
		}
	}
	return d.call(src, true)
}

// notesLookup is the index that a join with notes as its second table needs.
const notesLookup = "notes(item)"

// typed is a join or a select with a correlated subquery whose tables have columns of REAL and BLOB, most often in an
// order that decides every row.
func (d *orderedDraw) typed() Call {
	switch d.r.IntN(5) {
	case 0:
		return d.call("select i.k, n.k, "+d.pick("i.r", "n.r", "i.b, n.b", "n.n")+" from notes as n "+d.pick("", "left ")+"join items as i on i.k = n.item"+
			d.pick("", " where n.n > 1")+d.pick("", " order by n.k", " order by n.k desc, i.k", " order by i.k, n.k", " order by n.k, i.k limit 3"), true)
	case 1:
		c := d.call("select i.k, n.k, i.r, n.b from items as i "+d.pick("", "left ")+"join notes as n on n.item = i.k"+d.pick("", " and n.n > 1")+
			d.pick("", " where i.h > 1")+d.pick("", " order by i.k", " order by i.k, n.k desc", " order by i.k desc, n.k limit 4"), true)
		c.Lookup = notesLookup
		return c
	case 2:
		return d.call("select k, r, (select "+d.pick("count(*)", "max(n)", "min(k)")+" from notes where notes.item = items.k) as x from items"+d.pick("", " where h > 1")+d.pick("", " order by k", " order by k desc", " order by k limit 3"), true)
	}
	return d.call("select k, "+d.pick("r", "b", "h, r")+" from items where "+d.pick("", "not ")+"exists (select 1 from notes where notes.item = items.k and notes.n > "+d.number(0, 3)+")"+
		d.pick("", " order by k", " order by k desc", " order by h, k", " order by k desc limit 2"), true)
}

// refused is a select that s4ql refuses with the rewrite, and puts that in the queue.
func (d *orderedDraw) refused() Call {
	refuse := func(why, src, advice, follow string) Call {
		d.s.queue = append(d.s.queue, Call{Src: follow, Query: true, Supported: true, Follows: why, Lookup: notesLookup})
		return Call{Src: src, Query: true, Refusal: why, Advice: advice, Lookup: notesLookup}
	}
	switch d.r.IntN(5) {
	case 0:
		return refuse("write the tables in the other order", "select i.k, n.r from items as i join notes as n on n.n = i.k order by i.k, n.k",
			"join without a lookup on notes; create an index on notes(n) or write the tables in the other order", "select i.k, n.r from notes as n join items as i on n.n = i.k order by i.k, n.k")
	case 1:
		return refuse("pin the first column of a key", "select i.k, n.r from items as i join notes as n on n.k > i.k order by i.k, n.k",
			"join without a lookup on notes; pin the first column of a key or index by equality with a column of the outer table or a constant", "select i.k, n.r from items as i join notes as n on n.k > i.k and n.item = i.k order by i.k, n.k")
	case 2:
		return refuse("order by both primary keys", "select i.k, n.r from items as i join notes as n on n.item = i.k order by i.k limit 3",
			"LIMIT on a join without ORDER BY on both primary keys; include i.k, n.k", "select i.k, n.r from items as i join notes as n on n.item = i.k order by i.k, n.k limit 3")
	case 3:
		return refuse("order by the primary key", "select k, r from items where exists (select 1 from notes where notes.item = items.k) order by h limit 3",
			"LIMIT under an ORDER BY that can tie; add the columns of a unique key of items to the ORDER BY, such as its primary key k", "select k, r from items where exists (select 1 from notes where notes.item = items.k) order by h, k limit 3")
	}
	return refuse("order by an order", "select i.k, n.r from notes as n join items as i on i.k = n.item limit 2",
		"LIMIT on a join without ORDER BY on both primary keys; include n.k, i.k", "select i.k, n.r from notes as n join items as i on i.k = n.item order by n.k, i.k limit 2")
}

// OrderedForm names the form of the statement s of [Ordered] by what decides its rows, for the kinds that count it, or
// is "" for a statement of another profile's forms, such as one of the setup.
func OrderedForm(s stmt.Statement) string {
	var where []stmt.Condition
	var subqueries []stmt.Select
	kind := ""
	switch s := s.(type) {
	case *stmt.Insert:
		if !s.Returning.Present() {
			return ""
		}
		if s.Conflict.Present() {
			return "upsert"
		}
		return "insert"
	case *stmt.Update:
		kind, where, subqueries = "update", s.Where, s.Subqueries
	case *stmt.Delete:
		kind, where, subqueries = "delete", s.Where, s.Subqueries
	case *stmt.Select:
		switch {
		case s.Joins != nil:
			return "join"
		case s.GroupBy != nil:
			return "groups"
		case s.Subqueries != nil:
			return "select with a subquery"
		}
		return "select"
	default:
		return ""
	}
	if !ReturningOf(s).Present() {
		return ""
	}
	switch {
	case HasOr(s):
		return kind + " with OR"
	case HasLike(s):
		return kind + " with LIKE"
	case HasSet(s):
		return kind + " with IN of a subquery"
	case subqueries != nil:
		return kind + " with a correlated subquery"
	case HasExpression(s) && len(where) > 0 && where[0].Expression.Present():
		return kind + " by a value"
	}
	return kind
}
