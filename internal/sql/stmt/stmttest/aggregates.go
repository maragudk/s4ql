package stmttest

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// The aggregates of the piece of work aggregates: count(*), count(x), min(x), max(x), sum(x), and avg(x) selects
// (over columns of every class and generated expressions, constants, and parameters; repeated
// aggregates, expressions over aggregates, and values including EXISTS beside them; over every
// generated WHERE form — IN and NOT IN are not generated yet, as docs/todo/in-list.md records),
// aggregate scalar subqueries in the WHERE of SELECT, UPDATE, and DELETE, rich values for min and
// max, nested and misused aggregate faults, bind-time refusals, and the statement-pass refused
// forms of [AggregateRefused]. Every draw of the generator is from [Sequence.rAggregates].

// AggregateRefused are texts that the statement pass refuses for their aggregate, each with the
// name of a table for %[1]v and of a column for %[2]v where the text uses them. Those with
// count(distinct x) and with count(*) over () run.
var AggregateRefused = []string{
	"select sum(*) from %[1]v",
	"select avg(*) from %[1]v",
	"select sum(distinct %[2]v) from %[1]v",
	"select avg(distinct %[2]v) from %[1]v",
	"select count(*), * from %[1]v",                                                  // * beside an aggregate
	"select *, count(*) from %[1]v",                                                  // * beside an aggregate
	"select %[2]v, count(*) from %[1]v",                                              // column beside an aggregate
	"select count(*), %[2]v + 1 from %[1]v",                                          // column beside an aggregate
	"select min(%[2]v) + %[2]v from %[1]v",                                           // column beside an aggregate
	"select %[2]v = max(%[2]v) from %[1]v",                                           // column beside an aggregate
	"select count() from %[1]v",                                                      // count without *
	"select count(%[2]v, %[2]v) from %[1]v",                                          // wrong number of arguments
	"select count(distinct %[2]v) from %[1]v",                                        // count(distinct x), which runs
	"select distinct count(*) from %[1]v",                                            // DISTINCT with an aggregate
	"select min(all %[2]v) from %[1]v",                                               // ALL in a call
	"select count(*) filter (where %[2]v is not null) from %[1]v",                    // FILTER clause
	"select count(*) over () from %[1]v",                                             // count(*) over (), which runs
	"select total(%[2]v) from %[1]v",                                                 // aggregate other than count, min, max, sum, or avg
	"select group_concat(%[2]v) from %[1]v",                                          // aggregate other than count, min, max, sum, or avg
	"select string_agg(%[2]v, ',') from %[1]v",                                       // aggregate other than count, min, max, sum, or avg
	"select * from %[1]v where exists (select count(*) from %[1]v)",                  // aggregate in a subquery
	"select * from %[1]v where %[2]v = (select %[2]v from %[1]v where count(*) > 0)", // aggregate in a subquery
	"select * from %[1]v where exists (select * from %[1]v where count(*) > 0)",      // aggregate in a subquery
	"select * from %[1]v where (select count(*) from %[1]v) is 0",                    // IS with a value other than NULL
	"select * from %[1]v where %[2]v = (select count(*) from %[1]v order by %[2]v)",  // ORDER BY with an aggregate
	"select * from %[1]v where %[2]v = (select max(%[2]v) from %[1]v limit 1)",       // LIMIT with an aggregate
	"select count(*)", // aggregate without FROM
	"select min(1)",   // aggregate without FROM
	"select max('a')", // aggregate without FROM
	"select count(*) from %[1]v order by %[2]v",                                           // ORDER BY with an aggregate
	"select count(*) as n from %[1]v order by n limit 1",                                  // LIMIT without GROUP BY
	"select count(*) from %[1]v limit 1",                                                  // LIMIT with an aggregate
	"insert into %[1]v (%[2]v) values (count(*))",                                         // aggregate in VALUES
	"delete from %[1]v returning count(*)",                                                // SQLite's misuse of aggregate
	"create table %[1]v (%[2]v int primary key default (count(*))) strict, without rowid", // function call
	"create table %[1]v (%[2]v int primary key default (min(1))) strict, without rowid",   // function other than lower, hex, randomblob, coalesce, ifnull, nullif, iif, and those of date and time
	"select (count(*)) from %[1]v",                                                        // parentheses
	"select min((%[2]v)) from %[1]v",                                                      // parentheses
	"select min(randomblob(4)), min(randomblob(4)) from %[1]v",                            // duplicate aggregate with randomblob
	"select count(randomblob(2)) + count(randomblob(2)) from %[1]v",                       // duplicate aggregate with randomblob
	"select max(hex(randomblob(2))), max(hex(randomblob(2))) from %[1]v",                  // duplicate aggregate with randomblob
	"select min(%[2]v) from %[1]v where count(*) > 0 and max(%[2]v) is not null",          // second aggregate in WHERE
	"select min('a') + 1 from %[1]v",                                                      // text in arithmetic
	"select count(*) || 'a' from %[1]v",                                                   // number in a concatenation
	"select max(x'01') + 1 from %[1]v",                                                    // blob in arithmetic
	"select lower(min(1)) from %[1]v",                                                     // number in a call of lower
	"select randomblob(max(1.5)) from %[1]v",                                              // real as the length of randomblob
	"select count(%[2]v = 1) from %[1]v",                                                  // comparison as an operand
	"select min(exists (select * from %[1]v)) from %[1]v",                                 // EXISTS as an operand
}

// sumSequence puts cancellation, overflow, and opposite signs of zero together.
// A random table rarely keeps all six values between writes. The index reverses
// the key order, so only one of the two scans overflows on i. Reversing r changes
// the low bit of its sum. A missing insert or a rollback changes the case.
func sumSequence(r Rand) []Call {
	if r.IntN(3) != 0 {
		return nil
	}
	calls := []Call{
		{Src: "create table if not exists totals (k int primary key, j int, i int, r real, g int) strict, without rowid", Supported: true},
		{Src: "create index if not exists backwards on totals (g, j)", Supported: true},
	}
	ints := []string{"9223372036854775807", "1", "-1", "null", "null", "null"}
	reals := []string{"-1e100", "-2e10", "1.0", "0.3", "0.1", "1e100"}
	start := r.IntN(len(ints))
	for n := range ints {
		k := (start + n) % len(ints)
		calls = append(calls, Call{Src: fmt.Sprintf("insert into totals values (%d, %d, %s, %s, 1) on conflict (k) do nothing", k, -k, ints[k], reals[k]), Supported: true})
	}
	// Each batch can fill gaps left by a partial setup or a rollback.
	// Repeating the setup leaves existing rows intact.
	setup := Call{Each: true, Statements: len(calls)}
	var text strings.Builder
	for _, call := range calls {
		text.WriteString(call.Src)
		text.WriteString("; ")
		setup.Supports = append(setup.Supports, call.Supported)
	}
	setup.Src = text.String()
	calls = append(calls, setup, setup)
	lists := []string{
		"sum(r), avg(r), avg(i), min(r * 0.0), max(r * 0.0)",
		"sum(i)",
		"sum(r), avg(i), sum(i) - 1, min(r * 0.0), max(r * 0.0) where g = 1",
		"sum(r), avg(r), avg(i) where g = 1 and j <= 0",
		"sum(9223372036854775807)",
		"sum(1e308)",
		"avg(1e308)",
		"sum(i), avg(r) where k < 0",
		"sum(i), avg(r) where k = 1",
		"sum(i), avg(r) where k >= 3",
		"sum(i), avg(r) where k = null",
	}
	shuffle(r, lists)
	for _, list := range lists {
		expr, where, ok := strings.Cut(list, " where ")
		src := "select " + expr + " from totals"
		if ok {
			src += " where " + where
		}
		calls = append(calls, Call{Src: src, Supported: true, Query: true})
	}
	// Revisit both orders after the shuffled queries, giving writes time
	// to commit. Keep the overflowing sum separate from the real result.
	calls = append(calls,
		Call{Src: "select sum(r), avg(r), min(r * 0.0), max(r * 0.0) from totals where k >= 0", Query: true, Supported: true},
		Call{Src: "select sum(i), sum(r) from totals where g = 1 and j <= 0", Query: true, Supported: true},
		Call{Src: "select sum(i) from totals where k >= 0", Query: true, Supported: true},
	)
	for _, prefix := range []string{"select k from totals", "update totals set g = 1", "delete from totals"} {
		for _, fn := range []string{"sum", "avg"} {
			src := prefix + " where r < (select " + fn + "(r) from totals where g = 1)"
			calls = append(calls, Call{Src: src, Query: strings.HasPrefix(src, "select"), Supported: true})
		}
	}
	return calls
}

// aggregateNode builds an aggregate with an optional raw function name.
func aggregateNode(agg stmt.Aggregate, raw string, arg ...stmt.Expression) stmt.Expression {
	return stmt.Expression{Kind: stmt.ExprAggregate, Aggregate: agg, Name: stmt.Name{Raw: raw}, Operands: arg}
}

// countStarNode is the expression tree of count(*) with optional raw function name raw.
func countStarNode(raw string) stmt.Expression {
	return aggregateNode(stmt.AggCountStar, raw)
}

// aggTerm tracks a generated aggregate expression along with its class and whether it calls
// randomblob, so outer expressions over aggregates stay type-consistent and never accidentally
// duplicate an aggregate with randomblob.
type aggTerm struct {
	expr   stmt.Expression
	class  string
	random bool
}

// aggregateInsertValue draws a value of column c's type tailored for min and max: NULL (for
// nullable columns), ties, negative numbers, extreme 64-bit integers, integers beyond 2^53 beside
// reals, 0.0, empty text and blobs, text differing only in case or after a common prefix, and
// shorter-but-lexicographically-greater text and blobs.
func (q *Sequence) aggregateInsertValue(r Rand, c stmt.Column) stmt.Value {
	if !c.PrimaryKey && !c.NotNull && r.IntN(5) < 2 {
		return stmt.Null{}
	}
	switch c.Type {
	case stmt.TypeInt, stmt.TypeInteger:
		ints := []int64{
			0, 1, -1, 2, -2, 10, -10, 100, -100,
			math.MinInt64, math.MinInt64 + 1, math.MaxInt64 - 1, math.MaxInt64,
			9007199254740992, 9007199254740993, 9007199254740994, -9007199254740993,
		}
		return stmt.Integer(ints[r.IntN(len(ints))])
	case stmt.TypeReal:
		reals := []float64{
			0.0, math.Copysign(0, -1), 1.0, -1.0, 1.5, -1.5, 10.5, -10.5,
			9007199254740992.0, 9007199254740994.0, -9007199254740992.0,
			1e-308, -1e-308, 1e308, -1e308,
		}
		return stmt.Real(reals[r.IntN(len(reals))])
	case stmt.TypeText:
		texts := []string{
			"", "a", "A", "b", "B", "aa", "aA", "Aa", "AA", "ab", "aB", "ba",
			"prefix_a", "prefix_A", "prefix_b", "prefix_aa", "é", "É", "été", "ÉTÉ",
		}
		return stmt.Text(texts[r.IntN(len(texts))])
	case stmt.TypeBlob:
		blobs := [][]byte{
			{}, {0x00}, {0x00, 0x00}, {0x01}, {0x01, 0x00}, {0x01, 0xff},
			{0x02}, {0x02, 0x00}, {0xff}, {0xfe, 0xff},
		}
		return stmt.Blob(slices.Clone(blobs[r.IntN(len(blobs))]))
	}
	return q.valueOf(r, c.Type)
}

