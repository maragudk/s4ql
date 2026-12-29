package engine_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

// excusedListedRefusal is a statement with a select list of values or aliases, or with EXISTS, that
// the engine refuses as s4ql's rules say, which SQLite would run: see [pair.checkListed].
const excusedListedRefusal = "a statement with a select list or EXISTS that s4ql's rules refuse, judged by the rules"

// effectiveLengthLimit of an oracle length limit, SQLite's default of 1,000,000,000 where it is 0.
func effectiveLengthLimit(limit int) int {
	const defaultLimit = 1_000_000_000
	if limit <= 0 {
		return defaultLimit
	}
	return min(max(limit, 30), defaultLimit)
}

// listedNeed is the number of rows of the select list that [pair.listedGiven] needs from SQLite:
// the passing rows before the first failure in codes, capped by limit when it is non-negative.
func listedNeed(codes []string, limit int64) int {
	n := len(codes)
	if limit >= 0 && int64(n) > limit {
		n = int(limit)
	}
	for i := range n {
		if codes[i] != "null" {
			return i
		}
	}
	return n
}

// hasAggregateSubquery reports whether s has a grouped or aggregate scalar subquery in its WHERE.
func hasAggregateSubquery(s stmt.Statement) bool {
	return slices.ContainsFunc(subqueriesIn(s), func(q stmt.Select) bool { return q.HasAggregate() || len(q.GroupBy) > 0 })
}

// listedStatement reports whether s is one that [pair.checkListed] judges: a select whose select list
// has a value or an alias, or a select, an update, or a delete with EXISTS or an aggregate scalar
// subquery.
func listedStatement(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Results != nil || hasExists(s) || hasAggregateSubquery(s)
}

// groupTooBig reports whether the answer a to the grouped select q of the text src, with the arguments args,
// is that a record of its groups is longer than a lowered length limit, which the model of the groups does
// not measure: `string or blob too big`, which SQLite must give too, also where it alone sorts the groups for the ORDER BY
// apart from the GROUP BY, or, for a record that SQLite may still build, a refusal. The columns that src names must then be long enough in a row of the table: each once
// alone, and once for each node of the grouping terms, twice within a hex, with the text and the arguments of the
// statement.
func (p *pair) groupTooBig(src string, q *stmt.Select, args []any, a answer) bool {
	t, o := p.t, p.o
	t.Helper()
	refused := strings.HasPrefix(a.message, "s4ql: not supported: grouping record over the length limit within SQLite lookaside")
	if p.i.limit == 0 || computesNone(q, args) || !refused && (a.err != tooBig || !o.sortsTooBig(t, src, q, args) && !o.dueOf(t, src, args, tooBig)) {
		return false
	}
	parsed, _, err := parser.Parse(src)
	is.NotError(t, err)
	named := map[string]bool{}
	ast.Walk(parsed, func(n ast.Node) bool {
		if ref, ok := n.(*ast.ColumnRef); ok {
			named[strings.ToLower(strings.ReplaceAll(strings.Trim(ref.Column.Text, "\"'`[]"), "\"\"", "\""))] = true
		}
		return true
	})
	bytes := []string{"0"}
	_, columns := o.columns(t, q.Table.Value)
	for _, c := range columns {
		if named[strings.ToLower(c.Name)] {
			bytes = append(bytes, "coalesce(length(cast("+stmttest.Quote(c.Name)+" as blob)), 0) + 9")
		}
	}
	nodes, rest := 1, len(src)
	for _, e := range q.GroupBy {
		nodes += nodesOf(e)
	}
	for _, v := range args {
		rest += byteLength(v)
	}
	longest := o.unlimited(t, fmt.Sprintf("select max(%v) * %v + %v > %v from %v", strings.Join(bytes, " + "), nodes, rest, p.i.limit, q.Table.Raw))
	return slices.Equal(longest.rows, []string{"1"})
}

// nodesOf the expression e, with those of the argument of a hex, which gives twice its length, counted twice.
func nodesOf(e stmt.Expression) int {
	n := 0
	for _, o := range e.Operands {
		n += nodesOf(o)
	}
	if e.Function == stmt.FuncHex {
		n *= 2
	}
	return n + 1
}

// checkListed runs the call c of the statement s, as [listedStatement] says, on the instance, by its
// path, and on the other instance, by the rules' path, and judges each by s4ql's rules,
// independently of the engine, with what SQLite gives on the state before the call:
//
//   - The arguments are judged as [checkArguments] says. A text that SQLite does not prepare must
//     give SQLite's error, and so must a write in a read-only transaction.
//   - Where the rules refuse it, as [stmttest.ArithmeticRefusals] and [stmttest.SelectListRefusals]
//     say, the engine must refuse it with one of their refusals, or give `string or blob too big` for
//     a literal or an argument too long. Where they do not, it must not refuse it.
//   - Otherwise the statement fails or gives what [pair.listedOutcome] says.
//
// A write then runs in SQLite, in a savepoint that is rolled back where the engine failed, its
// answer must be SQLite's but for an evaluation error, and the count of changes is compared. It gives
// what differs, or "".
func (p *pair) checkListed(c stmttest.Call, s stmt.Statement) string {
	t, i, o := p.t, p.i, p.o
	t.Helper()
	p.sub, p.computed = nil, nil
	// run gives the answer of the instance i and the values that it computed for its scalar
	// subqueries, or nil where it computed none, as [engine.Engine.ObserveSubqueries] gives them.
	run := func(i *instance) (answer, []*s4qlpb.Value) {
		var computed []*s4qlpb.Value
		i.e.ObserveSubqueries(func(_ context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
			computed = append([]*s4qlpb.Value{}, vs...)
			return vs
		})
		var a answer
		if c.Query {
			a = i.queryValues(c.Src, values(c.Args))
		} else {
			a = i.execValues(c.Src, values(c.Args))
		}
		return a, computed
	}
	got, computed := run(i)
	p.last = got
	p.y.add(c.Src, got)
	sel, _ := s.(*stmt.Select)
	grouped := sel != nil && len(sel.GroupBy) > 0
	if !grouped {
		p.reachAggregate(c, s, got)
	}
	// The models of what a statement reaches know neither EXISTS nor the refusals of a select list,
	// and [pair.listedOutcome] counts those.
	if !grouped && !hasExists(s) && len(listedRefusals(t, o, s, oracleArgs(c.Args))) == 0 {
		p.reach(c, got)
	}
	p.other.e.SetPath(engine.Path{})
	all, allComputed := run(p.other)
	if kind, failure := checkArguments(c, got); kind != "" {
		if failure == "" && all.String() != got.String() {
			failure = fmt.Sprintf("%q with %#v: the instance gives %v, and the other instance %v", c.Src, c.Args, got, all)
		}
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	args := oracleArgs(c.Args)
	_, isSelect := s.(*stmt.Select)
	if se := o.prepare(t, c.Src); se != nil || len(args) != s.Parameters() {
		if se != nil && len(args) == s.Parameters() {
			if refusals := prepareRefusals(t, o, s, args, p.readOnly, se.Message); len(refusals) > 0 {
				// Check the first refusal, including its offset.
				for _, a := range []answer{got, all} {
					if a.err != "not supported" || !slices.Contains(refusals, a.message) {
						return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and the rules %q", c.Src, args, a, a.message, refusals)
					}
				}
				p.y.excused(excusedListedRefusal)
				return ""
			}
		}
		return p.listedAsSQLite(c, args, got, all)
	}
	refusals := slices.Concat(arithmeticRefusals(t, o, s, args, p.readOnly), listedRefusals(t, o, s, args))
	// tooLong holds the answers that [pair.groupTooBig] excuses, of which only the other one is judged.
	var tooLong [2]bool
	for j, a := range []answer{got, all} {
		tooLong[j] = len(refusals) == 0 && grouped && a.err == "not supported" && p.groupTooBig(c.Src, sel, args, a)
	}
	if len(refusals) > 0 || got.err == "not supported" && !tooLong[0] || all.err == "not supported" && !tooLong[1] {
		for _, a := range []answer{got, all} {
			switch {
			case a.err == "not supported" && slices.Contains(refusals, a.message):
			case len(refusals) > 0 && p.refusedForLength(s, args, a):
			case a.err == "not supported" && p.tooLongForCache(c.Src, a.message):
			default:
				return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and the rules %q", c.Src, args, a, a.message, refusals)
			}
		}
		if !isSelect && got.err != "not supported" && !p.argumentTooLong(args) {
			if !got.result.SetsChanges || got.result.Changes != 0 {
				return fmt.Sprintf("%q with the arguments %#v: the engine's result is %+v, and a literal that is too long sets the count of changes to 0", c.Src, args, got.result)
			}
			o.setChanges(t, 0)
			p.prev = 0
		}
		stmttest.GroupRefusal(c.Src, p.count)
		p.y.excused(excusedListedRefusal)
		return ""
	}
	if p.readOnly && !isSelect {
		// A write in a read-only transaction, which SQLite refuses after s4ql's refusals.
		return p.listedAsSQLite(c, args, got, all)
	}
	before := p.prev
	if !isSelect {
		is.Equal(t, "", o.run(t, "savepoint s4ql_listed").err)
	}
	p.listedTooBig, p.aggOverflow = false, false
	for j, a := range []struct {
		a        answer
		computed []*s4qlpb.Value
		other    bool
	}{{got, computed, false}, {all, allComputed, true}} {
		if tooLong[j] {
			continue
		}
		if why := p.listedOutcome(c, s, args, a.a, a.computed, a.other); why != "" {
			if grouped && p.groupTooBig(c.Src, sel, args, a.a) {
				tooLong[j] = true
				continue
			}
			if !isSelect {
				is.Equal(t, "", o.run(t, "rollback to s4ql_listed").err)
				is.Equal(t, "", o.run(t, "release s4ql_listed").err)
				o.setChanges(t, before)
			}
			who := map[bool]string{false: "the instance", true: "the other instance"}[a.other]
			return fmt.Sprintf("%q with the arguments %#v: %v gives %v (%v), and %v", c.Src, args, who, a.a, a.a.message, why)
		}
	}
	if tooLong != [2]bool{} {
		p.y.excused(excusedGroupTooBig)
	}
	if isSelect {
		return ""
	}
	if all.String() != got.String() || i.changes != p.other.changes {
		is.Equal(t, "", o.run(t, "rollback to s4ql_listed").err)
		is.Equal(t, "", o.run(t, "release s4ql_listed").err)
		o.setChanges(t, before)
		return fmt.Sprintf("%q with %#v: the instance gives %v, and the other instance %v", c.Src, c.Args, got, all)
	}
	// Both walks checked the scalar values before the outer write. SQLite
	// may otherwise skip a failing subquery or scan it in another order.
	var want answer
	if p.aggOverflow {
		want.err = "1/1: integer overflow"
		o.setChanges(t, 0)
	} else {
		src, bound := c.Src, args
		if hasAggregateSubquery(s) {
			if flat, vals, ok := p.listedFlatten(c, s, args, computed); ok {
				src, bound = flat, vals
			}
		}
		want = o.run(t, src, bound...)
	}
	flattened := false
	if want.err == tooBig && got.err != tooBig && got.err != evaluationError && p.i.limit > 0 {
		is.Equal(t, "", o.run(t, "rollback to s4ql_listed").err)
		o.setChanges(t, before)
		if flatSrc, flatArgs, ok := p.listedFlatten(c, s, args, computed); ok {
			want = o.run(t, flatSrc, flatArgs...)
			flattened = true
		}
	}
	if got.err != "" {
		// SQLite's count of changes after its failure, which one that comes while it steps sets to 0,
		// stays after the rollback of what it changed, where the engine gives SQLite's error; after an
		// error of evaluation, which leaves the count, it stays as before; and after `string or blob
		// too big` of a computed text or a long record, which the engine sets to 0 even when SQLite
		// succeeds, it is 0, while an argument that is too long leaves it as before.
		changes, _ := o.changes(t)
		switch {
		case got.err == evaluationError:
			changes = before
		case got.err == tooBig && !p.listedTooBig:
			if p.argumentTooLong(args) {
				changes = before
			} else {
				changes = 0
			}
		case want.err == "":
			changes = before
		}
		is.Equal(t, "", o.run(t, "rollback to s4ql_listed").err)
		o.setChanges(t, changes)
	}
	is.Equal(t, "", o.run(t, "release s4ql_listed").err)
	if got.err != evaluationError && (got.err != tooBig || p.listedTooBig) {
		if !c.Query {
			want.columns, want.rows = "", nil
		}
		if want.String() != got.String() {
			return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and SQLite %v", c.Src, args, got, got.message, want)
		}
		if c.Query {
			for _, a := range []answer{got, all} {
				if failure := returnedAs(a, want); failure != "" {
					return fmt.Sprintf("%q with the arguments %#v: %v", c.Src, args, failure)
				}
			}
		}
	}
	changes, _ := o.changes(t)
	p.prev = changes
	if changes != i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and the engine's results %v", c.Src, changes, i.changes)
	}
	if flattened {
		p.count("listed: a write with a sorted subquery run with its values, as SQLite gives string or blob too big")
	}
	if got.err == "" && hasAggregateSubquery(s) {
		p.reachAggregateSubqueryWrite(s, p.aggSubEmpty, p.aggSubIndex)
	}
	return ""
}

