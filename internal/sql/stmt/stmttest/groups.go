package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// batchRows keeps the six inputs whose integer sum overflows in primary
// key order and whose real sum changes in reverse order. Draw their common
// key and the other groups independently. In (j, g) the second group ties
// on j with the six, with several NULLs in the second position.
func batchRows(r Rand) []string {
	g, j := 1+r.IntN(8), 1+r.IntN(8)
	h := []string{"-0.0", "0.0", "-1.5", "2.75", "1e10"}[r.IntN(5)]
	s := []string{"'a'", "'A'", "''", "'å'"}[r.IntN(4)]
	b := []string{"x'00'", "x'ff'", "x''", "x'0001'"}[r.IntN(4)]
	var rows []string
	add := func(keys, i, real string, v int) {
		rows = append(rows, fmt.Sprintf("%d, %s, %s, %s, %d", len(rows)+1, keys, i, real, v))
	}
	common := fmt.Sprintf("%d, %d, %s, %s, %s", g, j, h, s, b)
	ints := []string{"9223372036854775807", "1", "-1", "null", "null", "null"}
	for i, real := range []string{"-1e100", "-2e10", "1.0", "0.3", "0.1", "1e100"} {
		add(common, ints[i], real, 2*i-5)
	}
	for i := range 2 + r.IntN(3) {
		add(fmt.Sprintf("null, %d, null, null, null", j), fmt.Sprint(r.IntN(5)), h, i)
	}
	for i := range 2 + r.IntN(3) {
		add(fmt.Sprintf("%d, null, %d.5, 'a%d', x'%02x'", g+1+i, 3+r.IntN(3), r.IntN(3), r.IntN(256)), fmt.Sprint(r.IntN(5)), h, -i-1)
	}
	shuffle(r, rows)
	return rows
}

