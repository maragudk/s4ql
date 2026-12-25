package engine

import (
	"cmp"
	"context"
	"iter"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The select list of a query of [Project.Results]: any mix of `*`, columns, literals, parameters,
// and expressions, each column and value with an alias or without. The build checks it in SQLite's
// order, each part of it before the same part of the WHERE:
//
//   - The names of the select list come first, once the table is found, each result column a walk of
//     its own, as [resolver] says: SQLite resolves the result columns in their order and stops after
//     the first with an error. Then come the names of the WHERE, in which a name that the table does
//     not have and that is an alias is taken, as SQLite takes it for the value of its result column,
//     and the names of the ORDER BY, in which an alias names its result column, as the statement pass
//     says ([stmt.OrderColumn.Result]). A name of a subquery that is an alias is correlated.
//   - Once SQLite would have given every error of the names, s4ql refuses an alias in WHERE or ON and a
//     correlated subquery, the first in the text, as [build.refusedNames] says.
//   - Then the lengths: a name of a result column longer than the length limit gives SQLite's `string
//     or blob too big`, which SQLite gives when it prepares the statement and names its columns. So
//     does a literal or an argument of the select list longer than the limit, in the order of the
//     text, and then those of the WHERE.
//   - Then the types: each expression is checked and bound, as [bindExpression] says, and then the
//     values of the WHERE. A result column needs no type of its own: it gives its value as it is.
//
// A result column is computed when its row is given, after the WHERE, the ORDER BY, and the LIMIT
// have chosen the rows. SQLite does so where it reads the rows in their order, and with a LIMIT; where
// it sorts without a LIMIT, it computes every result column before the first row, which s4ql does not
// copy. So `select 12 / (k - 3) from t order by k limit 0` gives no error, and the evaluation error
// of the third row comes with that row. An expression that the ORDER BY sorts by through its alias
// is computed for every row that passes the WHERE, before any row is given, as SQLite computes the
// keys of its sort: see [spooledRows]. Its value serves the result column too.
//
// A select without FROM projects one row of no values, as [build.withoutTable] builds it. It reads
// no table, but it is a read like any other: it runs in a read transaction, which needs the instance
// to serve.
//
// A comparison and a test for NULL in the select list are expressions, which the evaluator computes
// for each row as any other. EXISTS is a subquery of the statement: its names are looked up where the
// select list has it, as [subqueries.names] says, the lengths and the types of its values are checked
// at its place in the select list, and its value is computed once, before the first row, as
// [build.compute] says, and given in every row.

// maxResultColumns is SQLite's limit on the number of result columns in a select list and the
// number of terms in an ORDER BY or a GROUP BY clause.
const maxResultColumns = 2000

// tooManyOrderTerms is SQLite's `too many terms in ORDER BY clause`, for an ORDER BY of more than
// [maxResultColumns] terms.
func tooManyOrderTerms() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "too many terms in ORDER BY clause", Offset: -1}
}

// tooManyResults gives SQLite's `too many columns in result set` for the select list of p, on a
// table of width columns, if it has more than 2,000 columns, SQLite's limit, each * counting as
// width. SQLite gives it once it has found the table of the select, before the tables of its
// subqueries and before any name.
func tooManyResults(p *Project, width int) error {
	if resultWidth(p, width) > maxResultColumns {
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "too many columns in result set", Offset: -1}
	}
	return nil
}

// resultWidth is the number of columns of p, on a table of width columns.
func resultWidth(p *Project, width int) int {
	n := len(p.Columns)
	switch {
	case p.Results != nil:
		n = 0
		for _, c := range p.Results {
			if c.Star {
				n += width
			} else {
				n++
			}
		}
	case p.Star:
		n = width
	}
	return n
}

// withoutTable: the rows of the projection n of the rows of v, which are one row of no values, of a
// select without FROM. It checks in SQLite's order: `too many columns in result set` above 2,000
// result columns, a `*` counting as none; then, with a `*` anywhere in the list, the table of the
// first subquery of EXISTS only (without its column limit), whose `no such table` replaces `no
// tables specified`, and otherwise `no tables specified`; without a `*`, the errors of the tables of
// all subqueries of EXISTS, in the order of the text, as [subqueries.tables] gives them; then `no
// such column` for the first name in the text, of [Project.Columns] or, in [Project.Results], as
// [newResultList] gives it on a table of no columns; then the lengths and the types of the list, as
// for a select with FROM, and the order under the LIMIT of each subquery, as [totalOrder] says. Each
// value is computed as there: a literal or a parameter alone here, the subqueries of EXISTS here,
// after every check, and an expression when the row is given. What the subqueries read is not
// recorded, since the statement has no scan.
func (b build) withoutTable(ctx context.Context, n *Project, v *Values) (source, error) {
	if len(v.Rows) != 1 || len(v.Rows[0]) != 0 {
		return nil, internalError("a projection of values other than one row of none")
	}
	if err := tooManyResults(n, 0); err != nil {
		return nil, err
	}
	star := n.Star
	for _, c := range n.Results {
		star = star || c.Star
	}
	if star {
		if err := b.firstSubqueryTable(ctx, nil); err != nil {
			return nil, err
		}
		return nil, noTablesSpecified()
	}
	if err := b.subs.tables(ctx, b.r, nil, nil, nil); err != nil {
		return nil, err
	}
	none := &s4qlpb.CreateTable{}
	if b.level.reached(stageTables, none, nil) {
		return nil, errStage
	}
	switch {
	case len(n.Columns) > 0:
		return nil, noSuchResultColumn(n.Columns[0])
	case n.Results == nil:
		return nil, internalError("a projection of no columns")
	}
	list, err := newResultList(ctx, b, n, none, nil)
	if err != nil {
		return nil, err
	}
	if err := b.refusedNames(); err != nil {
		return nil, err
	}
	if b.level.reached(stageNames, none, list) {
		return nil, errStage
	}
	if b.level == nil || b.level.last {
		if err := list.columnLengths(b.limit); err != nil {
			return nil, err
		}
	}
	if b.level.reached(stagePrepared, none, list) {
		return nil, errStage
	}
	if err := b.subs.aggregateMisuse(nil, false); err != nil {
		return nil, err
	}
	if err := b.unreadLengths(); err != nil {
		return nil, err
	}
	if err := list.valueLengths(b); err != nil {
		return nil, err
	}
	if err := list.bind(b, none); err != nil {
		return nil, err
	}
	if err := b.subs.total(); err != nil {
		return nil, err
	}
	if b.level.reached(stageChecks, none, list) || b.level.reached(stagePlanned, none, list) {
		return nil, errStage
	}
	for _, it := range list.subqueryItems() {
		var err error
		if it.scalar {
			it.value, _, err = b.value(ctx, it.subquery, it.offset)
		} else {
			it.value, _, err = b.exists(ctx, it.subquery)
		}
		if err != nil {
			return nil, err
		}
	}
	return &resultRows{src: oneRow{twice: b.how.bugs.noFromTwice}, list: list}, nil
}

