package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The upserts: `insert ... on conflict [(target)] do nothing` and `insert ... on conflict (target) do
// update set ... [where ...]`, whose target is the columns of the primary key, of a constraint of
// uniqueness, or of a unique index. The insert proposes each of its rows in turn, as an insert does;
// where the table has no row with its values in the target, the upsert inserts it, and otherwise it does
// what its clause says. A row that has other unique values of another row fails the upsert, as SQLite
// fails it, but not where it has those of the target too: the target comes first. Without a target, any
// of them is a conflict.
//
// DO UPDATE reads two rows: the row that the table holds, whose columns it names as an update does,
// and the row that the insert proposes, whose columns it names as excluded.c. The engine reads them as
// one row of a combined table, [combinedTable]: the columns of the table, and after them a column for
// each of them under the name that [excludedName] gives, which no column of a table has. Each
// excluded.c of the clause becomes a column of that table, [combinedExpression], once SQLite would
// have given every error of its names, so that DO UPDATE is checked, bound, and computed by the
// operators of an update and a filter, as for a column of the type of its column: by the rule of
// exact types, a copy of excluded.c alone, as a column alone is copied, and arithmetic and text with
// it.

// excludedPrefix is the start of the name of a column of the row that an upsert proposes, in its
// combined table: a NUL byte, which the text of no statement holds, so that the name is no name of a
// column of a table.
const excludedPrefix = "\x00"

// excludedName of the column of the name in the combined table of an upsert, for the column of the
// name of the row that the insert proposes.
func excludedName(name string) string {
	return excludedPrefix + name
}

// combinedTable of an upsert into the table t: a table of the name of t, of its columns in their
// order, and then of a column of the name that [excludedName] gives and of the type of each, in their
// order. Its key is left out, since nothing reads it. A row of it is a row of t followed by the row that
// the insert proposes.
func combinedTable(t *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	columns := slices.Clone(t.GetColumns())
	for _, c := range t.GetColumns() {
		columns = append(columns, s4qlpb.Column_builder{Name: new(excludedName(c.GetName())), Type: new(c.GetType())}.Build())
	}
	return s4qlpb.CreateTable_builder{Table: new(t.GetTable()), Columns: columns}.Build()
}

// combinedExpression of the expression e of DO UPDATE: e with each excluded.c as the column of its
// name in the combined table, at the offset of excluded.c.
func combinedExpression(e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprExcluded {
		name := excludedName(e.Column.Value)
		e.Kind, e.Column, e.Table = stmt.ExprColumn, stmt.Name{Value: name, Raw: name, Offset: e.Table.Offset}, stmt.Name{}
		return e
	}
	if len(e.Operands) == 0 {
		return e
	}
	operands := make([]stmt.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operands[i] = combinedExpression(o)
	}
	e.Operands = operands
	return e
}

// combinedValue of a value of DO UPDATE: its expression as [combinedExpression] gives it, or the
// value itself if it is no expression.
func combinedValue(v Expr) Expr {
	if a, ok := v.(*Arithmetic); ok {
		return &Arithmetic{Expression: combinedExpression(a.Expression)}
	}
	return v
}

// combinedConditions of the WHERE of DO UPDATE: each condition with its expressions as
// [combinedExpression] gives them, and a condition that tests excluded.c alone as one that tests the
// column of the combined table.
func combinedConditions(where []Condition) []Condition {
	var conditions []Condition
	for _, c := range where {
		if c.Value != nil {
			c.Value = combinedValue(c.Value)
		}
		if c.List != nil {
			list := make([]Expr, len(c.List))
			for i, e := range c.List {
				list[i] = combinedValue(e)
			}
			c.List = list
		}
		if c.Expression.Present() {
			e := combinedExpression(c.Expression)
			c.Expression = e
			if e.Kind == stmt.ExprColumn {
				c.Column, c.Expression = e.Column, stmt.Expression{}
			}
		}
		conditions = append(conditions, c)
	}
	return conditions
}

