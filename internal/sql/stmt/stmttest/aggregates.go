package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The aggregates of the piece of work aggregates: count(*) selects (alone and repeated, with and
// without aliases, over every generated WHERE form including EXISTS; IN and NOT IN are not
// generated yet, as docs/todo/in-list.md records), aggregate misuse faults in WHERE and SET, and
// the refused forms of [AggregateRefused]. Every draw of the generator is from
// [Sequence.rAggregates].

// AggregateRefused are texts that the statement pass refuses for their aggregate, each with the
// name of a table for %[1]v and of a column for %[2]v where the text uses them.
var AggregateRefused = []string{
	"select count(*), * from %[1]v",                                                       // * beside an aggregate
	"select *, count(*) from %[1]v",                                                       // * beside an aggregate
	"select %[2]v, count(*) from %[1]v",                                                   // column beside an aggregate
	"select count(*), %[2]v + 1 from %[1]v",                                               // column beside an aggregate
	"select count(*), 1 from %[1]v",                                                       // value beside an aggregate
	"select 1, count(*) from %[1]v",                                                       // value beside an aggregate
	"select count() from %[1]v",                                                           // count without *
	"select count(%[2]v) from %[1]v",                                                      // count with an argument
	"select count(1) from %[1]v",                                                          // count with an argument
	"select count(distinct %[2]v) from %[1]v",                                             // DISTINCT or ALL
	"select distinct count(*) from %[1]v",                                                 // DISTINCT or ALL
	"select count(*) filter (where %[2]v is not null) from %[1]v",                         // FILTER clause
	"select count(*) over () from %[1]v",                                                  // OVER clause
	"select sum(%[2]v) from %[1]v",                                                        // aggregate other than count(*)
	"select avg(%[2]v) from %[1]v",                                                        // aggregate other than count(*)
	"select min(%[2]v) from %[1]v",                                                        // aggregate other than count(*)
	"select max(%[2]v) from %[1]v",                                                        // aggregate other than count(*)
	"select total(%[2]v) from %[1]v",                                                      // aggregate other than count(*)
	"select group_concat(%[2]v) from %[1]v",                                               // aggregate other than count(*)
	"select count(*) + 1 from %[1]v",                                                      // count(*) as an operand
	"select count(*) = 1 from %[1]v",                                                      // count(*) as an operand
	"select count(*) is null from %[1]v",                                                  // count(*) as an operand
	"select * from %[1]v where exists (select count(*) from %[1]v)",                       // aggregate in a subquery
	"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where count(*) > 0)",      // aggregate in a subquery
	"select * from %[1]v where exists (select * from %[1]v where count(*) > 0)",           // aggregate in a subquery
	"select * from %[1]v where %[2]v = (select count(*) from %[1]v)",                      // result column other than a column or *
	"select count(*)",                                                                     // aggregate without FROM
	"select count(*) from %[1]v order by %[2]v",                                           // ORDER BY with an aggregate
	"select count(*) as n from %[1]v order by n",                                          // ORDER BY with an aggregate
	"select count(*) from %[1]v limit 1",                                                  // LIMIT with an aggregate
	"select count(*) from %[1]v group by %[2]v",                                           // GROUP BY clause
	"select count(*) from %[1]v having count(*) > 0",                                      // HAVING clause
	"insert into %[1]v (%[2]v) values (count(*))",                                         // function call
	"delete from %[1]v returning count(*)",                                                // result column other than a column or *
	"create table %[1]v (%[2]v int primary key default (count(*))) strict, without rowid", // function call
	"select (count(*)) from %[1]v",                                                        // parentheses
}

// countStarNode is the expression tree of count(*) with optional raw function name raw.
func countStarNode(raw string) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: stmt.AggCountStar, Name: stmt.Name{Raw: raw}}
}