// firstSubqueryTable gives SQLite's `no such table` for the tables of the first subquery of a statement
// with the conditions of its WHERE and ON. After an error of a `*`, SQLite looks at no other subquery,
// and at nothing else of this one. The order is that of [subqueries.tables].
func (b build) firstSubqueryTable(ctx context.Context, conditions []Condition) error {
	if b.subs.count() == 0 {
		return nil
	}
	late := lateSubqueries(conditions, nil)
	first := slices.MinFunc(b.subs.list, func(a, b *inner) int { return late[a.number] - late[b.number] })
	return first.itsTables(ctx, b.r)
}

// lateSubqueries gives the subqueries whose tables SQLite looks up after all others, by their number: 1 for
// one in a condition that is in ON, and 2 for one in the HAVING of agg, which can be nil.
func lateSubqueries(conditions []Condition, agg *Aggregate) map[int]int {
	late := map[int]int{}
	for _, c := range leaves(conditions) {
		if !c.On {
			continue
		}
		for _, e := range []Expr{c.Tested, c.Value} {
			switch e := e.(type) {
			case *Subquery:
				late[e.Number] = 1
			case *Exists:
				late[e.Number] = 1
			}
		}
	}
	if agg != nil {
		for _, h := range agg.Having {
			setsOf(h, false, func(e stmt.Expression, _ bool) { late[e.Subquery] = 2 })
		}
	}
	return late
}

// oneRow gives one row of no values, the row of a select without FROM, unless the context has ended.
// It reads no table, so it has no scan. twice is the planted bug noFromTwice.
type oneRow struct {
	twice bool
}

func (oneRow) scanned() *scan {
	return nil
}

func (oneRow) columns() []Column {
	return nil
}

func (o oneRow) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(nil, err)
			return
		}
		if !yield([]*s4qlpb.Value{}, nil) || !o.twice {
			return
		}
		// The planted bug: the row again.
		yield([]*s4qlpb.Value{}, nil)
	}
}

// resultList of a query of [Project.Results], as the build resolves it on the table of its scan, or
// on a table of no columns for a select without FROM.
type resultList struct {
	keys    []groupKey
	keyed   []bool
	results []ResultColumn
	// starts are the indexes in items of the first item of each result column.
	starts []int
	// items give the columns of each row, one for each column of the query: `*` has one for each
	// column of the table.
	items   []resultItem
	columns []Column
	// aliases of the result columns, by their folds, keeping the first occurrence as SQLite does.
	aliases map[string]resultAlias
	// aliasRefusal records the earliest use of an alias in ON, WHERE, GROUP BY, or HAVING.
	aliasRefusal *stmt.NotSupportedError
	// outside refuses the ORDER BY of a DISTINCT, or is nil.
	outside *stmt.NotSupportedError
	// inOn reports whether the condition whose names are looked up is one of ON, and not of WHERE.
	inOn bool
	// scope of the expressions of a scalar subquery's select list and HAVING.
	scope expressionScope
	// aggregateAliasMisused reports whether an alias of an aggregate stands in WHERE, in ON, or inside a
	// term of GROUP BY.
	aggregateAliasMisused bool
	// bugs planted in the engine, for the tests of this package.
	bugs bugs
	// aggTerms holds the bound aggregate inputs for an aggregate query, in the order of
	// [Aggregate.Aggregates].
	aggTerms []aggInput
	// group holds input positions in GROUP BY order. The finished row
	// holds their values after the aggregate slots.
	group  []int
	inputs *groupInputs
	// extremum is that of the aggregate, one-based, where a grouping term that is a column shows its row, or zero.
	extremum int
	record   *groupResultRecord
	// having holds the bound conditions of predicates, in text order within each stage.
	having     havingConditions
	predicates []stmt.Expression
	// windows are the window functions of the list, in the order of the text.
	windows []*window
}

// resultAlias records the spelling and scope of an aliased result.
type resultAlias struct {
	name string
	expressionScope
}

// expressionScope records column references and aggregate calls separately.
// In count(k) + sum(j), each call has its own scope.
type expressionScope struct {
	local, outer  bool
	agg, outerAgg bool
	// window is set for the alias of a window function.
	window bool
}

func (s *expressionScope) include(child expressionScope) {
	s.local = s.local || child.local
	s.outer = s.outer || child.outer
	s.agg = s.agg || child.agg
	s.outerAgg = s.outerAgg || child.outerAgg
}

// aliasScope checks a resolved expression, expanding result aliases in HAVING.
// SQLite assigns a call to the outer query only if all its columns are outer
// and it has at least one.
func aliasScope(e stmt.Expression, of map[string]int, aliases map[string]resultAlias) expressionScope {
	if e.Kind == stmt.ExprColumn {
		if _, local := of[e.Column.Fold()]; local {
			return expressionScope{local: true}
		}
		if alias, ok := aliases[e.Column.Fold()]; ok {
			return alias.expressionScope
		}
		return expressionScope{outer: true}
	}
	var scope expressionScope
	for _, operand := range e.Operands {
		scope.include(aliasScope(operand, of, aliases))
	}
	if e.Kind == stmt.ExprAggregate {
		if scope.outer && !scope.local {
			scope.outerAgg = true
		} else {
			scope.agg = true
		}
	}
	return scope
}