// conflictNames of the clause c of an upsert into the table t, which r reads: SQLite's errors of its
// names, in SQLite's order, or the positions of the columns of SET, and the unique columns that the
// target names, which are none for a clause without one. First come the columns of the target, in their order, with `no such column` for one that the
// table does not have, and then `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE
// constraint` for a target that is none of [uniqueSets]. Then come the assignments of SET, in the order of the
// text, each its value before its column, as [checkSetNames] checks them, and then the conditions of
// WHERE, one walk, as [build.walkConditions] says. The walks are those of [resolver], with a column
// of excluded as a column, so one that the table does not have is `no such column: excluded.c`. The
// bugs b are those planted in it.
func conflictNames(ctx context.Context, r reader, t *s4qlpb.CreateTable, c *Conflict, b bugs) ([]int, uniqueSet, error) {
	of := columnPositions(t)
	var target []int
	for _, name := range c.Target {
		position, ok := of[name.Fold()]
		if !ok {
			return nil, uniqueSet{}, noSuchResultColumn(name)
		}
		target = append(target, position)
	}
	var matched uniqueSet
	if c.Target != nil {
		sets, err := uniqueSets(ctx, r, t)
		if err != nil {
			return nil, uniqueSet{}, err
		}
		i := slices.IndexFunc(sets, func(s uniqueSet) bool { return sameColumns(target, s.columns) })
		if i < 0 && b.anyTarget {
			// The planted bug takes any target as the key.
			i = 0
		}
		if i < 0 {
			return nil, uniqueSet{}, conflictTarget()
		}
		matched = sets[i]
	}
	positions, err := checkSetNames(t, of, c.Set, nil)
	if err != nil {
		return nil, uniqueSet{}, err
	}
	if _, err := (build{}).walkConditions(ctx, c.Where, nil, func(name stmt.Name, _ bool) (int, error) {
		if position, ok := of[name.Fold()]; ok {
			return position, nil
		}
		return 0, noSuchResultColumn(name)
	}); err != nil {
		return nil, uniqueSet{}, err
	}
	return positions, matched, nil
}

// sameColumns reports whether the two sets of positions, each without one twice, hold the same columns
// in any order, as SQLite matches a conflict target to a constraint of uniqueness.
func sameColumns(a, b []int) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(position int) bool { return !slices.Contains(b, position) })
}

// namedConflict of the clause c of an upsert into the table t, whose names [conflictNames] checks.
func (b build) namedConflict(ctx context.Context, t *s4qlpb.CreateTable, c *Conflict) (*namedConflict, error) {
	n := &namedConflict{}
	var err error
	if n.positions, n.target, err = conflictNames(ctx, b.r, t, c, b.bugs); err != nil || c.Action == stmt.DoNothing {
		return n, err
	}
	n.both = combinedTable(t)
	n.of = columnPositions(n.both)
	n.set = make([]Assignment, len(c.Set))
	for i, a := range c.Set {
		n.set[i] = Assignment{Column: a.Column, Value: combinedValue(a.Value)}
	}
	if c.Where != nil {
		n.filter = &Filter{Source: &Scan{Table: stmt.Name{Value: t.GetTable()}}, Conditions: combinedConditions(c.Where)}
		b.bugs, b.subs, b.agg = bugs{}, nil, nil
		n.conditions, err = b.walk(ctx, n.filter, n.both, nil)
	}
	return n, err
}