// rebuildTextEdges recomputes [Sequence.textEdges] from [Sequence.setEdges] and
// [Sequence.whereEdges] after a hook replaces a SET assignment or a WHERE slice.
func (q *Sequence) rebuildTextEdges() {
	q.textEdges = nil
	for _, e := range q.setEdges {
		if e.Length > 0 {
			q.wroteEdge(e.Function, e.Length)
		}
	}
	for _, e := range q.whereEdges {
		if e.Length > 0 {
			q.wroteEdge(e.Function, e.Length)
		}
	}
}

// aggregateHooks wrap the hooks of the select list, WHERE, UPDATE, DELETE, and ORDER BY so that
// [Profile.Aggregates] selects in four are aggregate selects over every generated WHERE form
// (including EXISTS and aggregate scalar subqueries; IN and NOT IN are not generated yet), without
// ORDER BY or LIMIT, non-aggregate SELECT, UPDATE, and DELETE also receive aggregate scalar
// subqueries in WHERE, and occasional alias-in-WHERE, nested, and aggregate-misuse faults appear.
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
			if q.rAggregates.IntN(3) == 0 {
				cs = q.withAggregateSubquery(q.rAggregates, table, cs, false)
			}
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
		if q.rAggregates.IntN(3) == 0 {
			cs = q.withAggregateSubquery(q.rAggregates, table, cs, true)
		}
		if q.fault(q.rAggregates, areaAggregates, 24) {
			if q.rAggregates.IntN(2) == 0 && len(set) > 0 {
				set = slices.Clone(set)
				idx := q.rAggregates.IntN(len(set))
				set[idx].Value = stmt.Term{Expression: q.misusedAggregateExpr(q.rAggregates, q.shapeOf(table), "")}
				if idx < len(q.setEdges) && q.setEdges[idx].Length > 0 {
					q.setEdges[idx] = TextEdge{}
					q.rebuildTextEdges()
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
		if q.rAggregates.IntN(3) == 0 {
			cs = q.withAggregateSubquery(q.rAggregates, table, cs, true)
		}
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

// aggregateResults gives the select list of an aggregate select of table for [Profile.Aggregates]
// selects in four, and nil otherwise: one to four result columns combining count(*), count(x),
// min(x), max(x), sum(x), avg(x), repeated aggregates, expressions over aggregates, values (and EXISTS) beside
// them, and occasional nested-aggregate or bind-time refusal faults.
func (q *Sequence) aggregateResults(table stmt.Name) []stmt.ResultColumn {
	r, p := q.rAggregates, q.profile
	q.aggregated = false
	if r.IntN(4) >= p.Aggregates {
		return nil
	}
	q.aggregated = true
	shape := q.shapeOf(table)
	n := 1
	if r.IntN(3) != 0 {
		n = 2 + r.IntN(3)
	}
	list := make([]stmt.ResultColumn, 0, n)
	var terms []aggTerm
	hasRandom := false
	mustAgg := r.IntN(n)
	for i := range n {
		var term stmt.Term
		switch k := r.IntN(16); {
		case i != mustAgg && k < 3:
			// A value without a bare column beside an aggregate (literal/?, constant expression, or EXISTS).
			term = q.besideAggregateValue(r, table)
		case len(terms) > 0 && k < 5 && slices.ContainsFunc(terms, func(t aggTerm) bool { return !t.random }):
			// Repeat an earlier non-randomblob aggregate directly or inside an outer expression.
			var prev aggTerm
			for {
				if t := terms[r.IntN(len(terms))]; !t.random {
					prev = t
					break
				}
			}
			if r.IntN(2) == 0 {
				term = stmt.Term{Expression: prev.expr}
			} else {
				term = stmt.Term{Expression: q.exprOverAggregates(r, table, shape, prev, terms)}
			}
		case k < 10:
			// A plain aggregate: count(*), count(x), min(x), max(x), sum(x), or avg(x).
			t := q.singleAggregate(r, table, shape, true, !hasRandom)
			hasRandom = hasRandom || t.random
			terms = append(terms, t)
			term = stmt.Term{Expression: t.expr}
		default:
			// An expression over one or more aggregates (arithmetic, text, comparison, IS NULL, randomblob).
			base := q.singleAggregate(r, table, shape, false, !hasRandom)
			hasRandom = hasRandom || base.random
			terms = append(terms, base)
			term = stmt.Term{Expression: q.exprOverAggregates(r, table, shape, base, terms)}
		}
		rc := stmt.ResultColumn{Value: term}
		if r.IntN(2) == 0 {
			rc.Alias.Raw = q.aggregateAlias(r, shape, list)
		}
		list = append(list, rc)
	}
	q.listed = list
	return list
}

// singleAggregate builds one count(*), count(x), min(x), max(x), sum(x), or avg(x) expression over table's shape.
// When allowFault is true, it occasionally draws a nested aggregate or a missing column.
// When allowRandom is false, randomblob arguments are avoided so a
// select list does not accidentally duplicate an aggregate with randomblob.
func (q *Sequence) singleAggregate(r Rand, table stmt.Name, shape []stmt.Column, allowFault, allowRandom bool) aggTerm {
	if allowFault && q.fault(r, areaAggregates, 36) {
		// Nested aggregate: SQLite prepare-time `misuse of aggregate function <Name>()`.
		outer := []stmt.Aggregate{stmt.AggCount, stmt.AggMin, stmt.AggMax, stmt.AggSum, stmt.AggAvg}[r.IntN(5)]
		inner := q.misusedAggregateExpr(r, shape, "")
		class := classInteger
		if outer == stmt.AggAvg {
			class = classReal
		}
		return aggTerm{expr: aggregateNode(outer, "", inner), class: class}
	}
	agg := []stmt.Aggregate{stmt.AggCountStar, stmt.AggCount, stmt.AggMin, stmt.AggMax, stmt.AggSum, stmt.AggAvg}[r.IntN(6)]
	if agg == stmt.AggCountStar {
		return aggTerm{expr: countStarNode(""), class: classInteger}
	}
	arg, class, random := q.aggregateArg(r, table, shape, agg, allowFault, allowRandom)
	outClass := class
	switch agg {
	case stmt.AggCount:
		outClass = classInteger
	case stmt.AggAvg:
		outClass = classReal
	}
	return aggTerm{expr: aggregateNode(agg, "", arg), class: outClass, random: random}
}

// aggregateArg builds the argument expression of count(x), min(x), max(x), sum(x), or avg(x) over table's shape,
// returning the expression, its class, and whether it calls randomblob.
func (q *Sequence) aggregateArg(r Rand, table stmt.Name, shape []stmt.Column, agg stmt.Aggregate, allowFault, allowRandom bool) (stmt.Expression, string, bool) {
	if allowFault && q.fault(r, areaAggregates, 48) {
		return columnNode(q.missing(r, shape)), classInteger, false
	}
	if agg == stmt.AggSum || agg == stmt.AggAvg {
		// Long text and blobs force a parameter, so the refusal comes at binding.
		numeric := append(q.columnsOf(shape, classInteger), q.columnsOf(shape, classReal)...)
		switch k := r.IntN(12); {
		case k < 6 && len(numeric) > 0:
			c := numeric[r.IntN(len(numeric))]
			return columnNode(q.spell(r, c.Name.Value)), classOf(&c, nil), false
		case k < 9:
			return q.aggregateArithArg(r, table, shape, agg, allowFault)
		case k == 9:
			return valueNode(stmt.Null{}), "null", false
		case k == 10 && allowFault:
			v := []stmt.Value{stmt.Text(strings.Repeat("a", 41)), stmt.Blob(make([]byte, 21)), stmt.Text("abc"), stmt.Blob{1}}[r.IntN(4)]
			return valueNode(v), classInteger, false
		default:
			typ := []stmt.Type{stmt.TypeInteger, stmt.TypeReal}[r.IntN(2)]
			v := q.aggregateInsertValue(r, stmt.Column{Type: typ, PrimaryKey: true})
			return valueNode(v), classOf(nil, v), false
		}
	}
	n := 16
	if !allowRandom {
		n = 15
	}
	switch k := r.IntN(n); {
	case k < 7:
		// A bare column of any class of shape, preferring nullable columns half the time so
		// count(x), min(x), and max(x) regularly see NULL alongside non-NULL values.
		var nullable []stmt.Column
		for _, c := range shape {
			if !c.PrimaryKey && !c.NotNull {
				nullable = append(nullable, c)
			}
		}
		var c stmt.Column
		if len(nullable) > 0 && r.IntN(2) == 0 {
			c = nullable[r.IntN(len(nullable))]
		} else {
			c = shape[r.IntN(len(shape))]
		}
		return columnNode(q.spell(r, c.Name.Value)), classOf(&c, nil), false
	case k < 10:
		// A constant literal or parameter of any type (including NULL, 0.0, extreme ints, case/prefix text, blobs).
		if r.IntN(3) == 0 {
			return valueNode(stmt.Null{}), "null", false
		}
		typ := Types[1+r.IntN(len(Types)-1)]
		v := q.aggregateInsertValue(r, stmt.Column{Type: typ, PrimaryKey: true})
		return valueNode(v), ArgumentClass(Argument(v)), false
	case k < 13:
		// An arithmetic expression (column or constant, occasionally failing with overflow/div0/non-finite).
		return q.aggregateArithArg(r, table, shape, agg, allowFault)
	case k < 15:
		// A text expression (lower, ||, hex, or near-limit concat/hex for ErrTooLong).
		return q.aggregateTextArg(r, shape)
	default:
		// randomblob (valid small length, failing length <= 0 or NULL via ?, or near-limit length).
		return q.aggregateRandomArg(r, shape)
	}
}

// aggregateArithArg builds an arithmetic argument for count(x), min(x), max(x), sum(x), or avg(x).
func (q *Sequence) aggregateArithArg(r Rand, table stmt.Name, shape []stmt.Column, agg stmt.Aggregate, allowFault bool) (stmt.Expression, string, bool) {
	ints := q.columnsOf(shape, classInteger)
	reals := q.columnsOf(shape, classReal)
	if (agg == stmt.AggMin || agg == stmt.AggMax) && len(reals) > 0 && r.IntN(2) == 0 {
		// A real expression with a column in min or max.
		c := reals[r.IntN(len(reals))]
		x := columnNode(q.spell(r, c.Name.Value))
		return operatorNode(stmt.ExprMultiply, x, valueNode(stmt.Real(0))), classReal, false
	}
	if len(reals) > 0 && r.IntN(3) == 0 {
		c := reals[r.IntN(len(reals))]
		raw := q.spell(r, c.Name.Value)
		if r.IntN(3) == 0 {
			return q.failing(r, shape, classReal, raw), classReal, false
		}
		return operatorNode(stmt.ExprAdd, columnNode(raw), valueNode(stmt.Real(1.5))), classReal, false
	}
	if len(ints) > 0 && r.IntN(4) != 0 {
		c := ints[r.IntN(len(ints))]
		raw := q.spell(r, c.Name.Value)
		x := columnNode(raw)
		switch r.IntN(6) {
		case 0:
			return q.failing(r, shape, classInteger, raw), classInteger, false
		case 1:
			if e, ok := q.divisionAtRow(r, table, c); ok {
				return e, classInteger, false
			}
			return operatorNode(stmt.ExprAdd, x, valueNode(stmt.Integer(1))), classInteger, false
		case 2:
			return operatorNode(stmt.ExprNegate, x), classInteger, false
		case 3:
			return operatorNode(stmt.ExprAdd, x, valueNode(q.small(r, classInteger))), classInteger, false
		case 4:
			return operatorNode(stmt.ExprSubtract, x, valueNode(q.small(r, classInteger))), classInteger, false
		default:
			return operatorNode(stmt.ExprMultiply, x, valueNode(stmt.Integer(2))), classInteger, false
		}
	}
	// Constant arithmetic expression.
	class := []string{classInteger, classReal}[r.IntN(2)]
	if r.IntN(4) == 0 {
		return q.failingConstant(r, class), class, false
	}
	if class == classReal && r.IntN(3) == 0 {
		return operatorNode(stmt.ExprMultiply, valueNode(stmt.Real(0.0)), valueNode(stmt.Integer(-1))), classReal, false
	}
	return q.constantOf(r, q.small(r, class), class), class, false
}

// aggregateTextArg builds a text expression argument (lower, ||, hex, or near-limit concat/hex)
// without recording into [Sequence.textEdges].
func (q *Sequence) aggregateTextArg(r Rand, shape []stmt.Column) (stmt.Expression, string, bool) {
	texts := q.columnsOf(shape, classText)
	blobs := q.columnsOf(shape, classBlob)
	piece := valueNode(stmt.Text([]string{"a", "A", "_x", "é", ""}[r.IntN(5)]))
	switch {
	case len(blobs) > 0 && r.IntN(4) == 0:
		c := blobs[r.IntN(len(blobs))]
		return hexNode(columnNode(q.spell(r, c.Name.Value))), classText, false
	case len(texts) > 0 && r.IntN(4) != 0:
		c := texts[r.IntN(len(texts))]
		x := columnNode(q.spell(r, c.Name.Value))
		switch r.IntN(5) {
		case 0:
			return lowerNode(x), classText, false
		case 1:
			return concatNode(x, piece), classText, false
		case 2:
			return concatNode(piece, lowerNode(x)), classText, false
		case 3:
			return hexNode(x), classText, false
		default:
			// Near LengthLimit concatenation to exercise ErrTooLong in an aggregate argument.
			return concatNode(x, valueNode(stmt.Text(strings.Repeat("z", LengthLimit)))), classText, false
		}
	}
	if r.IntN(2) == 0 {
		return lowerNode(piece), classText, false
	}
	return concatNode(piece, valueNode(stmt.Text("B"))), classText, false
}

// aggregateRandomArg builds a safe randomblob expression for an aggregate argument, never using a
// column value as a raw length so neither SQLite nor s4ql allocates an unbounded blob.
func (q *Sequence) aggregateRandomArg(r Rand, shape []stmt.Column) (stmt.Expression, string, bool) {
	var length stmt.Expression
	switch r.IntN(5) {
	case 0, 1:
		length = integerNode([]int64{1, 2, 4, 8}[r.IntN(4)])
	case 2:
		// Zero or negative length expression: fails with ErrRandomLength.
		n := int64(1 + r.IntN(3))
		length = operatorNode(stmt.ExprSubtract, integerNode(n), integerNode(n+int64(r.IntN(2))))
	case 3:
		// Per-row zero length when an integer column exists: fails with ErrRandomLength only when a row passes.
		if ints := q.columnsOf(shape, classInteger); len(ints) > 0 {
			col := columnNode(q.spell(r, ints[r.IntN(len(ints))].Name.Value))
			length = operatorNode(stmt.ExprSubtract, col, col)
		} else {
			length = valueNode(stmt.Null{})
		}
	default:
		// Near LengthLimit.
		length = integerNode(int64(LengthLimit + r.IntN(2)))
	}
	if r.IntN(3) == 0 {
		return hexNode(randomblobNode(length)), classText, true
	}
	return randomblobNode(length), classBlob, true
}

// exprOverAggregates builds an outer select-list expression over base (and optionally a second
// aggregate or an earlier term in prev), covering arithmetic, text, randomblob, comparisons,
// IS NULL / IS NOT NULL, evaluation errors over aggregate results, and occasional bind-time type
// refusals.
func (q *Sequence) exprOverAggregates(r Rand, table stmt.Name, shape []stmt.Column, base aggTerm, prev []aggTerm) stmt.Expression {
	// Occasional type refusal over a bare-column min/max aggregate whose declared column type is
	// checked against the outer operator once bound against the table schema.
	if (base.expr.Aggregate == stmt.AggMin || base.expr.Aggregate == stmt.AggMax) && len(base.expr.Operands) == 1 && base.expr.Operands[0].Kind == stmt.ExprColumn && q.fault(r, areaAggregates, 16) {
		switch base.class {
		case classText:
			return operatorNode(stmt.ExprAdd, base.expr, valueNode(stmt.Integer(1)))
		case classBlob:
			if r.IntN(2) == 0 {
				return operatorNode(stmt.ExprAdd, base.expr, valueNode(stmt.Integer(1)))
			}
			return lowerNode(base.expr)
		case classInteger:
			if r.IntN(2) == 0 {
				return concatNode(base.expr, valueNode(stmt.Text("x")))
			}
			return hexNode(base.expr)
		case classReal:
			if r.IntN(2) == 0 {
				return randomblobNode(base.expr)
			}
			return stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpEqual, Operands: []stmt.Expression{base.expr, countStarNode("")}}
		}
	}

	// IS NULL / IS NOT NULL over any aggregate.
	if r.IntN(7) == 0 {
		op := []stmt.Operator{stmt.OpIsNull, stmt.OpIsNotNull}[r.IntN(2)]
		return stmt.Expression{Kind: stmt.ExprIsNull, Operator: op, Operands: []stmt.Expression{base.expr}}
	}

	// Find or create a second aggregate of the same class (never duplicating randomblob).
	second := func(wantClass string) stmt.Expression {
		for _, t := range prev {
			if t.class == wantClass && !t.random && r.IntN(2) == 0 {
				return t.expr
			}
		}
		if wantClass == classInteger && r.IntN(2) == 0 {
			return countStarNode("")
		}
		if cols := q.columnsOf(shape, wantClass); len(cols) > 0 {
			c := cols[r.IntN(len(cols))]
			agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
			if wantClass == classInteger && r.IntN(3) == 0 {
				agg = stmt.AggCount
			}
			return aggregateNode(agg, "", columnNode(q.spell(r, c.Name.Value)))
		}
		if wantClass == classInteger {
			return countStarNode("")
		}
		return valueNode(q.aggregateInsertValue(r, stmt.Column{Type: typeOfClass(wantClass), PrimaryKey: true}))
	}

	switch base.class {
	case classInteger:
		switch r.IntN(9) {
		case 0:
			return operatorNode(stmt.ExprAdd, base.expr, valueNode(stmt.Integer(1)))
		case 1:
			return operatorNode(stmt.ExprSubtract, second(classInteger), base.expr)
		case 2:
			return operatorNode(stmt.ExprNegate, base.expr)
		case 3:
			// Division by aggregate result: divides by zero when count is 0 or min/max is 0.
			return operatorNode(stmt.ExprDivide, valueNode(stmt.Integer(10)), base.expr)
		case 4:
			// Overflow when max(i) == MaxInt64 or addend pushes past 64 bits.
			return operatorNode(stmt.ExprAdd, base.expr, valueNode(stmt.Integer(math.MaxInt64)))
		case 5:
			// Comparison between two integer aggregates or against a literal.
			op := comparisons[r.IntN(len(comparisons))]
			rhs := second(classInteger)
			if r.IntN(2) == 0 {
				rhs = valueNode(stmt.Integer(int64(r.IntN(4))))
			}
			return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{base.expr, rhs}}
		case 6:
			// randomblob over a bounded aggregate (count(*) is small in generated tables; 0 triggers ErrRandomLength).
			if base.expr.Aggregate == stmt.AggCountStar || base.expr.Aggregate == stmt.AggCount {
				return randomblobNode(base.expr)
			}
			return operatorNode(stmt.ExprMultiply, base.expr, valueNode(stmt.Integer(2)))
		case 7:
			return operatorNode(stmt.ExprSubtract, countStarNode(""), base.expr)
		default:
			return operatorNode(stmt.ExprAdd, base.expr, second(classInteger))
		}
	case classReal:
		switch r.IntN(5) {
		case 0:
			return operatorNode(stmt.ExprAdd, base.expr, valueNode(stmt.Real(1.5)))
		case 1:
			return operatorNode(stmt.ExprNegate, base.expr)
		case 2:
			// Non-finite when max(r) == 1e308 or -1e308.
			return operatorNode(stmt.ExprMultiply, base.expr, valueNode(stmt.Real(10.0)))
		case 3:
			// Division by zero when min(r)/max(r) == 0.0.
			return operatorNode(stmt.ExprDivide, valueNode(stmt.Real(1.0)), base.expr)
		default:
			op := comparisons[r.IntN(len(comparisons))]
			return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{base.expr, second(classReal)}}
		}
	case classText:
		switch r.IntN(6) {
		case 0:
			return lowerNode(base.expr)
		case 1:
			return concatNode(base.expr, valueNode(stmt.Text("_end")))
		case 2:
			return concatNode(base.expr, second(classText))
		case 3:
			return hexNode(base.expr)
		case 4:
			// Exceeds LengthLimit when base is non-NULL.
			return concatNode(base.expr, valueNode(stmt.Text(strings.Repeat("z", LengthLimit))))
		default:
			op := comparisons[r.IntN(len(comparisons))]
			return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{base.expr, second(classText)}}
		}
	case classBlob:
		if r.IntN(2) == 0 {
			return hexNode(base.expr)
		}
		op := comparisons[r.IntN(len(comparisons))]
		return stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{base.expr, second(classBlob)}}
	default:
		// NULL-typed aggregate (min(null) / max(null)).
		op := []stmt.Operator{stmt.OpIsNull, stmt.OpIsNotNull}[r.IntN(2)]
		return stmt.Expression{Kind: stmt.ExprIsNull, Operator: op, Operands: []stmt.Expression{base.expr}}
	}
}

