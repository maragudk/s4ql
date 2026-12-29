package stmttest

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// spool keeps SQLite's result expressions, literal spelling and aliases
// intact. LIMIT -1 prevents flattening the ordered input. A unary plus
// keeps an added tie-breaker from becoming a matching result expression:
// that would change which row supplies the sign of a zero.
func (p GroupPlan) spool(src string, q *stmt.Select, args []any, cols []TableColumn, back bool, maxRows int, query groupQuery) (GroupResult, error) {
	var r GroupResult
	read := termsSQL(cols, p.Key, len(p.Key))
	ordered := "(select * from " + Quote(q.Table.Value) + " order by " + read + " limit -1)"
	// The terms of the text can name the table, or its alias.
	input := ordered + " as " + q.Table.Raw
	if q.Alias.Raw != "" {
		input = ordered + " as " + q.Alias.Raw
	}
	// The generated spooled queries use literals, including in scalars.
	// Their only strict failures are in grouping expressions. Check them
	// in access order before asking SQLite to aggregate any rows.
	if len(args) != 0 {
		return r, fmt.Errorf("unexpected parameters in spooled query %q", src)
	}
	if err := r.checkGroupKeys(q, args, input, query); err != nil || r.Failure != nil {
		return r, err
	}
	head := src[q.Span.Start:q.Table.Offset] + input
	if q.Alias.Raw != "" {
		head = src[q.Span.Start:q.Table.Offset] + ordered
	}
	sql := head + src[q.Table.Offset+len(q.Table.Raw):q.Span.End]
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
	if err := r.spoolOrder(src, q, sql, len(head), maxRows, query); err != nil || r.Rows == 0 {
		return r, err
	}
	if err := r.spoolFilters(src, input, q, query); err != nil {
		return r, err
	}
	if err := r.spoolResults(p, src, q, cols, sql, len(head), query); err != nil || r.Failure != nil {
		return r, err
	}
	if r.Groups > maxRows {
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
		reversed = strings.Replace(reversed, "sum(r order by k)", "sum(r order by k desc)", 1)
		reverse, err := query(reversed, nil)
		if err != nil {
			return r, err
		}
		first, last := strings.Split(forward[0], ","), strings.Split(reverse[0], ",")
		r.Winner = r.Zeros && first[0] != first[1]
		r.Sensitive = first[3] != last[3]
	}
	if p.Computed && len(q.Having) > 0 && strings.Contains(sql, "sum(i)") {
		_, err := query(AnyOrder("select sum(i) from "+input+" group by "+src[q.GroupBy[0].Span.Start:q.GroupBy[0].Span.End], nil), nil)
		if err != nil && err.Error() != "1/1: integer overflow" {
			return r, err
		}
		r.Saved = err != nil
	}
	return r, nil
}

// withoutLimit gives sql, a select whose list and table are its first headLen bytes, without its LIMIT, and without its
// ORDER BY either. An ORDER BY or a LIMIT in parentheses belongs to a call or to a subquery.
func withoutLimit(sql string, headLen int) (whole, unordered string) {
	unordered = sql
	depth := 0
	for _, t := range token.Tokens(sql[headLen:]) {
		switch {
		case t.Kind == token.LP:
			depth++
		case t.Kind == token.RP:
			depth--
		case depth > 0:
		case t.Kind == token.Order:
			unordered = sql[:headLen+t.Offset]
		case t.Kind == token.Limit:
			whole = sql[:headLen+t.Offset]
			return whole, unordered[:min(len(unordered), len(whole))]
		}
	}
	return sql, unordered
}