// aggregateHooks wrap the hooks of the select list, WHERE, UPDATE, DELETE, and ORDER BY so that
// [Profile.Aggregates] selects in four are count(*) selects over every generated WHERE form
// (including EXISTS; IN and NOT IN are not generated yet), without ORDER BY or LIMIT, and with
// occasional alias-in-WHERE and aggregate-misuse faults.
func (q *Sequence) aggregateHooks() {
	results, where, update, del, order := q.g.Results, q.g.Where, q.g.Update, q.g.Delete, q.g.Order
	q.g.Results = func(table stmt.Name) ([]stmt.ResultColumn, bool) {
		if list := q.aggregateResults(table); list != nil {
			return list, false
		}
		if results != nil {
			return results(table)
		}
		return nil, false
	}
	q.g.Where = func(table stmt.Name) []stmt.Condition {
		cs := where(table)
		if !q.aggregated {
			if q.fault(q.rAggregates, areaAggregates, 24) {
				cs = q.misusedAggregateWhere(q.rAggregates, table, cs, false)
			}
			return cs
		}
		return q.aggregateWhere(table, cs)
	}
	q.g.Update = func(table stmt.Name) ([]stmt.Assignment, []stmt.Condition) {
		set, cs := update(table)
		q.aggregated, q.listed = false, nil
		if q.fault(q.rAggregates, areaAggregates, 24) {
			if q.rAggregates.IntN(2) == 0 && len(set) > 0 {
				set = slices.Clone(set)
				idx := q.rAggregates.IntN(len(set))
				set[idx].Value = stmt.Term{Expression: countStarNode("")}
				if idx < len(q.setEdges) && q.setEdges[idx].Length > 0 {
					q.setEdges[idx] = TextEdge{}
					q.textEdges = nil
					for _, e := range q.setEdges {
						if e.Length > 0 {
							q.wroteEdge(e.Function, e.Length)
						}
					}
					for _, e := range q.whereEdges {
						q.wroteEdge(e.Function, e.Length)
					}
				}
			} else {
				cs = q.misusedAggregateWhere(q.rAggregates, table, cs, false)
			}
		}
		return set, cs
	}
	q.g.Delete = func(table stmt.Name) []stmt.Condition {
		q.aggregated, q.listed = false, nil
		cs := del(table)
		if q.fault(q.rAggregates, areaAggregates, 24) {
			cs = q.misusedAggregateWhere(q.rAggregates, table, cs, false)
		}
		return cs
	}
	if order != nil {
		q.g.Order = func(table stmt.Name) ([]stmt.OrderColumn, stmt.Term) {
			if q.aggregated {
				return nil, stmt.Term{}
			}
			return order(table)
		}
	}
}

// aggregateResults gives the select list of a count(*) select of table for [Profile.Aggregates]
// selects in four, and nil otherwise: one count(*) half the time and two or three half the time,
// each with an alias one time in two.
func (q *Sequence) aggregateResults(table stmt.Name) []stmt.ResultColumn {
	r, p := q.rAggregates, q.profile
	q.aggregated = false
	if r.IntN(4) >= p.Aggregates {
		return nil
	}
	q.aggregated = true
	shape := q.shapeOf(table)
	n := 1
	if r.IntN(2) == 0 {
		n = 2 + r.IntN(2)
	}
	list := make([]stmt.ResultColumn, 0, n)
	for range n {
		rc := stmt.ResultColumn{Value: stmt.Term{Expression: countStarNode("")}}
		if r.IntN(2) == 0 {
			rc.Alias.Raw = q.aggregateAlias(r, shape, list)
		}
		list = append(list, rc)
	}
	q.listed = list
	return list
}

// aggregateAlias draws an alias for a count(*) result column of shape after list: a name over
// [LengthLimit] one time in 48 as a fault, an earlier alias one time in six, a column name of
// shape one time in four, and otherwise one of [aliases].
func (q *Sequence) aggregateAlias(r Rand, shape []stmt.Column, list []stmt.ResultColumn) string {
	switch {
	case q.fault(r, areaAggregates, 48):
		return strings.Repeat("a", LengthLimit+1)
	case r.IntN(6) == 0 && slices.ContainsFunc(list, func(rc stmt.ResultColumn) bool { return rc.Alias.Raw != "" }):
		for {
			if rc := list[r.IntN(len(list))]; rc.Alias.Raw != "" {
				return rc.Alias.Raw
			}
		}
	case r.IntN(4) == 0:
		return q.spell(r, shape[r.IntN(len(shape))].Name.Value)
	}
	return aliases[r.IntN(len(aliases))]
}