// typeOfClass maps a class string to its [stmt.Type].
func typeOfClass(class string) stmt.Type {
	switch class {
	case classReal:
		return stmt.TypeReal
	case classText:
		return stmt.TypeText
	case classBlob:
		return stmt.TypeBlob
	default:
		return stmt.TypeInteger
	}
}

// besideAggregateValue draws a non-column value that may stand beside an aggregate in a select
// list: a literal or ?, constant arithmetic, constant text or randomblob, a comparison or IS NULL
// of constants, or a select-list EXISTS subquery.
func (q *Sequence) besideAggregateValue(r Rand, table stmt.Name) stmt.Term {
	switch r.IntN(6) {
	case 0:
		if r.IntN(4) == 0 {
			return stmt.Term{Value: stmt.Null{}}
		}
		typ := Types[1+r.IntN(len(Types)-1)]
		return stmt.Term{Value: q.aggregateInsertValue(r, stmt.Column{Type: typ, PrimaryKey: true})}
	case 1:
		class := []string{classInteger, classReal}[r.IntN(2)]
		if r.IntN(5) == 0 {
			return stmt.Term{Expression: q.failingConstant(r, class)}
		}
		return stmt.Term{Expression: q.constantOf(r, q.small(r, class), class)}
	case 2:
		if r.IntN(3) == 0 {
			return stmt.Term{Expression: randomblobNode(integerNode(int64(1 + r.IntN(4))))}
		}
		return stmt.Term{Expression: concatNode(valueNode(stmt.Text("tag_")), lowerNode(valueNode(stmt.Text("AB"))))}
	case 3:
		op := comparisons[r.IntN(len(comparisons))]
		return stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprCompare, Operator: op, Operands: []stmt.Expression{
			valueNode(stmt.Integer(int64(r.IntN(3)))), valueNode(stmt.Integer(int64(r.IntN(3)))),
		}}}
	case 4:
		op := []stmt.Operator{stmt.OpIsNull, stmt.OpIsNotNull}[r.IntN(2)]
		return stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprIsNull, Operator: op, Operands: []stmt.Expression{valueNode(stmt.Null{})}}}
	default:
		return stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprExists, Subquery: q.aggregateExists(r, table)}}
	}
}