// listedFlatten replaces every subquery of the write s in c.Src with its verified value (EXISTS
// from [pair.subqueryOutcomes], scalar from computed) through [subqueryCall.flatten], where s has a
// sorted or aggregate subquery. SQLite can then run the outer write under its length limit when an unflattened
// sorted subquery hits SQLite's sorter record limit.
func (p *pair) listedFlatten(c stmttest.Call, s stmt.Statement, args []any, computed []*s4qlpb.Value) (string, []any, bool) {
	subs := subqueriesIn(s)
	if !slices.ContainsFunc(subs, func(q stmt.Select) bool { return q.OrderBy != nil || q.HasAggregate() || len(q.GroupBy) > 0 }) {
		return "", nil, false
	}
	vals := make([]*s4qlpb.Value, len(subs))
	scalars := 0
	for j, q := range subs {
		if hasExistsAt(s, j) {
			vs, failures, _, _ := p.subqueryOutcomes(c, s, j, q, args, false)
			if failures != nil || len(vs) != 1 {
				return "", nil, false
			}
			vals[j] = s4qlpb.Value_builder{Integer: new(map[string]int64{"0": 0, "1": 1}[vs[0]])}.Build()
			continue
		}
		if computed == nil || scalars >= len(computed) {
			return "", nil, false
		}
		vals[j] = computed[scalars]
		scalars++
	}
	flatSrc, flatArgs := (&subqueryCall{s: s, src: c.Src, args: args}).flatten(vals)
	return flatSrc, flatArgs, true
}

// argumentTooLong reports whether one of the arguments args is longer than the length limit of the pair,
// for which the engine gives `string or blob too big` without changing the count of changes, as SQLite
// does when it binds it, also after a literal that is too long.
func (p *pair) argumentTooLong(args []any) bool {
	return p.i.limit > 0 && slices.ContainsFunc(args, func(a any) bool { return byteLength(a) > p.i.limit })
}

// refusedForLength reports whether the answer got, to the statement s with the arguments args, is the
// error of a value that is too long, which may come where a refusal is due, as [pair.leafTooLong] says:
// `string or blob too big`, or in its place the error of a read-only transaction.
func (p *pair) refusedForLength(s stmt.Statement, args []any, got answer) bool {
	return (got.err == tooBig || p.readOnly && got.err == "8/8: attempt to write a readonly database") && p.leafTooLong(s, args)
}

// listedAsSQLite judges the answers got of the instance and all of the other instance to the call c,
// with the arguments args as SQLite binds them, as SQLite's answer, an error that SQLite gives before
// it changes or reads a row, and SQLite's count of changes after it.
func (p *pair) listedAsSQLite(c stmttest.Call, args []any, got, all answer) string {
	t, o := p.t, p.o
	t.Helper()
	want := o.run(t, c.Src, args...)
	for _, a := range []answer{got, all} {
		if want.err == "" || a.String() != want.String() {
			return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and SQLite %v", c.Src, args, a, a.message, want)
		}
	}
	if se := o.prepare(t, c.Src); se != nil && c.Names {
		for _, a := range []answer{got, all} {
			if a.offset != se.Offset {
				return fmt.Sprintf("%q: the engine gives %v at the offset %v, and SQLite at %v", c.Src, a, a.offset, se.Offset)
			}
		}
		if kind := stmttest.NameErrorKind(c.Src, se.Message, se.Offset); kind != "" {
			p.count("names: " + kind)
		}
	}
	changes, _ := o.changes(t)
	p.prev = changes
	if changes != p.i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and the engine's results %v", c.Src, changes, p.i.changes)
	}
	return ""
}

// listedRefusals of the statement s, with the arguments args as SQLite binds them, on the database of
// o, as [stmttest.SelectListRefusals] gives them.
func listedRefusals(t testing.TB, o *oracle, s stmt.Statement, args []any) []string {
	t.Helper()
	var name string
	var columns []stmttest.TableColumn
	if table, _ := tableWhere(s); table.Raw != "" {
		name, columns = o.tableOf(t, s)
	}
	return stmttest.SelectListRefusals(name, columns, s, args, func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) })
}

// prepareRefusals checks the refusals that precede a SQLite prepare error.
// A SELECT stops at a wide scalar before checking competing errors or
// deferred names. On writes competing errors precede deferred names.
// A correlated subquery of the select list beside an aggregate or groups comes before the WHERE,
// but for a subquery of several columns after a comparison.
func prepareRefusals(t testing.TB, o *oracle, s stmt.Statement, args []any, readOnly bool, message string) []string {
	t.Helper()
	tooBigName := message == "string or blob too big"
	aggMisuse := strings.HasPrefix(message, "misuse of aggregate: ")
	scoped := strings.HasPrefix(message, "misuse of aggregate function ") || strings.HasPrefix(message, "misuse of aliased aggregate ")
	wideErr := message == "row value misused" || strings.HasPrefix(message, "sub-select returns ")
	lookup := func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) }
	_, isSelect := s.(*stmt.Select)
	if !tooBigName && !aggMisuse && !scoped && !wideErr {
		return nil
	}
	var columns []stmttest.TableColumn
	table, _ := tableWhere(s)
	if table.Raw != "" {
		_, columns = o.columns(t, table.Value)
	}
	if table.Raw != "" && (aggMisuse || strings.HasPrefix(message, "sub-select returns ")) {
		if first := stmttest.ListRefusal(s, columns, lookup); first != "" {
			return []string{first}
		}
	}
	// SQLite takes an aggregate of the columns of the statement alone for one of the statement, which then misuses
	// another.
	if strings.HasPrefix(message, "misuse of aggregate function ") {
		if rule := stmttest.MisuseRefusal(s, columns, lookup); rule != "" {
			return []string{rule}
		}
	}
	outer := aggMisuse && table.Raw != "" && stmttest.OuterAggregateRefusals(s, columns, lookup) != nil
	if named := stmttest.NameRefusal(s, columns, lookup); named != "" && (tooBigName || aggMisuse) {
		if aggMisuse && !outer {
			if rule := stmttest.CompetingWriteRefusal(s, lookup); rule != "" {
				return []string{rule}
			}
		}
		return []string{named}
	}
	if aggMisuse || scoped && lateral(t, o, s) || !isSelect && wideErr {
		if rule := stmttest.CompetingSubqueryRefusal(s, lookup); rule != "" {
			return []string{rule}
		}
	}
	if !isSelect && wideErr {
		if rule := wideRule(t, o, s, &sqlite.Error{Message: message}); rule != "" {
			return []string{rule}
		}
	}
	return nil
}

// listedOutcome judges the answer a, of the instance of the pair or of the other instance, to the
// call c of the statement s with the arguments args as SQLite binds them, which the rules refuse
// nothing of, and whose subqueries the engine computed as computed, or nil where it did not, by
// s4ql's rules of order:
//
//   - A literal or an argument too long gives `string or blob too big` before anything else.
//   - Then the expressions without a column of the WHERE are computed, once, as
//     [stmttest.ConstantFailure] says.
//   - A select of LIMIT 0 computes no subquery and gives no row. Every other statement computes each
//     subquery once, in the order of the text, before any of its rows: an EXISTS as
//     [stmttest.ExistsWalk] says, forward, by the model's access of its select, and a
//     scalar subquery as [subqueryFound] says. An evaluation error of the WHERE of a scalar
//     subquery is not modelled: it must be justified as [stmttest.Justify] says.
//   - Then the rows, with the values of the subqueries in their place: those of a select as
//     [pair.listedRows] says, and those of an update or a delete as [pair.writeOrder] says.
//
// It gives what is wrong with a, or "".
func (p *pair) listedOutcome(c stmttest.Call, s stmt.Statement, args []any, a answer, computed []*s4qlpb.Value, other bool) string {
	t, o := p.t, p.o
	t.Helper()
	if p.leafTooLong(s, args) {
		if a.err != tooBig {
			return "a literal or an argument is longer than the length limit"
		}
		p.count("listed: a literal or an argument too long")
		return ""
	}
	if f, err := stmttest.ConstantFailure(s, args, effectiveLengthLimit(o.limit), p.walkQuery(nil)); err != nil {
		t.Fatalf("%q: %v", c.Src, err)
	} else if f != nil {
		if !gave(a, f) {
			return fmt.Sprintf("by the rules of order an expression without a column fails first, %v", f)
		}
		p.count("listed: an expression without a column failed first")
		return ""
	}
	if q, ok := s.(*stmt.Select); ok {
		if c.Names && !other && a.err == "" {
			_, columns := o.columns(t, q.Table.Value)
			for _, kind := range stmttest.NameKinds(c.Src, q, columns) {
				p.count("names: " + kind)
			}
		}
		s = o.named(t, q)
	}
	subs := subqueriesIn(s)
	if computesNone(s, args) {
		if a.err != "" || len(a.rows) > 0 || computed != nil {
			return "a select of LIMIT 0 computes nothing and gives no row"
		}
		if why := p.listedColumns(c, a); why != "" {
			return why
		}
		if q, ok := s.(*stmt.Select); ok && c.Query && !other {
			is.NotError(t, stmttest.GroupLimitZero(q, args, p.walkQuery(nil), p.count))
		}
		p.count("listed: a select of LIMIT 0")
		return ""
	}
	// The subqueries in the order of the text. The engine gives the values of its scalar subqueries,
	// in their order, where it computed every subquery; the value of an EXISTS is the walk's.
	if !other {
		p.aggSubEmpty, p.aggSubIndex = false, false
	}
	aggSubEmpty := false
	terms := make([]stmt.Term, len(subs))
	scalars := 0
	for j, q := range subs {
		q = *o.named(t, &q)
		values, failures, failurePhase, empty := p.subqueryOutcomes(c, s, j, q, args, other)
		if (q.HasAggregate() || len(q.GroupBy) > 0) && empty {
			aggSubEmpty = true
		}
		exists := hasExistsAt(s, j)
		switch {
		case exists && failures != nil:
			if !gaveListed(a, failures[0]) {
				return fmt.Sprintf("by the rules of order subquery %v fails first, %v", j+1, failures[0])
			}
			p.count("listed: EXISTS failed before any row")
			return ""
		case exists:
			terms[j] = stmt.Term{Value: stmt.Integer(map[string]int64{"0": 0, "1": 1}[values[0]])}
			p.count("listed: EXISTS gave " + values[0])
			continue
		case computed != nil:
			v := computed[scalars]
			scalars++
			if failures != nil {
				return fmt.Sprintf("the engine computes %v for subquery %v, and by the rules it fails, %v", valueText(t, v), j+1, failures[0])
			}
			if values != nil && !slices.Contains(values, valueText(t, v)) {
				reason := fmt.Sprintf("the engine computes %v for subquery %v, and the rules %v", valueText(t, v), j+1, values)
				if len(q.GroupBy) > 0 && q.Limited() && len(q.OrderBy) > 0 {
					e := p.i.e
					if other {
						e = p.other.e
					}
					plan, cols := p.groupPlan(&q, args, e.ForcedPath())
					reason += p.spoolDiagnostics(c.Src, &q, plan, cols, true, []string{valueText(t, v)}, values)
				}
				return reason
			}
			terms[j] = valueTerm(v)
			continue
		case slices.ContainsFunc(failures, func(f stmttest.Failure) bool { return gaveListed(a, f) }):
			if !other && failures[0].Kind == stmttest.ErrSubqueryRows {
				stmttest.GroupScalarKinds(s, true, p.inTx && !p.readOnly && p.wrote, p.count)
			}
			if !other && failurePhase == "final" && a.err == "1/1: integer overflow" {
				p.aggOverflow = true
			}
			if !other && q.HasAggregate() && a.eval != nil {
				switch failurePhase {
				case "arg":
					p.count("aggregates: evaluation error in argument")
				case "outer":
					p.count("aggregates: evaluation error over results")
				}
			}
		case len(failures) > 0 && failures[0].Kind != stmttest.ErrSubqueryRows:
			return fmt.Sprintf("by the rules subquery %v fails first, %v", j+1, failures[0])
		case !q.HasAggregate() && len(q.GroupBy) == 0 && a.eval != nil && a.eval.Kind != stmttest.ErrSubqueryRows && a.eval.Span.Start >= q.Span.Start && a.eval.Span.Start < q.Span.End:
			// An evaluation error of the WHERE of a non-aggregate scalar subquery, which the walk does not model.
			if why := p.justifyListed(s, args, a.eval); why != "" {
				return why
			}
		case a.err == tooBig && p.scalarSubqueryTooBig(c, j, q, args, other):
		case failures != nil:
			return fmt.Sprintf("by the rules subquery %v fails first, %v", j+1, failures[0])
		default:
			// The engine failed on a later subquery, or computed no scalar subquery, as below tells.
			scalars++
			continue
		}
		p.count("listed: a scalar subquery failed before any row")
		return ""
	}
	if computed == nil && scalars > 0 {
		return "the engine computed no scalar subquery, and none fails by the rules"
	}
	if _, selecting := s.(*stmt.Select); !selecting && a.err == "1/1: integer overflow" {
		return "no aggregate subquery overflowed before the outer statement"
	}
	flat := flattenListed(s, terms, p.keyOf(s))
	if other {
		saved := p.i
		p.i = p.other
		defer func() { p.i = saved }()
	}
	if sel, ok := flat.(*stmt.Select); ok {
		if len(sel.GroupBy) > 0 {
			return p.grouped(c, sel, args, a, other)
		}
		if len(sel.Having) > 0 && c.Query && a.err == "" {
			// A HAVING without GROUP BY takes the one row or leaves it out, which no order of the rows changes.
			if want := o.run(t, c.Src, args...); want.err == "" {
				if a.String() != want.String() {
					return fmt.Sprintf("the engine gives %v, and SQLite %v", a, want)
				}
				p.count("listed: HAVING without GROUP BY")
				return ""
			}
		}
		if a.access != nil || c.Query || !sel.HasTable() {
			return p.listedRows(c, s, sel, args, a, true, other, aggSubEmpty)
		}
		return p.listedExec(c, sel, args, a, map[bool]*instance{false: p.i, true: p.other}[other])
	}
	if !other && hasAggregateSubquery(s) {
		p.aggSubEmpty = aggSubEmpty
		table, flatWhere := tableWhere(flat)
		if tname, cols := o.columns(t, table.Value); cols != nil {
			_, indexes := o.tableIndexes(t, tname, cols)
			sel := &stmt.Select{Table: table, Where: flatWhere}
			var wa stmttest.WriteAccess
			var ok bool
			if p.i.e.Forced() {
				wa, ok = p.forcedAccess(sel, args, p.i.e.ForcedPath())
			} else {
				wa, ok = p.modelAccess(sel, args)
			}
			if ok {
				p.aggSubIndex = stmttest.AggregateSubqueryUsesIndex(s, wa.Access, cols, indexes)
			}
		}
	}
	decided, longRecord, why := p.writeOrder(c, flat, args, a, true)
	switch {
	case decided:
		return why
	case longRecord || a.err == tooBig:
		// A record that is too long, which the walk does not model, is judged by SQLite's answer.
		p.listedTooBig = true
	case a.err == evaluationError:
		return p.justifyListed(flat, args, a.eval)
	}
	return ""
}

