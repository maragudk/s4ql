package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// The rules of the upserts, as s4ql's documents give them: DO UPDATE reads the row that the table
// holds and the row that the insert proposes, and excluded.c is a column of the type of its column,
// copied and compared as a column alone is, and in arithmetic and in text as a column is. The rules
// read DO UPDATE as SET and WHERE over the columns of the table followed by a column for each of them
// under the name that [excludedColumn] gives, so that the rules of an update give its refusals.

// excludedPrefix starts the name of a column of the row that an upsert proposes, among the columns
// that the rules read DO UPDATE over: a NUL byte, which no name of a statement holds.
const excludedPrefix = "\x00"

// excludedColumn of the name: the name of the column of the row that an upsert proposes.
func excludedColumn(name string) string {
	return excludedPrefix + name
}

// UpsertRefusals of the upsert s, an insert with ON CONFLICT, into the table of the name, as the
// table stores it, and of the columns, in the order of the table, which SQLite prepares, with the
// arguments args as SQLite binds them, one for each parameter: every "not supported" that s4ql's
// rules give for it, whatever their order. They are none in a read-only transaction, which refuses
// the write before s4ql looks at a value, and for another number of arguments than parameters;
// otherwise the refusal of the proposed row, as [TypeRule] gives it for an insert, and the refusals
// of the SET and the WHERE of DO UPDATE, as [ArithmeticRefusals] gives those of an update, of
// arithmetic and of text, with excluded.c as a column of its type, named "the column excluded.c of
// type T" in a message. With DO UPDATE, every refusal comes before anything is computed, so the
// refusal of the proposed row comes also where it gives NULL to a column that does not take it,
// whose `NOT NULL constraint failed` comes after.
func UpsertRefusals(table string, columns []TableColumn, s *stmt.Insert, args []any, readOnly bool) []string {
	if readOnly || len(args) != s.Parameters() {
		return nil
	}
	var refusals []string
	if rule := UpsertRowRule(table, columns, s, args); rule != "" {
		refusals = append(refusals, rule)
	}
	both := UpsertColumns(columns)
	set, where := UpsertClause(s.Conflict)
	refusals = append(refusals, setRefusals(table, both, set, nil, args, nil)...)
	return append(refusals, whereRefusals(table, both, where, nil, args, nil)...)
}

// UpsertRowRule of the upsert s, into the table of the name and of the columns, with the arguments
// args: the refusal of the proposed row by s4ql's rule of exact types, as [TypeRule] gives it for an
// insert, or "". With DO UPDATE, the refusal comes also where the row gives NULL to a column that
// does not take it, since every refusal comes before anything is computed.
func UpsertRowRule(table string, columns []TableColumn, s *stmt.Insert, args []any) string {
	return typeRule(table, columns, s, args, s.Conflict.Action != stmt.DoUpdate)
}

// UpsertColumns of DO UPDATE of a table of the columns: the columns, and then a column of each, of
// its type, under the name that [excludedColumn] gives, which starts with a NUL byte, so that no name
// of a text is one of them.
func UpsertColumns(columns []TableColumn) []TableColumn {
	both := append([]TableColumn(nil), columns...)
	for _, c := range columns {
		both = append(both, TableColumn{Name: excludedColumn(c.Name), Type: c.Type, Nullable: true})
	}
	return both
}

// UpsertClause of the clause c of an upsert: its SET and its WHERE with each excluded.c as the column
// that [excludedColumn] names, also in its raw text, and a condition that tests excluded.c alone as
// one that tests that column, as the rules read them.
func UpsertClause(c stmt.Conflict) ([]stmt.Assignment, []stmt.Condition) {
	var set []stmt.Assignment
	for _, a := range c.Set {
		a.Value.Expression = upsertExpression(a.Value.Expression)
		set = append(set, a)
	}
	var where []stmt.Condition
	for _, cond := range c.Where {
		cond.Value.Expression = upsertExpression(cond.Value.Expression)
		if cond.List != nil {
			list := make([]stmt.Term, len(cond.List))
			for i, e := range cond.List {
				e.Expression = upsertExpression(e.Expression)
				list[i] = e
			}
			cond.List = list
		}
		if e := upsertExpression(cond.Expression); e.Kind == stmt.ExprColumn {
			cond.Column, cond.Expression = e.Column, stmt.Expression{}
		} else {
			cond.Expression = e
		}
		where = append(where, cond)
	}
	return set, where
}