// doUpdate of the clause c of an upsert into the table t, whose names and SET column positions
// [conflictNames] checked, in the transaction of w: the [update] that sets the columns of SET in a
// row of the combined table of t, and the [filter] of the conditions of WHERE on such a row, or nil
// if c has none. It fails with SQLite's error for the first value of SET, and then of WHERE, in the
// order of the text, that is longer than the limit of b, as an update gives it; and then, in a write
// transaction, with "not supported" for the values of another type than what they meet, as an update
// does, SET before WHERE, and then with what row gives, which refuses a value of the proposed row of
// another type than its column and one of the RETURNING, so that every refusal comes before anything is
// computed, and then computes the defaults of its first row; and then with the evaluation error of each
// part without a column, as [build.parts] computes them before the insert, in the order of the text, where
// the table has a row of the key or not, also SQLite's `string or blob too big` for a text that is too
// long. A part inside an expression with a column is computed again with it, on the row of the conflict. In a
// [readOnly] transaction, SQLite refuses the write before it looks at a value, so the expressions
// are neither checked nor computed there, and the update and the filter are built only for their
// lengths.
func (b build) doUpdate(ctx context.Context, w writer, t *s4qlpb.CreateTable, c *namedConflict, row func() error) (*update, *filter, error) {
	both, of, set, f, conditions := c.both, c.of, c.set, c.filter, c.conditions
	u, err := b.newUpdate(w, both, primaryKey(t), c.positions, set, nil)
	if err != nil {
		return nil, nil, err
	}
	s := &scan{table: both}
	if f != nil {
		if err := b.values(f, conditions); err != nil {
			return nil, nil, err
		}
	}
	where := &filter{src: s, conditions: conditions, limit: b.limit}
	if f == nil {
		where = nil
	}
	if _, lookups := w.(readOnly); lookups {
		return u, where, nil
	}

	if err := u.bind(of, set, b.args, b.limit, b.env, b.how.kept); err != nil {
		return nil, nil, err
	}
	if err := u.checkTypes(); err != nil {
		return nil, nil, err
	}
	if f != nil {
		if err := b.types(f, s, conditions); err != nil {
			return nil, nil, err
		}
	}
	if err := row(); err != nil {
		return nil, nil, err
	}
	// Every part without a column of SET and of WHERE, in the order of the text, also where the table
	// has no row of the key; then, with their values, the values of SET without a column and the
	// constants of WHERE, as for an update, which computes nothing new.
	if !b.bugs.partsOnConflict {
		// The planted bug partsOnConflict leaves the parts to SET and WHERE, on the row of a conflict.
		if err := b.parts(both, set, f); err != nil {
			return nil, nil, err
		}
	}
	if err := u.evalConstants(); err != nil {
		return nil, nil, err
	}
	if err := b.constants(conditions); err != nil {
		return nil, nil, err
	}
	if err := b.settle(conditions); err != nil {
		return nil, nil, err
	}
	return u, where, nil
}

// parts computes, once, each part without a column of the values of the assignments set of DO
// UPDATE and of the conditions of its filter f, if it has one, in the order of the text: a whole
// expression without a column, and each largest operator or call without a column inside an
// expression with a column, bound in the combined table both. A part with a call of randomblob is
// computed for each row, as SQLite computes it, so it is no part here, but the largest parts without
// one inside it are. A part of a CASE or a function that gives one of its arguments is one only where it
// is computed for every row, as [stmt.Expression.Always] says, and of conditions joined by AND the first
// alone is one, since they are no expression of their own. The first error fails the statement,
// also SQLite's `string or blob too big` for a text longer than the length limit. A literal or a
// parameter alone is no part: its length is checked when it is bound, and it computes nothing.
func (b build) parts(both *s4qlpb.CreateTable, set []Assignment, f *Filter) error {
	var parts []stmt.Expression
	var add func(e stmt.Expression)
	add = func(e stmt.Expression) {
		switch {
		case len(e.Operands) == 0:
		case !e.PerRow() && e.Kind != stmt.ExprAnd:
			parts = append(parts, e)
		default:
			for _, o := range e.Operands[:e.Always()] {
				add(o)
			}
		}
	}
	for _, a := range set {
		if value, ok := a.Value.(*Arithmetic); ok {
			add(value.Expression)
		}
	}
	if f != nil {
		for _, c := range f.Conditions {
			add(c.Expression)
			for _, v := range append([]Expr{c.Tested, c.Value}, c.List...) {
				if value, ok := v.(*Arithmetic); ok {
					add(value.Expression)
				}
			}
		}
	}
	slices.SortStableFunc(parts, func(a, b stmt.Expression) int { return cmp.Compare(a.Span.Start, b.Span.Start) })
	for _, e := range parts {
		bound, err := b.how.kept.bindExpression(both, b.positions(both), e, b.args, b.limit, b.env)
		if err != nil {
			return err
		}
		if _, err := bound.Eval(nil); err != nil {
			return fromExpr(err)
		}
	}
	return nil
}