// resultItem gives a column of the rows of a [resultList]: the column of the table at position, or
// else the value of plain, a literal or a parameter, which the build evaluates, or else the value of
// arithmetic, which it binds as bound, or else the value of subquery, one of EXISTS or, if scalar, one that
// stands at the offset, which the build computes, or each row if it is correlated. key is the position in a row of a [spooledRows] of the value of the item, which the
// sort computes, or -1.
type resultItem struct {
	position int
	// resultClass of the bound aggregate expression.
	resultClass class
	plain       Expr
	value       *s4qlpb.Value
	arithmetic  *Arithmetic
	bound       *expr.Bound
	subquery    *inner
	scalar      bool
	offset      int
	key         int
	// window of an item of a window function, whose value is at position, or nil.
	window *window
}

// newResultList of the select list of p, on the table t, in the transaction of the build b: SQLite's
// `no such column` for the first result column, in the order of the text, that names a column that
// the table does not have, as [resolver.all] gives it for an expression, or whose subquery of EXISTS
// names one that its table does not have, as [subqueries.names] gives it. The column of `*` and of a
// column alone has the name of the column in the table, and its declared type; a column with an
// alias has the alias as its name, and a value without one its [ResultColumn.Text], with no declared
// type. The aliases of the list are not known to the subqueries of EXISTS in it, as SQLite does not
// take them there. For an aggregate scalar subquery, a name missing from t
// can refer to outer. [build.refusedNames] rejects such correlations.
func newResultList(ctx context.Context, b build, p *Project, t, outer *s4qlpb.CreateTable) (*resultList, error) {
	of := columnPositions(t)
	columns := tableColumns(t)
	values := b.subs.values(outer)
	r := &resultList{results: p.Results, aliases: map[string]resultAlias{}, bugs: b.how.bugs}
	lookupColumn := func(name stmt.Name, _ bool) error {
		_, ok := b.subs.lookup(of, outer, name)
		if !ok {
			return missingScopedColumn(of, outer, name)
		}
		return nil
	}
	for _, c := range p.Results {
		name := c.Alias.Value
		// aliased is the scope of an alias of the result column, which has no outer column
		// where it stands for a value of the outer query.
		var scope, aliased expressionScope
		r.starts = append(r.starts, len(r.items))
		switch {
		case c.Star:
			if b.agg != nil && !b.agg.InvalidHaving {
				return nil, internalError("* in an aggregate projection")
			}
			for i, column := range columns {
				r.items = append(r.items, resultItem{position: i, key: -1})
				r.columns = append(r.columns, column)
			}
			continue
		case c.Value == nil:
			position, ok := b.subs.lookup(of, outer, c.Column)
			if !ok && c.FromStar {
				// SQLite writes the columns of a star of a join with the name of the schema.
				return nil, ambiguity("main."+c.Column.Qualifier+"."+c.Column.Value, c.Column.Offset)
			}
			if !ok {
				return nil, missingScopedColumn(of, outer, c.Column)
			}
			if position >= 0 && b.agg != nil && b.agg.GroupBy == nil && !b.agg.InvalidHaving {
				return nil, internalError("a column in an aggregate projection")
			}
			var column Column
			if position >= 0 {
				// A correlated column has no local position. Its refusal
				// waits for the remaining names, including this alias.
				column = columns[position]
			}
			scope.local, scope.outer = position >= 0, position < 0
			aliased = scope
			if scope.outer {
				alias, _ := b.subs.lookupOuter(outer, c.Column)
				_, value := values[c.Column.Fold()]
				aliased = expressionScope{outer: !value, agg: alias.agg}
			}
			if c.Alias != (stmt.Name{}) && !r.bugs.aliasLost {
				column.Name = name
			}
			r.items = append(r.items, resultItem{position: position, key: -1})
			r.columns = append(r.columns, column)
		default:
			item := resultItem{position: -1, key: -1}
			var declared string
			switch v := c.Value.(type) {
			case *Arithmetic:
				if b.agg == nil && !b.returning && v.Expression.HasAggregate() {
					return nil, internalError("an aggregate result column without an aggregate node")
				}
				n := &resolver{lookup: lookupColumn, allowAgg: b.agg != nil || b.returning}
				if err := n.all(v.Expression); err != nil {
					return nil, err
				}
				if outer != nil || c.Alias != (stmt.Name{}) {
					scope, aliased = aliasScope(v.Expression, of, nil), aliasScope(v.Expression, of, values)
				}
				item.arithmetic = v
				if v.Expression.Kind == stmt.ExprWindow {
					item.window, scope.window, aliased.window = r.addWindow(v.Expression, t), true, true
					if b.agg == nil {
						item.position = item.window.position
					}
				}
			case *Integer, *Real, *Text, *Blob, *Null, *Parameter:
				item.plain = v
			case *Exists:
				in, err := b.subs.existsAt(v, nil)
				if err != nil {
					return nil, err
				}
				if err := b.subs.names(ctx, b, in); err != nil {
					return nil, err
				}
				item.subquery, item.offset = in, v.Offset
			case *Subquery:
				in, err := b.subs.at(v, nil)
				if err != nil {
					return nil, err
				}
				if err := b.subs.names(ctx, b, in); err != nil {
					return nil, err
				}
				in.value = v
				item.subquery, item.scalar, item.offset = in, true, v.Offset
				declared = in.declType(b.subs.outer, func(position int) string { return typeName(b.subs.outer.GetColumns()[position].GetType()) })
			default:
				return nil, internalError("a result column of a value of type %T", c.Value)
			}
			if c.Alias == (stmt.Name{}) || r.bugs.aliasLost {
				// With the planted bug aliasLost, also with an alias.
				name = c.Text
			}
			r.items = append(r.items, item)
			r.columns = append(r.columns, Column{Name: name, DeclType: declared})
		}
		r.scope.include(scope)
		if c.Alias != (stmt.Name{}) {
			fold := c.Alias.Fold()
			if _, ok := r.aliases[fold]; !ok {
				r.aliases[fold] = resultAlias{name: c.Alias.Value, expressionScope: aliased}
			}
		}
	}
	if a := b.agg; a != nil {
		r.predicates = a.Having
		if a.InvalidHaving {
			return nil, &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "HAVING clause on a non-aggregate query", Offset: -1}
		}
		if outer == nil {
			b.subs.outerAliases(r.aliases)
		}
		// SQLite resolves HAVING before WHERE. A table column wins over
		// a result alias. Refuse aliases that would require substitution.
		lookup := func(name stmt.Name, allowAgg bool) error {
			if _, ok := of[name.Fold()]; ok {
				return nil
			}
			if ambiguousColumn(of, name) {
				return missingColumn(of, name)
			}
			if alias, ok := r.aliases[name.Fold()]; ok {
				if !allowAgg && alias.agg {
					return misuseAliasedAggregate(alias.name)
				}
				if alias.window {
					return misuseAliasedWindow(alias.name)
				}
				r.refuseAlias(name, "HAVING")
				return nil
			}
			return lookupColumn(name, allowAgg)
		}
		names := &resolver{lookup: lookup, allowAgg: true, set: func(e stmt.Expression, pending error) error {
			in, err := b.subs.setAt(e.Subquery, e.Operator)
			if err != nil {
				return err
			}
			return b.subs.reach(ctx, b, in, pending)
		}}
		for _, e := range a.Having {
			if err := names.resolve(e); err != nil {
				return nil, err
			}
			if outer != nil {
				r.scope.include(aliasScope(e, of, r.aliases))
			}
		}
		if names.pending != nil {
			return nil, names.pending
		}
	}
	return r, nil
}