// aggregateAlias draws an alias for an aggregate result column of shape after list: a name over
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

// aggregateWhere gives the conditions cs of an aggregate select of table with an EXISTS condition
// one time in five, an aggregate scalar subquery one time in four, an alias-in-WHERE or aliased
// aggregate misuse fault one time in twelve when an alias is not a column of shape, and a misused
// aggregate fault one time in twenty.
func (q *Sequence) aggregateWhere(table stmt.Name, cs []stmt.Condition) []stmt.Condition {
	r := q.rAggregates
	shape := q.shapeOf(table)
	if len(cs) > 0 && r.IntN(4) == 0 {
		cs = nil
		q.whereEdges = nil
		q.rebuildTextEdges()
	}
	if r.IntN(6) == 0 && (len(cs) > 0 || r.IntN(2) == 0) {
		c := stmt.Condition{Operator: stmt.OpExists, Value: stmt.Term{Subquery: q.aggregateExists(r, table)}}
		cs = slices.Insert(slices.Clone(cs), r.IntN(len(cs)+1), c)
	}
	if r.IntN(5) == 0 && (len(cs) > 0 || r.IntN(2) == 0) {
		cs = q.withAggregateSubquery(r, table, cs, false)
	}
	addedWhereAgg := false
	for _, rc := range q.listed {
		if rc.Alias.Raw == "" || len(rc.Alias.Raw) > LengthLimit || columnOfShape(shape, nameOf(rc.Alias.Raw, 0).Fold()) != nil || !q.fault(r, areaAggregates, 12) {
			continue
		}
		if rc.Value.Expression.HasAggregate() && r.IntN(3) == 0 {
			// Referencing an aggregate alias inside an aggregate in WHERE gives SQLite's
			// `misuse of aliased aggregate <alias>`.
			cs = append(slices.Clone(cs), stmt.Condition{
				Expression: aggregateNode(stmt.AggMin, "", columnNode(rc.Alias.Raw)),
				Operator:   stmt.OpIsNotNull,
			})
			addedWhereAgg = true
		} else {
			cs = append(slices.Clone(cs), stmt.Condition{Column: stmt.Name{Raw: rc.Alias.Raw}, Operator: stmt.OpIsNotNull})
		}
		break
	}
	if !addedWhereAgg && q.fault(r, areaAggregates, 20) {
		cs = q.misusedAggregateWhere(r, table, cs, true)
	}
	return cs
}

// withAggregateSubquery adds an aggregate scalar subquery comparison to cs for table (replacing cs
// half the time so the outer query can use an index on the compared column). When isWrite is true,
// the statement is an UPDATE or DELETE.
func (q *Sequence) withAggregateSubquery(r Rand, table stmt.Name, cs []stmt.Condition, isWrite bool) []stmt.Condition {
	shape := q.shapeOf(table)
	// Prefer the leading column of a live index on table (or the primary key) so the outer access
	// uses that index.
	var col stmt.Column
	indexed := q.indexed[table.Fold()]
	switch {
	case len(indexed) > 0 && r.IntN(4) != 0:
		ix := indexed[r.IntN(len(indexed))]
		if c := columnOfShape(shape, ix.columns[0].Name.Fold()); c != nil {
			col = *c
		} else {
			col = shape[r.IntN(len(shape))]
		}
	case r.IntN(2) == 0:
		col = shape[slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })]
	default:
		col = shape[r.IntN(len(shape))]
	}

	cond := q.aggregateSubqueryCondition(r, table, shape, col)

	// Occasionally add a second offending subquery to exercise `competing subquery errors in WHERE`.
	if q.fault(r, areaAggregates, 28) {
		c1 := q.misusedAggSubqueryCondition(r, table, shape, col)
		var c2 stmt.Condition
		if isWrite && r.IntN(2) == 0 {
			// Competing aggregate misuse and wide * subquery on UPDATE/DELETE.
			c2 = q.wideStarCondition(r, table, shape, col)
		} else {
			c2 = q.misusedAggSubqueryCondition(r, table, shape, col)
		}
		q.whereEdges = nil
		q.rebuildTextEdges()
		return []stmt.Condition{c1, c2}
	}

	// Half the time use the subquery condition alone so a prior PK pin does not shadow an index access.
	if len(cs) == 0 || r.IntN(2) == 0 {
		q.whereEdges = nil
		q.rebuildTextEdges()
		return []stmt.Condition{cond}
	}
	return slices.Insert(slices.Clone(cs), r.IntN(len(cs)+1), cond)
}

// aggregateSubqueryCondition builds `col <op> (select <aggExpr> from <inner> [where ...])` (or
// value-first) for outer column col of table.
func (q *Sequence) aggregateSubqueryCondition(r Rand, table stmt.Name, outerShape []stmt.Column, col stmt.Column) stmt.Condition {
	innerName := table
	if r.IntN(2) == 0 {
		innerName = stmt.Name{Raw: q.tables[r.IntN(len(q.tables))]}
	}
	innerShape := q.shapeOf(nameOf(innerName.Raw, 0))
	innerKey := innerShape[slices.IndexFunc(innerShape, func(c stmt.Column) bool { return c.PrimaryKey })]
	wantClass := classOf(&col, nil)

	// Occasional type mismatch fault against the outer column.
	if q.fault(r, areaAggregates, 12) {
		others := []string{classInteger, classReal, classText, classBlob}
		others = slices.DeleteFunc(others, func(c string) bool { return c == wantClass })
		wantClass = others[r.IntN(len(others))]
	}

	resExpr := q.subqueryAggregateExpr(r, innerName, outerShape, innerShape, wantClass)
	rc := stmt.ResultColumn{Value: stmt.Term{Expression: resExpr}}
	if r.IntN(4) == 0 {
		rc.Alias.Raw = q.aggregateAlias(r, innerShape, nil)
	}
	sel := stmt.Select{Table: innerName, Results: []stmt.ResultColumn{rc}}

	switch n := r.IntN(16); {
	case n < 5:
		// No WHERE: aggregates all rows of innerName.
	case n < 10:
		sel.Where = q.conditions(r, areaAggregates, nameOf(innerName.Raw, 0))
	case n < 13:
		// Guaranteed empty inner result: count gives 0, min/max gives NULL.
		sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: q.spell(r, innerKey.Name.Value)}, Operator: stmt.OpIsNull}}
	case n == 13 && rc.Alias.Raw != "" && len(rc.Alias.Raw) <= LengthLimit && columnOfShape(innerShape, nameOf(rc.Alias.Raw, 0).Fold()) == nil && q.fault(r, areaAggregates, 2):
		// Inner alias in WHERE (refused by s4ql) or aliased aggregate misuse.
		if r.IntN(2) == 0 {
			sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: rc.Alias.Raw}, Operator: stmt.OpIsNotNull}}
		} else {
			sel.Where = []stmt.Condition{{Expression: aggregateNode(stmt.AggMin, "", columnNode(rc.Alias.Raw)), Operator: stmt.OpIsNotNull}}
		}
	case n == 14 && q.fault(r, areaAggregates, 3):
		// Inner aggregate misuse in WHERE: SQLite `misuse of aggregate: <Name>()`.
		sel.Where = []stmt.Condition{{Expression: q.misusedAggregateExpr(r, innerShape, ""), Operator: stmt.OpIsNotNull}}
	default:
		// Occasional inner evaluation error in WHERE.
		c := innerShape[r.IntN(len(innerShape))]
		raw := q.spell(r, c.Name.Value)
		class := classOf(&c, nil)
		if class == classInteger || class == classReal {
			f := q.failing(r, innerShape, class, raw)
			if f.HasColumn() {
				sel.Where = []stmt.Condition{{Expression: f, Operator: stmt.OpGreater, Value: stmt.Term{Value: q.small(r, class)}}}
			} else {
				sel.Where = []stmt.Condition{{Column: stmt.Name{Raw: raw}, Operator: stmt.OpLess, Value: stmt.Term{Expression: f}}}
			}
		}
	}

	q.inner = append(q.inner, sel)
	// Weight =, <=, >= well so outer index/PK lookup and range accesses fire often.
	ops := []stmt.Operator{stmt.OpEqual, stmt.OpEqual, stmt.OpLessOrEqual, stmt.OpGreaterOrEqual, stmt.OpLess, stmt.OpGreater, stmt.OpNotEqual}
	return stmt.Condition{
		Column:     stmt.Name{Raw: q.spell(r, col.Name.Value)},
		Operator:   ops[r.IntN(len(ops))],
		Value:      stmt.Term{Subquery: len(q.inner)},
		ValueFirst: r.IntN(3) == 0,
	}
}