// upsertExpression of the expression e of DO UPDATE: e with each excluded.c as the column that
// [excludedColumn] names, at the offset of excluded.c.
func upsertExpression(e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprExcluded {
		name := excludedColumn(e.Column.Value)
		e.Kind, e.Column, e.Table = stmt.ExprColumn, stmt.Name{Value: name, Raw: name, Offset: e.Table.Offset}, stmt.Name{}
		return e
	}
	if len(e.Operands) == 0 {
		return e
	}
	operands := make([]stmt.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operands[i] = upsertExpression(o)
	}
	e.Operands = operands
	return e
}

// excludedName of a column of the columns that the rules read DO UPDATE over: the name of the column
// of excluded without its prefix, and true, or the name and false for a column of the table.
func excludedName(name string) (string, bool) {
	return strings.CutPrefix(name, excludedPrefix)
}

// UpsertSites of the clause c of an upsert, in the order of the text: SET, at the index Set, and the
// WHERE of DO UPDATE, at the index Where, as [ArithmeticSites] gives those of an update, but a column
// alone and excluded.c alone, which are copied or compared without the evaluator.
func UpsertSites(c stmt.Conflict) []ArithmeticSite {
	var sites []ArithmeticSite
	add := func(e stmt.Expression, site ArithmeticSite) {
		if e.Present() && e.Kind != stmt.ExprColumn && e.Kind != stmt.ExprExcluded {
			site.Root = e
			sites = append(sites, site)
		}
	}
	for i, a := range c.Set {
		add(a.Value.Expression, ArithmeticSite{Set: i, Where: -1})
	}
	for j, cond := range c.Where {
		for _, side := range sidesOf(cond) {
			add(side, ArithmeticSite{Set: -1, Where: j})
		}
		if hasJSON(cond.Tested.Expression) {
			add(cond.Tested.Expression, ArithmeticSite{Set: -1, Where: j})
		}
	}
	return sites
}

// UpsertQuirkQuery of the operator n of the site of DO UPDATE of the upsert s, of the text src, into
// a table whose key is the column of the name key, of the kind, with the arguments args: a statement
// that gives a row where SQLite shows the quirk of n, as [Quirk] says, and its arguments. For an
// operator that names no column, of the table or of excluded, a whole expression without a column or
// a part without a column of one with a column that computes it once, as [Once] says, it is a select of the one value of n, which needs no
// row, since the documented rule computes every such part before the insert, whatever the key and
// the WHERE. Otherwise it is the upsert of the row of s, with a DO UPDATE that sets the key
// to itself where every condition holds that the documented rule evaluates the site after, those of
// the WHERE before the site, or every one for SET, and the quirk shows, and with RETURNING 1: it gives
// a row where the table has a row of the key of the proposed row for which the rule evaluates n and
// SQLite shows the quirk, and the row that it inserts where the table has none of the key, which the
// caller tells apart by [UpsertConflictQuery]. It changes no value, but it writes, so the caller runs
// it in a savepoint that it rolls back.
func UpsertQuirkQuery(s *stmt.Insert, src string, key []string, site ArithmeticSite, n stmt.Expression, kind error, args []any) (string, []any) {
	condition, bound := Quirk(n, kind, args)
	reached, reachedArgs := ComputedWhere(site.Root, n, args)
	condition, bound = condition+reached, append(bound, reachedArgs...)
	if Once(site.Root, n) {
		return "select 1 where " + condition, bound
	}
	guard := s.Conflict.Where
	if site.Set < 0 {
		guard = guard[:site.Where]
	}
	where, whereArgs := whereText(guard, nil, args)
	if where == "" {
		where = " where "
	} else {
		where += " and "
	}
	text, valueArgs := UpsertConflictQuery(s, src, key, args)
	text = strings.TrimSuffix(text, "do nothing") + "do update set " + Quote(key[0]) + " = " + Quote(key[0]) + where + condition + " returning 1"
	return text, slices.Concat(valueArgs, whereArgs, bound)
}

