package stmttest

import (
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// insertOrderSequence draws the calls of [Profile.InsertOrders]: inserts with ON CONFLICT of the rows of a select, whose
// order decides which of two rows that meet stays, each before a read of its table, and selects over a body whose order
// shows in the sign of a zero, in the last bits of a sum, or in its overflow. A check judges each by its text alone.
type insertOrderSequence struct {
	setup []string
	queue []Call
	// indexed is whether m has an index. SQLite can read m by it, so that the order of a scan is not that of the key: m has then no
	// two zeros, and no numbers whose sum follows their order, and the order shows in the rows that meet alone.
	indexed bool
}

// newInsertOrderSequence draws the rows of the tables. The rows of m share the values of g, and have zeros of both signs, reals
// whose sum follows their order, and integers of which two overflow.
func newInsertOrderSequence(r Rand) *insertOrderSequence {
	d := &orderDraw{r: r}
	s := &insertOrderSequence{setup: []string{
		"create table if not exists m (k int primary key, g int not null, z real not null, v int not null) strict, without rowid",
		"create table if not exists p (k int primary key, a int not null) strict, without rowid",
		"create table if not exists d (k int primary key, v int, z real) strict, without rowid",
		"create table if not exists w (k int primary key, v int, u int unique) strict, without rowid",
	}}
	if s.indexed = r.IntN(4) == 0; s.indexed {
		s.setup = append(s.setup, "create index if not exists m_g on m ("+d.pick("g, v desc", "g, z", "z desc, g", "v")+")")
	}
	var rows, others []string
	for k := range 5 + r.IntN(3) {
		// The first two rows meet, with a zero of each sign.
		g, z := "1", []string{"0.0", "-0.0"}[min(k, 1)]
		if k > 1 {
			g, z = d.pick("1", "1", "2", "3"), d.pick("0.0", "-0.0", "0.0", "-0.0", "1.0", "0.1", "1e16", "-1e16")
		}
		v := d.pick("1", "2", "3", "4", "5", "9223372036854775807", "-9223372036854775807")
		if s.indexed {
			z, v = d.pick("0.5", "1.0", "2.0"), d.pick("1", "2", "3", "4", "5")
		}
		rows = append(rows, fmt.Sprintf("(%v, %v, %v, %v)", k+1, g, z, v))
	}
	for k := range 3 {
		a := d.pick("1", "1", "2")
		if k == 0 {
			// The first row has the larger value at most times, so that the two columns give two orders.
			a = d.pick("1", "2", "2", "2")
		}
		others = append(others, fmt.Sprintf("(%v, %v)", k+1, a))
	}
	s.setup = append(s.setup, "insert into m values "+strings.Join(rows, ", ")+" on conflict (k) do nothing", "insert into p values "+strings.Join(others, ", ")+" on conflict (k) do nothing",
		"insert into d values (2, 0, 0.5) on conflict (k) do nothing", "insert into w values (3, 0, 2) on conflict do nothing")
	s.fill()
	return s
}

// fill puts the setup in the queue.
func (s *insertOrderSequence) fill() {
	for _, src := range s.setup {
		s.queue = append(s.queue, Call{Src: src, Supported: true})
	}
}

// next call: one from the queue, the setup again, a write of a row, an insert, or a select.
func (s *insertOrderSequence) next(r Rand) Call {
	if len(s.queue) > 0 {
		c := s.queue[0]
		s.queue = s.queue[1:]
		return c
	}
	d := &orderDraw{r: r}
	switch n := r.IntN(24); {
	case n == 0:
		s.fill()
		return Call{Src: "delete from m where k > 3", Supported: true}
	case n < 3:
		set := d.pick("v = -v", "g = 3 - g", "v = 1", "z = -z", "z = 0.0")
		if s.indexed {
			set = d.pick("v = -v", "g = 3 - g", "v = 1")
		}
		return Call{Src: fmt.Sprintf("update m set %v where k = %v", set, 1+r.IntN(7)), Supported: true}
	case n < 16:
		table := d.pick("d", "d", "d", "w", "w")
		src := d.insert(table)
		c := Call{Src: src, Query: strings.HasSuffix(src, " returning *")}
		// The rows that are there would hide the order of those of the next insert.
		s.queue = append(s.queue, Call{Src: "select * from " + table + " order by k", Query: true}, Call{Src: "delete from " + table + d.pick("", "", " where k > 1"), Supported: true})
		return c
	}
	return Call{Src: d.settled(), Query: true}
}

// order draws the ORDER BY in the call of a sum of z over a body with z, v, and g.
func (d *orderDraw) order() string { return callOrder(d.pick, "z", "", "v", "g") }

// insert of the rows of a select into the table d, or into w, which has a second unique column, with ON CONFLICT.
func (d *orderDraw) insert(table string) string {
	third := map[string]string{"d": "z", "w": "u"}[table]
	conflict := d.pick(" on conflict do nothing", " on conflict (k) do nothing", " on conflict (k) do update set v = excluded.v", " on conflict (k) do update set "+third+" = excluded."+third,
		" on conflict (k) do update set v = coalesce(v, 0) / 2 + excluded.k", " on conflict (k) do update set v = excluded.v where excluded.v > 2")
	if table == "w" && d.r.IntN(2) == 0 {
		conflict = d.pick(" on conflict (u) do nothing", " on conflict (k) do update set u = excluded.u", " on conflict (u) do update set v = excluded.v", " on conflict (u) do update set k = excluded.k")
	}
	return "insert into " + table + " " + d.met(table) + conflict + d.pick("", " returning *")
}

// met is a select of rows for the table that can meet. The order of most of them is that of the text, or of a UNION.
func (d *orderDraw) met(table string) string {
	last := map[string]string{"d": "z", "w": "k / 3"}[table]
	one := map[string]string{"d": d.pick("0.0", "-0.0", "1.0"), "w": d.pick("1", "2", "3")}[table]
	where := func() string {
		return d.pick(" where true", " where true", " where k < 4", " where k > 2", " where k <> 3")
	}
	arm := func() string {
		if d.r.IntN(4) == 0 {
			return "select " + d.pick("1", "2") + ", " + d.pick("1", "5", "8") + ", " + one
		}
		return "select g, v, " + last + " from m" + where()
	}
	n := d.r.IntN(12)
	if table == "w" && d.r.IntN(3) == 0 {
		// Rows of a key each, which meet in the other column, or only where DO UPDATE moves one.
		return "select k, v, " + d.pick("k / 3", "k", "k", "null") + " from m" + where()
	}
	switch n {
	case 0, 1, 2, 3:
		return arm() + " union " + arm() + d.pick("", "", " union "+arm()) + d.pick("", "", " order by 1", " order by 2 desc", " order by 3", " order by 1 desc, 3")
	case 4:
		return arm() + " union " + arm() + " union all select " + d.pick("1", "2") + ", " + d.pick("1", "5", "8") + ", " + one
	case 5:
		return "select 1, " + d.pick("5", "7") + ", " + one + " union all select 1, " + d.pick("4", "7") + ", " + one + d.pick("", " union all select k, v, "+last+" from m"+where())
	case 6, 7:
		return "select g, v, " + last + " from m" + where() + d.pick(" order by k", " order by k desc", " order by z desc, k", " order by v, k desc", " order by 1, 2 desc, 3", " order by g desc, v, k", " order by k limit 4")
	case 8:
		return d.pick("select k, v, "+last+" from m"+where(), "select g, max(v), "+one+" from m"+where()+" group by g", "select distinct g, 7, "+one+" from m"+where(),
			"select row_number() over (order by z, k), v, "+last+" from m"+where(), "select max(g), 7, "+one+" from m"+where(), "select g, v, "+last+" from m"+where()+" order by 1, 2, 3")
	case 9:
		return "select g, v, " + map[string]string{"d": "z", "w": "n / 3"}[table] + " from (select g, v, z, k as n from m) order by n" + d.pick("", " desc")
	}
	return d.pick("select g, v, "+last+" from m"+where(), "select g, v, "+last+" from m"+where()+" order by "+d.pick("g", "v", "z"), "select distinct g, v, "+last+" from m"+where(),
		"select g, max(v), "+one+" from m"+where()+" group by g, v", arm()+" union all "+arm(), "select g, k, "+one+" from m"+where())
}

// settled is a select that takes the rows of a body, z, v, and g, in the order in which SQLite gives them.
func (d *orderDraw) settled() string {
	where := d.pick("", "", " where k < 5", " where z <= 0.0", " where k <> 2")
	var body string
	switch d.r.IntN(13) {
	case 7, 8, 9, 10:
		// A body that gives on the rows of an ordered one, beside a table, and at times one that shows a column twice.
		by := d.pick("v desc, k", "k desc", "k desc")
		switch d.r.IntN(7) {
		case 0:
			// A held body, which SQLite can read from its last row, and a sum that overflows in one of the two orders.
			body = "select q.g as g, sum(q.v) as v from p left join (select k, g, 1 as one, case k when 1 then 9223372036854775807 when 2 then 1 else -1 end as v from m order by g desc, k" + d.pick("", " desc") + " limit 9) as q on q.one = p.k where p.k = 1 group by q.g order by q.g limit 1"
			return d.over("select sum(v), count(*) from x", body)
		case 1, 2:
			// An EXISTS that SQLite can read before the body.
			body = "select max(z) as z, max(v) as v, max(g) as g from (select k, z, v, g from m where z <= 0.0 order by " + by + " limit 9) as q where exists (select 1 from p" + d.pick("", " where p.k > 0", " where p.k > 0 and p.a >= q.g") + ") group by " + by[:1]
			return d.over("select max(z), min(z) from x", body)
		case 3:
			// The key of the table before the body, after a column that has one value for each row of the table.
			body = "select max(case p.k when 1 then -0.0 else 0.0 end) as z, q.c as g from p " + d.pick("", "left ", "left ") + "join (select k as c, g from m order by g desc, k desc limit 9) as q on q.c = p.a group by q.c, p.k"
			return d.over("select max(z), min(z) from x", body)
		}
		inner := "(select k, z, v, g, " + d.pick("g + 0", "g + 0", "g + 0", "g + 0", "k") + " as c from m where z <= 0.0 order by " + by + " limit 9)"
		if d.r.IntN(9) > 0 {
			inner = "(select " + d.pick("*", "g, k, c, z, v", "c, k, v, z, 1 as g") + " from " + inner + d.pick("", "", "", " where v > 0", " where g = 1") + ")"
		}
		body = "select max(q.z) as z, max(q.v) as v, max(q.g) as g from " + inner + " as q left join p on p.k = q.g group by " + d.pick("", "", "", "q.g, ") + d.pick("q.c, q."+by[:1], "q."+by[:1], "q."+by[:1], "q."+by[:1])
		return d.over(d.pick("select max(z), min(z) from x", "select max(z), min(z) from x", "select sum(v), count(*) from x"), body)
	case 0, 1, 11:
		body = "select z, v, g, " + d.pick("", "count(*) over () as c, ") + "row_number() over (" + d.pick("", "", "partition by g ") + "order by " + d.pick("k desc", "k desc", "v desc, k", "z desc, k", "g desc, k desc") + ") as n from m" + where
	case 2, 12:
		body = d.pick("select distinct z, v, g from m"+where, "select distinct v, z, g from m"+where, "select distinct m.z, m.v, p.a as g from m join p on p.k = m.g", "select distinct z, v, g from (select z * 1.0 as z, v, g, k from m order by k desc limit 9)")
	case 3, 4, 5:
		if d.r.IntN(3) > 0 {
			// What a condition says of a term: the WHERE of the select, which SQLite is sure to use, or another one.
			order := d.pick("k", "k", "v", "z")
			from, equal := "select * from m", d.pick("1", "2", "3")
			if d.r.IntN(6) > 0 {
				// Every row has the value.
				from, equal = "select k, z, v, g - g as g from m", "0"
			}
			over := d.pick("select sum(z"+d.order()+") from x", "select sum(v), count(*) from x", "select sum(v), count(*) from x")
			if d.r.IntN(3) > 0 {
				// The largest is a zero.
				from, over = from+" where z <= 0.0", "select max(z), min(z) from x"
			}
			body = "select max(z) as z, max(v) as v, g from (" + from + " order by " + order + " desc" + map[bool]string{true: "", false: ", k"}[order == "k"] + " limit 9) as q"
			group := " group by g, " + order
			switch d.r.IntN(9) {
			case 0:
				return d.over(over, body+group+" having g = "+equal)
			case 1, 2:
				return d.over(over+" where g = "+equal, body+group)
			case 3:
				return d.over(over, body+" where g "+d.pick("in ("+equal+")", "= "+equal+" and g = "+equal, "= z - z + "+equal)+d.pick("", "", " and exists (select 1 from p where p.k = q.g)")+group)
			}
			return d.over(over, body+" where g = "+equal+group)
		}
		body = "select max(z) as z, max(v) as v, max(g) as g from "
		switch d.r.IntN(7) {
		case 0:
			// Two names of the key.
			body += "(select z, v, g, k as a, k as b from m" + where + ") as q group by " + d.pick("v, a, b", "a, v, b", "g, b, a", "v, b, a")
		case 1:
			// The order of the first body of a join.
			body += "(select k as c from m order by " + d.pick("g desc", "v desc", "z desc") + ", k desc limit 9) as q join m on m.k = q.c group by q.c"
		case 2, 3:
			body += "(select * from m order by " + d.pick("g desc", "g desc", "v desc", "z desc") + ", k limit 9) as q group by " + d.pick("g", "v", "g, k")
		default:
			body += "m" + where + " group by " + d.pick("g, k", "v, k", "z, g, k", "v, k", "g + 0, k", "k + 0, k", "k, g", "g, v")
		}
	default:
		body = "select max(z) as z, max(v) as v, g from m" + where + " group by " + d.pick("g, v, k", "g, k, v", "v, g, k", "g, v, z") + " union select 0.5, 1, 9 order by " + d.pick("3 desc, 1 desc, 2 desc", "3 desc, 2 desc, 1", "1 desc, 3 desc, 2", "2, 3 desc, 1 desc") + " limit 9"
	}
	return d.over(d.pick("select min(z), max(z) from x", "select distinct z from x", "select sum(z"+d.order()+") from x", "select sum(v), count(*) from x", "select g, min(z), max(z) from x group by g", "select z, count(*) from x group by z", "select avg(z"+d.order()+"), min(z) from x where g < 3"), body)
}

// InsertOrderForm names what the statement s of [Profile.InsertOrders] shows the order of, or is "" for another write.
func InsertOrderForm(s stmt.Statement) string {
	if insert, ok := s.(*stmt.Insert); ok && insert.Select != nil {
		form := map[bool]string{true: "a UNION", false: "a UNION ALL"}[insert.Select.Distinct]
		if !insert.Select.Compound {
			form = "a table"
		} else if mixes(insert.Select) {
			form = "a UNION and a UNION ALL"
		}
		return "insert of " + form + map[bool]string{true: ", ordered"}[insert.Select.OrderBy != nil]
	}
	sel, ok := s.(*stmt.Select)
	if !ok {
		return ""
	}
	if sel.Body == nil {
		return "read"
	}
	body := sel.Body.Select
	switch {
	case body.Compound || len(sel.Body.Arms) > 0:
		return "body of a compound"
	case slices.ContainsFunc(body.Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprWindow }):
		return "body with a row_number"
	case body.Distinct:
		return "body with DISTINCT"
	case body.GroupBy != nil:
		return "body with GROUP BY"
	}
	return "body"
}