// justifyListed is [pair.justify] for a statement without a scalar subquery in the model of the
// pair: an evaluation error must be one that SQLite's rows show.
func (p *pair) justifyListed(s stmt.Statement, args []any, ee *expr.Error) string {
	if ee == nil {
		return "is no evaluation error"
	}
	if why := stmttest.Justify(s, args, ee.Kind, ee.Op, ee.Span.Start, nil, p.rows); why != "" {
		return fmt.Sprintf("the error %v", why)
	}
	return ""
}

// hasExistsAt reports whether the subquery of the index j of s is of EXISTS.
func hasExistsAt(s stmt.Statement, j int) bool {
	if sel, ok := s.(*stmt.Select); ok && slices.ContainsFunc(sel.Results, func(r stmt.ResultColumn) bool {
		return r.Value.Expression.Kind == stmt.ExprExists && r.Value.Expression.Subquery == j+1
	}) {
		return true
	}
	return slices.ContainsFunc(onAndWhere(s), func(c stmt.Condition) bool { return c.Operator == stmt.OpExists && c.Value.Subquery == j+1 })
}

// subqueryOutcomes of the subquery q, of the index j, of the statement s of the call c with the
// arguments args, on SQLite's state before the call: the texts of the values that it may give, as
// [oracle.run] writes them, and the failures that it may give instead. An EXISTS gives 1, 0, or a
// failure, as [stmttest.ExistsWalk] walks it forward, as every subquery reads, by the access that the
// model chooses for its select, or, where the instance's path is forced, by the access of that path,
// as [pair.forcedAccess] gives it, and by every row where neither gives one. A scalar
// subquery gives what [subqueryFound] finds, or [engine.ErrSubqueryRows] where it finds two rows;
// where that is not known, nil for both, which judges nothing.
func (p *pair) subqueryOutcomes(c stmttest.Call, s stmt.Statement, j int, q stmt.Select, args []any, other bool) ([]string, []stmttest.Failure, string, bool) {
	t, o := p.t, p.o
	t.Helper()
	if !hasExistsAt(s, j) {
		if !q.Limited() || stmttest.BoundValue(q.Limit, args) != int64(0) {
			if f, err := stmttest.ConstantFailure(&q, args, effectiveLengthLimit(o.limit), p.walkQuery(nil)); err != nil {
				t.Fatalf("%q: the constants of subquery %v: %v", c.Src, j+1, err)
			} else if f != nil {
				return nil, []stmttest.Failure{*f}, "", false
			}
		}
		if len(q.GroupBy) > 0 {
			return p.groupedScalar(c.Src, s, j, q, args, other)
		}
		if q.HasAggregate() {
			return p.aggregateSubqueryOutcome(c, j, q, args, other)
		}
		found := subqueryFound(t, o, c.Src, q, args)
		if !found.known {
			return nil, nil, "", false
		}
		v, many := found.value()
		if many {
			// The error is at the term of the subquery, its parenthesis.
			where := onAndWhere(s)
			at := where[slices.IndexFunc(where, func(c stmt.Condition) bool { return c.Value.Subquery == j+1 })].Value.Span.Start
			return nil, []stmttest.Failure{{Kind: stmttest.ErrSubqueryRows, Offset: at}}, "", false
		}
		return []string{v}, nil, "", false
	}
	table, columns := o.columns(t, q.Table.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	access := stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: stmttest.Access{Full: true}}
	e := map[bool]*instance{false: p.i, true: p.other}[other].e
	sel := &stmt.Select{Table: q.Table, Where: q.Where}
	if e.Forced() {
		if a, ok := p.forcedAccess(sel, args, e.ForcedPath()); ok {
			access = a
		}
	} else if a, ok := p.modelAccess(sel, args); ok {
		access = a
	}
	found, f, err := stmttest.ExistsWalk(&access, &stmt.Select{Table: q.Table, Where: q.Where, Limit: q.Limit}, args, effectiveLengthLimit(o.limit), p.walkQuery(nil))
	switch {
	case err != nil:
		t.Fatalf("%q: the walk of subquery %v: %v", c.Src, j+1, err)
	case f != nil:
		return nil, []stmttest.Failure{*f}, "", false
	case found:
		return []string{"1"}, nil, "", false
	}
	return []string{"0"}, nil, "", false
}

// aggregateSubqueryOutcome evaluates the aggregate scalar subquery q (at index j) on SQLite by
// s4ql's exact two-phase aggregate order, forward over the subquery's access: first per-row WHERE
// and distinct aggregate arguments in text order, then outer expressions over finalized aggregate
// results (even over zero passing rows), returning either the exact single value text or the exact
// first failure, the failure phase ("arg", "final", "outer", or ""), and whether zero inner rows passed.
func (p *pair) aggregateSubqueryOutcome(c stmttest.Call, j int, q stmt.Select, args []any, other bool) ([]string, []stmttest.Failure, string, bool) {
	t, o := p.t, p.o
	t.Helper()
	table, columns := o.columns(t, q.Table.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	access := stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: stmttest.Access{Full: true}}
	e := map[bool]*instance{false: p.i, true: p.other}[other].e
	sel := &stmt.Select{Table: q.Table, Where: q.Where}
	if e.Forced() {
		if len(q.Where) > 0 {
			a, ok := p.forcedAccess(sel, args, e.ForcedPath())
			is.True(t, ok, c.Src)
			access = a
		}
	} else {
		a, ok := p.modelAccess(sel, args)
		is.True(t, ok, c.Src)
		access = a
	}
	rangeText, rangeArgs, read, ok := stmttest.AccessText(columns, indexes, access.Access, false)
	if !ok {
		t.Fatalf("%q: the access %v of aggregate subquery %v", c.Src, access.Access, j+1)
	}
	rw := stmttest.NewRowWalk(effectiveLengthLimit(o.limit))
	where, whereArgs := rw.Where(q.Where, args)
	from := " from " + stmttest.Quote(table)
	passing, passingArgs := " where ("+where+") = 0", whereArgs
	if rangeText != "" {
		passing, passingArgs = rangeText+" and ("+where+") = 0", slices.Concat(rangeArgs, whereArgs)
	}
	argCodes, argArgs := rw.Values(stmttest.AggregateTerms(q.Results), args)
	walked := o.unlimited(t, "select "+where+", case when ("+where+") = 0 then "+argCodes+" end"+from+rangeText+read,
		slices.Concat(whereArgs, whereArgs, argArgs, rangeArgs)...)
	if walked.err != "" {
		t.Fatalf("%q: the walk of aggregate subquery %v: %v", c.Src, j+1, walked.err)
	}
	var matched int64
	for _, row := range walked.rows {
		w, a, _ := strings.Cut(row, ",")
		if w != "null" && w != "0" {
			code, err := strconv.Atoi(w)
			if err != nil {
				t.Fatalf("%q: a code %q of aggregate subquery %v", c.Src, w, j+1)
			}
			return nil, []stmttest.Failure{rw.Failure(code)}, "", false
		}
		if w == "0" {
			matched++
			if a != "null" && a != "0" {
				code, err := strconv.Atoi(a)
				if err != nil {
					t.Fatalf("%q: an argument code %q of aggregate subquery %v", c.Src, a, j+1)
				}
				return nil, []stmttest.Failure{rw.Failure(code)}, "arg", false
			}
		}
	}
	input := stmttest.AggregateInput(from, passing, read)
	fail, err := stmttest.AggregateFailure(q.Results, args, input, passingArgs, p.walkQuery(nil))
	is.NotError(t, err)
	if fail != nil {
		return nil, []stmttest.Failure{*fail}, "final", matched == 0
	}
	outerCodes, outerArgs := rw.AggregateValues([]stmt.Expression{q.Results[0].Value.Expression}, args)
	if outerCodes != "null" {
		outer := o.unlimited(t, "select "+outerCodes+", count(*)"+input, slices.Concat(outerArgs, passingArgs)...)
		if outer.err != "" {
			t.Fatalf("%q: the outer walk of aggregate subquery %v: %v", c.Src, j+1, outer.err)
		}
		if len(outer.rows) == 1 {
			codeText, _, _ := strings.Cut(outer.rows[0], ",")
			if codeText != "null" && codeText != "0" {
				code, err := strconv.Atoi(codeText)
				if err != nil {
					t.Fatalf("%q: an outer code %q of aggregate subquery %v", c.Src, codeText, j+1)
				}
				return nil, []stmttest.Failure{rw.Failure(code)}, "outer", matched == 0
			}
		}
	}
	resText, resArgs := stmttest.TermText(q.Results[0].Value, nil, args)
	want := o.unlimited(t, "select "+resText+input, slices.Concat(resArgs, passingArgs)...)
	if want.err != "" {
		t.Fatalf("%q: the value of aggregate subquery %v: %v", c.Src, j+1, want.err)
	}
	return []string{splitValues(t, want.rows[0])[0]}, nil, "", matched == 0
}

// forcedAccess of the select sel, of a table and a WHERE, with the arguments args, on an engine that
// forces the path: the access that the engine's path gives it, as [engine.PathAccessOfSelect] says,
// forward, and true; or false where it gives none, as for a select without WHERE, which reads every
// row. It asks for the access of the parsed select, since s4ql refuses some of the text that
// [stmttest.SelectText] writes, such as the parentheses of -("k").
func (p *pair) forcedAccess(sel *stmt.Select, args []any, path engine.Path) (stmttest.WriteAccess, bool) {
	t, o := p.t, p.o
	t.Helper()
	table, columns := o.columns(t, sel.Table.Value)
	if columns == nil {
		return stmttest.WriteAccess{}, false
	}
	cis, indexes := o.tableIndexes(t, table, columns)
	path.Forward, path.Backward = true, false
	got, ok := engine.PathAccessOfSelect(sel, createTableOf(table, columns), cis, values(args), path)
	if !ok {
		return stmttest.WriteAccess{}, false
	}
	a := accessOf(got)
	guard, ok := stmttest.AccessRange(columns, indexes, a)
	return stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: a, Range: guard}, ok
}