// conflictClause of an insert with the clause c into a table whose key is the columns of the names key: ON
// CONFLICT DO NOTHING on the target of c, on any if c has none, and on the key if the insert has no clause.
func conflictClause(c stmt.Conflict, key []string) string {
	if c.Present() {
		key = nil
		for _, n := range c.Target {
			key = append(key, n.Value)
		}
	}
	if key == nil {
		return "on conflict do nothing"
	}
	return "on conflict (" + quotedList(key) + ") do nothing"
}

// UpsertConflictQuery of the upsert s of the text src, into a table whose key is the columns of the
// names key, with the arguments args: the insert of the row of s with DO NOTHING on its target, and its
// arguments, which changes a row, as SQLite's count of changes says, where the table has no row of the
// values of the target in the proposed row, and none where it has one. It returns "" and nil when s has no ON CONFLICT
// clause or args is shorter than a parameter of VALUES. The insert writes its row where it finds none, so it
// answers for the state before it only if it is undone.
func UpsertConflictQuery(s *stmt.Insert, src string, key []string, args []any) (string, []any) {
	if !s.Conflict.Present() || s.Span.Start < 0 || s.Span.Start > s.Conflict.Span.Start || s.Conflict.Span.Start > len(src) {
		return "", nil
	}
	var valueArgs []any
	for _, v := range s.Values {
		if v.Parameter > 0 {
			if v.Parameter > len(args) {
				return "", nil
			}
			valueArgs = append(valueArgs, args[v.Parameter-1])
		}
	}
	return src[s.Span.Start:s.Conflict.Span.Start] + conflictClause(s.Conflict, key), valueArgs
}

// The upserts that a [Sequence] writes, all of it drawn from the stream of the area of the upserts:
// one insert in [Profile.Upserts] has an ON CONFLICT clause of its key, as [Sequence.conflict] draws
// it, with a key that [Sequence.upsertKey] aims.

// upsertKey of an insert into table, whose shape is shape, with the list of columns list, or nil for
// the order of the shape, and the values, which it changes in place: whether the insert is an upsert,
// one time in [Profile.Upserts], for [Sequence.conflict]; and for an upsert that gives its key a
// value, that value five times in eight one that an insert gave the key, as [Sequence.store] keeps
// them, so that the row meets a row of the table where the table has it, or else one of
// [keyOfStep], which no row has, two times in eight one of [keyOfStep], and once the value as the
// insert drew it, also a fault of it.
func (q *Sequence) upsertKey(table stmt.Name, shape []stmt.Column, list []string, values []stmt.Value) {
	r := q.rUpserts
	q.upserting = r.IntN(q.profile.Upserts) == 0
	if !q.upserting {
		return
	}
	key := slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })
	at := -1
	if list == nil && key < len(values) {
		at = key
	}
	for i, raw := range list {
		if i < len(values) && nameOf(raw, 0).Fold() == shape[key].Name.Value {
			at = i
		}
	}
	n := r.IntN(8)
	if at < 0 {
		return
	}
	stored := q.stored[[2]string{table.Fold(), shape[key].Name.Value}]
	switch {
	case n < 5 && len(stored) > 0:
		values[at] = stored[r.IntN(len(stored))]
	case n < 7:
		values[at] = keyOfStep(shape[key].Type, q.step)
	}
}

// meetDefaults aims one insert in [Profile.MetDefaults] of those into table, whose shape is shape and which has the list
// of columns list and the values, at a row that exists and at the columns outside the key whose default is an expression.
// The insert leaves these columns out, which gives the list and the values that it returns, and its key, if the list has
// it, gets a value that an insert gave the key, as [Sequence.store] keeps them. An insert that [Sequence.upsertKey] made
// an upsert then sets one of these columns to its excluded.c, as [Sequence.conflict] does for [Sequence.proposed], so that
// the row shows the default that the insert computed. A plain insert meets the key where a default can fail.
func (q *Sequence) meetDefaults(table stmt.Name, shape []stmt.Column, list []string, values []stmt.Value) ([]string, []stmt.Value) {
	r := q.rUpserts
	q.proposed = nil
	computed := func(c stmt.Column) bool { return !c.PrimaryKey && c.Default.Expression.Present() }
	if list == nil || len(list) != len(values) || r.IntN(q.profile.MetDefaults) != 0 || !slices.ContainsFunc(shape, computed) {
		return list, values
	}
	var names []string
	var given []stmt.Value
	for i, raw := range list {
		c := columnOfShape(shape, nameOf(raw, 0).Fold())
		switch {
		case c != nil && computed(*c):
			continue
		case c != nil && c.PrimaryKey:
			if stored := q.stored[[2]string{table.Fold(), c.Name.Value}]; len(stored) > 0 {
				values[i] = stored[r.IntN(len(stored))]
			}
		}
		names, given = append(names, raw), append(given, values[i])
	}
	if names == nil {
		return list, values
	}
	if q.upserting {
		for _, c := range shape {
			if computed(c) {
				q.proposed = append(q.proposed, c)
			}
		}
	}
	return names, given
}