// subqueryItems of the list: the items of a subquery, in the order of the text, or none for a nil list.
func (r *resultList) subqueryItems() []*resultItem {
	if r == nil {
		return nil
	}
	var items []*resultItem
	for i := range r.items {
		if r.items[i].subquery != nil {
			items = append(items, &r.items[i])
		}
	}
	return items
}

// item of the result column of the number k, from 1, which is not `*`: the index of its item.
func (r *resultList) item(k int) (int, error) {
	if k < 1 || k > len(r.results) || r.results[k-1].Star {
		return 0, internalError("an ORDER BY of the result column %v of %v", k, len(r.results))
	}
	return r.starts[k-1], nil
}

// lookup the name of a condition of the WHERE or the ON of the statement in the table whose columns are of:
// the position of its column and nil; or, for a name that the table does not have and that is an
// alias, SQLite's `misuse of aliased aggregate <name>` when !allowAgg and the aliased result
// column holds an aggregate, or -1 and nil otherwise (recording the first such name in the text,
// whatever the order of the lookups); or SQLite's `no such column`.
func (r *resultList) lookup(of map[string]int, name stmt.Name, allowAgg bool) (int, error) {
	if position, ok := of[name.Fold()]; ok {
		return position, nil
	}
	if r.bugs.nameAmbiguous && ambiguousColumn(of, name) {
		// The planted bug.
		return firstOf(of, name), nil
	}
	alias, ok := r.aliases[name.Fold()]
	if !ok || ambiguousColumn(of, name) {
		return 0, missingColumn(of, name)
	}
	if !allowAgg && alias.agg {
		return -1, misuseAliasedAggregate(alias.name)
	}
	if alias.window {
		return -1, misuseAliasedWindow(alias.name)
	}
	r.aggregateAliasMisused = r.aggregateAliasMisused || alias.agg
	clause := "WHERE"
	if r.inOn {
		clause = "ON"
	}
	r.refuseAlias(name, clause)
	return -1, nil
}

func (r *resultList) refuseAlias(name stmt.Name, clause string) {
	what := "alias in " + clause
	if clause == "GROUP BY" || clause == "ORDER BY" {
		// Alone, an alias is a term there.
		what = "alias in an expression of " + clause + "; write the expression that it names in its place"
	}
	r.refuse(&stmt.NotSupportedError{What: what, Offset: name.Offset})
}

// refuse records the refusal of a name if it is the first in the text so far.
func (r *resultList) refuse(refusal *stmt.NotSupportedError) {
	if r.aliasRefusal == nil || refusal.Offset < r.aliasRefusal.Offset {
		r.aliasRefusal = refusal
	}
}

// orderKeys of the ORDER BY o of the query, on the table t: SQLite's `no such column` for the first
// name, in the order of the text, that is no alias and that t does not have, and then SQLite's `too
// many terms in ORDER BY clause` above [maxResultColumns] terms. An alias of a column alone orders
// by that column. An alias of a literal or a parameter orders by one value for every row, so it
// orders nothing and has no key. columns are the keys of the access, which delivers or sorts them,
// and nil if an alias of an expression is among them, which keys holds then, to be sorted as
// [spooledRows] sorts them. total holds the columns among them, by which [totalOrder] decides whether
// the order is total.
func (r *resultList) orderKeys(t *s4qlpb.CreateTable, o *Order) (columns, total []core.KeyColumn, keys []sortKey, err error) {
	of := columnPositions(t)
	total = []core.KeyColumn{}
	// computed is the position in a row of a sort of the value of the next expression, after the
	// columns of the table.
	width := r.sortWidth(t)
	computed := width
	for i, c := range o.Columns {
		if c.Position != 0 {
			if err := o.misplaced(i); err != nil {
				return nil, nil, nil, err
			}
			continue
		}
		if c.Expression.Present() {
			// The result is the same expression if its names are the same columns.
			if err := r.orderNames(of, nil, nil, c.Expression); err != nil {
				return nil, nil, nil, err
			}
		}
		var position int
		var item *resultItem
		switch c.Result {
		case 0:
			var ok bool
			if position, ok = of[c.Column.Fold()]; !ok {
				return nil, nil, nil, missingColumn(of, c.Column)
			}
		default:
			i, err := r.item(c.Result)
			if err != nil {
				return nil, nil, nil, err
			}
			switch it := &r.items[i]; {
			case it.window != nil && it.window.expression.Window.Function == stmt.WindowCount:
				// The pass refuses it where no * hides which result column the term is.
				r.refuse(&stmt.NotSupportedError{What: stmt.WindowCountInOrder, Offset: c.Column.Offset})
				continue
			case it.position >= 0:
				position = it.position
			case it.arithmetic != nil, it.lateral() != nil:
				position, item = computed, it
				computed++
			default:
				continue
			}
		}
		if item == nil {
			total = append(total, core.KeyColumn{Position: position, Descending: c.Descending})
		}
		keys = append(keys, sortKey{position: position, item: item, descending: c.Descending})
	}
	if len(o.Columns) > maxResultColumns {
		return nil, nil, nil, tooManyOrderTerms()
	}
	if err := o.beyond(); err != nil {
		return nil, nil, nil, err
	}
	if computed == width && !r.windowed() {
		if len(total) == 0 {
			// An ORDER BY of literals and parameters alone orders nothing, so the rows come as
			// without one.
			return nil, total, nil, nil
		}
		return total, total, nil, nil
	}
	// The values of the expressions serve their result columns too.
	for _, k := range keys {
		if k.item != nil {
			k.item.key = k.position
		}
	}
	return nil, total, keys, nil
}