// upsert is the sink of an insert with ON CONFLICT: for each row, the insert of the row, which it checks
// as an [insert] does, where the table has no row with its values in the target, and otherwise nothing for DO NOTHING, or,
// for DO UPDATE, the change of that row, also of its key, if the conditions of where hold
// for it, with the values of set. A row whose record is too long gets `string or blob too big` before
// the upsert looks for its key, as SQLite builds the record first, also where the table has a row of
// the key, and so does the row that DO UPDATE changes, when the upsert writes it. Its RETURNING gives
// the row that it inserts, or the row that it changes, with the values after the change, and none where
// it changes nothing.
type upsert struct {
	insert
	// target holds the unique columns that the clause names, and is the zero value without a target, for
	// any of the table.
	target uniqueSet
	// nothing reports whether the clause says DO NOTHING.
	nothing bool
	// set holds the assignments of DO UPDATE, as an [update] holds them, of the row of the combined
	// table of the upsert, [combinedTable], whose values are those of the row that the table holds
	// followed by those of the row that the insert proposes. It is nil for DO NOTHING.
	set *update
	// where holds the conditions of the WHERE of DO UPDATE on such a row, or is nil without a WHERE.
	where *filter
	// bugs planted in the upsert, for the tests of this package.
	bugs bugs
}

// run upserts the rows, each once it is complete, as [insert.complete] says, in the order of [insert.rows],
// so that a row meets the row of its key that an earlier one inserted or changed, and gives the
// number of rows that it inserted and changed, a row as often as it did.
func (u *upsert) run(ctx context.Context) (int64, error) {
	u.plantRows()
	defer u.discardHeld(ctx)
	var changed int64
	n := 0
	for row, err := range u.rows(ctx) {
		if err == nil {
			row, err = u.complete(ctx, n, row)
		}
		var c int64
		if err == nil {
			c, err = u.upsert(ctx, n, row)
		}
		if err != nil && (u.planted.rowsKeptOnError || u.wrong.valuesKeptOnError && errors.Is(err, expr.ErrEvaluation)) && n > 0 {
			// The planted bug.
			break
		}
		if err != nil {
			u.failed = n + 1
			return changed, err
		}
		changed += c
		n++
		if u.planted.rowsNothingStops && u.nothing && c == 0 {
			// The planted bug.
			break
		}
	}
	if u.planted.rowsAllCounted || u.query != nil && u.query.bugs.selectedCounted {
		// The planted bug.
		changed = int64(n)
	}
	if u.set == nil {
		return changed, nil
	}
	return u.set.cascades.counted(ctx, changed)
}