// conflict gives the ON CONFLICT clause of an insert into table that [Sequence.upsertKey] made an
// upsert, as [Generator.Conflict] gives it, and false for every other insert. Its target is the key,
// in any of its spellings, but one time in 16 as a fault of the area another column of the shape or a
// name that the shape does not have, which SQLite refuses. It is DO NOTHING one time in three, and
// where no column outside the key and the target is left to set; otherwise DO UPDATE of from one to
// all of those columns, in any order, each with a value as [Sequence.upsertValue] draws it, and one
// time in 24 as a fault of the area a name that the shape does not have in place of the column, and
// one time in two a WHERE of one or two conditions, as [Sequence.upsertCondition] draws them. With columns in
// [Sequence.proposed], it is DO UPDATE, and sets one of them to its excluded.c first.
func (q *Sequence) conflict(table stmt.Name) (stmt.Conflict, bool) {
	if !q.upserting {
		return stmt.Conflict{}, false
	}
	q.upserting = false
	r := q.rUpserts
	shape := q.shapeOf(table)
	key := slices.IndexFunc(shape, func(c stmt.Column) bool { return c.PrimaryKey })
	target, raw := shape[key].Name.Value, q.spell(r, shape[key].Name.Value)
	if q.fault(r, areaUpserts, 16) {
		if len(shape) > 1 && r.IntN(2) == 0 {
			other := shape[(key+1+r.IntN(len(shape)-1))%len(shape)]
			target, raw = other.Name.Value, q.spell(r, other.Name.Value)
		} else {
			raw = q.missing(r, shape)
			target = nameOf(raw, 0).Fold()
		}
	}
	c := stmt.Conflict{Target: []stmt.Name{{Raw: raw}}, Action: stmt.DoNothing}
	var settable []stmt.Column
	for _, col := range shape {
		if !col.PrimaryKey && col.Name.Value != target {
			settable = append(settable, col)
		}
	}
	proposed := slices.DeleteFunc(slices.Clone(q.proposed), func(col stmt.Column) bool { return col.Name.Value == target })
	if len(settable) == 0 || len(proposed) == 0 && r.IntN(3) == 0 {
		return c, true
	}
	c.Action = stmt.DoUpdate
	shuffle(r, settable)
	seen := map[string]bool{target: true}
	if len(proposed) > 0 {
		col := proposed[r.IntN(len(proposed))]
		seen[col.Name.Value] = true
		c.Set = append(c.Set, stmt.Assignment{Column: stmt.Name{Raw: q.spell(r, col.Name.Value)}, Value: stmt.Term{Expression: q.excludedNode(r, col.Name.Value)}})
	}
	for _, col := range settable[:1+r.IntN(len(settable))] {
		raw := q.spell(r, col.Name.Value)
		if q.fault(r, areaUpserts, 24) {
			raw = q.missing(r, shape)
		}
		if seen[nameOf(raw, 0).Fold()] {
			continue
		}
		seen[nameOf(raw, 0).Fold()] = true
		c.Set = append(c.Set, stmt.Assignment{Column: stmt.Name{Raw: raw}, Value: q.upsertValue(r, table, shape, col)})
	}
	if len(c.Set) == 0 {
		c.Action = stmt.DoNothing
		return c, true
	}
	if r.IntN(2) == 0 {
		for range 1 + r.IntN(2) {
			c.Where = append(c.Where, q.upsertCondition(r, table, shape))
		}
	}
	return c, true
}

// excludedNode of the column of the fold, excluded.c, with the name excluded and the name of the
// column in any of their spellings, drawn from r.
func (q *Sequence) excludedNode(r Rand, fold string) stmt.Expression {
	spellings := []string{"excluded", "EXCLUDED", "Excluded", `"excluded"`}
	return stmt.Expression{Kind: stmt.ExprExcluded, Table: stmt.Name{Raw: spellings[r.IntN(len(spellings))]}, Column: stmt.Name{Raw: q.spell(r, fold)}}
}