// scalarSubqueryTooBig reports whether the scalar subquery q, of the index j, of the call c with
// the arguments args fails with `string or blob too big` from a text expression with a column in
// its WHERE before it finds its rows, as the engine reads q by its access.
func (p *pair) scalarSubqueryTooBig(c stmttest.Call, j int, q stmt.Select, args []any, other bool) bool {
	t, o := p.t, p.o
	t.Helper()
	if q.Limited() && stmttest.BoundValue(q.Limit, args) == int64(0) {
		return false
	}
	table, columns := o.columns(t, q.Table.Value)
	if columns == nil {
		return false
	}
	_, indexes := o.tableIndexes(t, table, columns)
	sel := &stmt.Select{Table: q.Table, Where: q.Where}
	if q.Limited() {
		sel.OrderBy, sel.Limit = q.OrderBy, q.Limit
	}
	access := stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: stmttest.Access{Full: true}}
	forced := map[bool]*instance{false: p.i, true: p.other}[other].e.Forced()
	if a, ok := p.modelAccess(sel, args); ok && !forced {
		access = a
	}
	if access.Access.None {
		return false
	}
	var primary []stmttest.IndexKeyColumn
	for _, pos := range stmttest.KeyOf(columns) {
		primary = append(primary, stmttest.IndexKeyColumn{Position: pos})
	}
	var order []stmttest.IndexKeyColumn
	switch {
	case access.Access.Sorted:
		for _, ob := range q.OrderBy {
			order = append(order, stmttest.IndexKeyColumn{Position: stmttest.ColumnOf(columns, ob.Name), Descending: ob.Descending})
		}
		order = append(order, primary...)
	case access.Access.Index != "":
		ix := indexes[slices.IndexFunc(indexes, func(ix stmttest.TableIndex) bool { return ix.Name == access.Access.Index })]
		order = slices.Clone(ix.Columns)
		for _, pk := range primary {
			if !slices.ContainsFunc(order, func(c stmttest.IndexKeyColumn) bool { return c.Position == pk.Position }) {
				order = append(order, pk)
			}
		}
	default:
		order = primary
	}
	var by []string
	for _, col := range order {
		term := stmttest.Quote(columns[col.Position].Name)
		if col.Descending != (access.Access.Delivered && access.Access.Backward) {
			term += " desc"
		}
		by = append(by, term)
	}
	var rangeConds []string
	var rangeArgs []any
	for _, cond := range access.Range {
		if cond.Operator == stmt.OpIsNull {
			rangeConds = append(rangeConds, stmttest.Quote(cond.Column.Value)+" is null")
			continue
		}
		text, bound := stmttest.TermText(cond.Value, nil, args)
		rangeConds = append(rangeConds, stmttest.Quote(cond.Column.Value)+" "+cond.Operator.String()+" "+text)
		rangeArgs = append(rangeArgs, bound...)
	}
	rangeText := ""
	if len(rangeConds) > 0 {
		rangeText = " where " + strings.Join(rangeConds, " and ")
	}
	rw := stmttest.NewRowWalk(effectiveLengthLimit(o.limit))
	where, whereArgs := rw.Where(q.Where, args)
	walked := o.unlimited(t, "select "+where+" from "+stmttest.Quote(table)+rangeText+" order by "+strings.Join(by, ", "), slices.Concat(whereArgs, rangeArgs)...)
	if walked.err != "" {
		t.Fatalf("%q: the walk of subquery %v: %v", c.Src, j+1, walked.err)
	}
	stop := 2
	if q.Limited() && stmttest.BoundValue(q.Limit, args) == int64(1) {
		stop = 1
	}
	found := 0
	for _, row := range walked.rows {
		switch row {
		case "null":
			continue
		case "0":
			found++
			if !forced && found >= stop {
				return false
			}
			continue
		}
		code, err := strconv.Atoi(row)
		if err != nil {
			t.Fatalf("%q: a code %q of the walk of subquery %v", c.Src, row, j+1)
		}
		if rw.Failure(code).Kind == expr.ErrTooLong {
			return true
		}
		if !forced {
			return false
		}
	}
	return false
}

// gaveListed reports whether the answer got is the failure f, as [gave] says, or, for
// [stmttest.ErrSubqueryRows], that error at the offset of f.
func gaveListed(got answer, f stmttest.Failure) bool {
	if f.Op == stmt.ExprAggregate {
		if len(got.before) != 0 {
			return false
		}
		if f.Kind == expr.ErrOverflow {
			return got.err == f.String()
		}
		return gave(got, &f) && got.eval.Aggregate == f.Aggregate && got.eval.Span.End == f.End && got.message == f.String()
	}
	if f.Kind == stmttest.ErrSubqueryRows {
		return len(got.before) == 0 && len(got.rows) == 0 && got.eval != nil && got.eval.Kind == f.Kind && got.eval.Span.Start == f.Offset
	}
	return gave(got, &f)
}

// keyOf the table of the statement s: the name of the first column of its primary key, as SQLite
// stores it, or the zero Name where SQLite has no such table, or s has none.
func (p *pair) keyOf(s stmt.Statement) stmt.Name {
	table, _ := tableWhere(s)
	if table.Raw == "" {
		return stmt.Name{}
	}
	_, columns := p.o.columns(p.t, table.Value)
	for _, c := range columns {
		if c.PrimaryKey {
			return stmt.Name{Raw: stmttest.Quote(c.Name), Value: c.Name}
		}
	}
	return stmt.Name{}
}

// flattenListed of the statement s, whose subqueries give the values terms, in their order: s
// without subqueries, each scalar subquery replaced by its value, an EXISTS in the select list by 1
// or 0, an EXISTS of 1 in the WHERE left out, and one of 0 replaced by a test of the column key for
// NULL, which no row passes, and which stops the conditions after it, as a condition that is not true
// does.
func flattenListed(s stmt.Statement, terms []stmt.Term, key stmt.Name) stmt.Statement {
	where := func(cs []stmt.Condition) []stmt.Condition {
		var flat []stmt.Condition
		for _, c := range cs {
			switch {
			case c.Operator == stmt.OpExists && terms[c.Value.Subquery-1].Value == stmt.Value(stmt.Integer(1)):
				continue
			case c.Operator == stmt.OpExists:
				c = stmt.Condition{Column: key, Operator: stmt.OpIsNull}
			case c.Value.Subquery > 0:
				c.Value = stmt.Term{Value: terms[c.Value.Subquery-1].Value, Span: c.Value.Span}
			}
			flat = append(flat, c)
		}
		return flat
	}
	switch s := s.(type) {
	case *stmt.Select:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		f.Results = slices.Clone(s.Results)
		for k, r := range f.Results {
			if e := r.Value.Expression; e.Kind == stmt.ExprExists {
				f.Results[k].Value = stmt.Term{Value: terms[e.Subquery-1].Value, Span: r.Value.Span}
			}
		}
		return &f
	case *stmt.Update:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		return &f
	case *stmt.Delete:
		f := *s
		f.Where, f.Subqueries = where(s.Where), nil
		return &f
	}
	return s
}

// listedColumns judges the names and the declared types of the columns of the answer a to the call
// c, of a query that succeeded: SQLite's, as it prepares the text.
func (p *pair) listedColumns(c stmttest.Call, a answer) string {
	if !c.Query || a.err != "" {
		return ""
	}
	if want := p.o.columnNames(p.t, c.Src); a.columns != want {
		return fmt.Sprintf("the columns are %q, and SQLite's %q", a.columns, want)
	}
	return ""
}

// columnNames of the statement of src as SQLite prepares it, each as its name and declared type, as
// [oracle.run] gives them, without running it.
func (o *oracle) columnNames(t testing.TB, src string) string {
	t.Helper()
	s, _, err := o.c.PrepareFirst(src)
	is.NotError(t, err)
	defer func() { _ = s.Finalize() }()
	var columns []string
	for i := range s.ColumnCount() {
		columns = append(columns, s.ColumnName(i)+" "+s.ColumnDeclType(i))
	}
	return strings.Join(columns, ", ")
}

// listedExec judges the answer a of the instance i to the call c, through [engine.Conn.Exec], of a
// select, flat, without subqueries, with the arguments args, which reads every row that it gives and
// reports no access: as [pair.listedRows] does with the access of the same call through
// [engine.Conn.Query] on i, which changes nothing, read forward or backward, either of which i may
// draw for each call, or, where the access delivers an ORDER BY, in its one direction.
//
// An instance without a connection, which cannot run the call again, takes the model's access in place of the query's, where its engine reads by the rules' path; where
// it forces another, an evaluation error must be one that SQLite's rows show, and a success is taken.
func (p *pair) listedExec(c stmttest.Call, f *stmt.Select, args []any, a answer, i *instance) string {
	p.t.Helper()
	var access engine.Access
	switch {
	case i.c == nil && i.e.Forced() && f.HasAggregate():
		if fa, ok := p.forcedAccess(&stmt.Select{Table: f.Table, Alias: f.Alias, Qualified: f.Qualified, Where: f.Where}, args, i.e.ForcedPath()); ok {
			access = engineAccessOf(fa.Access)
		} else {
			access = engine.Access{Full: true}
		}
	case i.c == nil && i.e.Forced():
		p.count("listed: loose, an exec of a select on a forced path")
		if a.err == evaluationError {
			return p.justifyListed(f, args, a.eval)
		}
		return ""
	case i.c == nil:
		modelled, ok := p.modelEngineAccess(f, args)
		if !ok {
			if f.HasAggregate() {
				access = engine.Access{Full: true}
				break
			}
			p.count("listed: loose, an exec of a select whose access the model does not take")
			if a.err == evaluationError {
				return p.justifyListed(f, args, a.eval)
			}
			return ""
		}
		access = modelled
	default:
		queried := i.queryValues(c.Src, values(c.Args))
		if queried.access == nil {
			return fmt.Sprintf("the query of the same call reports no access, and gives %v", queried)
		}
		if failure := p.checkAccess(f, args, queried); failure != "" {
			return failure
		}
		if f.HasAggregate() && queried.access.Backward {
			return "the engine ran an aggregate query backward"
		}
		access = *queried.access
	}
	directions := []bool{false, true}
	if access.Delivered {
		directions = []bool{access.Backward}
	} else if f.HasAggregate() {
		directions = []bool{false}
	}
	var why string
	for _, backward := range directions {
		access.Backward = backward
		read := a
		read.access = &access
		if why = p.listedRows(c, f, f, args, read, false, true, false); why == "" {
			return ""
		}
	}
	return why
}

// modelEngineAccess of the select f, flat, without subqueries, with the arguments args: the access
// that the model chooses for it, as [pair.modelAccess] gives it, as [engine.Rows.Access] would give
// it, forward where it does not deliver an ORDER BY; or every row of a select without WHERE and
// ORDER BY; and false where the model takes neither.
func (p *pair) modelEngineAccess(f *stmt.Select, args []any) (engine.Access, bool) {
	p.t.Helper()
	if f.Where == nil && f.OrderBy == nil {
		return engine.Access{Full: true}, true
	}
	modelled, ok := p.modelAccess(f, args)
	if !ok {
		return engine.Access{}, false
	}
	return engineAccessOf(modelled.Access), true
}

func engineAccessOf(m stmttest.Access) engine.Access {
	bound := func(v any) *s4qlpb.Value {
		if v == nil {
			return nil
		}
		return values([]any{v})[0]
	}
	access := engine.Access{None: m.None, Full: m.Full, Index: m.Index, Lower: bound(m.Lower), Upper: bound(m.Upper), LowerOpen: m.LowerOpen, UpperOpen: m.UpperOpen,
		Backward: m.Delivered && m.Backward, Delivered: m.Delivered, Sorted: m.Sorted}
	// A pin of NULL, by IS NULL, is a value of NULL, as [values] gives it.
	pins := values(m.Pins)
	if m.Get {
		access.Point = pins
	} else {
		access.Equal = pins
	}
	if m.Points != nil {
		access.Points, access.After = append([]*s4qlpb.Value{}, values(m.Points)...), values(m.After)
	}
	return access
}

