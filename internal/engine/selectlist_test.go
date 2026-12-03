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
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// excusedListedRefusal is a statement with a select list of values or aliases, or with EXISTS, that
// the engine refuses as s4ql's rules say, which SQLite would run: see [pair.checkListed].
const excusedListedRefusal = "a statement with a select list or EXISTS that s4ql's rules refuse, judged by the rules"

// listedStatement reports whether s is one that [pair.checkListed] judges: a select whose select list
// has a value or an alias, or a select, an update, or a delete with EXISTS.
func listedStatement(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Results != nil || hasExists(s)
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
	// The models of what a statement reaches know neither EXISTS nor the refusals of a select list,
	// and [pair.listedOutcome] counts those.
	if !hasExists(s) && len(listedRefusals(t, o, s, oracleArgs(c.Args))) == 0 {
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
		if se != nil && se.Message == "string or blob too big" && len(args) == s.Parameters() {
			if named := namedRefusals(slices.Concat(arithmeticRefusals(t, o, s, args, p.readOnly), listedRefusals(t, o, s, args))); len(named) > 0 {
				// s4ql's refusals of a name of the WHERE come before a name of a result column longer than the
				// length limit, which SQLite refuses as it prepares the statement.
				for _, a := range []answer{got, all} {
					if a.err != "not supported" || !slices.Contains(named, a.message) {
						return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and the rules %q", c.Src, args, a, a.message, named)
					}
				}
				p.y.excused(excusedListedRefusal)
				return ""
			}
		}
		return p.listedAsSQLite(c, args, got, all)
	}
	refusals := slices.Concat(arithmeticRefusals(t, o, s, args, p.readOnly), listedRefusals(t, o, s, args))
	if len(refusals) > 0 || got.err == "not supported" || all.err == "not supported" {
		for _, a := range []answer{got, all} {
			switch {
			case a.err == "not supported" && slices.Contains(refusals, a.message):
			case a.err == tooBig && len(refusals) > 0 && p.leafTooLong(s, args):
			case a.err == "not supported" && p.tooLongForCache(c.Src, a.message):
			default:
				return fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%v), and the rules %q", c.Src, args, a, a.message, refusals)
			}
		}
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
	p.listedTooBig = false
	for _, a := range []struct {
		a        answer
		computed []*s4qlpb.Value
		other    bool
	}{{got, computed, false}, {all, allComputed, true}} {
		if why := p.listedOutcome(c, s, args, a.a, a.computed, a.other); why != "" {
			if !isSelect {
				is.Equal(t, "", o.run(t, "rollback to s4ql_listed").err)
				is.Equal(t, "", o.run(t, "release s4ql_listed").err)
				o.setChanges(t, before)
			}
			who := map[bool]string{false: "the instance", true: "the other instance"}[a.other]
			return fmt.Sprintf("%q with the arguments %#v: %v gives %v (%v), and %v", c.Src, args, who, a.a, a.a.message, why)
		}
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
	want := o.run(t, c.Src, args...)
	if got.err != "" {
		// SQLite's count of changes after its failure, which one that comes while it steps sets to 0,
		// stays after the rollback of what it changed, where the engine gives SQLite's error; after an
		// error of evaluation or a text too long that the rules decide, which SQLite need not give, the
		// count stays as it was before the statement.
		changes, _ := o.changes(t)
		if want.err == "" || got.err == evaluationError || got.err == tooBig && !p.listedTooBig {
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
	}
	changes, _ := o.changes(t)
	p.prev = changes
	if changes != i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and the engine's results %v", c.Src, changes, i.changes)
	}
	return ""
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
	table, _ := tableWhere(s)
	var name string
	var columns []stmttest.TableColumn
	if table.Raw != "" {
		name, columns = o.columns(t, table.Value)
	}
	return stmttest.SelectListRefusals(name, columns, s, args, func(name string) (string, []stmttest.TableColumn) { return o.columns(t, name) })
}

// namedRefusals of refusals, as [listedRefusals] and [arithmeticRefusals] give them: those of a name,
// an alias in the WHERE or a correlated name of a subquery, of EXISTS or scalar, which s4ql gives after SQLite's errors of names and before
// SQLite's `string or blob too big` of a name of a result column.
func namedRefusals(refusals []string) []string {
	return slices.DeleteFunc(refusals, func(r string) bool {
		return !strings.Contains(r, ": alias in WHERE ") && !strings.Contains(r, ": correlated subquery ")
	})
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
	if f, err := stmttest.ConstantFailure(s, args, o.limit, p.walkQuery(nil)); err != nil {
		t.Fatalf("%q: %v", c.Src, err)
	} else if f != nil {
		if !gave(a, f) {
			return fmt.Sprintf("by the rules of order an expression without a column fails first, %v", f)
		}
		p.count("listed: an expression without a column failed first")
		return ""
	}
	subs := subqueriesIn(s)
	if computesNone(s, args) {
		if a.err != "" || len(a.rows) > 0 || computed != nil {
			return "a select of LIMIT 0 computes nothing and gives no row"
		}
		p.count("listed: a select of LIMIT 0")
		return p.listedColumns(c, a)
	}
	// The subqueries in the order of the text. The engine gives the values of its scalar subqueries,
	// in their order, where it computed every subquery; the value of an EXISTS is the walk's.
	terms := make([]stmt.Term, len(subs))
	scalars := 0
	for j, q := range subs {
		values, failures := p.subqueryOutcomes(c, s, j, q, args, other)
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
				return fmt.Sprintf("the engine computes %v for subquery %v, and the rules %v", valueText(t, v), j+1, values)
			}
			terms[j] = valueTerm(v)
			continue
		case slices.ContainsFunc(failures, func(f stmttest.Failure) bool { return gaveListed(a, f) }):
		case a.eval != nil && a.eval.Kind != stmttest.ErrSubqueryRows && a.eval.Span.Start >= q.Span.Start && a.eval.Span.Start < q.Span.End:
			// An evaluation error of the WHERE of a scalar subquery, which the walk does not model.
			if why := p.justifyListed(s, args, a.eval); why != "" {
				return why
			}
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
	flat := flattenListed(s, terms, p.keyOf(s))
	if other {
		saved := p.i
		p.i = p.other
		defer func() { p.i = saved }()
	}
	if sel, ok := flat.(*stmt.Select); ok {
		if a.access != nil || c.Query || !sel.HasTable() {
			return p.listedRows(c, sel, args, a)
		}
		return p.listedExec(c, sel, args, a, map[bool]*instance{false: p.i, true: p.other}[other])
	}
	decided, why := p.writeOrder(c, flat, args, a, true)
	switch {
	case decided:
		return why
	case a.err == tooBig:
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
	_, where := tableWhere(s)
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.Operator == stmt.OpExists && c.Value.Subquery == j+1 })
}

