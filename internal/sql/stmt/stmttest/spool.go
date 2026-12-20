package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// spool keeps SQLite's result expressions, literal spelling and aliases
// intact. LIMIT -1 prevents flattening the ordered input. A unary plus
// keeps an added tie-breaker from becoming a matching result expression:
// that would change which row supplies the sign of a zero.
func (p GroupPlan) spool(src string, q *stmt.Select, args []any, cols []TableColumn, back bool, maxRows int, query groupQuery) (GroupResult, error) {
	var r GroupResult
	read := termsSQL(cols, p.Key, len(p.Key))
	input := "(select * from " + Quote(q.Table.Value) + " order by " + read + " limit -1)"
	// The generated spooled queries use literals, including in scalars.
	// Their only strict failures are in grouping expressions. Check them
	// in access order before asking SQLite to aggregate any rows.
	if len(args) != 0 {
		return r, fmt.Errorf("unexpected parameters in spooled query %q", src)
	}
	if slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return e.Kind == stmt.ExprDivide }) {
		rw := NewRowWalk(1_000_000_000)
		code, params := rw.Values(q.GroupBy, args)
		where, values := whereText(q.Where, nil, args)
		codes, err := query("select coalesce("+code+",0) from "+input+where, slices.Concat(params, values))
		if err != nil {
			return r, err
		}
		for i, s := range codes {
			n, err := strconv.Atoi(s)
			if err != nil {
				return r, err
			}
			if n > 0 {
				f := rw.Failure(n)
				r.KeyFailure = i + 1
				r.Failure = &f
				return r, nil
			}
		}
	}
	sql := src[q.Span.Start:q.Table.Offset] + input + src[q.Table.Offset+len(q.Table.Raw):q.Span.End]
	for i, b := range p.By[p.Explicit:] {
		var term string
		if p.Computed {
			e := q.GroupBy[b.Position]
			term = src[e.Span.Start:e.Span.End]
		} else {
			term = Quote(cols[b.Position].Name)
		}
		if len(q.OrderBy) == 0 && i == 0 {
			sql += " order by "
		} else {
			sql += ", "
		}
		sql += "+(" + term + ")"
		if b.Descending != back {
			sql += " desc"
		}
	}
	// Keep probes out of the comparison itself. In particular a new
	// extremum in the projection can select another representative.
	rank := "0"
	if len(q.OrderBy) > 0 && p.Explicit < len(p.By) {
		var terms []string
		for _, o := range q.OrderBy {
			e := o.Expression
			if !e.Present() && o.Result > 0 {
				e = q.Results[o.Result-1].Value.Expression
			}
			if e.Present() {
				terms = append(terms, src[e.Span.Start:e.Span.End])
			} else if o.Group > 0 {
				key := q.GroupBy[o.Group-1]
				terms = append(terms, src[key.Span.Start:key.Span.End])
			} else {
				return r, fmt.Errorf("unknown sort expression in %q", src)
			}
		}
		rank = "dense_rank() over (order by " + strings.Join(terms, ", ") + ")"
	}
	nulls := []string{"0"}
	for _, key := range q.GroupBy {
		if key.Kind == stmt.ExprColumn {
			continue
		}
		nulls = append(nulls, "("+src[key.Span.Start:key.Span.End]+") is null")
	}
	probe := "select " + rank + " as _rank, (" + strings.Join(nulls, " or ") + ") as _nil, count(*) over () as _total, " + sql[len("select"):]
	meta, err := query("select _rank, _nil, _total from ("+probe+")", nil)
	if err != nil {
		return r, fmt.Errorf("%s: %w", probe, err)
	}
	r.Rows = min(maxRows, len(meta))
	if r.Rows == 0 {
		return r, nil
	}
	var ranks []string
	for _, row := range meta[:r.Rows] {
		fields := strings.Split(row, ",")
		if len(fields) != 3 {
			return r, fmt.Errorf("bad group metadata %q", row)
		}
		r.Groups, err = strconv.Atoi(fields[2])
		if err != nil {
			return r, err
		}
		r.Null = r.Null || fields[1] == "1"
		r.Tied = r.Tied || fields[0] != "0" && slices.Contains(ranks, fields[0])
		ranks = append(ranks, fields[0])
	}
	if len(meta) > maxRows {
		sql = fmt.Sprintf("select * from (%s) limit %d", sql, maxRows)
	}
	r.Queries = []GroupRow{{SQL: sql}}
	// Verify the data-dependent witnesses against the rows actually
	// present, since a setup or an earlier write can roll back.
	if len(q.GroupBy) == 1 && q.GroupBy[0].Kind == stmt.ExprMultiply && r.Rows == 1 && len(q.Results) == 4 && q.Results[3].Value.Expression.Aggregate == stmt.AggSum {
		key := q.GroupBy[0]
		where, values := whereText(q.Where, nil, args)
		signs, err := query("select "+src[key.Span.Start:key.Span.End]+" from "+input+where, values)
		if err != nil {
			return r, err
		}
		r.Zeros = slices.Contains(signs, "real -0") && slices.Contains(signs, "real 0")
		// In the duplicate projection the first key follows the winner
		// of max(k), the second retains the first input's representation.
		forward, err := query(sql, nil)
		if err != nil {
			return r, err
		}
		reversed := strings.Replace(sql, " order by "+read+" limit -1", " order by "+termsSQL(cols, p.Key, 0)+" limit -1", 1)
		reverse, err := query(reversed, nil)
		if err != nil {
			return r, err
		}
		first, last := strings.Split(forward[0], ","), strings.Split(reverse[0], ",")
		r.Winner = r.Zeros && first[0] != first[1]
		r.Sensitive = first[3] != last[3]
	}
	if p.Computed && len(q.Having) > 0 && strings.Contains(sql, "sum(i)") {
		_, err := query("select sum(i) from "+input+" group by "+src[q.GroupBy[0].Span.Start:q.GroupBy[0].Span.End], nil)
		if err != nil && err.Error() != "1/1: integer overflow" {
			return r, err
		}
		r.Saved = err != nil
	}
	return r, nil
}