// listedRows judges the answer a to the call c of a select, flat, without subqueries, with the
// arguments args, by s4ql's rules of order, on the access that the answer reports, as
// [engine.Rows.Access] gives it with the direction that the engine drew:
//
//   - The access reads the rows of its range in the order of its key, or in its reverse, or, where it
//     sorts them, in the order of the ORDER BY and then of the primary key, or of its reverse. On each
//     row the WHERE is computed, as [stmttest.RowWalk.Where] says.
//   - Without an ORDER BY of an alias of an expression, each row that the WHERE holds for is given as
//     it is read, and its result columns are computed then, in the order of the text, as
//     [stmttest.RowWalk.Values] says, until the LIMIT has as many rows.
//   - With one, the key of each such expression is computed for every row that the WHERE holds for,
//     in the order of the ORDER BY, before any row is given; the rows are sorted by the ORDER BY, and
//     then by the primary key, or its reverse, and the other result columns are computed as each row
//     is given, until the LIMIT has as many rows.
//
// The rows that come before a failure, or all of them, must be SQLite's, in that order, and the
// failure the first that the walk finds. The columns must be SQLite's. When checkAccess is true,
// the reported access is checked against the model through [pair.checkAccess]. A select without
// FROM gives its one row so. It gives what is wrong with a, or "".
func (p *pair) listedRows(c stmttest.Call, orig stmt.Statement, f *stmt.Select, args []any, a answer, checkAccess, other, aggSubEmpty bool) string {
	t, o := p.t, p.o
	t.Helper()
	limit := int64(-1)
	if f.Limited() {
		limit = stmttest.BoundValue(f.Limit, args).(int64)
	}
	rw := stmttest.NewRowWalk(effectiveLengthLimit(o.limit))
	// keyed are the items of the select list that the ORDER BY sorts by through their alias, and keys
	// their expressions, in the order of the ORDER BY.
	keyed := map[int]bool{}
	var keys []stmt.Expression
	for _, ob := range f.OrderBy {
		if ob.Result > 0 && f.Results[ob.Result-1].Value.Expression.Present() {
			keyed[ob.Result-1] = true
			keys = append(keys, f.Results[ob.Result-1].Value.Expression)
		}
	}
	var listed []stmt.Expression
	var texts []string
	var textArgs []any
	for k, r := range f.Results {
		switch {
		case r.Star:
			texts = append(texts, "*")
		case r.Column.Raw != "":
			texts = append(texts, stmttest.Quote(r.Column.Value))
		default:
			text, bound := stmttest.TermText(r.Value, nil, args)
			texts, textArgs = append(texts, text), append(textArgs, bound...)
			if !keyed[k] {
				listed = append(listed, r.Value.Expression)
			}
		}
	}
	if f.Results == nil {
		texts = []string{"*"}
		if f.Columns != nil {
			texts = nil
			for _, n := range f.Columns {
				texts = append(texts, stmttest.Quote(n.Value))
			}
		}
	}
	results, resultArgs := rw.Values(listed, args)
	if !f.HasTable() {
		rows := o.unlimited(t, "select "+results, resultArgs...)
		if rows.err != "" {
			t.Fatalf("%q: the walk of the select list: %v", c.Src, rows.err)
		}
		var wantRows []string
		if listedNeed(rows.rows, limit) > 0 {
			want := o.unlimited(t, "select "+strings.Join(texts, ", "), textArgs...)
			if want.err != "" {
				t.Fatalf("%q: the rows of the select list: %v", c.Src, want.err)
			}
			wantRows = want.rows
		}
		if why := p.listedGiven(c, a, rw, rows.rows, wantRows, limit, false); why != "" {
			return why
		}
		p.count("listed: a select without FROM")
		return ""
	}
	if a.access == nil {
		return "the engine reports no access of a query that failed on no subquery"
	}
	// The rows are judged by the access that the engine reports, which must be the model's choice.
	if checkAccess {
		if failure := p.checkAccess(f, args, a); failure != "" {
			return failure
		}
	}
	table, columns := o.columns(t, f.Table.Value)
	ct := createTableOf(table, columns)
	cis, tableIndexes := o.tableIndexes(t, table, columns)
	key := accessKey(*a.access, ct, cis)
	rangeText, rangeArgs := accessRange(*a.access, ct, key)
	var primary []string
	for _, position := range ct.GetPrimaryKey() {
		term := stmttest.Quote(ct.GetColumns()[position].GetName())
		if a.access.Backward {
			term += " desc"
		}
		primary = append(primary, term)
	}
	read := orderOf(key, a.access.Backward)
	if keys == nil && a.access.Sorted {
		var by []string
		for _, ob := range f.OrderBy {
			name := stmttest.OrderedName(f, ob)
			if name.Raw == "" {
				continue
			}
			term := stmttest.Quote(name.Value)
			if ob.Descending {
				term += " desc"
			}
			by = append(by, term)
		}
		read = " order by " + strings.Join(append(by, primary...), ", ")
	}
	where, whereArgs := rw.Where(f.Where, args)
	from := " from " + stmttest.Quote(table)
	if a.access.None {
		rangeText, rangeArgs = " where 0", nil
	}
	passing := " where (" + where + ") = 0"
	passingArgs := whereArgs
	if rangeText != "" {
		passing, passingArgs = rangeText+" and ("+where+") = 0", slices.Concat(rangeArgs, whereArgs)
	}
	if f.HasAggregate() {
		if a.access.Backward {
			return "the engine ran an aggregate query backward"
		}
		argCodes, argArgs := rw.Values(stmttest.AggregateTerms(f.Results), args)
		walked := o.unlimited(t, "select "+where+", case when ("+where+") = 0 then "+argCodes+" end"+from+rangeText+read,
			slices.Concat(whereArgs, whereArgs, argArgs, rangeArgs)...)
		if walked.err != "" {
			t.Fatalf("%q: the walk of the rows: %v", c.Src, walked.err)
		}
		var matched int64
		for _, row := range walked.rows {
			w, argCode, _ := strings.Cut(row, ",")
			if w != "null" && w != "0" {
				return p.listedGiven(c, a, rw, []string{w}, nil, -1, true)
			}
			if w == "0" {
				matched++
				if argCode != "null" && argCode != "0" {
					why := p.listedGiven(c, a, rw, []string{argCode}, nil, -1, true)
					if why == "" && !other && a.eval != nil {
						p.count("aggregates: evaluation error in argument")
					}
					return why
				}
			}
		}
		input := stmttest.AggregateInput(from, passing, read)
		fail, err := stmttest.AggregateFailure(f.Results, args, input, passingArgs, p.walkQuery(nil))
		is.NotError(t, err)
		if fail != nil {
			if !gaveListed(a, *fail) {
				return fmt.Sprintf("aggregate finalization requires %v", fail)
			}
			if c.Query && !other {
				p.count(stmttest.AggregateFailureKind(*fail))
			}
			if a.err == "1/1: integer overflow" {
				p.aggOverflow = true
			}
			return ""
		}
		outerCodes, outerArgs := rw.AggregateValues(listed, args)
		if outerCodes != "null" {
			outer := o.unlimited(t, "select "+outerCodes+", count(*)"+input, slices.Concat(outerArgs, passingArgs)...)
			if outer.err != "" {
				t.Fatalf("%q: the outer aggregate walk: %v", c.Src, outer.err)
			}
			if len(outer.rows) == 1 {
				codeText, _, _ := strings.Cut(outer.rows[0], ",")
				if codeText != "null" && codeText != "0" {
					why := p.listedGiven(c, a, rw, []string{codeText}, nil, -1, true)
					if why == "" && !other && a.eval != nil {
						p.count("aggregates: evaluation error over results")
					}
					return why
				}
			}
		}
		want := o.unlimited(t, "select "+strings.Join(texts, ", ")+input, slices.Concat(textArgs, passingArgs)...)
		if want.err != "" {
			t.Fatalf("%q: the aggregate row: %v", c.Src, want.err)
		}
		if why := p.listedGiven(c, a, rw, []string{"null"}, want.rows, -1, true); why != "" {
			return why
		}
		if c.Query && !other {
			p.aggMatched = matched
			var total int64
			if totalAns := o.unlimited(t, "select count(*)"+from); totalAns.err == "" && len(totalAns.rows) == 1 {
				total, _ = strconv.ParseInt(totalAns.rows[0], 10, 64)
			}
			var perRow [][]any
			if calls := stmttest.AggregateTerms(f.Results); matched > 0 && len(calls) > 0 {
				var exprs []string
				var exprArgs []any
				for _, e := range calls {
					et, eb := stmttest.ExpressionText(e, args)
					exprs, exprArgs = append(exprs, et), append(exprArgs, eb...)
				}
				perRow = o.rawRows(t, "select "+strings.Join(exprs, ", ")+from+passing+read, slices.Concat(exprArgs, passingArgs)...)
			}
			numeric, err := stmttest.NumericKinds(f.Results, perRow, accessOf(*a.access), p.inTx && !p.readOnly && p.wrote, p.walkQuery(nil))
			is.NotError(t, err)
			for _, k := range numeric {
				p.count(k)
			}
			_, origWhere := tableWhere(orig)
			for _, k := range stmttest.AggregateKinds(f.Results, matched, total, len(origWhere) > 0, perRow) {
				p.count(k)
			}
			if p.inTx && !p.readOnly && p.wrote {
				p.count("aggregates: ok in a write transaction after its own writes")
			}
			p.countAggregateSubquerySelect(orig, a, columns, tableIndexes, aggSubEmpty)
		}
		return ""
	}
	if keys == nil {
		// The WHERE and then the select list of each row, in the order of the access, as it is given.
		walked := o.unlimited(t, "select "+where+", "+results+from+rangeText+read, slices.Concat(whereArgs, resultArgs, rangeArgs)...)
		if walked.err != "" {
			t.Fatalf("%q: the walk of the rows: %v", c.Src, walked.err)
		}
		var codes []string
		for _, row := range walked.rows {
			w, r, _ := strings.Cut(row, ",")
			if w == "null" {
				continue
			}
			if w != "0" {
				codes = append(codes, w)
				break
			}
			codes = append(codes, r)
		}
		var wantRows []string
		if need := listedNeed(codes, limit); need > 0 {
			want := o.unlimited(t, "select "+strings.Join(texts, ", ")+from+passing+read+" limit "+fmt.Sprint(need), slices.Concat(textArgs, passingArgs)...)
			if want.err != "" {
				t.Fatalf("%q: the rows of the select list: %v", c.Src, want.err)
			}
			wantRows = want.rows
		}
		if why := p.listedGiven(c, a, rw, codes, wantRows, limit, true); why != "" {
			return why
		}
		if c.Query && !other && a.err == "" {
			p.countAggregateSubquerySelect(orig, a, columns, tableIndexes, aggSubEmpty)
		}
		return ""
	}
	// The keys of every row that the WHERE holds for, in the order of the access, before any row.
	keyCodes, keyArgs := rw.Values(keys, args)
	walked := o.unlimited(t, "select "+where+", case when ("+where+") = 0 then "+keyCodes+" end"+from+rangeText+read, slices.Concat(whereArgs, whereArgs, keyArgs, rangeArgs)...)
	if walked.err != "" {
		t.Fatalf("%q: the walk of the keys: %v", c.Src, walked.err)
	}
	for _, row := range walked.rows {
		w, k, _ := strings.Cut(row, ",")
		if w != "null" && w != "0" {
			return p.listedGiven(c, a, rw, []string{w}, nil, -1, true)
		}
		if k != "null" && k != "0" {
			number, err := strconv.Atoi(k)
			if err != nil {
				t.Fatalf("%q: a code %q of the walk", c.Src, k)
			}
			f := rw.Failure(number)
			if !gave(a, &f) {
				return fmt.Sprintf("by the rules of order a key of the sort fails first, %v", f)
			}
			if c.Query && len(a.before) > 0 {
				return fmt.Sprintf("the engine gives the rows %v before a key of the sort fails", a.before)
			}
			p.count("listed: a key of the sort failed")
			return ""
		}
	}
	var by []string
	var orderArgs []any
	for _, ob := range f.OrderBy {
		var term string
		switch name := stmttest.OrderedName(f, ob); {
		case ob.Result > 0 && f.Results[ob.Result-1].Value.Expression.Present():
			text, bound := stmttest.ExpressionText(f.Results[ob.Result-1].Value.Expression, args)
			term, orderArgs = text, append(orderArgs, bound...)
		case name.Raw == "":
			continue
		default:
			term = stmttest.Quote(name.Value)
		}
		if ob.Descending {
			term += " desc"
		}
		by = append(by, term)
	}
	given := " order by " + strings.Join(append(by, primary...), ", ")
	rows := o.unlimited(t, "select "+results+from+passing+given, slices.Concat(resultArgs, passingArgs, orderArgs)...)
	if rows.err != "" {
		t.Fatalf("%q: the walk of the select list: %v", c.Src, rows.err)
	}
	var wantRows []string
	if need := listedNeed(rows.rows, limit); need > 0 {
		want := o.unlimited(t, "select "+strings.Join(texts, ", ")+from+passing+given+" limit "+fmt.Sprint(need), slices.Concat(textArgs, passingArgs, orderArgs)...)
		if want.err != "" {
			t.Fatalf("%q: the rows of the select list: %v", c.Src, want.err)
		}
		wantRows = want.rows
	}
	if why := p.listedGiven(c, a, rw, rows.rows, wantRows, limit, true); why != "" {
		return why
	}
	p.count("listed: a select sorted by an alias of an expression")
	if c.Query && !other && a.err == "" {
		p.countAggregateSubquerySelect(orig, a, columns, tableIndexes, aggSubEmpty)
	}
	return ""
}

// countAggregateSubquerySelect records coverage kinds for a compared SELECT with an aggregate
// scalar subquery.
func (p *pair) countAggregateSubquerySelect(orig stmt.Statement, a answer, columns []stmttest.TableColumn, indexes []stmttest.TableIndex, aggSubEmpty bool) {
	if !hasAggregateSubquery(orig) {
		return
	}
	if !aggSubEmpty {
		stmttest.GroupScalarKinds(orig, false, p.inTx && !p.readOnly && p.wrote, p.count)
	}
	p.count("aggregates: subquery in SELECT")
	for _, k := range stmttest.NumericSubqueryKinds(orig, p.inTx && !p.readOnly && p.wrote) {
		p.count(k)
	}
	if aggSubEmpty {
		p.count("aggregates: subquery with empty inner result")
	}
	if a.access != nil && stmttest.AggregateSubqueryUsesIndex(orig, accessOf(*a.access), columns, indexes) {
		p.count("aggregates: subquery with index used by outer access")
	}
	if p.inTx && !p.readOnly && p.wrote {
		p.count("aggregates: subquery in a write transaction after its own writes")
	}
}

// listedGiven judges the answer a to the call c of a select whose rows, in the order in which they
// are given, have the codes of the walk rw, "null" for a row whose result columns all succeed, and
// otherwise the code of its first failure, which ends the walk, and the texts want, up to the LIMIT
// of limit rows, or none where it is negative. When hasTable is true, a succeeding select is counted
// under "listed: no row" or "listed: rows".
func (p *pair) listedGiven(c stmttest.Call, a answer, rw *stmttest.RowWalk, codes, want []string, limit int64, hasTable bool) string {
	for n, code := range codes {
		if limit >= 0 && int64(n) >= limit {
			break
		}
		if code == "null" {
			continue
		}
		number, err := strconv.Atoi(code)
		if err != nil {
			p.t.Fatalf("%q: a code %q of the walk", c.Src, code)
		}
		f := rw.Failure(number)
		if !gave(a, &f) {
			return fmt.Sprintf("by the rules of order the first failure is %v, after %v rows", f, n)
		}
		if c.Query && !slices.Equal(a.before, want[:min(n, len(want))]) {
			return fmt.Sprintf("the engine gives the rows %v before its failure, and the rules %v", a.before, want[:min(n, len(want))])
		}
		p.count(fmt.Sprint("listed: a failure ", map[bool]string{true: "at the first row", false: "at a later row"}[n == 0]))
		return ""
	}
	if a.err != "" {
		return "by the rules of order the select fails nowhere"
	}
	if limit >= 0 && int64(len(want)) > limit {
		want = want[:limit]
	}
	if c.Query && !slices.Equal(a.rows, want) {
		return fmt.Sprintf("the engine gives the rows %v, and the rules, in their order, %v", a.rows, want)
	}
	if why := p.listedColumns(c, a); why != "" {
		return why
	}
	if hasTable {
		p.count(map[bool]string{true: "listed: no row", false: "listed: rows"}[len(want) == 0])
	}
	return ""
}