// subqueryAggregateExpr builds a single aggregate result expression of class wantClass for an
// aggregate scalar subquery over innerShape, occasionally drawing a correlated outer column, a
// nested aggregate, a real expression in min/max, or an expression over aggregates.
func (q *Sequence) subqueryAggregateExpr(r Rand, innerName stmt.Name, outerShape, innerShape []stmt.Column, wantClass string) stmt.Expression {
	// Occasional correlated column fault: outer column not in innerShape.
	if q.fault(r, areaAggregates, 16) {
		var correlated []stmt.Column
		for _, oc := range outerShape {
			if columnOfShape(innerShape, oc.Name.Fold()) == nil {
				correlated = append(correlated, oc)
			}
		}
		if len(correlated) > 0 {
			oc := correlated[r.IntN(len(correlated))]
			agg := []stmt.Aggregate{stmt.AggCount, stmt.AggMin, stmt.AggMax, stmt.AggSum, stmt.AggAvg}[r.IntN(5)]
			return aggregateNode(agg, "", columnNode(q.spell(r, oc.Name.Value)))
		}
	}
	// Occasional nested aggregate fault.
	if q.fault(r, areaAggregates, 24) {
		return aggregateNode(stmt.AggMin, "", q.misusedAggregateExpr(r, innerShape, ""))
	}
	// Occasional NULL-typed min(null)/max(null) (compatible with every outer column class).
	if r.IntN(14) == 0 {
		agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
		return aggregateNode(agg, "", valueNode(stmt.Null{}))
	}

	cols := q.columnsOf(innerShape, wantClass)
	if (wantClass == classInteger || wantClass == classReal) && r.IntN(3) == 0 {
		agg := stmt.AggSum
		if wantClass == classReal && r.IntN(3) != 0 {
			agg = stmt.AggAvg
			cols = append(cols, q.columnsOf(innerShape, classInteger)...)
		}
		arg := valueNode(q.small(r, wantClass))
		if len(cols) > 0 {
			c := cols[r.IntN(len(cols))]
			arg = columnNode(q.spell(r, c.Name.Value))
			if r.IntN(4) == 0 {
				arg = operatorNode(stmt.ExprAdd, arg, valueNode(q.small(r, classOf(&c, nil))))
			}
		}
		base := aggregateNode(agg, "", arg)
		if r.IntN(4) == 0 {
			return operatorNode(stmt.ExprAdd, base, valueNode(q.small(r, wantClass)))
		}
		return base
	}
	switch wantClass {
	case classInteger:
		switch r.IntN(8) {
		case 0:
			return countStarNode("")
		case 1:
			c := innerShape[r.IntN(len(innerShape))]
			return aggregateNode(stmt.AggCount, "", columnNode(q.spell(r, c.Name.Value)))
		case 2, 3:
			if len(cols) > 0 {
				c := cols[r.IntN(len(cols))]
				agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
				return aggregateNode(agg, "", columnNode(q.spell(r, c.Name.Value)))
			}
			return countStarNode("")
		case 4:
			// Expression over aggregates: max(a) - min(a) or count(*) + 1.
			if len(cols) > 0 {
				raw := q.spell(r, cols[r.IntN(len(cols))].Name.Value)
				return operatorNode(stmt.ExprSubtract, aggregateNode(stmt.AggMax, "", columnNode(raw)), aggregateNode(stmt.AggMin, "", columnNode(raw)))
			}
			return operatorNode(stmt.ExprAdd, countStarNode(""), valueNode(stmt.Integer(1)))
		case 5:
			// Aggregate of arithmetic (possibly failing on a row).
			if len(cols) > 0 {
				c := cols[r.IntN(len(cols))]
				raw := q.spell(r, c.Name.Value)
				if r.IntN(4) == 0 {
					return aggregateNode(stmt.AggMin, "", q.failing(r, innerShape, classInteger, raw))
				}
				return aggregateNode(stmt.AggMax, "", operatorNode(stmt.ExprAdd, columnNode(raw), valueNode(stmt.Integer(1))))
			}
			return countStarNode("")
		case 6:
			// Comparison or IS NULL over aggregates (yields integer 0/1 or NULL).
			if len(cols) > 0 && r.IntN(2) == 0 {
				raw := q.spell(r, cols[r.IntN(len(cols))].Name.Value)
				return stmt.Expression{Kind: stmt.ExprIsNull, Operator: stmt.OpIsNull, Operands: []stmt.Expression{aggregateNode(stmt.AggMin, "", columnNode(raw))}}
			}
			return stmt.Expression{Kind: stmt.ExprCompare, Operator: stmt.OpGreater, Operands: []stmt.Expression{countStarNode(""), valueNode(stmt.Integer(0))}}
		default:
			// Division by count(c) for occasional evaluation error over subquery aggregate results.
			c := innerShape[r.IntN(len(innerShape))]
			return operatorNode(stmt.ExprDivide, valueNode(stmt.Integer(1)), aggregateNode(stmt.AggCount, "", columnNode(q.spell(r, c.Name.Value))))
		}
	case classReal:
		if len(cols) > 0 {
			c := cols[r.IntN(len(cols))]
			raw := q.spell(r, c.Name.Value)
			if q.fault(r, areaAggregates, 8) {
				// Per-row real expression in min/max.
				return aggregateNode(stmt.AggMax, "", operatorNode(stmt.ExprAdd, columnNode(raw), valueNode(stmt.Real(1.0))))
			}
			agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
			base := aggregateNode(agg, "", columnNode(raw))
			if r.IntN(3) == 0 {
				return operatorNode(stmt.ExprAdd, base, valueNode(stmt.Real(1.0)))
			}
			return base
		}
		return aggregateNode(stmt.AggMin, "", valueNode(stmt.Real(0.0)))
	case classText:
		if len(cols) > 0 {
			c := cols[r.IntN(len(cols))]
			raw := q.spell(r, c.Name.Value)
			agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
			base := aggregateNode(agg, "", columnNode(raw))
			switch r.IntN(4) {
			case 0:
				return lowerNode(base)
			case 1:
				return concatNode(base, valueNode(stmt.Text("_x")))
			default:
				return base
			}
		}
		if blobs := q.columnsOf(innerShape, classBlob); len(blobs) > 0 {
			raw := q.spell(r, blobs[r.IntN(len(blobs))].Name.Value)
			return hexNode(aggregateNode(stmt.AggMax, "", columnNode(raw)))
		}
		return aggregateNode(stmt.AggMin, "", valueNode(stmt.Text("a")))
	case classBlob:
		if len(cols) > 0 {
			c := cols[r.IntN(len(cols))]
			agg := []stmt.Aggregate{stmt.AggMin, stmt.AggMax}[r.IntN(2)]
			return aggregateNode(agg, "", columnNode(q.spell(r, c.Name.Value)))
		}
		if r.IntN(2) == 0 {
			return randomblobNode(operatorNode(stmt.ExprAdd, countStarNode(""), valueNode(stmt.Integer(1))))
		}
		return aggregateNode(stmt.AggMin, "", valueNode(stmt.Blob{0x01}))
	}
	return countStarNode("")
}

// misusedAggSubqueryCondition builds a scalar subquery condition whose inner aggregate select has a
// misused aggregate in its WHERE.
func (q *Sequence) misusedAggSubqueryCondition(r Rand, table stmt.Name, outerShape []stmt.Column, col stmt.Column) stmt.Condition {
	innerName := stmt.Name{Raw: q.tables[r.IntN(len(q.tables))]}
	innerShape := q.shapeOf(nameOf(innerName.Raw, 0))
	sel := stmt.Select{
		Table:   innerName,
		Results: []stmt.ResultColumn{{Value: stmt.Term{Expression: countStarNode("")}}},
		Where:   []stmt.Condition{{Expression: q.misusedAggregateExpr(r, innerShape, ""), Operator: stmt.OpIsNotNull}},
	}
	q.inner = append(q.inner, sel)
	return stmt.Condition{Column: stmt.Name{Raw: q.spell(r, col.Name.Value)}, Operator: stmt.OpEqual, Value: stmt.Term{Subquery: len(q.inner)}}
}

// wideStarCondition builds a scalar subquery condition `col = (select * from u)` over a table u
// (which has 3+ columns in [Aggregates]) for competing subquery errors on UPDATE/DELETE.
func (q *Sequence) wideStarCondition(r Rand, table stmt.Name, outerShape []stmt.Column, col stmt.Column) stmt.Condition {
	sel := stmt.Select{Table: table}
	q.inner = append(q.inner, sel)
	return stmt.Condition{Column: stmt.Name{Raw: q.spell(r, col.Name.Value)}, Operator: stmt.OpEqual, Value: stmt.Term{Subquery: len(q.inner)}}
}

// aggregateExists draws a subquery for EXISTS in the WHERE or select list of an aggregate select of
// table, using only r, and appends it to [Sequence.inner].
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

// misusedAggregateExpr builds an aggregate over a column or count(*) for
// a misused or nested aggregate position, with optional raw name raw.
func (q *Sequence) misusedAggregateExpr(r Rand, shape []stmt.Column, raw string) stmt.Expression {
	col := shape[r.IntN(len(shape))]
	agg := []stmt.Aggregate{stmt.AggCountStar, stmt.AggCount, stmt.AggMin, stmt.AggMax, stmt.AggSum, stmt.AggAvg}[r.IntN(6)]
	if agg == stmt.AggCountStar {
		return countStarNode(raw)
	}
	return aggregateNode(agg, raw, columnNode(q.spell(r, col.Name.Value)))
}