// columnLengths checks that every result column name fits within limit, as SQLite checks at prepare
// time before binding arguments or checking aggregates in WHERE.
func (r *resultList) columnLengths(limit int) error {
	for _, c := range r.columns {
		if len(c.Name) > limit {
			return tooBig()
		}
	}
	return nil
}

// valueLengths of the select list, with the arguments and the length limit of the build b: SQLite's
// `string or blob too big` for the first literal or argument, in the order of the text, longer than the
// limit, also of an expression, and those of a subquery of EXISTS as [subqueries.existsLengths] checks
// them. The value of a literal or a parameter alone is evaluated here.
func (r *resultList) valueLengths(b build) error {
	args, limit := b.args, b.limit
	for i := range r.items {
		it := &r.items[i]
		switch {
		case it.plain != nil:
			v, err := eval(it.plain, args)
			if err != nil {
				return err
			}
			if err := checkValueLength(it.plain, v, args, limit); err != nil {
				return err
			}
			it.value = v
		case it.arithmetic != nil:
			if err := expressionLengths(it.arithmetic.Expression, args, limit); err != nil {
				return err
			}
		case it.scalar:
			if err := b.subs.lengths(b, it.subquery.value); err != nil {
				return err
			}
		case it.subquery != nil:
			if err := b.subs.existsLengths(b, it.subquery); err != nil {
				return err
			}
		}
	}
	for _, k := range r.keys {
		if k.expression != nil {
			if err := expressionLengths(*k.expression, args, limit); err != nil {
				return err
			}
		}
	}
	if r.inputs != nil {
		for _, e := range r.inputs.keys {
			if err := expressionLengths(e, args, limit); err != nil {
				return err
			}
		}
	}
	for _, e := range r.predicates {
		if err := expressionLengths(e, args, limit); err != nil {
			return err
		}
		var long error
		setsOf(e, false, func(e stmt.Expression, _ bool) { long = cmp.Or(long, b.subs.list[e.Subquery-1].set.long) })
		if long != nil {
			return long
		}
	}
	return nil
}

// expressionLengths of the expression e, with the arguments args and the length limit: SQLite's
// `string or blob too big` for the first literal or argument of its parameters, in the order of the
// text, that is longer than the limit.
func expressionLengths(e stmt.Expression, args []*s4qlpb.Value, limit int) error {
	switch e.Kind {
	case stmt.ExprParameter:
		return argumentLengths(e, args, limit)
	case stmt.ExprValue:
		switch v := e.Value.(type) {
		case stmt.Text:
			if len(v) > limit {
				return literalTooBig(args, limit)
			}
		case stmt.Blob:
			if len(v) > limit {
				return literalTooBig(args, limit)
			}
		}
		return nil
	}
	for _, o := range e.Operands {
		if err := expressionLengths(o, args, limit); err != nil {
			return err
		}
	}
	return nil
}

// bind each expression of the select list on the table t, in the order of the text, with the
// arguments and the length limit of the build b, as [bindExpression] does: "not supported" for the
// first of a type that its place does not take, also of a comparison of two types, and for those of a
// subquery of EXISTS as [subqueries.existsTypes] refuses them.
func (r *resultList) bind(b build, t *s4qlpb.CreateTable) error {
	for i := range r.items {
		it := &r.items[i]
		if it.subquery != nil {
			if err := it.bindSubquery(b); err != nil {
				return err
			}
			continue
		}
		if it.window != nil {
			if err := it.window.bind(b, t); err != nil {
				return err
			}
			continue
		}
		if it.arithmetic == nil {
			continue
		}
		e := it.arithmetic.Expression
		if r.bugs.notNullIsNull && e.Kind == stmt.ExprIsNull {
			// The planted bug: IS NOT NULL as IS NULL.
			e.Operator = stmt.OpIsNull
		}
		bound, err := bindExpression(t, e, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		if it.key >= 0 && expressionClass(e, bound).several() {
			// The rows of a DISTINCT have a key for each value of the list that depends on the row.
			if b.order.distinct != nil {
				return severalIn("DISTINCT", e.Span.Start)
			}
			return severalIn("ORDER BY", e.Span.Start)
		}
		it.bound = bound
	}
	return nil
}

// checkZeros refuses a term of GROUP BY that can be both 0.0 and -0.0 in one group, where how SQLite runs the select
// decides of which row it shows the zero. SQLite may merge a body that s4ql streams, and take two calls of min or max
// for one or not, and then shows the row of another call. It can sort the rows of an arm of a compound, and then
// computes a term again that is no column. Two equal terms change which result columns have the key of the first row.
// Beside a window function, a term can read one row for one of its columns and another row for another.
func (r *resultList) checkZeros(b build, t *s4qlpb.CreateTable, agg *Aggregate, of map[string]int) error {
	// Before that stage, a level can still be merged with the one around it.
	if agg.Extremum == 0 || b.level == nil || b.level.stage != stagePlanned && b.level.stage != stageAll || r.bugs.groupZerosTaken {
		return nil
	}
	if own, _ := b.level.query.aggregate(); own != agg {
		return nil
	}
	twice := slices.ContainsFunc(agg.GroupReads, func(g stmt.GroupRead) bool { return g&stmt.GroupReadsTwice != 0 })
	for i, e := range agg.GroupBy {
		const mixed = stmt.GroupReadsTerms | stmt.GroupReadsOthers
		unsure := agg.ExtremumUnsure || twice || r.windowed() && agg.GroupReads != nil && agg.GroupReads[i]&mixed == mixed
		if e.Kind == stmt.ExprColumn {
			pos := of[e.Column.Fold()]
			if unsure && t.GetColumns()[pos].GetType() == s4qlpb.Type_TYPE_REAL && b.level.computes(pos) {
				return bothZeros(agg.GroupOffsets[i])
			}
			continue
		}
		switch expressionClass(e, r.inputs.bound[i]) {
		case classInteger, classText, classBlob:
			continue
		}
		if zero := len(e.Operands) == 2 && e.Kind == stmt.ExprAdd && e.Operands[1].Equal(stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Real(0)}); !zero && (unsure || b.level.arm) {
			return bothZeros(agg.GroupOffsets[i])
		}
	}
	return nil
}