// accessRange of the access a, whose key is key, of the table ct: the conditions, after " where ",
// that hold for a row exactly where a reads it, and the arguments of their parameters; or "" where it
// reads every row.
func accessRange(a engine.Access, ct *s4qlpb.CreateTable, key []keyColumn) (string, []any) {
	var conditions []string
	var bound []any
	arg := func(v *s4qlpb.Value) any { return stmttest.BoundValue(valueTerm(v), nil) }
	pin := func(name string, v *s4qlpb.Value) {
		if v.HasNull() {
			conditions = append(conditions, stmttest.Quote(name)+" is null")
			return
		}
		conditions, bound = append(conditions, stmttest.Quote(name)+" = ?"), append(bound, arg(v))
	}
	if a.Point != nil {
		for k, position := range ct.GetPrimaryKey() {
			pin(ct.GetColumns()[position].GetName(), a.Point[k])
		}
	}
	for k, v := range a.Equal {
		pin(key[k].name, v)
	}
	if a.Points != nil {
		var points []string
		for _, v := range a.Points {
			points, bound = append(points, "?"), append(bound, arg(v))
		}
		conditions = append(conditions, stmttest.Quote(key[len(a.Equal)].name)+" in ("+strings.Join(points, ", ")+")")
	}
	for k, v := range a.After {
		pin(key[len(a.Equal)+1+k].name, v)
	}
	if a.Lower != nil {
		op := map[bool]string{false: " >= ?", true: " > ?"}[a.LowerOpen]
		conditions, bound = append(conditions, stmttest.Quote(key[a.Pinned()].name)+op), append(bound, arg(a.Lower))
	}
	if a.Upper != nil {
		op := map[bool]string{false: " <= ?", true: " < ?"}[a.UpperOpen]
		conditions, bound = append(conditions, stmttest.Quote(key[a.Pinned()].name)+op), append(bound, arg(a.Upper))
	}
	if conditions == nil {
		return "", nil
	}
	return " where " + strings.Join(conditions, " and "), bound
}