// excludedOf e: e with each column of the row of the table as the column of the row that the insert
// proposes, excluded.c, as [Sequence.excludedNode] writes it, drawn from r.
func (q *Sequence) excludedOf(r Rand, e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprColumn {
		return q.excludedNode(r, nameOf(e.Column.Raw, 0).Fold())
	}
	if len(e.Operands) == 0 {
		return e
	}
	operands := make([]stmt.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operands[i] = q.excludedOf(r, o)
	}
	e.Operands = operands
	return e
}

// upsertValue of an assignment of DO UPDATE of the column col of table, whose shape is shape, drawn
// from r, in 20 draws: six times excluded.c of the column, the common upsert; once excluded.c of a
// column of its class, also the column itself, or as a fault of the area one time in two of any
// column, which s4ql refuses where its class differs; once a column of the row of its class, also
// the column itself; twice a value as
// [Sequence.conditionValue] draws one for the column, now and then of another type; once NULL, which a
// column that does not take NULL refuses on a conflict, and for such a column one time in eight of
// the rest as a fault of the area; and otherwise an expression of its class.
// For a number, the column and excluded.c, excluded.c and a small number, each as [Sequence.nested]
// may nest it, a value without a column, as [Sequence.constantOf] draws it, an expression that fails
// for some rows or for every row, as [Sequence.failing] draws it, with its own fault of a column of
// another class, and with its columns of excluded one time in two, excluded.c and a part without a
// column that fails, and as a fault of the area a text for it. For text, the column or a piece and excluded.c, lower of excluded.c, hex of excluded.c of a
// blob, excluded.c and a text that takes it past the length limit, two texts without a column whose
// concatenation is at the length limit, one byte shorter, or one byte longer, NULL and excluded.c,
// the column and a piece, and as a fault of the area excluded.c of a number in a concatenation. For a blob, excluded.c, and as
// a fault of the area hex of it, which is a text.
func (q *Sequence) upsertValue(r Rand, table stmt.Name, shape []stmt.Column, col stmt.Column) stmt.Term {
	class := classOf(&col, nil)
	self := q.spell(r, col.Name.Value)
	same := q.columnsOf(shape, class)
	term := func(e stmt.Expression) stmt.Term { return stmt.Term{Expression: e} }
	switch n := r.IntN(20); {
	case n < 6:
		return term(q.excludedNode(r, col.Name.Value))
	case n < 7:
		of := same
		if q.fault(r, areaUpserts, 2) {
			of = shape
		}
		return term(q.excludedNode(r, of[r.IntN(len(of))].Name.Value))
	case n < 8:
		return term(columnNode(q.spell(r, same[r.IntN(len(same))].Name.Value)))
	case n < 10:
		return stmt.Term{Value: q.conditionValue(r, areaUpserts, table, col.Name.Value, col.Type)}
	case n < 11 || col.NotNull && q.fault(r, areaUpserts, 8):
		return stmt.Term{Value: stmt.Null{}}
	}
	excluded := q.excludedNode(r, col.Name.Value)
	switch class {
	case classInteger, classReal:
		k := []stmt.ExpressionKind{stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply}[r.IntN(3)]
		switch m := r.IntN(10); {
		case m < 2:
			return term(q.nested(r, operatorNode(k, columnNode(self), excluded), class))
		case m < 4:
			return term(q.nested(r, operatorNode(k, excluded, valueNode(q.small(r, class))), class))
		case m < 5:
			return term(q.constantOf(r, q.valueOf(r, col.Type), class))
		case m < 8:
			e := q.failing(r, shape, class, self)
			if r.IntN(2) == 0 {
				e = q.excludedOf(r, e)
			}
			return term(e)
		case m < 9 || !q.fault(r, areaUpserts, 2):
			// A part without a column that fails, whatever the rows are, inside an expression with one.
			failing := q.failing(r, shape, class, self)
			for failing.HasColumn() {
				failing = q.failing(r, shape, class, self)
			}
			return term(operatorNode(stmt.ExprAdd, excluded, failing))
		}
		texts := q.columnsOf(shape, classText)
		if len(texts) == 0 {
			return term(concatNode(excluded, valueNode(stmt.Text("1"))))
		}
		return term(lowerNode(q.excludedNode(r, texts[r.IntN(len(texts))].Name.Value)))
	case classText:
		piece := valueNode(stmt.Text(textPieces[r.IntN(len(textPieces))]))
		switch m := r.IntN(10); {
		case m < 4:
			return term([]stmt.Expression{concatNode(columnNode(self), excluded), concatNode(excluded, piece), lowerNode(excluded), concatNode(piece, excluded)}[r.IntN(4)])
		case m < 5:
			if blobs := q.columnsOf(shape, classBlob); len(blobs) > 0 {
				return term(hexNode(q.excludedNode(r, blobs[r.IntN(len(blobs))].Name.Value)))
			}
			return term(lowerNode(excluded))
		case m < 6:
			// excluded.c and a text that takes a value of more than a byte past the length limit.
			return term(concatNode(excluded, valueNode(stmt.Text(strings.Repeat("u", LengthLimit-1)))))
		case m < 7:
			delta := edgeDeltas[r.IntN(len(edgeDeltas))]
			left := 1 + r.IntN(LengthLimit-1)
			return term(concatNode(valueNode(stmt.Text(strings.Repeat("c", left))), valueNode(stmt.Text(strings.Repeat("d", LengthLimit+delta-left)))))
		case m < 8:
			return term(concatNode(valueNode(stmt.Null{}), excluded))
		case m < 9 || !q.fault(r, areaUpserts, 2):
			return term(concatNode(columnNode(self), piece))
		}
		of := slices.Concat(q.columnsOf(shape, classInteger), q.columnsOf(shape, classReal))
		if len(of) == 0 {
			return term(concatNode(excluded, piece))
		}
		return term(concatNode(q.excludedNode(r, of[r.IntN(len(of))].Name.Value), piece))
	}
	if q.fault(r, areaUpserts, 2) {
		return term(hexNode(excluded))
	}
	return term(excluded)
}