// bothZeros refuses the term of GROUP BY at the offset.
func bothZeros(offset int) error {
	return &stmt.NotSupportedError{What: "GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX, of which SQLite shows one by how it runs the statement; add 0.0 to it, as in x + 0.0, both where the SELECT computes it and in GROUP BY, unless GROUP BY has its alias or its position", Offset: offset}
}

// bindAggregate checks and binds each aggregate term of agg and each result expression of r in the
// order of the text, recording the bound aggregate inputs in r.aggTerms.
func (r *resultList) bindAggregate(b build, t *s4qlpb.CreateTable, agg *Aggregate) error {
	of := columnPositions(t)
	var columns map[string]expr.Column
	if len(r.group) > 0 {
		// The grouping terms that are columns, by the position of the column in the table.
		terms := make(map[int]int, len(r.group))
		for i, e := range agg.GroupBy {
			if e.Kind == stmt.ExprColumn {
				terms[of[e.Column.Fold()]] = i
			}
		}
		// A term that is a column has the value of the row that the last min or max selects, as SQLite reads it.
		// Of equal values only the two zeros differ, which a real of a body can hold, and one of a table cannot.
		shown := 0
		for pos := range terms {
			if agg.Extremum != 0 && b.level != nil && b.level.from != nil && t.GetColumns()[pos].GetType() == s4qlpb.Type_TYPE_REAL && !r.bugs.groupColumnFirst {
				r.extremum, shown = agg.Extremum, len(agg.GroupBy)
			}
		}
		// A column has a name with its table and one without, and the statement can write either in each place.
		columns = make(map[string]expr.Column, len(of))
		for name, pos := range of {
			if i, ok := terms[pos]; ok && (!r.bugs.nameOneSpelling || name == agg.GroupBy[i].Column.Fold()) {
				columns[name] = expr.Column{Position: len(agg.Aggregates) + shown + i, Type: t.GetColumns()[pos].GetType()}
			}
		}
	}
	// SQLite copies the first key into the last matching result, or into the
	// one at the position that is the term. Other occurrences use the row selected by the last min/max.
	last := make(map[int]int)
	if r.inputs != nil {
		for i, it := range r.items {
			if it.arithmetic != nil {
				last[it.arithmetic.Expression.Group] = i
			}
		}
		for i, n := range agg.GroupResults {
			if n > 0 {
				last[i+1] = n - 1
			}
		}
		if err := r.inputs.bind(b, t, agg, of, r); err != nil {
			return err
		}
	}
	if err := r.checkZeros(b, t, agg, of); err != nil {
		return err
	}
	terms := make([]aggInput, len(agg.Aggregates))
	slots := make([]expr.Slot, len(agg.Aggregates))
	done := make([]bool, len(agg.Aggregates))
	ensure := func(idx int) (expr.Slot, error) {
		if !done[idx] {
			in, s, err := bindAggregateTerm(b, t, of, agg.Aggregates[idx], idx)
			if err != nil {
				return expr.Slot{}, err
			}
			terms[idx] = in
			slots[idx] = s
			done[idx] = true
		}
		return slots[idx], nil
	}
	// listed is whether lookup binds the select list, which a select with a window function computes over the
	// groups. SQLite computes a term there from the columns that it reads: one of a body that is a term has the value
	// of the first row, and every other that of the row of the last min or max.
	listed := true
	lookup := func(e stmt.Expression) (expr.Slot, error) {
		if e.Group != 0 {
			pos := len(agg.Aggregates) + e.Group - 1
			if r.inputs.extremum == 0 {
				return r.inputs.bound[e.Group-1].Slot(pos), nil
			}
			var reads stmt.GroupRead
			if listed && r.windowed() && agg.GroupReads != nil {
				reads = agg.GroupReads[e.Group-1] &^ stmt.GroupReadsTwice
			}
			if reads != stmt.GroupReadsTerms {
				pos += len(r.group)
			}
			return r.inputs.bound[e.Group-1].Slot(pos), nil
		}
		idx := aggregateTermIndex(agg.Aggregates, aggregateTermOf(e))
		if idx < 0 {
			return expr.Slot{}, internalError("aggregate %v missing from plan", e.Aggregate)
		}
		return ensure(idx)
	}
	for i := range r.items {
		it := &r.items[i]
		if it.subquery != nil {
			if err := it.bindSubquery(b); err != nil {
				return err
			}
			continue
		}
		if it.window != nil {
			// The groups are counted in place of the aggregate that holds the place of the window
			// functions, the last.
			it.window.position = len(agg.Aggregates) - 1
			it.position, it.resultClass = it.window.position, columnClass(s4qlpb.Type_TYPE_INTEGER)
			continue
		}
		if it.position >= 0 {
			col, ok := columns[r.results[i].Column.Fold()]
			if !ok {
				return internalError("a result column outside the group")
			}
			it.position = col.Position
			it.resultClass = columnClass(col.Type)
			continue
		}
		if it.plain != nil {
			it.resultClass = valueClass(it.value)
			continue
		}
		if it.arithmetic == nil {
			continue
		}
		e := it.arithmetic.Expression
		// Beside a window function SQLite computes the terms of GROUP BY again from the columns of the
		// row that stands for the group.
		if e.Group != 0 && last[e.Group] == i && !r.inputs.sortedResults[i+1] && !r.windowed() {
			it.position = len(agg.Aggregates) + e.Group - 1
			it.resultClass = expressionClass(e, r.inputs.bound[e.Group-1])
			continue
		}
		if e.Kind == stmt.ExprAggregate {
			s, err := lookup(e)
			if err != nil {
				return err
			}
			it.position = s.Position
			it.resultClass = slotClass(e, s)
			continue
		}
		if r.bugs.notNullIsNull && e.Kind == stmt.ExprIsNull {
			// The planted bug: IS NOT NULL as IS NULL.
			e.Operator = stmt.OpIsNull
		}
		bound, err := bindAggregateExpression(e, columns, lookup, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		it.bound = bound
		it.resultClass = expressionClass(e, bound)
	}
	listed = false
	for _, e := range agg.Having {
		// SQLite moves each deterministic condition on grouping columns
		// and constants into WHERE, but none with a subquery. Bind it
		// against input rows so a group it discards cannot fail while
		// evaluating an aggregate.
		// The planted bug groupHavingLate keeps key predicates on the finished group, and inHavingEarly tests
		// those with a subquery on the rows.
		if len(r.group) > 0 && !e.HasAggregate() && !e.Random() && (!e.HasSet() || r.bugs.inHavingEarly) && (!r.bugs.groupHavingLate || !e.HasColumn()) {
			bound, err := bindExpression(t, e, b.args, b.limit, b.env)
			if err != nil {
				return err
			}
			if e.HasColumn() {
				r.having.row = append(r.having.row, bound)
			} else {
				r.having.constant = append(r.having.constant, bound)
			}
			continue
		}
		bound, err := bindAggregateExpression(e, columns, lookup, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		r.having.group = append(r.having.group, bound)
	}
	for i := range r.keys {
		k := &r.keys[i]
		if k.expression != nil {
			bound, err := bindAggregateExpression(*k.expression, columns, lookup, b.args, b.limit, b.env)
			if err != nil {
				return err
			}
			if expressionClass(*k.expression, bound).several() {
				return severalIn("ORDER BY", k.expression.Span.Start)
			}
			k.bound = bound
		}
		if k.result > 0 && r.items[k.result-1].resultClass.several() {
			return severalIn("ORDER BY", r.items[k.result-1].arithmetic.Expression.Span.Start)
		}
	}
	for i := range agg.Aggregates {
		if _, err := ensure(i); err != nil {
			return err
		}
	}
	r.aggTerms = terms
	return nil
}

// bindAggregateTerm binds one [AggregateTerm] on table t for slot index slot.
func bindAggregateTerm(b build, t *s4qlpb.CreateTable, of map[string]int, at AggregateTerm, slot int) (aggInput, expr.Slot, error) {
	switch at.Aggregate {
	case stmt.AggCountStar:
		if at.Argument.Present() {
			return aggInput{}, expr.Slot{}, internalError("count(*) with an argument")
		}
		return aggInput{agg: stmt.AggCountStar, col: -1}, expr.Slot{Position: slot, Type: expr.TypeInteger}, nil
	case stmt.AggCount, stmt.AggCountDistinct, stmt.AggMin, stmt.AggMax, stmt.AggSum, stmt.AggAvg:
		if !at.Argument.Present() {
			return aggInput{}, expr.Slot{}, internalError("aggregate %v without an argument", at.Aggregate)
		}
	default:
		return aggInput{}, expr.Slot{}, internalError("an aggregate of %v", at.Aggregate)
	}
	in := aggInput{agg: at.Aggregate, col: -1, span: at.Span}
	var s expr.Slot
	arg := at.Argument
	switch arg.Kind {
	case stmt.ExprValue:
		v, err := eval(term(stmt.Term{Value: arg.Value}), b.args)
		if err != nil {
			return aggInput{}, expr.Slot{}, err
		}
		in.val = v
		s = expr.Slot{Position: slot, Type: exprTypeOfValue(v)}
	case stmt.ExprParameter:
		if arg.Parameter < 1 || arg.Parameter > len(b.args) {
			return aggInput{}, expr.Slot{}, internalError("the parameter %v of a statement with %v arguments", arg.Parameter, len(b.args))
		}
		in.val = b.args[arg.Parameter-1]
		s = expr.Slot{Position: slot, Type: exprTypeOfValue(in.val)}
	case stmt.ExprColumn:
		pos, ok := of[arg.Column.Fold()]
		if !ok {
			return aggInput{}, expr.Slot{}, internalError("an aggregate column %v that the table %v does not have", arg.Column.Value, t.GetTable())
		}
		in.col = pos
		s = expr.Slot{Position: slot, Type: exprTypeOfColumn(t.GetColumns()[pos].GetType())}
	default:
		bound, err := bindExpression(t, arg, b.args, b.limit, b.env)
		if err != nil {
			return aggInput{}, expr.Slot{}, err
		}
		in.bound = bound
		s = bound.Slot(slot)
	}
	switch at.Aggregate {
	case stmt.AggCount, stmt.AggCountDistinct:
		s = expr.Slot{Position: slot, Type: expr.TypeInteger}
	case stmt.AggSum, stmt.AggAvg:
		typ, _ := s.Values()
		if typ == expr.TypeMixed {
			return aggInput{}, expr.Slot{}, severalIn(at.Aggregate.String(), at.Span.Start)
		}
		if typ == expr.TypeText || typ == expr.TypeBlob {
			return aggInput{}, expr.Slot{}, &stmt.NotSupportedError{What: typ.String() + " in " + at.Aggregate.String(), Offset: at.Span.Start}
		}
		if at.Aggregate == stmt.AggAvg {
			s = expr.Slot{Position: slot, Type: expr.TypeReal}
		}
	case stmt.AggMin, stmt.AggMax:
		if typ, _ := s.Values(); typ == expr.TypeNumber || typ == expr.TypeMixed {
			return aggInput{}, expr.Slot{}, severalIn(at.Aggregate.String(), at.Span.Start)
		}
	}
	return in, s, nil
}

// severalIn is "not supported" for values of several types in what compares, orders, or groups by them, at the
// offset.
func severalIn(what string, offset int) error {
	return &stmt.NotSupportedError{What: "values of several types in " + what + expr.OneType, Offset: offset}
}

// exprTypeOfValue maps a bound [*s4qlpb.Value] to its [expr.Type].
func exprTypeOfValue(v *s4qlpb.Value) expr.Type {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return expr.TypeInteger
	case s4qlpb.Value_Real_case:
		return expr.TypeReal
	case s4qlpb.Value_Text_case:
		return expr.TypeText
	case s4qlpb.Value_Blob_case:
		return expr.TypeBlob
	}
	return expr.TypeNull
}

// exprTypeOfColumn maps a table column's declared type to its [expr.Type].
func exprTypeOfColumn(t s4qlpb.Type) expr.Type {
	switch t {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		return expr.TypeInteger
	case s4qlpb.Type_TYPE_REAL:
		return expr.TypeReal
	case s4qlpb.Type_TYPE_TEXT:
		return expr.TypeText
	case s4qlpb.Type_TYPE_BLOB:
		return expr.TypeBlob
	case expr.ColumnNumber:
		return expr.TypeNumber
	case expr.ColumnMixed:
		return expr.TypeMixed
	}
	return 0
}

// resultRows gives the columns of the select list of its list for each row of its source, in their
// order. It computes each expression for the row when it gives it, but one that its source has
// computed for a sort.
type resultRows struct {
	src  source
	list *resultList
}

func (p *resultRows) scanned() *scan {
	return p.src.scanned()
}

func (p *resultRows) columns() []Column {
	return p.list.columns
}

func (p *resultRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var sequence int64
		for row, err := range p.src.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			out := make([]*s4qlpb.Value, len(p.list.items))
			for i, it := range p.list.items {
				if out[i], err = p.list.valueOf(it, row); err != nil {
					yield(nil, err)
					return
				}
			}
			if record := p.list.record; record != nil {
				if err := record.check(row[len(p.list.aggTerms):], out, sequence); err != nil {
					yield(nil, err)
					return
				}
				sequence++
			}
			if !yield(out, nil) {
				return
			}
		}
	}
}