// spoolSequence draws from the same rows as the column groups. The
// scalar writes come last so none can remove an input of the sums.
func spoolSequence(r Rand) []Call {
	var calls []Call
	add := func(src string) {
		calls = append(calls, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	choose := func(options ...string) string { return options[r.IntN(len(options))] }
	dir := func() string { return choose(" asc", " desc") }
	arithmetic := fmt.Sprintf("g + %d", 1+r.IntN(5))
	// Only scalar values can be operands of a further NULL test.
	type term struct {
		sql       string
		predicate bool
	}
	keys := []term{
		{arithmetic, false},
		{choose("j > 2", "v <= 0", "g = 4"), true},
		{choose("h is null", "b is not null"), true},
		{choose("g in (1, 3)", "v not in (-1, 2)"), true},
		{"s || " + choose("'!'", "'a'"), false},
		{"lower(s)", false},
		{choose("hex(b)", "hex(s)"), false},
		{"strftime(s, 'now')", false},
	}
	shuffle(r, keys)
	// Pair terms in different orders, use aliases independently of the
	// grouping list, and vary which terms the explicit order leaves out.
	for i, t := range keys {
		key := t.sql
		group := []string{key}
		switch r.IntN(3) {
		case 0:
			group = append(group, keys[(i+1)%len(keys)].sql)
		case 1:
			group = append(group, choose("g", "j", "s", "b"))
		}
		list := []string{key + " as part"}
		order := []string{choose("part", key) + dir()}
		if len(group) > 1 {
			list = append(list, group[1])
			order = append(order, group[1]+dir())
			shuffle(r, group)
			shuffle(r, order)
		}
		agg := choose("count(*)", "max(k)", "min(v)", "sum(k)")
		list = append(list, agg+" as score", "sum(r)")
		where := choose("", "", " where k >= 1", " where g >= 1", " where h is not null", " where v >= -5")
		tail := where + " group by " + strings.Join(group, ", ")
		if !t.predicate {
			tail += choose("", "", " having "+key+" is not null", " having count(*) > 0", " having "+key+" is not null and count(*) > 0")
		} else {
			tail += choose("", " having count(*) > 0")
		}
		n := r.IntN(len(order) + 1)
		order = order[:n]
		if r.IntN(2) == 0 {
			order = append(order, choose(agg, "score")+dir())
			shuffle(r, order)
		}
		if len(order) > 0 {
			tail += " order by " + strings.Join(order, ", ")
		}
		if n == len(group) && r.IntN(2) == 0 {
			tail += fmt.Sprintf(" limit %d", r.IntN(5))
		}
		add("select " + strings.Join(list, ", ") + " from batches" + tail)
	}
	// Several singleton groups tie on their count. A top N can displace
	// the first arrivals. A zero limit must skip even a failing key.
	for _, key := range []string{choose("g", "h", "s"), arithmetic} {
		head := "select " + key + ", count(*) as n from batches group by " + key + " order by "
		add(head + choose("n", "count(*)") + dir())
		add(head + choose("n", "count(*)") + dir() + ", " + key + dir() + fmt.Sprintf(" limit %d", 1+r.IntN(2)))
	}
	add("select " + arithmetic + ", sum(k) from batches group by " + arithmetic + " order by " + choose("sum(k)", "count(*)") + " + (" + arithmetic + ")" + dir())
	for _, k := range []int{1, 3 + r.IntN(4)} {
		key := fmt.Sprintf("%d / (k - %d)", 1+r.IntN(20), k)
		head := "select " + key + ", count(*) from batches group by " + key
		add(head + choose("", " order by "+key+dir()+" limit 1"))
		if k == 1 {
			add(head + " order by count(*)" + dir() + ", " + key + " limit 0")
		}
	}
	// The six rows of g have both signs of zero, an order-sensitive
	// sum and a maximum on a different row from the first input.
	zero := choose("v", "r") + " * 0.0"
	add("select " + zero + ", " + zero + ", max(k), sum(r) from batches where k <= 6 group by " + zero)
	add("select " + arithmetic + ", sum(i) from batches group by " + arithmetic + " having " + arithmetic + " is null" + choose("", " and count(*) > 0"))
	for _, ref := range groupRefusals {
		calls = append(calls, Call{Src: ref.sql, Query: true, Supported: ref.kind == "alias"})
	}
	// Draw the scalar calls before shuffling the independent queries.
	n := len(calls)
	for _, outer := range []string{"select k from batches where k", "update batches set i = 4 where k", "delete from batches where k"} {
		key := keys[r.IntN(len(keys))].sql
		src := outer + " = (select " + choose("max(k)", "min(k)") + " from batches group by " + key + " order by " + choose("count(*)", "sum(k)") + dir() + ", " + key + dir() + " limit 1)"
		add(src)
	}
	shuffle(r, calls[:n])
	return calls
}

var groupRefusals = []struct{ sql, kind string }{
	{"select g, count(*) from batches group by 1", "position"},
	{"select count(*) from batches group by randomblob(k)", "randomblob"},
	{"select count(*) from batches group by 2 + 3", "constant"},
	{"select g from batches group by g + 1", "bare column"},
	{"select 1 as n, count(*) from batches group by n", "alias"},
}

// GroupRefusal counts an actual refusal of one of the grouping forms.
func GroupRefusal(src string, count func(string)) {
	for _, ref := range groupRefusals {
		if strings.HasSuffix(src, strings.TrimPrefix(ref.sql, "select")) {
			count("groups: refused " + ref.kind)
			return
		}
	}
}

func (p GroupPlan) spoolKinds(q *stmt.Select, r GroupResult, back bool, add func(string)) {
	if r.KeyFailure > 0 {
		if r.KeyFailure == 1 {
			add("first input key error")
		} else {
			add("later input key error")
		}
		return
	}
	if r.Rows == 0 {
		return
	}
	if r.Zeros {
		add("both signs of zero")
	}
	if r.Winner {
		add("extremum chooses representative")
	}
	if r.Sensitive {
		add("order-sensitive sum")
	}
	if r.Saved {
		add("expression HAVING prevents overflow")
	}
	if p.Computed {
		if r.Null {
			add("NULL expression key")
		}
		n := 0
		for _, e := range q.GroupBy {
			if e.Kind == stmt.ExprColumn {
				continue
			}
			n++
			switch e.Kind {
			case stmt.ExprIn:
				add("key IN")
			case stmt.ExprIsNull:
				add("key NULL test")
			case stmt.ExprCompare:
				add("key comparison")
			case stmt.ExprConcat:
				add("key concatenation")
			case stmt.ExprCall:
				add("key " + e.Function.String())
			default:
				add("key arithmetic")
			}
		}
		if len(q.GroupBy) == 1 {
			add("one expression")
		}
		if n > 1 {
			add("several expressions")
		}
		if n < len(q.GroupBy) {
			add("expression beside column")
		}
		for _, e := range q.Having {
			if e.HasAggregate() {
				add("aggregate HAVING on expression groups")
			} else if e.HasColumn() {
				add("expression HAVING")
			}
		}
		if r.Rows > 1 {
			switch {
			case len(q.OrderBy) == 0:
				add("expression unordered")
			case p.Explicit == len(p.By):
				add("expression total order")
			case p.Explicit > 0 && r.Tied:
				add("expression partial order")
			}
			for _, o := range q.OrderBy {
				if o.Group == 0 {
					add("expression ordered by aggregate")
				} else if q.GroupBy[o.Group-1].Kind != stmt.ExprColumn {
					if o.Expression.Present() {
						add("order by expression key")
					} else {
						add("order by expression alias")
					}
				}
			}
		}
	}
	if !p.Ranked || r.Groups < 2 {
		return
	}
	if q.Limited() {
		if r.Rows < r.Groups {
			add("aggregate LIMIT cuts groups")
		}
	} else {
		add("aggregate order without LIMIT")
	}
	if p.Explicit > 0 {
		add("aggregate and key order")
	}
	if r.Tied {
		if back {
			add("aggregate tie backward")
		} else {
			add("aggregate tie forward")
		}
	}
	for _, o := range q.OrderBy {
		if o.Group != 0 {
			continue
		}
		if o.Descending {
			add("aggregate descending")
		} else {
			add("aggregate ascending")
		}
		switch {
		case !o.Expression.Present():
			add("order by aggregate alias")
		case o.Expression.Kind == stmt.ExprAggregate:
			add("order by aggregate")
		default:
			add("order by aggregate expression")
		}
	}
}