// subqueryOutcomes of the subquery q, of the index j, of the statement s of the call c with the
// arguments args, on SQLite's state before the call: the texts of the values that it may give, as
// [oracle.run] writes them, and the failures that it may give instead. An EXISTS gives 1, 0, or a
// failure, as [stmttest.ExistsWalk] walks it forward, as every subquery reads, by the access that the
// model chooses for its select, or by every row where the instance's path is forced or the model
// chooses none. A scalar
// subquery gives what [subqueryFound] finds, or [engine.ErrSubqueryRows] where it finds two rows;
// where that is not known, nil for both, which judges nothing.
func (p *pair) subqueryOutcomes(c stmttest.Call, s stmt.Statement, j int, q stmt.Select, args []any, other bool) ([]string, []stmttest.Failure) {
	t, o := p.t, p.o
	t.Helper()
	if !hasExistsAt(s, j) {
		found := subqueryFound(t, o, c.Src, q, args)
		if !found.known {
			return nil, nil
		}
		v, many := found.value()
		if many {
			// The error is at the term of the subquery, its parenthesis.
			_, where := tableWhere(s)
			at := where[slices.IndexFunc(where, func(c stmt.Condition) bool { return c.Value.Subquery == j+1 })].Value.Span.Start
			return nil, []stmttest.Failure{{Kind: stmttest.ErrSubqueryRows, Offset: at}}
		}
		return []string{v}, nil
	}
	table, columns := o.columns(t, q.Table.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	access := stmttest.WriteAccess{Columns: columns, Indexes: indexes, Access: stmttest.Access{Full: true}}
	forced := map[bool]*instance{false: p.i, true: p.other}[other].e.Forced()
	if a, ok := p.modelAccess(&stmt.Select{Table: q.Table, Where: q.Where}, args); ok && !forced {
		access = a
	}
	found, f, err := stmttest.ExistsWalk(&access, &stmt.Select{Table: q.Table, Where: q.Where, Limit: q.Limit}, args, o.limit, p.walkQuery(nil))
	switch {
	case err != nil:
		t.Fatalf("%q: the walk of subquery %v: %v", c.Src, j+1, err)
	case f != nil:
		return nil, []stmttest.Failure{*f}
	case found:
		return []string{"1"}, nil
	}
	return []string{"0"}, nil
}

// gaveListed reports whether the answer got is the failure f, as [gave] says, or, for
// [stmttest.ErrSubqueryRows], that error at the offset of f.
func gaveListed(got answer, f stmttest.Failure) bool {
	if f.Kind == stmttest.ErrSubqueryRows {
		return got.eval != nil && got.eval.Kind == f.Kind && got.eval.Span.Start == f.Offset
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
func (p *pair) listedExec(c stmttest.Call, f *stmt.Select, args []any, a answer, i *instance) string {
	p.t.Helper()
	queried := i.queryValues(c.Src, values(c.Args))
	if queried.access == nil {
		return fmt.Sprintf("the query of the same call reports no access, and gives %v", queried)
	}
	access := *queried.access
	directions := []bool{false, true}
	if access.Delivered {
		directions = []bool{access.Backward}
	}
	var why string
	for _, backward := range directions {
		access.Backward = backward
		read := a
		read.access = &access
		if why = p.listedRows(c, f, args, read); why == "" {
			return ""
		}
	}
	return why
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
// failure the first that the walk finds. The columns must be SQLite's. A select without FROM gives
// its one row so. It gives what is wrong with a, or "".
func (p *pair) listedRows(c stmttest.Call, f *stmt.Select, args []any, a answer) string {
	t, o := p.t, p.o
	t.Helper()
	limit := int64(-1)
	if f.Limited() {
		limit = stmttest.BoundValue(f.Limit, args).(int64)
	}
	rw := stmttest.NewRowWalk(o.limit)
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
		want := o.unlimited(t, "select "+strings.Join(texts, ", "), textArgs...)
		if rows.err != "" || want.err != "" {
			t.Fatalf("%q: the walk of the select list: %v%v", c.Src, rows.err, want.err)
		}
		p.count("listed: a select without FROM")
		return p.listedGiven(c, a, rw, rows.rows, want.rows, limit)
	}
	if a.access == nil {
		return "the engine reports no access of a query that failed on no subquery"
	}
	// The rows are judged by the access that the engine reports, which must be the model's choice.
	if failure := p.checkAccess(f, args, a); failure != "" {
		return failure
	}
	table, columns := o.columns(t, f.Table.Value)
	ct := createTableOf(table, columns)
	cis, _ := o.tableIndexes(t, table, columns)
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
		want := o.unlimited(t, "select "+strings.Join(texts, ", ")+from+passing+read, slices.Concat(textArgs, passingArgs)...)
		if want.err != "" {
			t.Fatalf("%q: the rows of the select list: %v", c.Src, want.err)
		}
		return p.listedGiven(c, a, rw, codes, want.rows, limit)
	}
	// The keys of every row that the WHERE holds for, in the order of the access, before any row.
	keyCodes, keyArgs := rw.Values(keys, args)
	walked := o.unlimited(t, "select "+where+", case when ("+where+") = 0 then "+keyCodes+" end"+from+rangeText+read, slices.Concat(whereArgs, whereArgs, keyArgs, rangeArgs)...)
	if walked.err != "" {
		t.Fatalf("%q: the walk of the keys: %v", c.Src, walked.err)
	}
	for _, row := range walked.rows {
		w, k, _ := strings.Cut(row, ",")
		for _, code := range []string{w, k} {
			if code != "null" && code != "0" {
				p.count("listed: a key of the sort failed")
				return p.listedGiven(c, a, rw, []string{code}, nil, -1)
			}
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
	want := o.unlimited(t, "select "+strings.Join(texts, ", ")+from+passing+given, slices.Concat(textArgs, passingArgs, orderArgs)...)
	if want.err != "" {
		t.Fatalf("%q: the rows of the select list: %v", c.Src, want.err)
	}
	p.count("listed: a select sorted by an alias of an expression")
	return p.listedGiven(c, a, rw, rows.rows, want.rows, limit)
}

// listedGiven judges the answer a to the call c of a select whose rows, in the order in which they
// are given, have the codes of the walk rw, "null" for a row whose result columns all succeed, and
// otherwise the code of its first failure, which ends the walk, and the texts want, up to the LIMIT
// of limit rows, or none where it is negative.
func (p *pair) listedGiven(c stmttest.Call, a answer, rw *stmttest.RowWalk, codes, want []string, limit int64) string {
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
	p.count(map[bool]string{true: "listed: no row", false: "listed: rows"}[len(want) == 0])
	return p.listedColumns(c, a)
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
	if a.Lower != nil {
		op := map[bool]string{false: " >= ?", true: " > ?"}[a.LowerOpen]
		conditions, bound = append(conditions, stmttest.Quote(key[len(a.Equal)].name)+op), append(bound, arg(a.Lower))
	}
	if a.Upper != nil {
		op := map[bool]string{false: " <= ?", true: " < ?"}[a.UpperOpen]
		conditions, bound = append(conditions, stmttest.Quote(key[len(a.Equal)].name)+op), append(bound, arg(a.Upper))
	}
	if conditions == nil {
		return "", nil
	}
	return " where " + strings.Join(conditions, " and "), bound
}