// spoolResults looks for the first group whose result columns fail, in sql, the select of the groups in the order in
// which they are given, whose list and table are the first headLen bytes. Groups that come in the order of their
// terms are each given before the next is computed. Those that an aggregate sorts are computed in the order of their
// terms, forward, before any is given: the result columns outside the sort first, and then the terms of the sort.
// Under a limit the terms of the sort come first, and the other result columns only for a group that is one of the
// best so far.
func (r *GroupResult) spoolResults(p GroupPlan, src string, q *stmt.Select, cols []TableColumn, sql string, headLen int, query groupQuery) error {
	rest, keys := resultExpressions(q), []stmt.Expression(nil)
	whole, unordered := withoutLimit(sql, headLen)
	var terms []string
	if p.Ranked {
		for _, o := range q.OrderBy {
			if o.Expression.Present() {
				keys = append(keys, o.Expression)
			} else if o.Result > 0 && q.Results[o.Result-1].Value.Expression.Present() {
				keys = append(keys, q.Results[o.Result-1].Value.Expression)
			}
		}
		rest = slices.DeleteFunc(slices.Clone(rest), func(e stmt.Expression) bool { return slices.ContainsFunc(keys, e.Equal) })
		for _, b := range p.By {
			var term string
			if p.Computed {
				e := q.GroupBy[b.Position]
				term = src[e.Span.Start:e.Span.End]
			} else {
				term = Quote(cols[b.Position].Name)
			}
			term = "+(" + term + ")"
			if b.Descending {
				term += " desc"
			}
			terms = append(terms, term)
		}
	}
	rw := NewRowWalk(1_000_000_000)
	// codes gives the numbers that values, a list of expressions for SQLite, have for each group in the order of sql. They
	// follow the select list, so that a term that is a position keeps its result column.
	from := strings.LastIndex(strings.ToLower(src[q.Span.Start:q.Table.Offset]), "from")
	codes := func(sql string, params []any, values ...string) ([][]int, error) {
		rows, err := query(sql[:from]+", "+strings.Join(values, ", ")+" "+sql[from:], params)
		if err != nil {
			return nil, err
		}
		var all [][]int
		for _, row := range rows {
			fields := strings.Split(row, ",")
			var ns []int
			for _, field := range fields[len(fields)-len(values):] {
				n, err := strconv.Atoi(field)
				if err != nil {
					return nil, err
				}
				ns = append(ns, n)
			}
			all = append(all, ns)
		}
		return all, nil
	}
	fails := func(n, given int) {
		f := rw.Failure(n)
		r.Failure, r.ResultFailed, r.Rows = &f, true, given
	}

	if p.Ranked && q.Limited() {
		first, params := rw.AggregateValues(keys, nil)
		second, more := rw.AggregateValues(rest, nil)
		if first == "null" && second == "null" {
			return nil
		}
		groups, err := codes(whole, slices.Concat(params, more), "coalesce("+first+", 0)", "coalesce("+second+", 0)", "row_number() over (order by "+strings.Join(terms, ", ")+")")
		if err != nil {
			return err
		}
		// The place of a group is that in the result without its limit, and the groups come by their numbers.
		arrived := make([]int, len(groups))
		for place, g := range groups {
			arrived[g[2]-1] = place
		}
		n := int(BoundValue(q.Limit, nil).(int64))
		var best []int
		for _, place := range arrived {
			if k := groups[place][0]; k != 0 {
				fails(k, 0)
				return nil
			}
			if len(best) == n && place > best[n-1] {
				continue
			}
			if v := groups[place][1]; v != 0 {
				fails(v, 0)
				r.LimitFailed = true
				return nil
			}
			best = append(best[:min(len(best), n-1)], place)
			slices.Sort(best)
		}
		return nil
	}

	code, params := rw.AggregateValues(slices.Concat(rest, keys), nil)
	if code == "null" {
		return nil
	}
	if p.Ranked {
		sql = unordered + " order by " + strings.Join(terms, ", ")
	}
	groups, err := codes(sql, params, "coalesce("+code+", 0)")
	if err != nil {
		return err
	}
	for i, g := range groups {
		switch {
		case g[0] == 0:
		case p.Ranked:
			fails(g[0], 0)
			return nil
		case i < r.Rows:
			fails(g[0], i)
			if i > 0 {
				r.Queries = []GroupRow{{SQL: fmt.Sprintf("select * from (%s) limit %d", sql, i)}}
			}
			return nil
		}
	}
	return nil
}