func TestPair_selectList(t *testing.T) {
	t.Run("should check competing aggregate errors before those of a correlated filter", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{"create table t(x int primary key) strict, without rowid", "create table u(y int primary key) strict, without rowid", "create table v(a int primary key, b int) strict, without rowid"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		wide := "x=(select * from v)"
		terms := []string{
			"x=(select sum(x+y) from u where avg(y)>0)",
			"x=(select count(*) from u where sum(x)>0)",
			"x=(select count(*) from u where sum(y)>0)",
			"x=(select sum(y) as m from u where m>0)",
			"exists (select x from u)",
			"x=(select x from u)",
		}
		check := func(filter string) {
			t.Helper()
			src := "select x from t where " + filter
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true, Query: true}), src)
		}
		for _, left := range terms {
			check(left + " and " + wide)
			check(wide + " and " + left)
			for _, right := range terms {
				check(left + " and " + right + " and " + wide)
				check(left + " and " + wide + " and " + right)
				check(wide + " and " + left + " and " + right)
			}
		}
		for _, head := range []string{"update t set x=1", "delete from t"} {
			wide := "x=(select * from v)"
			corr := "x=(select sum(x+y) from u where avg(y)>0)"
			for _, filter := range []string{wide + " and " + corr, corr + " and " + wide} {
				src := head + " where " + filter
				t.Run(src, func(t *testing.T) {
					want := fmt.Sprintf("s4ql: not supported: competing subquery errors in WHERE (at offset %d)", strings.LastIndex(src, "(select"))
					is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
					is.Equal(t, want, p.last.message, src)
				})
			}
		}
		for _, fn := range []string{"count", "sum", "avg"} {
			local := "x=(select count(*) from t where count(*)>0)"
			correlated := "x=(select count(*) from u where " + fn + "(x)>0)"
			for _, head := range []string{"select x from t", "update t set x=1", "delete from t"} {
				for _, filter := range []string{
					local + " and " + correlated,
					correlated + " and " + local,
					local + " and x=(select " + fn + "(x+y) from u where avg(y)>0)",
					correlated,
					local + " and x=(select " + fn + "(x) from u where avg(y)>0)",
				} {
					src := head + " where " + filter
					t.Run(src, func(t *testing.T) {
						want := fmt.Sprintf("s4ql: not supported: competing subquery errors in WHERE (at offset %d)", strings.LastIndex(src, "(select"))
						if filter == correlated {
							want = "misuse of aggregate: " + fn + "()"
						} else if at := strings.Index(src, fn+"(x) from u"); at >= 0 {
							want = fmt.Sprintf("s4ql: not supported: aggregate of columns outside a subquery alone (at offset %d)", at+len(fn)+1)
						}
						is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: strings.HasPrefix(head, "select"), Supported: true}), src)
						is.Equal(t, want, p.last.message, src)
					})
				}
			}
		}
	})
	t.Run("should judge a subquery on a forced index by its access also where the text of its WHERE needs parentheses", func(t *testing.T) {
		path := engine.Path{Index: "tv"}
		options := engine.Options{}
		options.Path(path)
		for _, c := range []stmttest.Call{
			{Src: `select min(-k) as x1 from t where (select max(v) from t where -"k" > -3) <> "k"`, Query: true},
			{Src: "select min(k) from t where (select count(*) from t where lower(a || 'x') = 'bx') <> k", Query: true},
			{Src: "select k from t where k > ? and (select count(*) from t where lower(a || ?) = ?) = 1 order by k", Args: []any{int64(0), "x", "bx"}, Query: true},
			// By the index the subquery finds the row of k = 2 before the one of k = 1, which fails.
			{Src: "select k from t where exists (select k from t where -k < 0 and 10 / (k - 1) > 0) order by k", Query: true},
			{Src: "update t set a = 'c' where k = (select min(k) from t where lower(a || 'x') = 'bx')"},
		} {
			c.Supported = true
			t.Run(c.Src, func(t *testing.T) {
				p := newPair(t, newInstance(t, options), tally{})
				for _, src := range []string{
					"create table t (k int primary key, v int, a text) strict, without rowid",
					"create index tv on t (v)",
					"insert into t values (1, 20, 'A')",
					"insert into t values (2, 10, 'B')",
				} {
					is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
				}
				is.Equal(t, "", p.step(c), c.Src)
				is.Equal(t, "", p.last.err, c.Src)

				s, err := stmt.Check(c.Src)
				is.NotError(t, err)
				q := subqueriesIn(s)[0]
				a, ok := p.forcedAccess(&stmt.Select{Table: q.Table, Where: q.Where}, c.Args, path)
				is.True(t, ok, c.Src)
				is.Equal(t, "tv", a.Access.Index, c.Src)
			})
		}
	})
	t.Run("should judge an exec of an aggregate on a forced index by its access without a connection", func(t *testing.T) {
		options := engine.Options{}
		options.Path(engine.Path{Index: "tv"})
		p := newPair(t, newInstance(t, options), tally{})
		for _, src := range []string{
			"create table t (k int primary key, v int) strict, without rowid",
			"create index tv on t (v)",
			"insert into t values (1, 20)",
			"insert into t values (2, 10)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		// The row of k = 1 fails in the division, and that of k = 2, the first by the index, in the sum.
		for _, tail := range []string{"t where -k < 0", "t where t.v > 0", "t as b where b.v > 0"} {
			c := stmttest.Call{Src: "select count(10 / (k - 1)), count(9223372036854775806 + k) from " + tail, Supported: true}
			s, err := stmt.Check(c.Src)
			is.NotError(t, err)
			a := p.i.exec(c.Src)
			is.True(t, strings.Contains(a.message, "integer overflow in +"), a.message)
			is.Equal(t, "", p.listedExec(c, s.(*stmt.Select), nil, a, &instance{e: p.i.e}), c.Src)
		}
	})
	t.Run("should check the first aggregate failure even when SQLite skips the subquery", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{
			"create table t (k int primary key, i int, r real) strict, without rowid",
			"insert into t values (1,9223372036854775807,1e308)",
			"insert into t values (2,1,1e308)",
			"insert into t values (3,-1,-1e308)",
			"delete from t where k is null and i = (select sum(i) from t)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		is.Equal(t, "1/1: integer overflow", p.last.err)
		c := stmttest.Call{Src: "select k from t where k = (select sum(i) from t)", Query: true, Supported: true}
		is.Equal(t, "", p.step(c), c.Src)
		s, err := stmt.Check(c.Src)
		is.NotError(t, err)
		wrong := p.last
		wrong.before = []string{"1"}
		is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "", c.Src)
		for _, list := range []string{"sum(i), avg(r)", "avg(r), sum(i)", "sum(r), sum(i)", "sum(i), sum(1 / (k - 3))"} {
			c := stmttest.Call{Src: "select " + list + " from t", Query: true, Supported: true}
			is.Equal(t, "", p.step(c), c.Src)
			s, err := stmt.Check(c.Src)
			is.NotError(t, err)
			wrong := p.last
			wrong.err = "1/1: integer overflow"
			if p.last.err == wrong.err {
				wrong.err = ""
			}
			is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "", list)
			if p.last.eval != nil && p.last.eval.Op == stmt.ExprAggregate {
				wrong = p.last
				e := *p.last.eval
				e.Span.End--
				wrong.eval = &e
				is.True(t, p.listedOutcome(c, s, nil, wrong, nil, false) != "", list)
			}
		}
	})

	t.Run("should check access on listed selects with a subquery parameter or a select-list parameter and WHERE expression", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"create table t (k int primary key, a int) strict, without rowid",
			"create table u (k int primary key, a int) strict, without rowid",
			"insert into t values (1, 10)",
			"insert into t values (3, 30)",
			"insert into u values (1, 10)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// Listed select whose EXISTS subquery has a parameter: flattenListed strips the subquery
		// while args keeps all original parameters.
		subSrc := "select 1 from t where exists (select * from u where a = ?) and k = ?"
		subArgs := []any{int64(10), int64(1)}
		is.Equal(t, "", p.step(stmttest.Call{Src: subSrc, Args: subArgs, Query: true}))
		s, err := stmt.Check(subSrc)
		is.NotError(t, err)
		flat := flattenListed(s, []stmt.Term{{Value: stmt.Integer(1)}}, p.keyOf(s)).(*stmt.Select)
		// Positive: matching point get of k = 1.
		goodGet := answer{access: &engine.Access{Point: []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}}}
		is.Equal(t, "", p.checkAccess(flat, subArgs, goodGet))
		// Negative: wrong access (full scan instead of point get) must be rejected.
		wrongFull := answer{access: &engine.Access{}}
		is.True(t, strings.Contains(p.checkAccess(flat, subArgs, wrongFull), "and the model chooses"))

		// Listed select with a parameter in the select list and a constant expression in WHERE.
		t.Run("select-list parameter with WHERE expression", func(t *testing.T) {
			listSrc := "select ? from t where k = 1 + 2"
			listArgs := []any{int64(99)}
			is.Equal(t, "", p.step(stmttest.Call{Src: listSrc, Args: listArgs, Query: true}))
			ls, err := stmt.Check(listSrc)
			is.NotError(t, err)
			listSel := ls.(*stmt.Select)
			goodListGet := answer{access: &engine.Access{Point: []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(3))}.Build()}}}
			is.Equal(t, "", p.checkAccess(listSel, listArgs, goodListGet))
			is.True(t, strings.Contains(p.checkAccess(listSel, listArgs, wrongFull), "and the model chooses"))
		})
	})

	t.Run("should judge write order on listed updates and deletes whose EXISTS subquery has a parameter", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"create table t (k int primary key, a int) strict, without rowid",
			"create table u (k int primary key, a int) strict, without rowid",
			"insert into t values (1, 0)",
			"insert into t values (2, 1)",
			"insert into u values (1, 10)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// Listed UPDATE whose EXISTS subquery uses a parameter.
		upSrc := "update t set a = 1 / a where exists (select * from u where a = ?) and k = ?"
		upArgs := []any{int64(10), int64(1)}
		upCall := stmttest.Call{Src: upSrc, Args: upArgs}
		is.Equal(t, "", p.step(upCall))
		is.Equal(t, 0, y["reached: "+writeOrderUnmodeled])
		us, err := stmt.Check(upSrc)
		is.NotError(t, err)
		upFlat := flattenListed(us, []stmt.Term{{Value: stmt.Integer(1)}}, p.keyOf(us))
		// Negative: missed evaluation error (bogus ok answer) must be caught.
		decided, _, why := p.writeOrder(upCall, upFlat, upArgs, answer{}, true)
		is.True(t, decided, "update writeOrder should decide")
		is.True(t, why != "", "update writeOrder should reject missed evaluation error")
		// Negative: wrong error kind / offset must be caught.
		wrongEval := answer{err: evaluationError, eval: &expr.Error{Kind: expr.ErrOverflow, Op: stmt.ExprAdd}}
		decided, _, why = p.writeOrder(upCall, upFlat, upArgs, wrongEval, true)
		is.True(t, decided, "update writeOrder should decide on wrong eval error")
		is.True(t, why != "", "update writeOrder should reject wrong eval error")

		// Listed DELETE whose EXISTS subquery uses a parameter.
		delSrc := "delete from t where exists (select * from u where a = ?) and 1 / a = 1"
		delArgs := []any{int64(10)}
		delCall := stmttest.Call{Src: delSrc, Args: delArgs}
		is.Equal(t, "", p.step(delCall))
		is.Equal(t, 0, y["reached: "+writeOrderUnmodeled])
		ds, err := stmt.Check(delSrc)
		is.NotError(t, err)
		delFlat := flattenListed(ds, []stmt.Term{{Value: stmt.Integer(1)}}, p.keyOf(ds))
		// Negative: missed evaluation error (bogus ok answer) must be caught.
		decided, _, why = p.writeOrder(delCall, delFlat, delArgs, answer{}, true)
		is.True(t, decided, "delete writeOrder should decide")
		is.True(t, why != "", "delete writeOrder should reject missed evaluation error")
	})

	t.Run("should accept a real string or blob too big from a scalar subquery WHERE and reject a bogus one", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		longBlob := strings.Repeat("aa", 600)
		for _, src := range []string{
			"create table t (k int primary key) strict, without rowid",
			"create table u (k int primary key, b blob, s text) strict, without rowid",
			"create table u2 (k int primary key, b blob, s text) strict, without rowid",
			"insert into t values (1)",
			"insert into u values (1, x'" + longBlob + "', 'x')",
			"insert into u2 values (1, x'01', 'x')",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// Positive: column text expression in scalar subquery WHERE exceeds the length limit.
		colSrc := "select 1 from t where k = (select k from u where hex(b) = '')"
		is.Equal(t, "", p.step(stmttest.Call{Src: colSrc, Query: true}))

		// Positive: constant text expression in scalar subquery WHERE exceeds the length limit.
		constSrc := "select 1 from t where k = (select k from u2 where s = ? || ?)"
		constArgs := []any{strings.Repeat("a", 600), strings.Repeat("b", 600)}
		is.Equal(t, "", p.step(stmttest.Call{Src: constSrc, Args: constArgs, Query: true}))

		// Negative: bogus tooBig when no scalar subquery fails must be rejected.
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into u values (0, x'', 'ok')", Supported: true}))
		for _, bogusSrc := range []string{
			"select 1 from t where k = (select k from u2 where hex(b) = '')",
			"select 1 from t where k = (select k from u where hex(b) = '' order by k limit 0)",
			// Row k = 0 passes hex(b) = '' so LIMIT 1 stops before row k = 1's long blob.
			"select 1 from t where k = (select k from u where hex(b) = '' order by k limit 1)",
		} {
			s, err := stmt.Check(bogusSrc)
			is.NotError(t, err, bogusSrc)
			why := p.listedOutcome(stmttest.Call{Src: bogusSrc, Query: true}, s, nil, answer{err: tooBig}, nil, false)
			is.True(t, why != "", bogusSrc)
		}
	})

	t.Run("should latch listedTooBig on a record that is too long", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		long := strings.Repeat("y", 600)
		for _, src := range []string{
			"create table t (k int primary key, s text) strict, without rowid",
			"create table u (k int primary key) strict, without rowid",
			"insert into t values (1, '" + long + "')",
			"insert into u values (1)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// A text too long on a path that the test forces, which the walk does not model, is judged by
		// SQLite's answer too.
		p.i.e.SetPath(engine.Path{Forward: true})
		defer p.i.e.SetPath(engine.Path{})
		is.Equal(t, "", p.step(stmttest.Call{Src: "update t set s = s || s where exists (select * from u)"}))
		is.True(t, p.listedTooBig)
		is.True(t, y["reached: "+writeOrderForced] > 0)
		p.i.e.SetPath(engine.Path{})

		// A real LongRecord on an unforced path sets listedTooBig.
		is.Equal(t, "", p.step(stmttest.Call{
			Src:  "update t set s = s || ? where exists (select * from u) and k = 1",
			Args: []any{strings.Repeat("z", 398)},
		}))
		is.True(t, p.listedTooBig)
		is.True(t, y["reached: "+writeOrderLongRecord] > 0)
	})

	t.Run("should handle SQLite sorter string or blob too big on an unflattened sorted subquery in checkListed", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		bigA := strings.Repeat("a", 990)
		bigB := strings.Repeat("b", 990)
		for _, src := range []string{
			"create table t (k int primary key, b text, c real) strict, without rowid",
			"insert into t values (1, '" + bigA + "', 4.0)",
			"insert into t values (2, '" + bigB + "', 5.0)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// Confirm SQLite itself hits sorter string or blob too big on the unflattened DELETE.
		delSrc := "delete from t where exists (select '' from t) and k <= (select k from t order by b asc, c desc, k desc limit ?)"
		is.Equal(t, "", p.o.run(t, "savepoint check_sobig").err)
		is.Equal(t, tooBig, p.o.run(t, delSrc, int64(1)).err)
		is.Equal(t, "", p.o.run(t, "rollback to check_sobig").err)
		is.Equal(t, "", p.o.run(t, "release check_sobig").err)

		// s4ql sorts in Go and succeeds; checkListed must accept it and keep SQLite's table and changes in sync.
		is.Equal(t, "", p.step(stmttest.Call{Src: delSrc, Args: []any{int64(1)}}))
		is.Equal(t, int64(1), p.i.changes)
		is.Equal(t, "", p.step(stmttest.Call{Src: "select k from t order by k", Query: true}))
		is.EqualSlice(t, []string{"2"}, p.last.rows)

		// UPDATE with a sorted subquery exceeding SQLite's sorter limit also succeeds and stays in sync.
		upSrc := "update t set c = 6.0 where exists (select '' from t) and k = (select k from t order by b asc, c desc, k desc limit ?)"
		is.Equal(t, "", p.o.run(t, "savepoint check_up_sobig").err)
		is.Equal(t, tooBig, p.o.run(t, upSrc, int64(1)).err)
		is.Equal(t, "", p.o.run(t, "rollback to check_up_sobig").err)
		is.Equal(t, "", p.o.run(t, "release check_up_sobig").err)
		is.Equal(t, "", p.step(stmttest.Call{Src: upSrc, Args: []any{int64(1)}}))
		is.Equal(t, int64(1), p.i.changes)
		is.Equal(t, "", p.step(stmttest.Call{Src: "select c from t where k = 2", Query: true}))
		is.EqualSlice(t, []string{"real 6"}, p.last.rows)
		is.Equal(t, 2, y["reached: listed: a write with a sorted subquery run with its values, as SQLite gives string or blob too big"])
	})

	t.Run("should count listed sort-key failures, expression-alias sorts, and selects without FROM accurately", func(t *testing.T) {
		newSetUp := func(t *testing.T) (*pair, tally) {
			t.Helper()
			y := tally{}
			p := newPair(t, newInstance(t, engine.Options{}), y)
			for _, src := range []string{
				"create table t (k int primary key, a int, b int) strict, without rowid",
				"insert into t values (1, 1, 0)",
				"insert into t values (2, 1, 1)",
			} {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			return p, y
		}

		t.Run("select without FROM does not count under listed: rows", func(t *testing.T) {
			p, y := newSetUp(t)
			is.Equal(t, "", p.step(stmttest.Call{Src: "select 1", Query: true, Supported: true}))
			is.Equal(t, 2, y["reached: listed: a select without FROM"])
			is.Equal(t, 0, y["reached: listed: rows"])
			is.Equal(t, "", p.step(stmttest.Call{Src: "select 7 / (2 - 2)", Query: true, Supported: true}))
			is.Equal(t, 4, y["reached: listed: a select without FROM"])
			is.Equal(t, 2, y["reached: listed: a failure at the first row"])
			is.Equal(t, 0, y["reached: listed: rows"])
		})

		t.Run("WHERE failure on an expression-alias sort is not counted as a sort-key failure", func(t *testing.T) {
			p, y := newSetUp(t)
			is.Equal(t, "", p.step(stmttest.Call{Src: "select a + 1 as e from t where 1 / b = 1 order by e", Query: true, Supported: true}))
			is.Equal(t, 0, y["reached: listed: a key of the sort failed"])
			is.Equal(t, 2, y["reached: listed: a failure at the first row"])
		})

		t.Run("sort-key failure is not double-counted under a failure at the first row", func(t *testing.T) {
			p, y := newSetUp(t)
			is.Equal(t, "", p.step(stmttest.Call{Src: "select 1 / b as e from t order by e", Query: true, Supported: true}))
			is.Equal(t, 2, y["reached: listed: a key of the sort failed"])
			is.Equal(t, 0, y["reached: listed: a failure at the first row"])
		})

		t.Run("listedExec does not double-count expression-alias sort on a failing first direction", func(t *testing.T) {
			p, y := newSetUp(t)
			execSrc := "select a + 0 as e, 1 / b, 9223372036854775807 + b from t order by e, k"
			p.i.e.SetPath(engine.Path{Backward: true})
			defer p.i.e.SetPath(engine.Path{})
			execAns := p.i.execValues(execSrc, nil)
			is.Equal(t, evaluationError, execAns.err)
			s, err := stmt.Check(execSrc)
			is.NotError(t, err)
			is.Equal(t, "", p.listedExec(stmttest.Call{Src: execSrc}, s.(*stmt.Select), nil, execAns, p.i))
			is.Equal(t, 1, y["reached: listed: a select sorted by an alias of an expression"])
		})

		t.Run("listedExec does not fabricate or double-count select read by the access that the model chooses", func(t *testing.T) {
			t.Run("without a connection (modelled access)", func(t *testing.T) {
				p, y := newSetUp(t)
				execSrc := "select a + 0 from t where k = 1"
				execAns := p.i.execValues(execSrc, nil)
				is.Equal(t, "", execAns.err)
				s, err := stmt.Check(execSrc)
				is.NotError(t, err)
				sim := *p.i
				sim.c = nil
				is.Equal(t, "", p.listedExec(stmttest.Call{Src: execSrc}, s.(*stmt.Select), nil, execAns, &sim))
				is.Equal(t, 0, y["reached: select read by the access that the model chooses"])
			})

			t.Run("with a connection on a two-direction fallback", func(t *testing.T) {
				p, y := newSetUp(t)
				execSrc := "select a + 0 as e, 1 / b, 9223372036854775807 + b from t order by e, k"
				p.i.e.SetPath(engine.Path{Backward: true})
				execAns := p.i.execValues(execSrc, nil)
				p.i.e.SetPath(engine.Path{})
				is.Equal(t, evaluationError, execAns.err)
				s, err := stmt.Check(execSrc)
				is.NotError(t, err)
				is.Equal(t, "", p.listedExec(stmttest.Call{Src: execSrc}, s.(*stmt.Select), nil, execAns, p.i))
				is.Equal(t, 1, y["reached: select read by the access that the model chooses"])
				is.Equal(t, 1, y["reached: listed: a select sorted by an alias of an expression"])
			})
		})
	})

	t.Run("should handle SQLite's default 1 GB length limit in listedRows", func(t *testing.T) {
		for _, limit := range []int{0, 1000} {
			t.Run(fmt.Sprint("limit ", limit), func(t *testing.T) {
				p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, limit), tally{})
				for _, src := range []string{
					"create table t (k int primary key, a int, b int) strict, without rowid",
					"create table u (k int primary key, b int) strict, without rowid",
					"insert into t values (1, 1, 4)",
					"insert into t values (2, 2, 1000000001)",
					"insert into u values (1, 1000000001)",
				} {
					is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
				}
				for _, c := range []stmttest.Call{
					{Src: "select randomblob(1000000001)", Query: true, Supported: true},
					{Src: "select randomblob(1000000001)", Query: false, Supported: true},
					{Src: "select randomblob(1000000001) from t order by k", Query: true, Supported: true},
					{Src: "select randomblob(1000000001) from t order by k", Query: false, Supported: true},
					{Src: "select k, randomblob(b) from t order by k", Query: true, Supported: true},
					{Src: "select a + 0 as e, randomblob(b) from t order by e, k", Query: true, Supported: true},
					{Src: "select randomblob(b) as e from t order by e", Query: true, Supported: true},
					{Src: "select k + 0 from t where randomblob(b) = x'00' order by k", Query: true, Supported: true},
					{Src: "select k from t where exists (select 1 from u where randomblob(b) = x'00') order by k", Query: true, Supported: true},
				} {
					is.Equal(t, "", p.step(c), c.Src)
					is.Equal(t, tooBig, p.last.err, c.Src)
				}
			})
		}
	})

	t.Run("should check aggregate argument errors, outer expression errors, and aggregate scalar subqueries", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{
			"create table t (k int primary key, a int, r real, s text) strict, without rowid",
			"create table e (k int primary key, a int) strict, without rowid",
			"insert into t values (1, 0, 1.5, 'a')",
			"insert into t values (2, 2, 2.5, 'b')",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}

		// Phase 1 per-row argument evaluation errors and empty-table suppression.
		for _, tc := range []struct {
			src     string
			wantErr string
		}{
			{"select min(1 / a) from t", evaluationError},
			{"select min(1 / (2 - 2)) from e", ""},
			{"select min(1 / (2 - 2)) from t", evaluationError},
			// Phase 2 outer expression evaluation errors (including on an empty table).
			{"select count(*) / (2 - 2) from e", evaluationError},
			{"select min(k) + 9223372036854775807 from t", evaluationError},
			{"select min(k) + 9223372036854775807 from e", ""},
			// Aggregate scalar subqueries across SELECT, UPDATE, DELETE.
			{"select k from t where k = (select max(k) from t)", ""},
			{"select k from t where a = (select min(1 / a) from t) order by k", evaluationError},
			{"select k from t where a = (select count(*) / (2 - 2) from e) order by k", evaluationError},
			{"select k from t where s = (select count(*) from t)", "not supported"},
			{"select k from t where a = (select min(r * 1.0) from t)", "not supported"},
			{"update t set a = 5 where k = (select max(k) from t)", ""},
			{"delete from t where k = (select min(k) from e)", ""},
			// Competing subquery errors, outer misuse precedence, and wideRule ignoring EXISTS/aggregate subqueries.
			{"select k from t where a = (select count(*) from t where count(*) > 0) and k = (select min(a) from t where min(a) > 0)", "not supported"},
			{"update t set a = 1 where a = (select count(*) from t where count(*) > 0) and k = (select * from t)", "not supported"},
			{"select count(*) from t where a = (select count(*) from t where count(*) > 0) and k = (select min(a) from t where min(a) > 0) and count(*) > 0", "1/1: misuse of aggregate: count()"},
			{"update t set a = 1 where exists (select * from t) and k = (select * from t)", "1/1: sub-select returns 4 columns - expected 1"},
			{"update t set a = 1 where a = (select count(*) from t) and k = (select * from t)", "1/1: sub-select returns 4 columns - expected 1"},
			// Misuse of aliased aggregate in WHERE, and correlated aggregate subquery with inner WHERE aggregate.
			{"select min(a) as m from t where min(m) > 0", "1/1: misuse of aliased aggregate m"},
			{"select avg(a) as n from t where (select count(r) from e) <> a and min(n) is not null", "1/1: misuse of aliased aggregate n"},
			{"select count(*) from t where r < (select max(r) as m from e where min(m) is not null)", "not supported"},
			{"update t set a = 1 where r < (select max(r) from e where min(k) > 0)", "not supported"},
			{"delete from t where r < (select max(r) from e) returning nope", "not supported"},
			{"select a from t where r < (select max(r) as m from e where nope = 1 and min(m) is not null)", "1/1: no such column: nope"},
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: tc.src, Query: strings.HasPrefix(tc.src, "select"), Supported: true}), tc.src)
			is.Equal(t, tc.wantErr, p.last.err, tc.src)
		}

		// Verify the oracle rejects bogus answers on aggregate argument errors, outer errors, and
		// aggregate scalar subqueries for the specific aggregate reasons (not missing access/subquery metadata).
		full := engine.Access{Full: true}
		point2 := engine.Access{Point: values([]any{int64(2)})}
		for _, tc := range []struct {
			src      string
			got      answer
			computed []*s4qlpb.Value
			wantSub  string
		}{
			{"select min(1 / a) from t", answer{columns: "min(1 / a)", rows: []string{"null"}, access: &full}, nil, "by the rules of order the first failure is"},
			{"select count(*) / (2 - 2) from e", answer{columns: "count(*) / (2 - 2)", rows: []string{"null"}, access: &full}, nil, "by the rules of order the first failure is"},
			{"select k from t where a = (select min(1 / a) from t) order by k", answer{columns: "k", rows: nil, access: &full}, nil, "by the rules subquery 1 fails first"},
			{"select k from t where a = (select count(*) / (2 - 2) from e) order by k", answer{columns: "k", rows: nil, access: &full}, nil, "by the rules subquery 1 fails first"},
			{"select k from t where k = (select max(k) from t)", answer{columns: "k", rows: []string{"int 1"}, access: &point2}, values([]any{int64(2)}), "and the rules, in their order"},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			why := p.listedOutcome(stmttest.Call{Src: tc.src, Query: true, Supported: true}, s, nil, tc.got, tc.computed, false)
			is.True(t, strings.Contains(why, tc.wantSub), fmt.Sprintf("%q: got %q, want %q", tc.src, why, tc.wantSub))
		}

		// prepareRefusals gives the refusal of an aggregate of outer columns alone, not SQLite's
		// aggregate misuse, and keeps independent column errors before the refusal.
		const alone = "s4ql: not supported: aggregate of columns outside a subquery alone (at offset %d)"
		corrSrc := "select count(*) from t where r < (select max(r) as m from e where min(m) is not null)"
		corrStmt, err := stmt.Check(corrSrc)
		is.NotError(t, err)
		gotRefusals := prepareRefusals(t, p.o, corrStmt, nil, false, "misuse of aggregate function min()")
		is.EqualSlice(t, []string{fmt.Sprintf(alone, strings.Index(corrSrc, "r) as m"))}, gotRefusals)

		aliasedCorrSrc := "select a from t where a < (select count(a + r) as m from e where min(m) is not null)"
		aliasedCorrStmt, err := stmt.Check(aliasedCorrSrc)
		is.NotError(t, err)
		is.Equal(t, 0, len(prepareRefusals(t, p.o, aliasedCorrStmt, nil, false, "misuse of aliased aggregate m")))

		outer, err := stmt.Check("select avg(a) as n from t where (select count(r) from e) <> a and min(n) is not null")
		is.NotError(t, err)
		is.Equal(t, 0, len(prepareRefusals(t, p.o, outer, nil, false, "misuse of aliased aggregate n")))

		retCorrSrc := "update t set a = 1 where a < (select count(r) from e) returning nope"
		retCorrStmt, err := stmt.Check(retCorrSrc)
		is.NotError(t, err)
		gotRetRefusals := prepareRefusals(t, p.o, retCorrStmt, nil, false, "misuse of aggregate: count()")
		is.EqualSlice(t, []string{fmt.Sprintf(alone, strings.Index(retCorrSrc, "r) from e"))}, gotRetRefusals)

		indepSrc := "select a from t where r < (select max(r) as m from e where nope = 1 and min(m) is not null)"
		indepStmt, err := stmt.Check(indepSrc)
		is.NotError(t, err)
		is.Equal(t, 0, len(prepareRefusals(t, p.o, indepStmt, nil, false, "no such column: nope")))

		indepColSrc := "select nope from t where r < (select max(r) as m from e where min(m) is not null)"
		indepColStmt, err := stmt.Check(indepColSrc)
		is.NotError(t, err)
		is.Equal(t, 0, len(prepareRefusals(t, p.o, indepColStmt, nil, false, "no such column: nope")))
	})
}