// misusedAggregateWhere appends one or, when aggregated is true and half the time, two aggregate
// conditions to cs (triggering `second aggregate in WHERE`).
func (q *Sequence) misusedAggregateWhere(r Rand, table stmt.Name, cs []stmt.Condition, aggregated bool) []stmt.Condition {
	shape := q.shapeOf(table)
	one := func(agg stmt.Expression) stmt.Condition {
		switch r.IntN(3) {
		case 0:
			return stmt.Condition{Expression: agg, Operator: stmt.OpGreater, Value: stmt.Term{Value: stmt.Integer(0)}}
		case 1:
			return stmt.Condition{Expression: agg, Operator: stmt.OpIsNull}
		}
		col := shape[r.IntN(len(shape))]
		return stmt.Condition{Column: stmt.Name{Raw: q.spell(r, col.Name.Value)}, Operator: stmt.OpEqual, Value: stmt.Term{Expression: agg}}
	}
	out := slices.Clone(cs)
	if aggregated && r.IntN(2) == 0 {
		q.refused = true
		q.textEdges = nil
		if r.IntN(2) == 0 {
			return append(out, one(countStarNode("count")), one(countStarNode("COUNT")))
		}
		return append(out, one(q.misusedAggregateExpr(r, shape, "")), one(q.misusedAggregateExpr(r, shape, "")))
	}
	return append(out, one(q.misusedAggregateExpr(r, shape, "")))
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

// AggregateCall is one distinct outermost one-argument aggregate call across a select list,
// matching the order of [AggregateTerms].
type AggregateCall struct {
	Span      stmt.Span
	Aggregate stmt.Aggregate
	Arg       stmt.Expression
}

// AggregateCalls collects the distinct outermost one-argument aggregate calls across results in
// text order of first appearance (using [stmt.Expression.Equal]), and reports whether results
// contain count(*), an expression over an aggregate, a value without an aggregate beside one, or a
// repeated outermost aggregate call.
func AggregateCalls(results []stmt.ResultColumn) (calls []AggregateCall, hasCountStar, hasExprOver, hasValueBeside, hasRepeated bool) {
	var seen []stmt.Expression
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			for _, prev := range seen {
				if prev.Equal(e) {
					hasRepeated = true
					return
				}
			}
			seen = append(seen, e)
			switch e.Aggregate {
			case stmt.AggCountStar:
				hasCountStar = true
			default:
				if len(e.Operands) == 1 {
					calls = append(calls, AggregateCall{Span: e.Span, Aggregate: e.Aggregate, Arg: e.Operands[0]})
				}
			}
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range results {
		e := r.Value.Expression
		if !e.Present() {
			hasValueBeside = true
			continue
		}
		switch {
		case !e.HasAggregate():
			hasValueBeside = true
		case e.Kind != stmt.ExprAggregate:
			hasExprOver = true
		}
		walk(e)
	}
	return calls, hasCountStar, hasExprOver, hasValueBeside, hasRepeated
}

// AggregateWrite replaces each aggregate subquery in a write with its
// checked value. SQLite would otherwise choose its own access when replaying
// the write. Values are indexed by subquery, including EXISTS.
func AggregateWrite(src string, s stmt.Statement, args, values []any) (string, []any) {
	where, subs := whereOf(s)
	for i := len(where) - 1; i >= 0; i-- {
		term := where[i].Value
		j := term.Subquery - 1
		if j < 0 || !subs[j].HasAggregate() && len(subs[j].GroupBy) == 0 {
			continue
		}
		// Count placeholders before the replacement, ignoring quoted question
		// marks and comments. Work backwards to preserve offsets and positions.
		n := 0
		for _, tok := range token.Tokens(src[:term.Span.Start]) {
			if tok.Kind == token.Variable {
				n++
			}
		}
		args = slices.Concat(args[:n], []any{values[j]}, args[n+subs[j].Parameters():])
		src = src[:term.Span.Start] + " ? " + src[term.Span.End:]
	}
	return src, args
}

// AggregateInput gives SQLite the passing rows in the order of the access.
// LIMIT prevents flattening, including in an aggregate scalar subquery.
func AggregateInput(from, passing, read string) string {
	return " from (select *" + from + passing + read + " limit -1)"
}

// AggregateFailure asks SQLite to finish each numeric aggregate in text order,
// after checking the arguments and before computing any outer expression.
// Separate queries keep an overflow from masking an earlier infinity.
func AggregateFailure(results []stmt.ResultColumn, args []any, input string, bound []any, query func(string, []any) ([]string, error)) (*Failure, error) {
	calls, _, _, _, _ := AggregateCalls(results)
	if terms := AggregateTerms(results); slices.ContainsFunc(terms, hasChoice) {
		rw := NewRowWalk(1_000_000_000)
		code, params := rw.Values(terms, args)
		codes, err := query("select code from (select "+code+" as code"+input+") where code is not null limit 1", slices.Concat(params, bound))
		if err != nil {
			return nil, err
		}
		if len(codes) > 0 {
			n, err := strconv.Atoi(codes[0])
			f := rw.Failure(n)
			return &f, err
		}
	}
	for _, c := range calls {
		if c.Aggregate != stmt.AggSum && c.Aggregate != stmt.AggAvg {
			continue
		}
		arg, params := ExpressionText(c.Arg, args)
		rows, err := query("select "+c.Aggregate.String()+"("+arg+")"+input, slices.Concat(params, bound))
		f := Failure{Op: stmt.ExprAggregate, Aggregate: c.Aggregate, Offset: c.Span.Start, End: c.Span.End}
		if err != nil {
			if c.Aggregate != stmt.AggSum || err.Error() != "1/1: integer overflow" {
				return nil, err
			}
			f.Kind = expr.ErrOverflow
			return &f, nil
		}
		if len(rows) != 1 {
			return nil, fmt.Errorf("%v gave %d rows", c.Aggregate, len(rows))
		}
		if rows[0] == "real +Inf" || rows[0] == "real -Inf" {
			f.Kind = expr.ErrNotFinite
			return &f, nil
		}
	}
	return nil, nil
}

// AggregateTerms collects the distinct outermost aggregate calls across results in text order of
// first appearance (using [stmt.Expression.Equal]), and returns the argument expression of each
// one-argument aggregate in that order for per-row evaluation checks.
func AggregateTerms(results []stmt.ResultColumn) []stmt.Expression {
	calls, _, _, _, _ := AggregateCalls(results)
	args := make([]stmt.Expression, len(calls))
	for i, c := range calls {
		args[i] = c.Arg
	}
	return args
}

// CompetingWriteRefusal gives the competing errors that take precedence over a
// name refusal when SQLite reports aggregate misuse. A write checks for this
// conflict before refusing a correlated filter. A SELECT checks names first,
// and a correlated result can fail while resolving the inner WHERE itself.
func CompetingWriteRefusal(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) string {
	if _, ok := s.(*stmt.Select); ok {
		return ""
	}
	rule := CompetingSubqueryRefusal(s, columnsOf)
	if rule == "" {
		return ""
	}
	_, outer := columnsOf(tableOf(s).Value)
	if CorrelatedAggregateFilter(outer, s, columnsOf) {
		return ""
	}
	return rule
}

// CompetingSubqueryRefusal returns s4ql's refusal when s has two scalar subqueries in WHERE that
// compete at prepare time (two aggregate subqueries with aggregate or aliased-aggregate misuse in
// their WHERE, or on an UPDATE/DELETE one such subquery and a wide * subquery of more than one
// column, or both misuses in one subquery), or "".
func CompetingSubqueryRefusal(s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) string {
	where, subs := whereOf(s)
	if HasAggregateIn(s) {
		return ""
	}
	_, isSelect := s.(*stmt.Select)
	var seenMisuse, seenWide bool
	for _, c := range where {
		if c.Operator == stmt.OpExists || c.Value.Subquery == 0 {
			continue
		}
		q := subs[c.Value.Subquery-1]
		_, inner := columnsOf(q.Table.Value)
		aggregate := q.HasAggregate() || len(q.GroupBy) > 0
		plain, aliased := aggregate && HasAggregateIn(&q), aggregate && hasAggregateAlias(&q, inner)
		hasMisuse := plain || aliased
		isWide := false
		if !isSelect && !aggregate && q.Columns == nil {
			isWide = len(inner) > 1
		}
		if !isSelect && plain && aliased || hasMisuse && (seenMisuse || seenWide) || isWide && seenMisuse {
			return fmt.Sprintf("s4ql: not supported: competing subquery errors in WHERE (at offset %v)", c.Value.Span.Start)
		}
		seenMisuse = seenMisuse || hasMisuse
		seenWide = seenWide || isWide
	}
	return ""
}

// hasAggregateAlias reports whether WHERE, or a larger term of GROUP BY, has an alias of an aggregate of q.
func hasAggregateAlias(q *stmt.Select, inner []TableColumn) bool {
	if inner == nil {
		return false
	}
	var aliases map[string]bool
	for _, r := range q.Results {
		if r.Alias != (stmt.Name{}) && r.Value.Expression.HasAggregate() {
			if aliases == nil {
				aliases = map[string]bool{}
			}
			aliases[r.Alias.Fold()] = true
		}
	}
	if len(aliases) == 0 {
		return false
	}
	for _, wc := range q.Where {
		if wc.Operator == stmt.OpExists {
			continue
		}
		for _, n := range conditionNames(wc) {
			if ColumnOf(inner, n) < 0 && aliases[n.Fold()] {
				return true
			}
		}
	}
	for _, key := range q.GroupBy {
		for _, n := range expressionNames(key) {
			if key.Kind != stmt.ExprColumn && ColumnOf(inner, n) < 0 && aliases[n.Fold()] {
				return true
			}
		}
	}
	return false
}

// CorrelatedAggregateFilter reports whether s reaches an aggregate expression inside the WHERE of
// an aggregate scalar subquery whose ungrouped result or HAVING resolved a correlated name, before any outer
// aggregate misuse, earlier subquery error, or missing column.
func CorrelatedAggregateFilter(outer []TableColumn, s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) bool {
	return correlatedAggregatePrepare(outer, s, columnsOf, false)
}

// CorrelatedAggregateReturning reports whether an UPDATE or DELETE with RETURNING has an aggregate
// scalar subquery whose ungrouped result or HAVING resolved a correlated name, with no earlier error in SET or
// WHERE (so the refusal precedes RETURNING name resolution).
func CorrelatedAggregateReturning(outer []TableColumn, s stmt.Statement, columnsOf func(name string) (string, []TableColumn)) bool {
	switch s := s.(type) {
	case *stmt.Update:
		if !s.Returning.Present() {
			return false
		}
	case *stmt.Delete:
		if !s.Returning.Present() {
			return false
		}
	default:
		return false
	}
	return correlatedAggregatePrepare(outer, s, columnsOf, true)
}

func correlatedAggregatePrepare(outer []TableColumn, s stmt.Statement, columnsOf func(name string) (string, []TableColumn), forReturning bool) bool {
	if outer == nil {
		return false
	}
	where, subs := whereOf(s)
	var outerAliases map[string]bool
	outerAgg := false
	switch s := s.(type) {
	case *stmt.Select:
		outerAgg = s.HasAggregate() || len(s.GroupBy) > 0
		if hasNestedAggregate(s.Results) {
			return false
		}
		for _, col := range s.Columns {
			if ColumnOf(outer, col) < 0 {
				return false
			}
		}
		for _, r := range s.Results {
			if r.Alias != (stmt.Name{}) {
				if outerAliases == nil {
					outerAliases = map[string]bool{}
				}
				outerAliases[r.Alias.Fold()] = true
			}
			if r.Column.Raw != "" && ColumnOf(outer, r.Column) < 0 {
				return false
			}
			if r.Value.Expression.Kind == stmt.ExprExists {
				if subqueryHasPrepareError(subs[r.Value.Expression.Subquery-1], outer, nil, columnsOf) {
					return false
				}
				continue
			}
			for _, n := range expressionNames(r.Value.Expression) {
				if ColumnOf(outer, n) < 0 {
					return false
				}
			}
		}
	case *stmt.Update:
		for _, a := range s.Set {
			if ColumnOf(outer, a.Column) < 0 || a.Value.Expression.HasAggregate() {
				return false
			}
			for _, n := range expressionNames(a.Value.Expression) {
				if ColumnOf(outer, n) < 0 {
					return false
				}
			}
		}
	}
	outerMissing := func(n stmt.Name) bool {
		return ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()]
	}
	pendingOuterMissing := false
	foundProjectCorrelated := false
	for _, c := range where {
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			if !outerAgg && c.Expression.HasAggregate() {
				return false
			}
			for _, n := range conditionNames(c) {
				if outerMissing(n) {
					pendingOuterMissing = true
				}
			}
			continue
		}
		if c.Operator == stmt.OpExists {
			if pendingOuterMissing {
				return false
			}
			if subqueryHasPrepareError(subs[c.Value.Subquery-1], outer, outerAliases, columnsOf) {
				return false
			}
			continue
		}
		if pendingOuterMissing {
			return false
		}
		checkOuterSide := func() bool {
			if !outerAgg && (c.Expression.HasAggregate() || c.Value.Expression.HasAggregate()) {
				return false
			}
			for _, e := range c.List {
				if !outerAgg && e.Expression.HasAggregate() {
					return false
				}
			}
			for _, n := range conditionNames(c) {
				if outerMissing(n) {
					return false
				}
			}
			return true
		}
		if !c.ValueFirst && !checkOuterSide() {
			return false
		}
		if c.Value.Subquery > 0 {
			q := subs[c.Value.Subquery-1]
			if !q.HasAggregate() && len(q.GroupBy) == 0 {
				if _, selecting := s.(*stmt.Select); selecting && q.Columns == nil && q.Results == nil {
					if _, inner := columnsOf(q.Table.Value); len(inner) > 1 {
						return false
					}
				}
				if subqueryHasPrepareError(q, outer, outerAliases, columnsOf) {
					return false
				}
			} else {
				if hasNestedAggregate(q.Results) {
					return false
				}
				_, inner := columnsOf(q.Table.Value)
				if inner == nil {
					return false
				}
				innerAliases, correlated, outerCall, missing := aggregateScope(q, inner, outer, outerAliases)
				if missing {
					return false
				}
				ungrouped := len(q.GroupBy) == 0 && correlated
				if ungrouped && !forReturning && whereReachesAggregate(q.Where, inner, outer, innerAliases, outerAliases) {
					return true
				}
				if whereHasMissing(q.Where, inner, outer, innerAliases, outerAliases) {
					return false
				}
				for _, key := range q.GroupBy {
					for _, n := range expressionNames(key) {
						if ColumnOf(inner, n) < 0 && !innerAliases[n.Fold()] && ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()] {
							return false
						}
					}
				}
				foundProjectCorrelated = foundProjectCorrelated || ungrouped || outerCall || hasAggregateAlias(&q, inner)
			}
		}
		if c.ValueFirst && !checkOuterSide() {
			return false
		}
	}
	return forReturning && !pendingOuterMissing && foundProjectCorrelated
}