// valueOf the item it of the list for the row, which it computes unless a sort has.
func (r *resultList) valueOf(it resultItem, row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	switch {
	case it.key >= 0:
		return row[it.key], nil
	case it.position >= 0:
		return row[it.position], nil
	case it.bound != nil:
		if r.bugs.aggExprFromFirst && len(r.group) == 0 && it.arithmetic.Expression.HasAggregate() && len(r.aggTerms) > 0 && len(row) == 2*len(r.aggTerms) {
			// The planted bug: compute expressions over aggregate results from the first row's results.
			row = row[len(r.aggTerms):]
		}
		v, err := it.bound.Eval(row)
		if err != nil {
			return nil, fromExpr(err)
		}
		out := v.Proto()
		if r.bugs.nullComparesZero && out.HasNull() && it.arithmetic.Expression.Kind == stmt.ExprCompare {
			// The planted bug: NULL of a comparison as false.
			out = truth(false)
		}
		return out, nil
	case it.lateral() != nil:
		return it.lateral().value(row)
	case it.value != nil:
		return it.value, nil
	}
	return nil, internalError("a result column without a value")
}

// lateral of the correlated subquery of the item, or nil.
func (it *resultItem) lateral() *lateral {
	if it.subquery == nil {
		return nil
	}
	return it.subquery.lateral
}