// TestPrepareRefusals_names holds the rule for the refusals of names that come before SQLite's error to the engine, on
// each pair of subqueries that name what the statement around them has.
func TestPrepareRefusals_names(t *testing.T) {
	t.Run("should give the one refusal of a name that the engine gives, or none where the engine gives SQLite's error", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), nil)
		for _, src := range []string{
			"create table t (k int primary key, i int) strict, without rowid", "create table u (k int primary key, x int) strict, without rowid",
			"insert into t values (1, 1)", "insert into u values (1, 1)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
		}
		subqueries := []string{
			"select k from u where x = n",
			"select k from u where x = i",
			"select k from u order by i limit 1",
			"select k from u order by n limit 1",
			"select k from u where x = n order by n limit 1",
			"select k from u where x = n order by i, k limit 1",
			"select distinct i from u where x = n",
			"select distinct i from u",
			"select max(k) as m from u where m = 1",
			"select max(k) as m from u where x = n group by i",
			"select count(*) as m from u where x = n and m = 1 group by i",
			"select max(i) from u where x = n",
			"select max(i) as m from u where min(m) = 1",
			"select i as i from u where i = 1 and x = n",
			"select count(*) from u where count(*) > 0",
			"select max(k) from u",
			"select * from u",
		}
		var statements []string
		for _, a := range subqueries {
			for _, b := range subqueries {
				statements = append(statements,
					fmt.Sprintf("select max(i) as n from t where i = (%v) and k = (%v)", a, b),
					fmt.Sprintf("select i as n from t where i = (%v) and k = (%v) and max(k) > 0", a, b),
				)
				if strings.Contains(a+b, "min(m)") {
					statements = append(statements, fmt.Sprintf("select i as n from t where i = (%v) and max(k) > 0 and k = (%v)", a, b))
				}
				if !strings.Contains(a+b, " n") {
					statements = append(statements, fmt.Sprintf("delete from t where i = (%v) and k = (%v) and max(k) > 0", a, b))
				}
			}
			statements = append(statements, fmt.Sprintf("select max(i) as n from t where n = 1 and k = (%v)", a), fmt.Sprintf("select max(i) as n from t where k = (%v) and n = 1", a))
			for _, exists := range []string{"exists (select k from u where x = i)", "exists (select k from u where x = 1), exists (select k from u where x <> i and x = i)",
				"exists (select k from u where x = t.k), exists (select k from u where x = i)", "coalesce((select x from u where x = t.k), 1)"} {
				statements = append(statements,
					fmt.Sprintf("select max(i) as n, %v as e from t where k = (%v) and n = 1", exists, a),
					fmt.Sprintf("select max(i), %v as e from t where k = (%v) and i in (select * from u)", exists, a),
					fmt.Sprintf("select k, %v as e from t where k = (%v) and max(k) > 0 group by k", exists, a),
				)
				if !strings.Contains(a, "min(m)") {
					// The rule for two misuses of an aggregate does not hold a refusal between them.
					statements = append(statements, fmt.Sprintf("select %v as e, max(i) from t where max(k) > 0 and k = (%v)", exists, a))
				}
			}
		}
		judged, refused := 0, 0
		for _, src := range statements {
			s, err := stmt.Check(src)
			se := p.o.prepare(t, src)
			if err != nil || se == nil {
				continue
			}
			judged++
			got := p.i.query(src).message
			rules := prepareRefusals(t, p.o, s, nil, false, se.Message)
			if strings.Contains(got, "not supported") {
				refused++
				if len(rules) != 1 || rules[0] != got {
					t.Errorf("%q: the engine gives %q, SQLite %q, and the rules %q", src, got, se.Message, rules)
				}
			} else if len(rules) > 0 {
				t.Errorf("%q: the engine gives SQLite's error %q, and the rules %q", src, got, rules)
			}
		}
		t.Logf("%v statements have an error in SQLite, and the engine refuses %v of them", judged, refused)
		is.True(t, refused > 100 && judged > refused)
	})
}

func TestPair_groupTooBig(t *testing.T) {
	newSetUp := func(t *testing.T, length int) (*pair, tally) {
		t.Helper()
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		for _, src := range []string{"create table g (k int primary key, a text, b text, n int) strict, without rowid", "insert into g values (1, '" + strings.Repeat("x", length) + "', 'y', 3)"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p, y
	}

	t.Run("should excuse a grouped select whose record is longer than the limit, refused or with SQLite's error, and count it", func(t *testing.T) {
		for _, step := range []struct {
			length int
			src    string
			err    string
		}{
			{350, "select a || a, count(*) from g group by a || a order by a || a", "not supported"},
			{280, "select a || a || a, count(*) from g group by a || a || a order by a || a || a", "not supported"},
			{210, "select min(a) from g group by hex(hex(a)) order by hex(hex(a))", "not supported"},
			{360, "select hex(a), a, lower(a) from g group by hex(a), a, lower(a) order by hex(a), a, lower(a)", tooBig},
			{110, "select count(*), min(a) from g group by a || '" + strings.Repeat("z", 850) + "' order by a || '" + strings.Repeat("z", 850) + "'", "not supported"},
		} {
			p, y := newSetUp(t, step.length)
			is.Equal(t, "", p.step(stmttest.Call{Src: step.src, Query: true, Supported: true}), step.src)
			is.Equal(t, step.err, p.last.err, step.src)
			is.Equal(t, 1, y["excused: "+excusedGroupTooBig], step.src)
		}
	})

	t.Run("should not excuse a refusal where every row is short, nor an error that SQLite does not give", func(t *testing.T) {
		p, _ := newSetUp(t, 10)
		const src = "select a, count(*) from g group by a"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q := s.(*stmt.Select)
		is.True(t, !p.groupTooBig(src, q, nil, answer{err: "not supported", message: "s4ql: not supported: grouping record over the length limit within SQLite lookaside (at offset 30)"}))
		is.True(t, !p.groupTooBig(src, q, nil, answer{err: tooBig}))
	})

	t.Run("should not excuse a refusal where the long column is not in the statement, nor under LIMIT 0", func(t *testing.T) {
		p, _ := newSetUp(t, 610)
		for _, src := range []string{"select n, count(*) from g group by n", "select a, lower(a), count(*) from g group by a, lower(a) order by a, lower(a) limit 0"} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.True(t, !p.groupTooBig(src, s.(*stmt.Select), nil, answer{err: "not supported", message: "s4ql: not supported: grouping record over the length limit within SQLite lookaside (at offset 30)"}), src)
		}
	})
}