// aggregateScope resolves the result and HAVING names of a scalar.
// Check each call separately. With k from the outer table and d from
// the inner, count(k) + sum(d) contains an outer call, count(k+d) none.
func aggregateScope(q stmt.Select, inner, outer []TableColumn, outerAliases map[string]bool) (aliases map[string]bool, correlated, outerCall, missing bool) {
	aliases = map[string]bool{}
	expansion := map[string][]stmt.Name{}
	var names []stmt.Name
	var calls [][]stmt.Name
	for _, r := range q.Results {
		ns := expressionNames(r.Value.Expression)
		if r.Column.Raw != "" {
			ns = []stmt.Name{r.Column}
		}
		names = append(names, ns...)
		if r.Alias != (stmt.Name{}) {
			aliases[r.Alias.Fold()] = true
			expansion[r.Alias.Fold()] = ns
		}
	}
	names = append(names, q.Columns...)
	for _, arg := range AggregateTerms(q.Results) {
		calls = append(calls, expressionNames(arg))
	}
	// A table column takes precedence over a result alias in HAVING.
	expanded := func(e stmt.Expression) []stmt.Name {
		var ns []stmt.Name
		for _, n := range expressionNames(e) {
			if alias, ok := expansion[n.Fold()]; ok && ColumnOf(inner, n) < 0 {
				ns = append(ns, alias...)
			} else {
				ns = append(ns, n)
			}
		}
		return ns
	}
	for _, e := range q.Having {
		names = append(names, expanded(e)...)
		for _, arg := range AggregateTerms([]stmt.ResultColumn{{Value: stmt.Term{Expression: e}}}) {
			calls = append(calls, expanded(arg))
		}
	}
	local := func(n stmt.Name) bool { return ColumnOf(inner, n) >= 0 }
	for _, n := range names {
		if !local(n) {
			correlated = true
			if ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()] {
				missing = true
			}
		}
	}
	for _, ns := range calls {
		if len(ns) > 0 && !slices.ContainsFunc(ns, local) {
			outerCall = true
		}
	}
	return aliases, correlated, outerCall, missing
}

// subqueryHasPrepareError reports whether a non-aggregate subquery (EXISTS or scalar) fails name or
// aggregate-misuse resolution (missing table, missing column, or aggregate in its WHERE).
func subqueryHasPrepareError(q stmt.Select, outer []TableColumn, outerAliases map[string]bool, columnsOf func(name string) (string, []TableColumn)) bool {
	_, inner := columnsOf(q.Table.Value)
	if inner == nil {
		return true
	}
	if HasAggregateIn(&q) {
		return true
	}
	missing := func(n stmt.Name) bool {
		return ColumnOf(inner, n) < 0 && ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()]
	}
	for _, col := range q.Columns {
		if missing(col) {
			return true
		}
	}
	for _, r := range q.Results {
		if r.Column.Raw != "" && missing(r.Column) {
			return true
		}
		for _, n := range expressionNames(r.Value.Expression) {
			if missing(n) {
				return true
			}
		}
	}
	for _, wc := range q.Where {
		for _, n := range conditionNames(wc) {
			if missing(n) {
				return true
			}
		}
	}
	for _, ob := range q.OrderBy {
		if missing(ob.Name) {
			return true
		}
	}
	return false
}

func whereHasMissing(where []stmt.Condition, inner, outer []TableColumn, innerAliases, outerAliases map[string]bool) bool {
	for _, wc := range where {
		if wc.Operator == stmt.OpExists {
			continue
		}
		for _, n := range conditionNames(wc) {
			if ColumnOf(inner, n) < 0 && !innerAliases[n.Fold()] && ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()] {
				return true
			}
		}
	}
	return false
}

func hasNestedAggregate(results []stmt.ResultColumn) bool {
	var walk func(e stmt.Expression, inAgg bool) bool
	walk = func(e stmt.Expression, inAgg bool) bool {
		if e.Kind == stmt.ExprAggregate {
			if inAgg {
				return true
			}
			inAgg = true
		}
		for _, o := range e.Operands {
			if walk(o, inAgg) {
				return true
			}
		}
		return false
	}
	for _, r := range results {
		if walk(r.Value.Expression, false) {
			return true
		}
	}
	return false
}