// aggregateWhere gives the conditions cs of a count(*) select of table with an EXISTS condition
// one time in five, an alias-in-WHERE fault one time in twelve when an alias is not a column of
// shape, and a misused count(*) fault one time in twenty.
func (q *Sequence) aggregateWhere(table stmt.Name, cs []stmt.Condition) []stmt.Condition {
	r := q.rAggregates
	shape := q.shapeOf(table)
	if r.IntN(5) == 0 {
		c := stmt.Condition{Operator: stmt.OpExists, Value: stmt.Term{Subquery: q.aggregateExists(r, table)}}
		cs = slices.Insert(slices.Clone(cs), r.IntN(len(cs)+1), c)
	}
	for _, rc := range q.listed {
		if rc.Alias.Raw == "" || len(rc.Alias.Raw) > LengthLimit || columnOfShape(shape, nameOf(rc.Alias.Raw, 0).Fold()) != nil || !q.fault(r, areaAggregates, 12) {
			continue
		}
		cs = append(slices.Clone(cs), stmt.Condition{Column: stmt.Name{Raw: rc.Alias.Raw}, Operator: stmt.OpIsNotNull})
		break
	}
	if q.fault(r, areaAggregates, 20) {
		cs = q.misusedAggregateWhere(r, table, cs, true)
	}
	return cs
}

// aggregateExists draws a subquery for EXISTS in the WHERE of a count(*) select of table, using
// only r, and appends it to [Sequence.inner].
func (q *Sequence) aggregateExists(r Rand, table stmt.Name) int {
	name := table
	if table.Raw == "" || r.IntN(2) == 0 {
		name = stmt.Name{Raw: q.tables[r.IntN(len(q.tables))]}
	}
	shape := q.shapeOf(nameOf(name.Raw, 0))
	key := shape[slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })]
	sel := stmt.Select{Table: name}
	if r.IntN(2) == 0 {
		sel.Results = []stmt.ResultColumn{{Star: true}}
	} else {
		sel.Results = []stmt.ResultColumn{{Column: stmt.Name{Raw: q.spell(r, shape[r.IntN(len(shape))].Name.Value)}}}
	}
	switch n := r.IntN(16); {
	case n < 6:
		sel.Where = q.conditions(r, areaAggregates, nameOf(name.Raw, 0))
	case n < 8:
		sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: q.spell(r, key.Name.Value)}, Operator: stmt.OpIsNull}}
	case n < 10:
		c := shape[r.IntN(len(shape))]
		raw := q.spell(r, c.Name.Value)
		class := classOf(&c, nil)
		if class != classInteger && class != classReal {
			class, raw = classInteger, q.spell(r, key.Name.Value)
			if classOf(&key, nil) != classInteger {
				break
			}
		}
		f := q.failing(r, shape, class, raw)
		if f.HasColumn() {
			sel.Where = []stmt.Condition{{Expression: f, Operator: stmt.OpGreater, Value: stmt.Term{Value: q.small(r, class)}}}
		} else {
			sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: raw}, Operator: stmt.OpLess, Value: stmt.Term{Expression: f}}}
		}
	}
	if r.IntN(8) == 0 {
		sel.Limit.Value = stmt.Integer(r.IntN(3))
		sel.OrderBy = []stmt.OrderColumn{{Name: stmt.Name{Raw: q.spell(r, key.Name.Value)}, Descending: r.IntN(2) == 0}}
	}
	q.inner = append(q.inner, sel)
	return len(q.inner)
}

// misusedAggregateWhere appends one or, when aggregated is true and half the time, two differently
// cased count(*) conditions to cs.
func (q *Sequence) misusedAggregateWhere(r Rand, table stmt.Name, cs []stmt.Condition, aggregated bool) []stmt.Condition {
	shape := q.shapeOf(table)
	one := func(raw string) stmt.Condition {
		switch r.IntN(3) {
		case 0:
			return stmt.Condition{Expression: countStarNode(raw), Operator: stmt.OpGreater, Value: stmt.Term{Value: stmt.Integer(0)}}
		case 1:
			return stmt.Condition{Expression: countStarNode(raw), Operator: stmt.OpIsNull}
		}
		col := shape[r.IntN(len(shape))]
		return stmt.Condition{Column: stmt.Name{Raw: q.spell(r, col.Name.Value)}, Operator: stmt.OpEqual, Value: stmt.Term{Expression: countStarNode(raw)}}
	}
	out := slices.Clone(cs)
	if aggregated && r.IntN(2) == 0 {
		return append(out, one("count"), one("COUNT"))
	}
	return append(out, one(""))
}