// groupSequence opens some of the sequences without a totals table.
func groupSequence(r Rand) []Call {
	if r.IntN(3) != 0 {
		return nil
	}
	setup := []string{
		"create table if not exists batches (k int primary key, g int, j int, h real, s text, b blob, i int, r real, v int) strict, without rowid",
		"create table if not exists detail (d int primary key) strict, without rowid",
		"create index if not exists rising on batches (g)",
		"create index if not exists falling on batches (h desc)",
		"create index if not exists parts on batches (j desc, g, v desc)",
		"create index if not exists covered on batches (b, v desc, r, i, g, j, h, s)",
		"create index if not exists keyed on batches (s, k desc)",
	}
	for _, row := range batchRows(r) {
		setup = append(setup, "insert into batches values ("+row+") on conflict (k) do nothing")
	}
	// A transaction can roll back any part of the opening. Repeat it as a
	// batch so that a later read can still meet the complete table.
	var calls []Call
	batch := Call{Src: strings.Join(setup, "; "), Statements: len(setup), Each: true}
	for _, src := range setup {
		calls = append(calls, Call{Src: src, Supported: true})
		batch.Supports = append(batch.Supports, true)
	}
	calls = append(calls, batch, batch)
	var queries []Call
	add := func(src string) {
		queries = append(queries, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	const values = "count(*), count(i), min(v * 0.0), max(v * 0.0), sum(r), avg(r)"
	choose := func(options ...string) string { return options[r.IntN(len(options))] }
	columns := []string{"g", "j", "h", "s", "b"}
	// Sample one prefix of each access. A free draw rarely matches the
	// mixed directions of parts or includes the primary key of keyed.
	for _, key := range []string{"k", "g", "h", "j, g", "b", "s, k"} {
		add("select " + key + ", " + values + " from batches group by " + key + choose("", " having count(*) > 0", " having min(k) is not null"))
	}
	for _, prefix := range []struct{ key, next, order string }{
		{"g", "k", "g"}, {"h", "k", "h desc"}, {"j", "g", "j desc"}, {"b", "v", "b"}, {"s", "k", "s"},
		{"j", "h", choose("j", "j desc")}, {"j", "g", choose("j desc", "j")},
	} {
		// Group by both terms, in either spelling order. Always project
		// both so a missed reversal is visible even on singleton groups.
		key := choose(prefix.key+", "+prefix.next, prefix.next+", "+prefix.key)
		add("select " + key + ", " + values + " from batches group by " + key + " order by " + prefix.order)
	}
	// An unordered (h, j) always sorts. The order of (g, j) decides
	// between another sort and the composite index.
	for _, pair := range [][]string{{"h", "j"}, {"g", "j"}} {
		shuffle(r, pair)
		key := strings.Join(pair, ", ")
		add("select " + key + ", " + values + " from batches group by " + key + " having count(*) > 0")
	}
	for range 4 {
		shuffle(r, columns)
		keys := slices.Clone(columns[:1+r.IntN(4)])
		key := strings.Join(keys, ", ")
		tail := " group by " + key
		terms := []string{keys[0] + choose(" is null", " is not null"), fmt.Sprintf("count(*) > %d", r.IntN(4)), choose("1 = 1", "null = 1", "1 = 0", "max(v) in (1, 3)")}
		shuffle(r, terms)
		if n := r.IntN(len(terms) + 1); n > 0 {
			tail += " having " + strings.Join(terms[:n], " and ")
		}
		shuffle(r, keys)
		for i := range keys {
			keys[i] += choose("", " asc", " desc")
		}
		if n := r.IntN(len(keys) + 1); n > 0 {
			tail += " order by " + strings.Join(keys[:n], ", ")
			if n == len(keys) && r.IntN(2) == 0 {
				tail += fmt.Sprintf(" limit %d", r.IntN(5))
			}
		}
		add("select " + key + ", " + values + " from batches" + tail)
	}
	// Aim at a limit before an error, a filter that prevents overflow,
	// a failing constant, and a point or empty access.
	key := columns[0]
	add("select g, sum(i) from batches group by g order by g")
	// The forward input of rising gives the overflow that
	// this filter must prevent, even with every index present.
	add("select g, sum(i) from batches group by g having g is null and count(*) > 0")
	for _, tail := range []string{
		" having 1 / min(v) <= 0",
		" order by " + key + choose("", " desc") + fmt.Sprintf(" limit %d", 1+r.IntN(2)),
		"",
	} {
		add("select " + key + ", sum(i) from batches group by " + key + tail)
	}
	add("select " + key + ", " + values + " from batches group by " + key + " having " + choose("1 / (2 - 2) = 0", "1 = 0 and 1 / (2 - 2) = 0", "null = 1"))
	add("select " + key + ", count(*) from batches where k " + choose("is null", fmt.Sprintf("= %d", 1+r.IntN(9))) + " group by " + key)
	add("select " + key + ", count(*) from batches group by " + key + " order by " + key + choose("", " desc") + fmt.Sprintf(" limit %d", r.IntN(4)))
	for _, outer := range []string{"select k from batches", "update batches set i = 4", "delete from batches"} {
		key := columns[r.IntN(len(columns))]
		for _, tail := range []string{"", " order by " + key + choose("", " desc") + " limit 1", " having count(*) >= 5"} {
			add(outer + " where k = (select " + choose("max(k)", "min(k)") + " from batches group by " + key + tail + ")")
		}
	}
	add("update batches set v = v + 1 where k = (select max(k) from batches group by " + key + " order by " + key + choose("", " desc") + " limit 1)")
	add("select k from batches where k = (select g from batches group by g" + choose("", " order by g desc limit 1", " having count(*) > 4") + ")")
	add(choose("select k from batches where k = (select count(k) from detail where sum(d) > 0 and missing = 1 group by d)",
		"delete from batches where k = (select count(k + d) from detail group by d) returning missing",
		"delete from batches where k = (select count(*) from detail group by d having sum(k + d) > 0) returning missing",
		"select k from batches where k = (select count(*) from detail group by g)"))
	refused := []string{"select k from batches group by g", "select count(*) from batches group by g + 1", "select g from batches group by g order by count(*)", "select g from batches group by g having g = (select max(g) from batches)", "select s from batches group by s having s collate binary = 'a'"}
	queries = append(queries, Call{Src: refused[r.IntN(len(refused))], Query: true})
	add(fmt.Sprintf("select g, count(*) from batches group by g, j order by g limit %d", r.IntN(3)))
	shuffle(r, queries)
	return append(calls, queries...)
}

// groupOrder puts the explicit order first, then the remaining grouping
// terms in text order. The latter have no direction until a key is chosen.
func groupOrder(q *stmt.Select) []stmt.OrderColumn {
	by := AccessOrder(q)
	for _, n := range q.GroupBy {
		if !slices.ContainsFunc(by, func(o stmt.OrderColumn) bool { return o.Name.Fold() == n.Fold() }) {
			by = append(by, stmt.OrderColumn{Name: n})
		}
	}
	return by
}

// Unlike an ordinary ORDER BY, grouping matches the physical prefix,
// including pinned columns, and never turns a key to satisfy an explicit term.
func deliversGroups(cols []TableColumn, q *stmt.Select, key []int, desc []bool) bool {
	for i, c := range groupOrder(q) {
		if i >= len(key) || ColumnOf(cols, c.Name) != key[i] || i < len(q.OrderBy) && c.Descending != desc[i] {
			return false
		}
	}
	return true
}

// GroupPlan describes a grouped scan before the direction draw.
type GroupPlan struct {
	Covering   bool
	Access     Access
	By         []IndexKeyColumn
	Key        []IndexKeyColumn
	Explicit   int
	HasPrimary bool
	AtMostOne  bool
}

// PlanGroups chooses the physical access or fits a forced scan to the grouping
// terms. For scalar queries without LIMIT, omit ORDER BY.
func PlanGroups(q *stmt.Select, args []any, cols []TableColumn, ix []TableIndex, forced *Access, sort bool) (GroupPlan, error) {
	scan := &stmt.Select{Table: q.Table, Where: q.Where, GroupBy: q.GroupBy, OrderBy: AccessOrder(q), Limit: q.Limit}
	if sort {
		scan.OrderBy = nil
		scan.GroupBy = nil
		scan.Limit = stmt.Term{}
	}
	a, ok := ChosenAccess(cols, ix, scan, args)
	if !ok {
		return GroupPlan{}, fmt.Errorf("no access for grouped scan %v", scan)
	}
	if forced != nil {
		a = *forced
	}
	key, ok := AccessKey(cols, ix, a)
	if !ok {
		return GroupPlan{}, fmt.Errorf("no key for %v", a)
	}
	p := GroupPlan{Key: key, Covering: len(key) == len(cols), Explicit: len(q.OrderBy)}
	delivered := !sort
	for i, o := range groupOrder(q) {
		pos := ColumnOf(cols, o.Name)
		if pos < 0 {
			return GroupPlan{}, fmt.Errorf("unknown group term %v", o.Name)
		}
		if i >= len(key) || pos != key[i].Position || i < p.Explicit && o.Descending != key[i].Descending {
			delivered = false
		}
		p.By = append(p.By, IndexKeyColumn{Position: pos, Descending: o.Descending})
	}
	p.HasPrimary = true
	for i, c := range cols {
		if c.PrimaryKey && !slices.ContainsFunc(p.By, func(b IndexKeyColumn) bool { return i == b.Position }) {
			p.HasPrimary = false
		}
	}
	a.Delivered, a.Sorted, a.Backward = delivered, !delivered, false
	p.AtMostOne = a.None || a.Get || a.Index == "" && len(a.Pins) == len(key)
	if p.AtMostOne {
		a.Delivered, a.Sorted = true, false
	} else if delivered {
		copy(p.By, key)
	} else {
		p.Key, _ = AccessKey(cols, nil, Access{Full: true})
	}
	p.Access = a
	return p, nil
}

// GroupRow is the SQLite query for one passing group, including the
// forward input order of every aggregate. Args bind the values in SQL.
type GroupRow struct {
	SQL  string
	Args []any
}

// GroupResult describes the rows before the first error or the limit.
type GroupResult struct {
	Rows                                     []GroupRow
	Failure                                  *Failure
	Groups                                   int
	Null, SharedNull, Many, Saved, Cut, Tied bool
}

type groupQuery func(string, []any) ([]string, error)

// groupTest evaluates a HAVING term by checking its operators for a
// strict evaluation failure before asking SQLite for the truth value.
func groupTest(e stmt.Expression, args []any, from string, bound []any, query groupQuery) (bool, *Failure, error) {
	rw := NewRowWalk(1_000_000_000)
	code, params := rw.AggregateValues([]stmt.Expression{e}, args)
	text, values := ExpressionText(e, args)
	rows, err := query("select coalesce("+code+", case when "+text+" then -1 else 0 end)"+from, slices.Concat(params, values, bound))
	if err != nil {
		return false, nil, err
	}
	if len(rows) != 1 {
		return false, nil, fmt.Errorf("HAVING %s gave %d rows", text, len(rows))
	}
	n, err := strconv.Atoi(rows[0])
	if n > 0 {
		f := rw.Failure(n)
		return false, &f, nil
	}
	return n < 0, nil, err
}

func termsSQL(cols []TableColumn, by []IndexKeyColumn, reverseFrom int) string {
	var terms []string
	for i, c := range by {
		term := Quote(cols[c.Position].Name)
		if c.Descending != (i >= reverseFrom) {
			term += " desc"
		}
		terms = append(terms, term)
	}
	return strings.Join(terms, ", ")
}

// Groups checks the generated grouping forms. SQLite ranks the groups by
// the drawn order. Read one rank at a time so an error in a later group
// cannot hide earlier output or escape a LIMIT. LIMIT -1 prevents SQLite
// from flattening the ordered input, including for min and max.
func (p GroupPlan) Groups(q *stmt.Select, args []any, cols []TableColumn, backward bool, maxRows int, query groupQuery) (GroupResult, error) {
	var result GroupResult
	if q.Limited() {
		maxRows = min(maxRows, int(BoundValue(q.Limit, args).(int64)))
	}
	if maxRows == 0 {
		return result, nil
	}
	var early, late []stmt.Expression
	discarded := false
	for _, e := range q.Having {
		if discarded {
			break
		}
		switch {
		case e.HasAggregate():
			late = append(late, e)
		case len(expressionNames(e)) != 0:
			early = append(early, e)
		default:
			ok, f, err := groupTest(e, args, "", nil, query)
			if f != nil || err != nil {
				result.Failure = f
				return result, err
			}
			if !ok {
				discarded = true
			}
		}
	}
	rev := len(p.By)
	if backward {
		rev = p.Explicit
	}
	order := termsSQL(cols, p.By, rev)
	read := termsSQL(cols, p.Key, len(p.Key))
	where, bound := whereText(q.Where, nil, args)
	ranked := " from (select *, dense_rank() over (order by " + order + ") as _grp from " + Quote(q.Table.Value) + where + ")"
	var nulls []string
	for _, n := range q.GroupBy {
		nulls = append(nulls, Quote(n.Value)+" is null")
	}
	// Include the explicit prefix rank to tell a genuine tie from a
	// partial ORDER BY which happens to order every passing group.
	prefix := "0"
	if p.Explicit > 0 && p.Explicit < len(p.By) {
		prefix = "dense_rank() over (order by " + termsSQL(cols, p.By[:p.Explicit], p.Explicit) + ")"
	}
	sizes, err := query("select count(*), ("+strings.Join(nulls, " or ")+"), "+prefix+ranked+" group by _grp order by _grp", bound)
	if err != nil {
		return result, err
	}
	result.Groups = len(sizes)
	if discarded {
		return result, nil
	}
	list, values := SelectText(&stmt.Select{Table: q.Table, Results: q.Results, Columns: q.Columns}, args, "")
	list = strings.TrimSuffix(list, " from "+Quote(q.Table.Value))
	previous := ""
	for i, size := range sizes {
		fields := strings.Split(size, ",")
		if len(fields) != 3 {
			return result, fmt.Errorf("bad group metadata %q", size)
		}
		n, err := strconv.Atoi(fields[0])
		if err != nil {
			return result, err
		}
		input := " from (select *" + ranked + fmt.Sprintf(" where _grp = %d order by ", i+1) + read + " limit -1)"
		pass := true
		for _, e := range early {
			ok, f, err := groupTest(e, args, input+" limit 1", bound, query)
			if err != nil || f != nil {
				result.Failure = f
				return result, err
			}
			if !ok {
				pass = false
				break
			}
		}
		// Also check a discarded group's sum, to distinguish a filter
		// which actually prevented overflow from one which merely ran.
		f, err := AggregateFailure(q.Results, args, input, bound, query)
		if err != nil {
			return result, err
		}
		if !pass {
			if f != nil && f.Kind == expr.ErrOverflow {
				result.Saved = true
			}
			continue
		}
		if f != nil {
			result.Failure = f
			return result, nil
		}
		for _, e := range late {
			ok, f, err := groupTest(e, args, input, bound, query)
			if err != nil || f != nil {
				result.Failure = f
				return result, err
			}
			if !ok {
				pass = false
				break
			}
		}
		if !pass {
			continue
		}
		result.Null = result.Null || fields[1] == "1"
		result.SharedNull = result.SharedNull || fields[1] == "1" && n > 1
		result.Tied = result.Tied || fields[2] != "0" && fields[2] == previous
		previous = fields[2]
		result.Many = result.Many || n > 1
		// A projection of just the key returns it once per input row
		// without an aggregate. Every row of this rank has the same key.
		if !q.HasAggregate() {
			input += " limit 1"
		}
		result.Rows = append(result.Rows, GroupRow{SQL: list + input, Args: slices.Concat(values, bound)})
		if len(result.Rows) == maxRows {
			result.Cut = i+1 < len(sizes) && len(q.Having) == 0
			break
		}
	}
	return result, nil
}

// GroupCardinalityError is the strict scalar failure at the opening
// parenthesis of subquery j when its second group passes HAVING.
func GroupCardinalityError(s stmt.Statement, j int) Failure {
	where, _ := whereOf(s)
	at := slices.IndexFunc(where, func(c stmt.Condition) bool { return c.Value.Subquery == j+1 })
	return Failure{Kind: ErrSubqueryRows, Offset: where[at].Value.Span.Start}
}

// GroupKinds counts outcomes after the complete answer matched. Credit a
// direction only for a varying key. With a partial order, a backward
// match must follow a failed forward comparison or a known direction.
func (p GroupPlan) GroupKinds(q *stmt.Select, r GroupResult, back, wrote bool, count func(string)) {
	add := func(kind string) { count("groups: " + kind) }
	if r.Failure != nil {
		if r.Groups != 0 {
			if len(r.Rows) == 0 {
				add("error in first group")
			} else {
				add("error after earlier rows")
			}
		}
		return
	}
	if wrote {
		add("after own writes")
	}
	switch len(r.Rows) {
	case 0:
		add("no result")
	case 1:
		add("one result")
	default:
		add("several results")
	}
	if r.Null {
		add("NULL key")
	}
	if r.SharedNull {
		add("shared NULL key")
	}
	if r.Saved {
		add("HAVING prevents overflow")
	}
	if r.Cut {
		add("LIMIT cuts groups")
	}
	if len(q.Having) > 0 && r.Groups > 0 && !q.Limited() {
		switch len(r.Rows) {
		case 0:
			add("HAVING keeps none")
		case r.Groups:
			add("HAVING keeps all")
		default:
			add("HAVING keeps some")
		}
	}
	if len(r.Rows) < 2 || p.Explicit == len(p.By) {
		return
	}
	direction := " forward"
	if back {
		direction = " backward"
	}
	if p.Explicit > 0 {
		if !r.Tied {
			return
		}
		add("partial ORDER BY")
		if p.Access.Sorted {
			add("partial ORDER BY sort" + direction)
		} else if p.Access.Index != "" {
			add("partial ORDER BY index" + direction)
		}
	}
	if back && p.Access.Delivered && r.Many && !p.HasPrimary {
		add("sort inside a group")
		if p.Explicit > len(p.Access.Pins) {
			add("enumerate prefixes")
		}
	}
	if p.Explicit != 0 {
		return
	}
	switch {
	case p.Access.Sorted:
		add("sort" + direction)
	case p.Access.Index == "":
		add("primary key" + direction)
	case p.HasPrimary:
		add("index with primary key" + direction)
	case p.Covering:
		add("covering index" + direction)
	case len(p.Key) > 2:
		add("composite index" + direction)
	case p.Key[0].Descending:
		add("descending index" + direction)
	default:
		add("ascending index" + direction)
	}
}

// GroupScalarKinds records the checked scalar cardinality for the outer
// statement. The grouped workload writes one scalar per statement.
func GroupScalarKinds(s stmt.Statement, second, wrote bool, count func(string)) {
	_, subs := whereOf(s)
	if len(subs) != 1 || len(subs[0].GroupBy) == 0 {
		return
	}
	var name string
	switch s.(type) {
	case *stmt.Select:
		name = "SELECT"
	case *stmt.Update:
		name = "UPDATE"
	case *stmt.Delete:
		name = "DELETE"
	default:
		return
	}
	kind := "groups: scalar in " + name
	if second {
		kind += " ErrSubqueryRows"
	} else {
		kind += " one group"
	}
	count(kind)
	if wrote {
		count(kind + " after own writes")
	}
}