// spoolOrder ranks the explicit sort terms independently to find
// which ones distinguish groups in the observed result.
func (r *GroupResult) spoolOrder(src string, q *stmt.Select, sql string, headLen, maxRows int, query groupQuery) error {
	// Keep probes out of the comparison itself. In particular a new
	// extremum in the projection can select another representative.
	var ranks, names []string
	for i, o := range q.OrderBy {
		e := o.Expression
		if !e.Present() && o.Result > 0 {
			e = q.Results[o.Result-1].Value.Expression
		}
		if !e.Present() && o.Group > 0 {
			e = q.GroupBy[o.Group-1]
		}
		if !e.Present() {
			return fmt.Errorf("unknown sort expression in %q", src)
		}
		name := fmt.Sprintf("_rank%d", i)
		names = append(names, name)
		ranks = append(ranks, "dense_rank() over (order by "+src[e.Span.Start:e.Span.End]+") as "+name)
	}
	formatted := "0"
	nulls := []string{"0"}
	for _, key := range q.GroupBy {
		if key.Kind != stmt.ExprColumn {
			term := src[key.Span.Start:key.Span.End]
			nulls = append(nulls, "("+term+") is null")
			if key.Function == stmt.FuncStrftime {
				formatted = "substr(" + term + ", -1) = '%'"
			}
		}
	}
	names = append(names, "_nil", "_formatted")
	ranks = append(ranks, "("+strings.Join(nulls, " or ")+") as _nil", formatted+" as _formatted")
	// Compare a returned group also with those outside the limit. Even
	// LIMIT 1 can change its answer when a term changes direction.
	body := sql[len("select"):]
	if q.Limited() {
		after := headLen - len("select")
		for _, t := range token.Tokens(body[after:]) {
			if t.Kind == token.Limit {
				body = body[:after+t.Offset]
				break
			}
		}
	}
	// The ranks come after the select list, so that a term that is a position keeps its result column.
	from := strings.LastIndex(strings.ToLower(src[q.Span.Start:q.Table.Offset]), "from") - len("select")
	probe := "select " + strings.Join(names, ", ") + " from (select " + body[:from] + ", " + strings.Join(ranks, ", ") + " " + body[from:] + ")"
	meta, err := query(probe, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", probe, err)
	}
	r.Groups = len(meta)
	r.Rows = min(maxRows, r.Groups)
	if r.Rows == 0 {
		return nil
	}
	r.Cut = q.Limited() && int64(r.Groups) > BoundValue(q.Limit, nil).(int64)
	r.Decides = make([]bool, len(q.OrderBy))
	var visible [][]string
	arrivals := make([]groupArrival, len(meta))
	for i, row := range meta {
		fields := strings.Split(row, ",")
		if len(fields) != len(names) {
			return fmt.Errorf("bad group metadata %q", row)
		}
		// The groups arrive in the order of their key. With one grouping
		// term its dense rank is also its arrival number (reversed for DESC).
		arrivals[i] = groupArrival{first: fields[0], place: i}
		for j, o := range q.OrderBy {
			if o.Group == 0 || len(q.GroupBy) != 1 {
				continue
			}
			n, err := strconv.Atoi(fields[j])
			if err != nil {
				return err
			}
			if o.Descending {
				n = r.Groups + 1 - n
			}
			arrivals[i].number = n
			break
		}
		for _, prior := range visible {
			// Only the first unequal term decides this pair.
			at := 0
			for at < len(r.Decides) && prior[at] == fields[at] {
				at++
			}
			if at < len(r.Decides) {
				r.Decides[at] = true
			} else if i < r.Rows && at > 0 {
				r.Tied = true
			}
		}
		if i < r.Rows {
			visible = append(visible, fields)
			r.Null = r.Null || fields[len(fields)-2] == "1"
			r.Formatted = r.Formatted || fields[len(fields)-1] == "1"
		}
	}
	if r.Cut {
		r.displacements(arrivals, int(BoundValue(q.Limit, nil).(int64)))
	}
	return nil
}

// groupArrival is a group by its place in the result without its limit, its
// number in the order of arrival, or zero if the order does not name it, and
// its rank in the first explicit term.
type groupArrival struct {
	place, number int
	first         string
}

// displacements replays the choice of the best n groups in the order of their
// arrival. A group after the first n that is better than the worst of the n
// takes its place. It counts only if it reaches the result, and for Displaced
// only where n is above one.
func (r *GroupResult) displacements(groups []groupArrival, n int) {
	if groups[0].number == 0 || n < 1 {
		return
	}
	slices.SortFunc(groups, func(a, b groupArrival) int { return cmp.Compare(a.number, b.number) })
	later := func(a, b groupArrival) int { return cmp.Compare(a.place, b.place) }
	kept := slices.SortedFunc(slices.Values(groups[:n]), later)
	for _, g := range groups[n:] {
		worst := kept[n-1]
		if g.place > worst.place {
			continue
		}
		if g.place < r.Rows {
			r.Displaced = r.Displaced || n > 1
			r.TieDisplaced = r.TieDisplaced || g.first == worst.first
		}
		kept[n-1] = g
		slices.SortFunc(kept, later)
	}
}