// IsAggregateRefused reports whether src is an instance of one of the forms in [AggregateRefused],
// with each %[1]v and %[2]v replaced by a SQL identifier (matching wherever a slot repeats).
func IsAggregateRefused(src string) bool {
	return slices.ContainsFunc(AggregateRefused, func(form string) bool {
		return matchRefusedForm(form, src)
	})
}

// matchRefusedForm reports whether src is form with %[1]v and %[2]v each replaced by a single SQL
// identifier, using the same identifier wherever a slot repeats.
func matchRefusedForm(form, src string) bool {
	var slots [2]string
	for form != "" {
		i := strings.IndexByte(form, '%')
		if i < 0 {
			return src == form
		}
		if !strings.HasPrefix(src, form[:i]) {
			return false
		}
		src = src[i:]
		form = form[i:]
		var slot int
		switch {
		case strings.HasPrefix(form, "%[1]v"):
			slot = 0
			form = form[5:]
		case strings.HasPrefix(form, "%[2]v"):
			slot = 1
			form = form[5:]
		default:
			return false
		}
		ident, ok := scanIdentifier(src)
		if !ok {
			return false
		}
		if slots[slot] == "" {
			slots[slot] = ident
		} else if slots[slot] != ident {
			return false
		}
		src = src[len(ident):]
	}
	return src == ""
}

// scanIdentifier reads a leading SQL identifier from s (double-quoted with "" escapes or unquoted
// SQLite identifier bytes) and returns the raw token.
func scanIdentifier(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	if s[0] == '"' {
		for i := 1; i < len(s); i++ {
			if s[i] == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					i++
					continue
				}
				return s[:i+1], i > 1
			}
		}
		return "", false
	}
	isStart := func(b byte) bool {
		return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || b == '_' || b >= 0x80
	}
	if !isStart(s[0]) {
		return "", false
	}
	i := 1
	for i < len(s) && (isStart(s[i]) || '0' <= s[i] && s[i] <= '9' || s[i] == '$') {
		i++
	}
	return s[:i], true
}

// HasAggregateIn reports whether s has an aggregate call anywhere in its WHERE, UPDATE SET, or
// upsert DO UPDATE SET or WHERE.
func HasAggregateIn(s stmt.Statement) bool {
	if s == nil {
		return false
	}
	whereHasAgg := func(cs []stmt.Condition) bool {
		for _, c := range cs {
			if c.Expression.HasAggregate() || c.Value.Expression.HasAggregate() {
				return true
			}
			for _, v := range c.List {
				if v.Expression.HasAggregate() {
					return true
				}
			}
		}
		return false
	}
	setHasAgg := func(set []stmt.Assignment) bool {
		return slices.ContainsFunc(set, func(a stmt.Assignment) bool { return a.Value.Expression.HasAggregate() })
	}
	switch s := s.(type) {
	case *stmt.Select:
		return whereHasAgg(s.Where)
	case *stmt.Update:
		return setHasAgg(s.Set) || whereHasAgg(s.Where)
	case *stmt.Delete:
		return whereHasAgg(s.Where)
	case *stmt.Insert:
		return s.Conflict.Present() && (setHasAgg(s.Conflict.Set) || whereHasAgg(s.Conflict.Where))
	}
	return false
}

// AggregateCountBucket names which of the row-count outcomes a succeeding count(*) query reached
// against a table of total rows: 0 on an empty table, 0 with WHERE filtering all rows, some rows,
// or all rows (split by whether the query has a WHERE).
func AggregateCountBucket(n, total int64, hasWhere bool) string {
	switch {
	case total == 0:
		return "0 rows on an empty table"
	case n == 0:
		return "0 rows with WHERE filtering all rows"
	case n < total:
		return "some rows"
	case hasWhere:
		return "all rows with WHERE"
	default:
		return "all rows without WHERE"
	}
}

// AggregateAccessKind names the access branch that an aggregate query used for [Access].
func AggregateAccessKind(a Access) string {
	switch {
	case a.None:
		return "no-row access"
	case a.Full:
		return "full table scan"
	case a.Get:
		return "primary key get"
	case a.Index == "":
		return "primary key range"
	case len(a.Pins) > 0 && a.Lower == nil && a.Upper == nil:
		return "index equality"
	case a.Lower != nil || a.Upper != nil:
		return "index range"
	default:
		return "index scan"
	}
}