func whereReachesAggregate(where []stmt.Condition, inner, outer []TableColumn, innerAliases, outerAliases map[string]bool) bool {
	isMissing := func(n stmt.Name) bool {
		return ColumnOf(inner, n) < 0 && !innerAliases[n.Fold()] && ColumnOf(outer, n) < 0 && !outerAliases[n.Fold()]
	}
	pendingMissing := false
	// walkExpr walks an expression in name-resolution order: ExprAggregate aborts immediately
	// (hitAgg), ExprCall and ExprIsNull record missing columns into pendingMissing and continue,
	// and other nodes stop if pendingMissing is already set.
	var walkExpr func(e stmt.Expression) (hitAgg, hitMissing bool)
	walkExpr = func(e stmt.Expression) (bool, bool) {
		switch e.Kind {
		case stmt.ExprAggregate:
			return true, false
		case stmt.ExprColumn:
			return false, isMissing(e.Column)
		case stmt.ExprCall, stmt.ExprIsNull:
			for _, o := range e.Operands {
				a, m := walkExpr(o)
				if a {
					return true, false
				}
				if m {
					pendingMissing = true
					break
				}
			}
			return false, false
		}
		if pendingMissing {
			return false, true
		}
		for _, o := range e.Operands {
			if a, m := walkExpr(o); a || m {
				return a, m
			}
		}
		return false, false
	}
	for _, c := range where {
		switch c.Operator {
		case stmt.OpIsNull, stmt.OpIsNotNull:
			if c.Expression.Present() {
				a, m := walkExpr(c.Expression)
				if a {
					return true
				}
				if m {
					pendingMissing = true
				}
			} else if isMissing(c.Column) {
				pendingMissing = true
			}
		default:
			if pendingMissing {
				return false
			}
			if c.ValueFirst && c.Value.Expression.Present() {
				if a, m := walkExpr(c.Value.Expression); a || m {
					return a
				}
			}
			if c.Expression.Present() {
				if a, m := walkExpr(c.Expression); a || m {
					return a
				}
			} else if c.Column.Raw != "" && isMissing(c.Column) {
				return false
			}
			if !c.ValueFirst && c.Value.Expression.Present() {
				if a, m := walkExpr(c.Value.Expression); a || m {
					return a
				}
			}
			for _, e := range c.List {
				if e.Expression.Present() {
					if a, m := walkExpr(e.Expression); a || m {
						return a
					}
				}
			}
		}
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

// AggregateKinds names the distinct aggregate coverage kinds reached by a compared aggregate select
// whose select list is results, with matched passing rows out of total table rows, hasWhere
// reporting whether the select had a WHERE, and perRow holding the SQLite argument values for each
// call of [AggregateCalls](results) across the matched rows in forward scan order.
func AggregateKinds(results []stmt.ResultColumn, matched, total int64, hasWhere bool, perRow [][]any) []string {
	calls, hasCountStar, hasExprOver, hasValueBeside, hasRepeated := AggregateCalls(results)
	var kinds []string
	add := func(k string) {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if hasCountStar {
		add("count(*): ok, " + AggregateCountBucket(matched, total, hasWhere))
	}
	if hasExprOver {
		add("aggregates: expression over results")
	}
	if hasValueBeside {
		add("aggregates: value beside aggregate")
	}
	if hasRepeated {
		add("aggregates: repeated aggregate")
	}
	for col, c := range calls {
		fn := aggregateFnName(c.Aggregate)
		if matched == 0 {
			add("aggregates: " + fn + " no rows")
			continue
		}
		var nulls int
		var nonNull []any
		for _, row := range perRow {
			if col >= len(row) {
				continue
			}
			if row[col] == nil {
				nulls++
			} else {
				nonNull = append(nonNull, row[col])
			}
		}
		if len(nonNull) == 0 {
			add("aggregates: " + fn + " all NULL")
			continue
		}
		for _, v := range nonNull {
			if cls := valueStorageClass(v); cls != "" {
				add("aggregates: " + fn + " " + cls)
			}
		}
		if nulls > 0 {
			add("aggregates: " + fn + " with NULL left out")
		}
		if c.Aggregate != stmt.AggMin && c.Aggregate != stmt.AggMax {
			continue
		}
		best := nonNull[0]
		for _, v := range nonNull[1:] {
			d := cmpSQLiteValue(v, best)
			if c.Aggregate == stmt.AggMin && d < 0 || c.Aggregate == stmt.AggMax && d > 0 {
				best = v
			}
		}
		winCount, firstWin, lastWin := 0, -1, -1
		for idx, v := range nonNull {
			if cmpSQLiteValue(v, best) == 0 {
				winCount++
				if firstWin < 0 {
					firstWin = idx
				}
				lastWin = idx
			}
		}
		if winCount >= 2 {
			add("aggregates: min/max tie at winner")
		}
		if len(nonNull) >= 3 {
			switch {
			case lastWin == 0:
				add("aggregates: min/max winner first")
			case firstWin == len(nonNull)-1:
				add("aggregates: min/max winner last")
			case firstWin > 0 && lastWin < len(nonNull)-1:
				add("aggregates: min/max winner in the middle")
			}
		}
	}
	return kinds
}

// NumericKinds classifies the arguments of a compared aggregate result.
// Ask SQLite about the opposite order too, using the exact values read by
// the ordered walk. The integer check uses an unbounded running total.
func NumericKinds(results []stmt.ResultColumn, perRow [][]any, access Access, wrote bool, query func(string, []any) ([]string, error)) ([]string, error) {
	var kinds []string
	add := func(name string) {
		k := "aggregates: " + name
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	calls, _, _, _, _ := AggregateCalls(results)
	for col, c := range calls {
		fn := c.Aggregate.String()
		if c.Aggregate == stmt.AggSum || c.Aggregate == stmt.AggAvg {
			add(fn + " by " + AggregateAccessKind(access))
			if wrote {
				add(fn + " after own writes")
			}
		}
		var ints []int64
		var reals []any
		var pos, neg bool
		for _, row := range perRow {
			switch v := row[col].(type) {
			case int64:
				ints = append(ints, v)
			case float64:
				reals = append(reals, v)
				if v == 0 {
					if math.Signbit(v) {
						neg = true
					} else {
						pos = true
					}
				}
			}
		}
		// An outer expression can erase the sign of zero or the low bits
		// of a sum. Only credit those bits in a result of their own.
		direct := slices.ContainsFunc(results, func(r stmt.ResultColumn) bool {
			e := r.Value.Expression
			return e.Kind == stmt.ExprAggregate && e.Aggregate == c.Aggregate && e.Operands[0].Equal(c.Arg)
		})
		switch c.Aggregate {
		case stmt.AggMin, stmt.AggMax:
			if direct && pos && neg && c.Arg.HasColumn() {
				winner := true
				for _, v := range reals {
					if c.Aggregate == stmt.AggMin && v.(float64) < 0 || c.Aggregate == stmt.AggMax && v.(float64) > 0 {
						winner = false
					}
				}
				if winner {
					add(fn + " tied signed zeros")
				}
			}
		case stmt.AggAvg:
			if runningOverflow(ints) {
				add("avg continues after integer overflow")
			}
		case stmt.AggSum:
			slices.Reverse(ints)
			if runningOverflow(ints) {
				add("sum fits but reverse overflows")
			}
			if direct && len(reals) > 2 {
				var rows []string
				for i := range reals {
					rows = append(rows, fmt.Sprintf("(%d, ?)", i))
				}
				sql := "with inputs(k,v) as (values " + strings.Join(rows, ",") + ") select sum(v) from (select v from inputs order by k "
				f, err := query(sql+"asc limit -1)", reals)
				if err != nil {
					return nil, err
				}
				b, err := query(sql+"desc limit -1)", reals)
				if err != nil {
					return nil, err
				}
				if len(f) != 1 || len(b) != 1 {
					return nil, fmt.Errorf("sum in two orders gave %v and %v", f, b)
				}
				if f[0] != b[0] && !strings.Contains(b[0], "Inf") {
					add("sum real bits differ in reverse")
				}
			}
		}
	}
	for _, r := range results {
		if r.Value.Expression.Kind == stmt.ExprAggregate {
			continue
		}
		terms, _, _, _, _ := AggregateCalls([]stmt.ResultColumn{r})
		for _, c := range terms {
			if c.Aggregate == stmt.AggSum {
				add("expression over sum")
			}
		}
	}
	return kinds, nil
}

func runningOverflow(values []int64) bool {
	var total, term big.Int
	for _, v := range values {
		total.Add(&total, term.SetInt64(v))
		if !total.IsInt64() {
			return true
		}
	}
	return false
}

// NumericSubqueryKinds names the numeric aggregates of a compared statement.
func NumericSubqueryKinds(s stmt.Statement, wrote bool) []string {
	var kind string
	switch s.(type) {
	case *stmt.Select:
		kind = "SELECT"
	case *stmt.Update:
		kind = "UPDATE"
	case *stmt.Delete:
		kind = "DELETE"
	default:
		return nil
	}
	_, subs := whereOf(s)
	var kinds []string
	for _, q := range subs {
		calls, _, _, _, _ := AggregateCalls(q.Results)
		for _, c := range calls {
			if c.Aggregate != stmt.AggSum && c.Aggregate != stmt.AggAvg {
				continue
			}
			prefix := "aggregates: " + c.Aggregate.String() + " subquery "
			if !slices.Contains(kinds, prefix+"in "+kind) {
				kinds = append(kinds, prefix+"in "+kind)
				if wrote {
					kinds = append(kinds, prefix+"after own writes")
				}
			}
		}
	}
	return kinds
}

// AggregateFailureKind names a compared error from finalization.
func AggregateFailureKind(f Failure) string {
	if f.Kind == expr.ErrOverflow {
		return "aggregates: sum integer overflow"
	}
	return "aggregates: " + f.Aggregate.String() + " non-finite result"
}

// AggregateSubqueryUsesIndex reports whether the outer access a used a secondary index in indexes
// via a pin or range bound that an aggregate scalar subquery condition in s's WHERE can supply
// (excluding non-indexable operators such as != and columns already pinned by another equality
// condition).
func AggregateSubqueryUsesIndex(s stmt.Statement, a Access, columns []TableColumn, indexes []TableIndex) bool {
	if a.Index == "" {
		return false
	}
	where, subs := whereOf(s)
	if len(subs) == 0 {
		return false
	}
	idxPos := slices.IndexFunc(indexes, func(idx TableIndex) bool {
		return (stmt.Name{Value: idx.Name}).Fold() == (stmt.Name{Value: a.Index}).Fold()
	})
	if idxPos < 0 {
		return false
	}
	idxCols := indexes[idxPos].Columns
	pinCount := min(len(a.Pins), len(idxCols))
	hasRange := (a.Lower != nil || a.Upper != nil) && pinCount < len(idxCols)
	isAggSub := func(c stmt.Condition) bool {
		return c.Operator != stmt.OpExists && c.Value.Subquery > 0 && (subs[c.Value.Subquery-1].HasAggregate() || len(subs[c.Value.Subquery-1].GroupBy) > 0)
	}
	otherPinOn := func(fold string) bool {
		for _, c := range where {
			if isAggSub(c) || c.Expression.Present() || c.Column.Raw == "" || c.Column.Fold() != fold {
				continue
			}
			if c.Operator == stmt.OpEqual || c.Operator == stmt.OpIsNull {
				return true
			}
		}
		return false
	}
	otherRangeOn := func(fold string) bool {
		for _, c := range where {
			if isAggSub(c) || c.Expression.Present() || c.Column.Raw == "" || c.Column.Fold() != fold {
				continue
			}
			switch c.Operator {
			case stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
				return true
			}
		}
		return false
	}
	for _, c := range where {
		if !isAggSub(c) || c.Expression.Present() || c.Column.Raw == "" {
			continue
		}
		fold := c.Column.Fold()
		for i := range pinCount {
			pos := idxCols[i].Position
			if pos >= 0 && pos < len(columns) && fold == (stmt.Name{Value: columns[pos].Name}).Fold() {
				if c.Operator == stmt.OpEqual && !otherPinOn(fold) {
					return true
				}
			}
		}
		if hasRange {
			pos := idxCols[pinCount].Position
			if pos >= 0 && pos < len(columns) && fold == (stmt.Name{Value: columns[pos].Name}).Fold() {
				switch c.Operator {
				case stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
					if !otherRangeOn(fold) {
						return true
					}
				}
			}
		}
	}
	return false
}

func aggregateFnName(agg stmt.Aggregate) string {
	switch agg {
	case stmt.AggCount:
		return "count(x)"
	case stmt.AggMin:
		return "min(x)"
	case stmt.AggMax:
		return "max(x)"
	default:
		return agg.String()
	}
}

func valueStorageClass(v any) string {
	switch v.(type) {
	case int64:
		return classInteger
	case float64:
		return classReal
	case string:
		return classText
	case []byte:
		return classBlob
	default:
		return ""
	}
}

func valueOrderRank(v any) int {
	switch v.(type) {
	case nil:
		return 0
	case int64, float64:
		return 1
	case string:
		return 2
	case []byte:
		return 3
	default:
		return 4
	}
}

func cmpSQLiteValue(a, b any) int {
	ra, rb := valueOrderRank(a), valueOrderRank(b)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch a := a.(type) {
	case nil:
		return 0
	case int64:
		switch b := b.(type) {
		case int64:
			return cmp.Compare(a, b)
		case float64:
			return cmpIntFloat(a, b)
		}
	case float64:
		switch b := b.(type) {
		case float64:
			return cmp.Compare(a, b)
		case int64:
			return -cmpIntFloat(b, a)
		}
	case string:
		return cmp.Compare(a, b.(string))
	case []byte:
		return bytes.Compare(a, b.([]byte))
	}
	return 0
}

func cmpIntFloat(i int64, f float64) int {
	if math.IsNaN(f) {
		return 1
	}
	if math.IsInf(f, 1) {
		return -1
	}
	if math.IsInf(f, -1) {
		return 1
	}
	bf := new(big.Float).SetPrec(128).SetFloat64(f)
	bi := new(big.Float).SetPrec(128).SetInt64(i)
	return bi.Cmp(bf)
}