// checkGroupKeys looks for a strict error in the generated division keys.
func (r *GroupResult) checkGroupKeys(q *stmt.Select, args []any, input string, query groupQuery) error {
	if slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return e.Kind == stmt.ExprDivide || typedBySets(e) }) {
		rw := NewRowWalk(1_000_000_000)
		code, params := rw.Values(q.GroupBy, args)
		where, values := whereText(q.Where, nil, args)
		codes, err := query("select coalesce("+code+",0) from "+input+where, slices.Concat(params, values))
		if err != nil {
			return err
		}
		for i, s := range codes {
			n, err := strconv.Atoi(s)
			if err != nil {
				return err
			}
			if n > 0 {
				f := rw.Failure(n)
				r.KeyFailure = i + 1
				r.Failure = &f
				return nil
			}
		}
	}
	return nil
}

// spoolFilters checks the inputs still present after earlier writes.
// Keep grouping-key predicates when removing aggregate HAVING, so an
// early rejection cannot give credit to an always-true aggregate.
func (r *GroupResult) spoolFilters(src, input string, q *stmt.Select, query groupQuery) error {
	where, args := whereText(q.Where, nil, nil)
	if where != "" {
		rows, err := query("select 1 from "+input+" where ("+strings.TrimPrefix(where, " where ")+") is not true limit 1", args)
		if err != nil {
			return err
		}
		r.Filtered = len(rows) > 0
	}
	if len(q.Having) == 0 {
		return nil
	}
	var keys, early, late []string
	for _, key := range q.GroupBy {
		keys = append(keys, src[key.Span.Start:key.Span.End])
	}
	for _, e := range q.Having {
		term := src[e.Span.Start:e.Span.End]
		if e.HasAggregate() {
			late = append(late, term)
		} else {
			early = append(early, term)
		}
	}
	from := " from " + input + where + " group by " + strings.Join(keys, ", ")
	if len(early) > 0 {
		rows, err := query("select 1"+from+" having ("+strings.Join(early, " and ")+") is not true limit 1", args)
		if err != nil {
			return err
		}
		r.EarlyRejected = len(rows) != 0
		from += " having " + strings.Join(early, " and ")
	}
	if len(late) > 0 {
		rows, err := query("select ("+strings.Join(late, " and ")+") is null"+from, args)
		if err != nil {
			return err
		}
		r.Rejected = len(rows) > r.Groups
		r.NullHaving = r.Rejected && slices.Contains(rows, "1")
	}
	return nil
}

// spoolSequence draws from the same rows as the column groups. The
// scalar writes come last so none can remove an input of the sums.
func spoolSequence(r Rand, last int) []Call {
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
		// Only 'now' is supported. Format %% as one percent after
		// the row's text without putting the clock in the key.
		{"strftime(s || '%%', 'now')", false},
	}
	shuffle(r, keys)
	// Keys 1 through 6 share g and sum to 21. From 7 on there
	// are NULL g values followed by singletons through last.
	having := func() string {
		return choose("count(*) > 1", fmt.Sprintf("max(k) >= %d", 7+r.IntN(last-6)),
			fmt.Sprintf("sum(k) < %d", last+1+r.IntN(21-last)), "max(g) >= 1")
	}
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
		list = append(list, agg+" as score", choose("sum(r order by k)", "sum(r order by v desc, k)", "total(r order by k desc)"))
		where := choose("", "", " where k >= 3", " where g >= 1", " where h is not null", " where v >= -2")
		tail := where + " group by " + strings.Join(group, ", ")
		if !t.predicate {
			tail += choose("", "", " having "+key+" is not null", " having "+having(), " having "+key+" is not null and "+having())
		} else {
			tail += choose("", " having "+having())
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
		head := "select " + key + ", count(*) as n from batches group by " + key
		add(head + " order by " + choose("n", "count(*)") + dir())
		add(head + " having " + having() + " order by " + choose("n", "count(*)") + dir() + ", " + key + dir() + fmt.Sprintf(" limit %d", 1+r.IntN(2)))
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
	add("select " + zero + ", " + zero + ", max(k), sum(r order by k) from batches where k <= 6 group by " + zero)
	add("select " + arithmetic + ", sum(i) from batches group by " + arithmetic + " having " + arithmetic + " is null" + choose("", " and count(*) > 0"))
	for _, ref := range groupRefusals {
		calls = append(calls, Call{Src: ref.sql, Query: true, Supported: strings.HasPrefix(ref.kind, "alias")})
	}
	// Draw the scalar calls before shuffling the independent queries.
	n := len(calls)
	for _, outer := range []string{"select k from batches where k", "update batches set i = 4 where k", "delete from batches where k"} {
		key := keys[r.IntN(len(keys))].sql
		src := outer + " = (select " + choose("max(k)", "min(k)") + " from batches group by " + key + " having " + having() + " order by " + choose("count(*)", "sum(k)") + dir() + ", " + key + dir() + " limit 1)"
		add(src)
	}
	shuffle(r, calls[:n])
	// Rank singleton groups in reverse arrival order. Every group after
	// the first N displaces a predecessor, or one of the same count(g).
	var ranked []Call
	for _, direction := range []string{" asc", " desc"} {
		key := choose("k", "k + 1")
		score := choose("min(k)", "max(k)", "sum(k)")
		reverse := " desc"
		if direction == " desc" {
			reverse = " asc"
		}
		// Every group ties in count(*), and count(g) has two values, so the
		// score decides most displacements as the second term. The key
		// cannot decide one, since the groups arrive in its order.
		first := choose("", "count(*)", "count(g)")
		if first != "" {
			first += dir() + ", "
		}
		src := fmt.Sprintf("select %s, %s as score from batches group by %s order by %s%s%s, %s%s limit %d",
			key, score, key, first, choose("score", score), direction, key, reverse, 2+r.IntN(2))
		ranked = append(ranked, Call{Src: src, Supported: true, Query: true})
	}
	return append(ranked, calls...)
}