// MeetRefusal is the message with which s4ql refuses the insert s for its ON CONFLICT, since two rows of its select can
// meet in an order that the text does not decide, or "", and whether the model is sure of it.
func MeetRefusal(s *stmt.Insert, args []any, table func(n stmt.Name) JoinTable, query JoinQuery) (refusal string, sure bool) {
	if s.Select == nil || !s.Conflict.Present() {
		return "", true
	}
	p := &SelectedPlan{s: s, columns: table(s.Table).Columns}
	positions, ok := p.positions()
	if !ok {
		return "", false
	}
	return p.meets(positions, args, func(n stmt.Name) JoinTable {
		// The rule computes no row, and so needs no model of the reals.
		t := table(n)
		t.Reals = true
		return t
	}, query)
}

// DecidesOrder reports whether the text of the insert s of the rows of a select decides the order of all of them: by an ORDER BY that leaves
// no two different rows tied, by a UNION, whose rows SQLite inserts ascending under ON CONFLICT, or by a UNION ALL of one row for each arm. table gives
// the columns of a table.
func DecidesOrder(s *stmt.Insert, table func(n stmt.Name) JoinTable) bool {
	q := s.Select
	switch {
	case q == nil || givesOne(q):
		return true
	case q.Compound && (q.Distinct || mixes(q)) && s.Conflict.Present():
		return true
	case q.Compound:
		return q.OrderBy == nil && givesOne(q.Body.Select) && !slices.ContainsFunc(q.Body.Arms, func(a stmt.Arm) bool { return !givesOne(a.Select) })
	case q.OrderBy == nil:
		return false
	}
	if same, _, _ := sameWhereTied(q, nil, len(q.Results)+len(q.Columns), func(int) bool { return false }); same {
		return true
	}
	return q.Body == nil && q.Joins == nil && q.GroupBy == nil && !q.Distinct && !slices.ContainsFunc(table(q.Table).Columns, func(c TableColumn) bool {
		return c.PrimaryKey && !slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool {
			return !o.Expression.Present() && o.Result == 0 && asciiFold(o.Name.Value) == asciiFold(c.Name)
		})
	})
}