// upsert the n-th row, and give the number of rows that it inserted or changed, 1 or 0.
func (u *upsert) upsert(ctx context.Context, n int, row []*s4qlpb.Value) (int64, error) {
	name := u.table.GetTable()
	if u.bugs.countNoInsert {
		// The planted bug: a row that meets no row of its key is counted and given, and not inserted.
		old, err := u.w.get(ctx, name, valuesAt(row, u.key), nil)
		if err != nil {
			return 0, err
		}
		if old == nil {
			return 1, u.ret.add(ctx, row)
		}
	}
	on := core.Conflict{Target: u.target.columns, Any: u.target.columns == nil}
	if on.Any && u.bugs.uniqueAnyIsKey {
		// The planted bug.
		on = core.Conflict{Target: u.key}
	}
	var old []*s4qlpb.Value
	inserted := false
	var err error
	if u.bugs.keyConflictFirst {
		// The planted bug: the row meets one that has the first column of its key.
		if old, err = firstOfPart(ctx, u.w, name, valuesAt(row, u.key)); old == nil && err == nil {
			inserted, err = u.w.insertNew(ctx, name, row, on)
		}
	} else {
		inserted, err = u.w.insertNew(ctx, name, row, on)
	}
	if err != nil {
		return 0, err
	}
	met := u.met(row)
	if met && !inserted && u.planted.rowsBlind {
		// The planted bug.
		inserted = true
		if err := u.w.upsert(ctx, name, row); err != nil {
			return 0, err
		}
	}
	if inserted {
		return 1, u.ret.add(ctx, row)
	}
	if u.nothing {
		if u.bugs.returningNothing {
			// The planted bug.
			return 0, u.ret.add(ctx, row)
		}
		if u.bugs.nothingWrites {
			// The planted bug: DO NOTHING writes the row over the row of its key.
			return 0, u.w.upsert(ctx, name, row)
		}
		return 0, nil
	}
	if old == nil {
		target := u.target
		if u.bugs.uniqueTargetIsKey {
			// The planted bug: the row of the key of the row that the insert proposes.
			target = uniqueSet{columns: u.key}
		}
		if old, err = target.holder(ctx, u.w, u.table, row); err != nil {
			return 0, err
		}
	}
	if old == nil {
		if u.bugs.uniqueTargetIsKey {
			// The planted bug: no row to change.
			return 0, nil
		}
		return 0, internalError("the row of a conflict for which an upsert did not insert its row is gone")
	}
	proposed := row
	if u.bugs.excludedNoDefault {
		// The planted bug: excluded.c of a column whose default the insert computed is NULL.
		proposed = proposedWithoutDefaults(row, u.defaults)
	}
	if u.bugs.valuesExcludedNull && u.values != nil {
		// The planted bug: excluded.c of a column that an expression gives is NULL.
		proposed = slices.Clone(proposed)
		for _, v := range u.values[n] {
			proposed[v.position] = null()
		}
	}
	if u.bugs.excludedOld {
		// The planted bug: excluded.c is the column of the row of the table.
		proposed = old
	}
	both := slices.Concat(old, proposed)
	if u.where != nil {
		holds, err := u.where.holds(both)
		// The planted bug whereIgnored changes the row where the WHERE does not hold.
		if err != nil || !holds && !u.bugs.whereIgnored {
			return 0, err
		}
	}
	changed, err := u.set.newRow(both)
	if err != nil {
		return 0, err
	}
	changed = changed[:len(old)]
	// SQLite checks NOT NULL on the row that DO UPDATE changes, for a value of one run of the statement
	// too, in the order of the table.
	if err := u.set.checkNotNull(changed); err != nil {
		return 0, err
	}
	if err := checkNegativeZero(u.table, changed, func(int) bool { return u.bugs.negativeUpserted }); err != nil {
		return 0, err
	}
	if err := u.write(ctx, old, changed); err != nil {
		return 0, err
	}
	u.updated++
	if u.bugs.returnProposed {
		// The planted bug: RETURNING gives the row that the insert proposes.
		changed = row
	}
	if met && u.planted.rowsReturnedOnce {
		// The planted bug.
		return 1, nil
	}
	return 1, u.ret.add(ctx, changed)
}

// write the row changed, which DO UPDATE made of the row old of the table: over it, or, where the clause
// sets another key, as an update does, the old row deleted and the new one inserted, and then the cascades from
// it.
func (u *upsert) write(ctx context.Context, old, changed []*s4qlpb.Value) error {
	name := u.table.GetTable()
	same, err := sameValues(changed, old, u.key)
	if err != nil {
		return err
	}
	if same {
		if err := u.w.upsert(ctx, name, changed); err != nil {
			return err
		}
		return u.set.cascades.afterRow(ctx, old, changed)
	}
	if _, err := u.w.delete(ctx, name, valuesAt(old, u.key)); err != nil {
		return err
	}
	if _, err := u.w.insertNew(ctx, name, changed, core.Conflict{}); err != nil {
		return err
	}
	return u.set.cascades.afterRow(ctx, old, changed)
}