// bindSubquery checks the types of the subquery of the item, as [subqueries.bind] and
// [subqueries.existsTypes] do.
func (it *resultItem) bindSubquery(b build) error {
	if !it.scalar {
		return b.subs.existsTypes(b, it.subquery)
	}
	class, _, err := b.subs.bind(b, it.subquery.value)
	it.resultClass = class
	if err == nil && it.key >= 0 && class.several() {
		return severalIn("ORDER BY", it.offset)
	}
	return err
}

// declType of the value of the scalar subquery, whose names are looked up, in a select list of the table
// outer, whose columns have the types that of gives: that of its column, or "" for any other value, as SQLite
// gives it.
func (in *inner) declType(outer *s4qlpb.CreateTable, of func(position int) string) string {
	columns, position := in.s.table.GetColumns(), in.position
	switch {
	case in.lateral != nil && in.lateral.result >= 0:
		return of(in.lateral.result)
	case in.agg != nil:
		if len(in.project.Results) != 1 || in.project.Results[0].Value != nil {
			return ""
		}
		name := in.project.Results[0].Column.Fold()
		local, ok := columnPositions(in.s.table)[name]
		if !ok {
			if at, ok := columnPositions(outer)[name]; ok {
				return of(at)
			}
			return ""
		}
		position = local
	}
	if position < 0 || position >= len(columns) {
		return ""
	}
	return typeName(columns[position].GetType())
}

// compute the value of the item for the row, which a sort takes for its key.
func (it *resultItem) compute(row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if l := it.lateral(); l != nil {
		return l.value(row)
	}
	v, err := it.bound.Eval(row)
	if err != nil {
		return nil, fromExpr(err)
	}
	return v.Proto(), nil
}

// sortKey of a [spooledRows]: the column of the row at position, or the expression of item, whose value
// the sort computes for each row; ascending, with NULL first, or descending, with NULL last.
type sortKey struct {
	position   int
	item       *resultItem
	descending bool
}

// compareKey a and b, values of one type or NULL, as an ascending ORDER BY orders them: NULL first.
func compareKey(a, b *s4qlpb.Value) (int, error) {
	switch an, bn := a.HasNull(), b.HasNull(); {
	case an && bn:
		return 0, nil
	case an:
		return -1, nil
	case bn:
		return 1, nil
	}
	return compare(a, b)
}