// upsertCondition of the WHERE of DO UPDATE of table, whose shape is shape, drawn from r, on a column
// of the shape at random, in 8 draws: twice the column compared with excluded.c of it, which is false
// where the insert proposes another value; twice the column compared with a value, and twice
// excluded.c compared with a value, each as [Sequence.conditionValue] draws one, now and then of
// another type, which s4ql refuses; once a test for NULL of excluded.c or of the column; and once
// arithmetic of the column compared with excluded.c for a number, lower of excluded.c compared with a
// text for text, and a test for NULL of excluded.c for a blob.
func (q *Sequence) upsertCondition(r Rand, table stmt.Name, shape []stmt.Column) stmt.Condition {
	col := shape[r.IntN(len(shape))]
	self := stmt.Name{Raw: q.spell(r, col.Name.Value)}
	op := operators[r.IntN(6)].op
	excluded := q.excludedNode(r, col.Name.Value)
	switch n := r.IntN(8); {
	case n < 2:
		return stmt.Condition{Column: self, Operator: op, Value: stmt.Term{Expression: excluded}}
	case n < 4:
		return stmt.Condition{Column: self, Operator: op, Value: stmt.Term{Value: q.conditionValue(r, areaUpserts, table, col.Name.Value, col.Type)}}
	case n < 6:
		return stmt.Condition{Expression: excluded, Operator: op, Value: stmt.Term{Value: q.conditionValue(r, areaUpserts, table, col.Name.Value, col.Type)}}
	case n < 7:
		c := stmt.Condition{Operator: []stmt.Operator{stmt.OpIsNull, stmt.OpIsNotNull}[r.IntN(2)]}
		if r.IntN(2) == 0 {
			c.Expression = excluded
		} else {
			c.Column = self
		}
		return c
	}
	switch class := classOf(&col, nil); class {
	case classInteger, classReal:
		return stmt.Condition{Expression: operatorNode(stmt.ExprAdd, columnNode(self.Raw), valueNode(q.small(r, class))), Operator: op, Value: stmt.Term{Expression: excluded}}
	case classText:
		return stmt.Condition{Expression: lowerNode(excluded), Operator: op, Value: stmt.Term{Value: stmt.Text(textPieces[r.IntN(len(textPieces))])}}
	}
	return stmt.Condition{Expression: excluded, Operator: stmt.OpIsNotNull}
}