// AddsUpAll reports whether the select s gives one row that takes up all that it reads, so that no row comes before an error of it.
func AddsUpAll(s *stmt.Select) bool { return !s.Compound && s.GroupBy == nil && s.HasAggregate() }

// Meets reports whether message is a refusal of [MeetRefusal].
func Meets(message string) bool {
	return refusedWith(message, meetsUnordered) || refusedWith(message, meetsTied)
}

// GroupsUnsure is the name of a refusal of [GroupsUnsureRefusals].
const GroupsUnsure = "GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain"

// refusesGroups reports whether the outcome is a refusal of [GroupsUnsureRefusals] of the select, before any row.
func refusesGroups(s *stmt.Select, got JoinOutcome) bool {
	return got.Refused != "" && len(got.Rows) == 0 && slices.Contains(GroupsUnsureRefusals(s), "s4ql: not supported: "+got.Refused)
}

// GroupsUnsureRefusals gives each message with which s4ql may refuse the statement s since the order of its groups hangs on what SQLite
// makes of its conditions and bodies: at a GROUP BY inside a body, over one whose rows an ORDER BY or a UNION orders. In a join it can also be the order of the rows of a group. Something in
// the statement has to raise the doubt: an equality, an IN, an IS NULL, an EXISTS, a join, a window function, or a body with a constant or
// with one column twice. These are all that a refusal can be, and not all of them are due: a statement that s4ql answers is judged by its rows.
func GroupsUnsureRefusals(s stmt.Statement) []string {
	var refusals []string
	doubt, repeated := false, false
	raises := func(o stmt.Operator) bool {
		return o == stmt.OpEqual || o == stmt.OpIn || o == stmt.OpIsNull || o == stmt.OpExists
	}
	var says func(cs []stmt.Condition)
	says = func(cs []stmt.Condition) {
		for _, c := range cs {
			doubt = doubt || raises(c.Operator)
			for _, side := range c.Sides {
				says(side)
			}
		}
	}
	// read reports whether an ORDER BY or a compound is in a body of q, and whether q or a body of it is a join. own is whether q gives the
	// rows of the statement.
	var read func(q *stmt.Select, own bool) (ordered, joined bool)
	read = func(q *stmt.Select, own bool) (ordered, joined bool) {
		says(q.Where)
		doubt = doubt || q.Joins != nil || q.HasWindow()
		for _, h := range q.Having {
			eachExpression(h, func(e stmt.Expression) { doubt = doubt || raises(e.Operator) })
		}
		shown := map[string]bool{}
		show := func(n stmt.Name) {
			name := asciiFold(n.Value)
			doubt, shown[name] = doubt || shown[name], true
		}
		for _, c := range q.Columns {
			show(c)
		}
		for _, r := range q.Results {
			switch e := r.Value.Expression; {
			case r.Column.Raw != "":
				show(r.Column)
			case e.Kind == stmt.ExprColumn:
				show(e.Column)
			case r.Star:
				doubt = doubt || len(q.Results) > 1
			case !e.HasColumn():
				doubt = true
			}
		}
		// SQLite can hold the rows of a body in a join, also in one that it writes into q, and of a common table expression, and read them
		// backward.
		held := repeated
		joined = q.Joins != nil
		for _, b := range q.Bodies() {
			if b == nil {
				continue
			}
			repeated = repeated || b.Repeated
			ordered = ordered || b.Select.OrderBy != nil || b.Select.Compound || len(b.Arms) > 0
			o, j := read(b.Select, false)
			ordered, joined = ordered || o, joined || j
			for _, a := range b.Arms {
				read(a.Select, false)
			}
			held = held || repeated
		}
		held = held || joined
		// The limit keeps an ORDER BY in a body, and one by every term of the GROUP BY leaves no two groups in a tie.
		total := q.Limited()
		for i := range q.GroupBy {
			total = total && slices.ContainsFunc(q.OrderBy, func(c stmt.OrderColumn) bool { return c.Group == i+1 })
		}
		if ordered && q.GroupBy != nil && (held || !own && !total) {
			doubt = doubt || held
			refusals = append(refusals, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", GroupsUnsure, q.GroupOffsets[0]))
		}
		return ordered, joined
	}
	for _, q := range selectsOf(s) {
		read(q, true)
	}
	if !doubt {
		return nil
	}
	return refusals
}