var groupRefusals = []struct{ sql, kind string }{
	{"select g, count(*) from batches group by (1)", "position"},
	{"select count(*) from batches group by randomblob(k)", "randomblob"},
	{"select count(*) from batches group by 2 + 3", "constant"},
	{"select g from batches group by g + 1", "bare column"},
	{"select 1 as n, count(*) from batches group by n", "alias"},
	{"select 1, count(*) from batches group by 1", "position of a value"},
	{"select g + 1 as n, count(*) from batches group by g + 1, n + 1", "alias in an expression"},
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

// RankedScalarKind credits a LIMIT that chooses between groups
// distinguished by an aggregate in the scalar's ordering.
func (p GroupPlan) RankedScalarKind(s stmt.Statement, q stmt.Select, r GroupResult, count func(string)) {
	if !p.Computed || !r.Cut || r.Rows != 1 {
		return
	}
	for i, o := range q.OrderBy {
		if o.Group == 0 && r.Decides[i] {
			switch s.(type) {
			case *stmt.Select:
				count("groups: ranked expression scalar in SELECT")
			case *stmt.Update:
				count("groups: ranked expression scalar in UPDATE")
			case *stmt.Delete:
				count("groups: ranked expression scalar in DELETE")
			}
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
	if r.Filtered {
		add("WHERE rejects an input")
	}
	if r.Rejected {
		add("aggregate HAVING rejects a group")
		if r.NullHaving {
			add("NULL aggregate HAVING rejects a group")
		}
		if p.Computed {
			add("aggregate HAVING on expression groups")
		} else {
			add("aggregate HAVING on ranked column groups")
		}
		if p.Ranked && r.Cut {
			add("aggregate HAVING before aggregate LIMIT")
		}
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
				if e.Function != stmt.FuncStrftime || r.Formatted {
					add("key " + e.Function.String())
				}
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
		if r.EarlyRejected {
			add("expression HAVING")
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
			for i, o := range q.OrderBy {
				if !r.Decides[i] {
					continue
				}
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
	if r.Tied {
		if back {
			add("aggregate tie backward")
		} else {
			add("aggregate tie forward")
		}
	}
	var aggregate, key bool
	for i, o := range q.OrderBy {
		if !r.Decides[i] {
			continue
		}
		if o.Group != 0 {
			key = true
			continue
		}
		aggregate = true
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
	if r.Displaced {
		add("later group enters top N")
	}
	if r.TieDisplaced {
		add("later term displaces a group")
	}
	if r.Cut {
		add("aggregate LIMIT cuts groups")
	}
	if aggregate && !q.Limited() {
		add("aggregate order without LIMIT")
	}
	if aggregate && key {
		add("aggregate and key order")
	}
}
