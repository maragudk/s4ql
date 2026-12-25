package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// batchRows keeps the six inputs whose integer sum overflows in primary
// key order and whose real sum changes in reverse order. Draw their common
// key and the other groups independently. In (j, g) the second group ties
// on j with the six, with several NULLs in the second position.
func batchRows(r Rand, g, j int) ([]string, map[string]string) {
	h := []string{"-0.0", "0.0", "-1.5", "2.75", "1e10"}[r.IntN(5)]
	s := []string{"'a'", "'z'", "'abc'", "'prefix_a'"}[r.IntN(4)]
	b := []string{"00", "ff", "01", "0001"}[r.IntN(4)]
	sample := map[string]string{"g": fmt.Sprint(g), "j": fmt.Sprint(j), "h": h, "s": s, "b": "x'" + b + "'", "k": "3", "v": "-1", "i": "-1", "r": "1.0"}
	var rows []string
	add := func(keys, i, real string, v int) {
		rows = append(rows, fmt.Sprintf("%d, %s, %s, %s, %d", len(rows)+1, keys, i, real, v))
	}
	common := fmt.Sprintf("%d, %d, %s, %s, %s", g, j, h, s, sample["b"])
	ints := []string{"9223372036854775807", "1", "-1", "null", "null", "null"}
	for i, real := range []string{"-1e100", "-2e10", "1.0", "0.3", "0.1", "1e100"} {
		add(common, ints[i], real, 2*i-5)
	}
	for i := range 2 + r.IntN(3) {
		add(fmt.Sprintf("null, %d, null, null, null", j), fmt.Sprint(r.IntN(5)), h, i)
	}
	// The first two spell the same integer-valued REAL differently.
	// Keep both text cases and a blob with and without a trailing zero.
	n := fmt.Sprint(3 + r.IntN(3))
	for i := range 2 + r.IntN(3) {
		real := []string{n + ".0", n + "e0", n + ".000000000000001", n + ".5"}[i]
		text := []string{strings.ToUpper(s), s, "'A'", "'a'"}[i]
		blob := []string{b + "00", b, b + "01", b + "ff"}[i]
		add(fmt.Sprintf("%d, null, %s, %s, x'%s'", g+1+i, real, text, blob), fmt.Sprint(r.IntN(5)), h, -i-1)
	}
	shuffle(r, rows)
	return rows, sample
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
	g, j := 1+r.IntN(8), 1+r.IntN(8)
	rows, sample := batchRows(r, g, j)
	for _, row := range rows {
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
	add := func(src string, args ...any) {
		queries = append(queries, Call{Src: src, Args: args, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	const values = "count(*), count(i), min(v * 0.0), max(v * 0.0), sum(r), avg(r)"
	choose := func(options ...string) string { return options[r.IntN(len(options))] }
	columns := []string{"g", "j", "h", "s", "b"}
	// Draw a prefix of a physical key, then a pin or a range on
	// its next column. A predicate on v alone has no leading key.
	where := func() string {
		switch r.IntN(6) {
		case 0:
			return choose(" where k < 0", " where k >= 1", " where v > 0", " where v not in (2, 4)")
		case 1:
			return ""
		}
		index := choose("k", "gk", "hk", "jgvk", "bvrigjhsk", "sk")
		last := r.IntN(len(index))
		var tests []string
		for i, col := range strings.Split(index[:last+1], "") {
			op := " = "
			if i == last {
				op = choose(" = ", " = ", " < ", " <= ", " > ", " >= ")
			}
			tests = append(tests, col+op+sample[col])
		}
		return " where " + strings.Join(tests, " and ")
	}
	// The first bound applies to j, never to g when seeking each prefix.
	// The pin leaves a varying suffix even though ORDER BY is constant.
	add("select j, g, count(*) from batches where j " + choose(">= 1", "<= 8", ">= 1 and j <= 8") + " group by g, j order by j desc")
	add("select j, g, count(*) from batches where j = ? group by j, g order by j desc", int64(j))
	add("select b, v, count(*) from batches where b = " + sample["b"] + " and v " + choose(">= -3", "< 4", "> -5 and v <= 3") + " group by b, v order by b")
	add("select s as part from batches group by s order by part" + choose("", " desc limit 2"))
	add("select g, g + sum(g) as total from batches" + where() + " group by g" + choose("", " order by g", " order by g desc"))
	add("select h, count(*) from batches group by h having 1 / (2 - 2) = 0 order by h limit 0")
	add("select s, count(*) from batches where k = 99 group by s")
	// An integer literal for a REAL column must be refused.
	add("insert into batches (k, h) values (99, 3)")
	add("select s from batches where s = (select s from batches group by s order by s desc limit 1)")
	add("select k from batches where k = (select s from batches group by s)")
	for _, term := range []string{choose("g > 2", "s = 'a'", "h >= 1.0"), choose("g not in (1, 3)", "s not in ('a', 'z')", "j not in (2, 5)")} {
		key := term[:1]
		filter := choose(term, term+" and count(*) > 0", "count(*) > 0 and "+term)
		add("select " + key + ", count(*) from batches group by " + key + " having " + filter)
	}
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
		filter := ""
		if r.IntN(2) == 0 {
			filter = where()
		}
		add("select " + key + ", " + values + " from batches" + filter + " group by " + key + " order by " + prefix.order)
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
		tail := where() + " group by " + key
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
	add("select " + key + ", count(*) from batches" + where() + " group by " + key + " order by " + key + choose("", " desc") + fmt.Sprintf(" limit %d", r.IntN(4)))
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
	refused := []string{"select k from batches group by g", "select g from batches group by g + 1", "select g from batches group by g order by count(*) filter (where g is null)", "select g from batches group by g having g = (select max(g) from batches)", "select s from batches group by s having s collate binary = 'a'"}
	queries = append(queries, Call{Src: refused[r.IntN(len(refused))], Query: true})
	add(fmt.Sprintf("select g, count(*) from batches group by g, j order by g limit %d", r.IntN(3)))
	shuffle(r, queries)
	// In ascending order the NULL group fails HAVING before the six
	// rows pass. In the scalar, their sum overflows on the first or second
	// group. Backward, two singleton groups arrive before the overflow.
	add("select g, count(*) from batches group by g having count(*) >= 5 order by g limit 1")
	for _, filter := range []string{"", " where k > 0", " where g is not null"} {
		add("select k from batches where k = (select sum(i) from batches" + filter + " group by g)")
	}
	// Give short write transactions adjacent writes and grouped reads.
	// Each new largest key changes the scalar, even after a rollback.
	for d := 1; d <= 4; d++ {
		add(fmt.Sprintf("insert into detail values (%d)", d))
		if d >= 3 {
			add("delete from detail where d = (select max(d) from detail group by d)")
		}
		outer := "select d from detail"
		if d%2 == 0 {
			outer = "delete from detail"
		}
		add(outer + " where d = (select max(d) from detail group by d order by d desc limit 1)")
	}
	calls = append(calls, queries...)
	calls = append(calls, batch)
	calls = append(calls, namedGroups(r)...)
	return append(calls, spoolSequence(r, len(rows))...)
}

// groupOrder puts the explicit order first, then the remaining grouping
// terms in text order. The latter have no direction until a key is chosen.
func groupOrder(q *stmt.Select) []stmt.OrderColumn {
	by := AccessOrder(q)
	for _, key := range q.GroupBy {
		n := key.Column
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
	Covering         bool
	Access           Access
	By               []IndexKeyColumn
	Key              []IndexKeyColumn
	Explicit         int
	HasPrimary       bool
	AtMostOne        bool
	Computed, Ranked bool
}

// OmitsGroup reports whether any grouping term needs a direction from the draw.
func OmitsGroup(q *stmt.Select) bool {
	for i := range q.GroupBy {
		if !slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == i+1 }) {
			return true
		}
	}
	return false
}

// ScalarGroups returns the grouped scalar with its ignored ORDER BY
// removed from both the plan and the SQL span.
func ScalarGroups(src string, q stmt.Select) stmt.Select {
	if !q.Limited() && len(q.OrderBy) > 0 {
		for _, t := range token.Tokens(src[q.Span.Start:q.Span.End]) {
			if t.Kind == token.Order {
				q.Span.End = q.Span.Start + t.Offset
				break
			}
		}
		q.OrderBy = nil
	}
	return q
}

// PlanGroups chooses the physical access or fits a forced scan to the grouping
// terms. For scalar queries without LIMIT, omit ORDER BY.
func PlanGroups(q *stmt.Select, args []any, cols []TableColumn, ix []TableIndex, forced *Access, sort bool) (GroupPlan, error) {
	computed := slices.ContainsFunc(q.GroupBy, func(e stmt.Expression) bool { return e.Kind != stmt.ExprColumn })
	scan := &stmt.Select{Table: q.Table, Where: q.Where, GroupBy: q.GroupBy, Limit: q.Limit}
	for _, o := range q.OrderBy {
		if o.Group > 0 {
			scan.OrderBy = append(scan.OrderBy, stmt.OrderColumn{Name: q.GroupBy[o.Group-1].Column, Descending: o.Descending})
		}
	}
	grouped := *scan
	explicit := len(grouped.OrderBy)
	if sort || computed {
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
	p := GroupPlan{Key: key, Covering: len(key) == len(cols), Explicit: explicit, Computed: computed, Ranked: explicit != len(q.OrderBy)}
	if computed {
		p.Access = a
		// By indexes grouping terms here, since an expression need not
		// correspond to a column of the input.
		for _, o := range q.OrderBy {
			if o.Group > 0 {
				p.By = append(p.By, IndexKeyColumn{Position: o.Group - 1, Descending: o.Descending})
			}
		}
		for i := range q.GroupBy {
			if !slices.ContainsFunc(p.By, func(b IndexKeyColumn) bool { return i == b.Position }) {
				p.By = append(p.By, IndexKeyColumn{Position: i})
			}
		}
		return p, nil
	}
	delivered := !sort
	for i, o := range groupOrder(&grouped) {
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
	for _, i := range KeyOf(cols) {
		if !slices.ContainsFunc(p.By, func(b IndexKeyColumn) bool { return i == b.Position }) {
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

// GroupRow holds a SQLite query for one streamed group or the entire
// sorted result. Args bind the values in SQL.
type GroupRow struct {
	SQL  string
	Args []any
}

// GroupResult describes the rows before the first error or the limit.
type GroupResult struct {
	Queries                                  []GroupRow
	Rows                                     int
	KeyFailure                               int
	Failure                                  *Failure
	Groups                                   int
	Null, SharedNull, Many, Saved, Cut, Tied bool
	Zeros, Sensitive, Winner, Formatted      bool
	NullHaving, CasePair                     bool
	Filtered, EarlyRejected, Rejected        bool
	Displaced, TieDisplaced                  bool
	Decides                                  []bool

	// ResultFailed holds if Failure is that of a result column.
	ResultFailed bool
	// Failures are those that the select can give where a limit on groups that an aggregate sorts decides
	// which result columns it computes, and nil elsewhere. MustFail holds if one of its rows has one.
	Failures []Failure
	MustFail bool
}

type groupQuery func(string, []any) ([]string, error)

// groupTest evaluates a HAVING term by checking its operators for a
// strict evaluation failure before asking SQLite for the truth value.
func groupTest(e stmt.Expression, args []any, from string, bound []any, query groupQuery) (bool, bool, *Failure, error) {
	rw := NewRowWalk(1_000_000_000)
	code, params := rw.AggregateValues([]stmt.Expression{e}, args)
	text, values := ExpressionText(e, args)
	rows, err := query("select coalesce("+code+", case "+text+" when 1 then -1 when 0 then 0 else -2 end)"+from, slices.Concat(params, values, bound))
	if err != nil {
		return false, false, nil, err
	}
	if len(rows) != 1 {
		return false, false, nil, fmt.Errorf("HAVING %s gave %d rows", text, len(rows))
	}
	n, err := strconv.Atoi(rows[0])
	if n > 0 {
		f := rw.Failure(n)
		return false, false, &f, nil
	}
	return n == -1, n == -2, nil, err
}

// GroupLimitZero checks for a skipped grouping key or constant HAVING
// that would have failed without the zero limit.
func GroupLimitZero(q *stmt.Select, args []any, query groupQuery, count func(string)) error {
	if len(q.GroupBy) > 0 && slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool { return o.Group == 0 }) {
		var r GroupResult
		if err := r.checkGroupKeys(q, args, Quote(q.Table.Value), query); err != nil {
			return err
		}
		if r.KeyFailure != 0 {
			count("groups: aggregate LIMIT 0")
		}
	}
	if len(q.GroupBy) == 0 || len(q.Having) != 1 {
		return nil
	}
	e := q.Having[0]
	if e.HasAggregate() || len(expressionNames(e)) != 0 {
		return nil
	}
	_, _, f, err := groupTest(e, args, "", nil, query)
	if f != nil && f.Kind == expr.ErrDivisionByZero {
		count("groups: LIMIT 0 skips failing HAVING")
	}
	return err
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

// Groups checks computed keys and aggregate sorts as one ordered query.
// For streamed column groups SQLite ranks the groups by the drawn order.
// Read one rank at a time so an error in a later group cannot hide earlier
// output or escape a LIMIT.
func (p GroupPlan) Groups(src string, q *stmt.Select, args []any, cols []TableColumn, backward bool, maxRows int, query groupQuery) (GroupResult, error) {
	var result GroupResult
	if q.Limited() {
		maxRows = min(maxRows, int(BoundValue(q.Limit, args).(int64)))
	}
	if maxRows == 0 {
		return result, nil
	}
	if p.Computed || p.Ranked {
		return p.spool(src, q, args, cols, backward, maxRows, query)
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
			ok, _, f, err := groupTest(e, args, "", nil, query)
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
	for _, key := range q.GroupBy {
		n := key.Column
		nulls = append(nulls, Quote(n.Value)+" is null")
	}
	// Include the explicit prefix rank to tell a genuine tie from a
	// partial ORDER BY which happens to order every passing group.
	prefix := "0"
	if p.Explicit > 0 && p.Explicit < len(p.By) {
		prefix = "dense_rank() over (order by " + termsSQL(cols, p.By[:p.Explicit], p.Explicit) + ")"
	}
	// Two distinct single-column text groups with the same folded rank
	// differ only in case. Count them only if both reach the result.
	fold := "0"
	if len(p.By) == 1 && cols[p.By[0].Position].Type == "TEXT" {
		fold = "dense_rank() over (order by lower(" + Quote(cols[p.By[0].Position].Name) + "))"
	}
	sizes, err := query("select count(*), ("+strings.Join(nulls, " or ")+"), "+prefix+", "+fold+ranked+" group by _grp order by _grp", bound)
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
	var folded []string
	for i, size := range sizes {
		fields := strings.Split(size, ",")
		if len(fields) != 4 {
			return result, fmt.Errorf("bad group metadata %q", size)
		}
		n, err := strconv.Atoi(fields[0])
		if err != nil {
			return result, err
		}
		input := " from (select *" + ranked + fmt.Sprintf(" where _grp = %d order by ", i+1) + read + " limit -1)"
		pass := true
		for _, e := range early {
			ok, null, f, err := groupTest(e, args, input+" limit 1", bound, query)
			result.NullHaving = result.NullHaving || null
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
			ok, _, f, err := groupTest(e, args, input, bound, query)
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
		if fields[3] != "0" {
			result.CasePair = result.CasePair || slices.Contains(folded, fields[3])
			folded = append(folded, fields[3])
		}
		result.Many = result.Many || n > 1
		// A projection of just the key returns it once per input row
		// without an aggregate. Every row of this rank has the same key.
		if !q.HasAggregate() {
			input += " limit 1"
		}
		// The result columns are computed once the group has passed, when the groups before it are given.
		rw := NewRowWalk(1_000_000_000)
		if code, params := rw.AggregateValues(resultExpressions(q), args); code != "null" {
			codes, err := query("select coalesce("+code+", 0)"+input, slices.Concat(params, bound))
			if err != nil {
				return result, err
			}
			if result.Failure, err = codeFailure(rw, codes[0]); err != nil || result.Failure != nil {
				result.ResultFailed = true
				return result, err
			}
		}
		result.Rows++
		result.Queries = append(result.Queries, GroupRow{SQL: list + input, Args: slices.Concat(values, bound)})
		if result.Rows == maxRows {
			result.Cut = i+1 < len(sizes) && len(q.Having) == 0
			break
		}
	}
	return result, nil
}

// resultExpressions gives the expressions of the select list of q, in the order of the text.
func resultExpressions(q *stmt.Select) []stmt.Expression {
	var es []stmt.Expression
	for _, r := range q.Results {
		if r.Value.Expression.Present() {
			es = append(es, r.Value.Expression)
		}
	}
	return es
}

// codeFailure gives the failure of the code of rw that ends the row, or nil for a code of 0.
func codeFailure(rw *RowWalk, row string) (*Failure, error) {
	n, err := strconv.Atoi(row[strings.LastIndex(row, ",")+1:])
	if err != nil || n == 0 {
		return nil, err
	}
	f := rw.Failure(n)
	return &f, nil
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
	switch {
	case r.Failures != nil:
		add("result column fails under a limit of ranked groups")
		return
	case r.ResultFailed && p.Ranked:
		add("result column fails before ranked groups")
		return
	case r.ResultFailed && r.Rows == 0:
		add("result column fails in the first group")
		return
	case r.ResultFailed:
		add("result column fails after earlier groups")
		return
	}
	if p.Computed || p.Ranked {
		p.spoolKinds(q, r, back, add)
		return
	}
	if r.Failure != nil {
		if r.Groups != 0 {
			if r.Rows == 0 {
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
	switch r.Rows {
	case 0:
		add("no result")
	case 1:
		add("one result")
	default:
		add("several results")
	}
	if p.Access.Get && r.Groups == 0 && len(q.Where) == len(p.Access.Pins) {
		add("point miss")
	}
	if r.NullHaving {
		add("NULL HAVING comparison")
	}
	if r.CasePair {
		add("text keys differing only in case")
	}
	if r.Groups > 0 && slices.ContainsFunc(q.Having, func(e stmt.Expression) bool { return e.Operator == stmt.OpNotIn }) {
		add("HAVING NOT IN")
	}
	if r.Rows > 0 {
		if !q.HasAggregate() {
			add("key only")
		}
		if slices.ContainsFunc(q.Results, func(c stmt.ResultColumn) bool { return c.Alias.Raw != "" }) {
			add("result alias")
		}
		for _, c := range q.Results {
			e := c.Value.Expression
			if e.Kind != stmt.ExprAggregate && e.HasAggregate() && slices.ContainsFunc(e.Operands, func(op stmt.Expression) bool { return op.Kind == stmt.ExprColumn }) {
				add("key and aggregate expression")
				break
			}
		}
	}
	if r.Rows > 1 && slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool { return o.Result != 0 }) {
		add("ORDER BY key alias")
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
		switch r.Rows {
		case 0:
			add("HAVING keeps none")
		case r.Groups:
			add("HAVING keeps all")
		default:
			add("HAVING keeps some")
		}
	}
	if r.Rows < 2 || p.Explicit == len(p.By) {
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
		pinned := len(p.Access.Pins) > 0
		bounded := p.Access.Lower != nil || p.Access.Upper != nil
		switch {
		case pinned && bounded:
			add("partial ORDER BY pin and range" + direction)
		case pinned:
			add("partial ORDER BY pin" + direction)
		case bounded:
			add("partial ORDER BY range" + direction)
		}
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
