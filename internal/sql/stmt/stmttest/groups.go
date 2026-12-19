package stmttest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// groupSequence opens some of the sequences without a totals table. The
// non-NULL keys split the six cancellation inputs from two singleton groups.
// The composite index reads the six rows in reverse primary key order.
func groupSequence(r Rand) []Call {
	if r.IntN(3) != 0 {
		return nil
	}
	setup := []string{
		"create table if not exists batches (k int primary key, g int, j int, h real, s text, b blob, i int, r real, v int) strict, without rowid",
		"create index if not exists rising on batches (g)",
		"create index if not exists falling on batches (h desc)",
		"create index if not exists parts on batches (j desc, g, v desc)",
		"create index if not exists covered on batches (b, v desc, r, i, g, j, h, s)",
		"create index if not exists keyed on batches (s, k desc)",
	}
	rows := []string{
		"1, 1, 1, 1.5, 'a', x'00', 9223372036854775807, -1e100, -3",
		"2, 1, 1, 1.5, 'a', x'00', 1, -2e10, -2",
		"3, 1, 1, 1.5, 'a', x'00', -1, 1.0, -1",
		"4, 1, 1, 1.5, 'a', x'00', null, 0.3, 1",
		"5, 1, 1, 1.5, 'a', x'00', null, 0.1, 2",
		"6, 1, 1, 1.5, 'a', x'00', null, 1e100, 3",
		"7, null, 1, null, null, null, 2, 0.0, 0",
		"8, 2, null, -1.5, 'A', x'ff', 3, -0.0, -1",
	}
	shuffle(r, rows)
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
	add := func(src string) {
		queries = append(queries, Call{Src: src, Supported: true, Query: strings.HasPrefix(src, "select")})
	}
	const values = "count(*), count(i), min(v * 0.0), max(v * 0.0), sum(r), avg(r)"
	for _, key := range []string{"k", "g", "h", "j, g", "b", "s, k", "s, h", "b, s, h, g"} {
		add("select " + key + ", " + values + " from batches group by " + key + " having count(*) > 0")
	}
	for _, tail := range []string{
		"group by j, g order by j desc",
		"group by g, j order by g",
		"where j >= 1 group by g, j order by j desc",
		"where k < 0 group by g",
		"group by g having count(*) > 1 and g is not null and 1 = 1",
		"group by g having count(*) > 0 and null = 1",
		"group by g having 1 = 0 and 1 / (2 - 2) = 0",
		"group by g having 1 / (2 - 2) = 0",
		"group by g having 1 / min(v) <= 0",
		"group by g order by g desc limit 1",
		"group by g order by g limit 0",
	} {
		add("select g, " + values + " from batches " + tail)
	}
	for _, tail := range []string{"g", "j, g", "g having g is null and count(*) > 0", "g having 1 / min(v) <= 0", "g order by g limit 1"} {
		add("select g, sum(i) from batches group by " + tail)
	}
	for _, outer := range []string{"select k from batches", "update batches set i = 4", "delete from batches"} {
		for _, tail := range []string{"g having count(*) > 1", "g", "h order by h desc limit 1"} {
			add(outer + " where k = (select max(k) from batches group by " + tail + ")")
		}
	}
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
	Access     Access
	By         []IndexKeyColumn
	Key        []IndexKeyColumn
	Explicit   int
	HasPrimary bool
}

// PlanGroups chooses the physical access or fits a forced scan to the grouping
// terms. The caller passes a scalar query without ORDER BY unless it has LIMIT.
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
	p := GroupPlan{Key: key, Explicit: len(q.OrderBy)}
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
	if delivered {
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
	Rows                   []GroupRow
	Failure                *Failure
	Groups                 int
	Null, Many, Saved, Cut bool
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
	for _, e := range q.Having {
		switch {
		case e.HasAggregate():
			late = append(late, e)
		case len(expressionNames(e)) != 0:
			early = append(early, e)
		default:
			ok, f, err := groupTest(e, args, "", nil, query)
			if !ok || err != nil {
				result.Failure = f
				return result, err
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
	sizes, err := query("select 2 * count(*) + ("+strings.Join(nulls, " or ")+")"+ranked+" group by _grp order by _grp", bound)
	if err != nil {
		return result, err
	}
	result.Groups = len(sizes)
	list, values := SelectText(&stmt.Select{Table: q.Table, Results: q.Results}, args, "")
	list = strings.TrimSuffix(list, " from "+Quote(q.Table.Value))
	for i, size := range sizes {
		n, err := strconv.Atoi(size)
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
		result.Null = result.Null || n%2 != 0
		result.Many = result.Many || n/2 > 1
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
