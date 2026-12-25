package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Foreign keys. The storage counts the rows that a statement leaves without the row that their foreign key
// references, and the engine asks it once, at the end of the statement, as SQLite judges a key that is not
// deferred: the rows may come in any order within the statement. The storage changes no row on its own, so
// the engine runs the actions of ON DELETE, and what they change is in the commit object as any other
// change is.

// maxActionDepth is how deep SQLite nests the actions of one statement, which it runs as triggers: its limit
// SQLITE_MAX_TRIGGER_DEPTH.
const maxActionDepth = 1000

// checkForeignKeys of the statement of the sink s, which has run in w: SQLite's `FOREIGN KEY constraint
// failed` if a row lacks the row that it references, with the keys that the statement can break as the
// advice. The bugs b are those planted in the check.
func checkForeignKeys(ctx context.Context, w writer, s sink, b foreignKeyBugs) error {
	broken, err := w.foreignKeysBroken(ctx)
	if err != nil || !broken {
		return err
	}
	if passed, err := b.passes(ctx, w, s); passed || err != nil {
		return err
	}
	var t *s4qlpb.CreateTable
	writes, changes, deletes := false, false, false
	switch s := s.(type) {
	case *insert:
		t, writes = s.table, true
	case *upsert:
		t, writes, changes = s.table, true, !s.nothing
	case *update:
		t, writes, changes = s.table, true, true
	case *remove:
		t, deletes = s.table, true
	default:
		return internalError("a statement of type %T broke a foreign key", s)
	}
	advice, err := keyAdvice(ctx, w, t, writes, changes, deletes)
	if err != nil {
		return err
	}
	return foreignKeyFailed(advice)
}

// foreignKeyFailed is SQLite's `FOREIGN KEY constraint failed`, with the advice.
func foreignKeyFailed(advice string) error {
	return &sqlerr.Error{Code: sqlerr.CodeConstraint, ExtendedCode: sqlerr.CodeConstraintForeignKey, Message: "FOREIGN KEY constraint failed", Offset: -1, Advice: advice}
}

// keyAdvice names the keys that a statement on the table t can break, which SQLite's message does not: those
// of t for one that writes rows, and those that reference t for one that changes rows or deletes them.
func keyAdvice(ctx context.Context, w writer, t *s4qlpb.CreateTable, writes, changes, deletes bool) (string, error) {
	var parts []string
	if writes {
		var keys []string
		for _, k := range t.GetForeignKeys() {
			columns := make([]string, len(k.GetColumns()))
			for i, position := range k.GetColumns() {
				columns[i] = t.GetColumns()[position].GetName()
			}
			keys = append(keys, fmt.Sprintf("%v (%v) REFERENCES %v (%v)", t.GetTable(), strings.Join(columns, ", "), k.GetParent(), strings.Join(k.GetParentColumns(), ", ")))
		}
		if keys != nil {
			parts = append(parts, "a row with the values must be in the table that is referenced when the statement ends: "+strings.Join(keys, ", "))
		}
	}
	if changes || deletes {
		keys, err := keysTo(ctx, w, t, deletes)
		if err != nil {
			return "", err
		}
		if keys != nil {
			parts = append(parts, "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: "+strings.Join(keys, ", "))
		}
	}
	return strings.Join(parts, "; and "), nil
}

// keysTo the table t that a change of its rows can break. If deletes, those are the keys without an action,
// also those to the tables whose rows a delete from t deletes with its own; the actions of the others leave
// no row without its parent, but do nothing for an update.
func keysTo(ctx context.Context, w writer, t *s4qlpb.CreateTable, deletes bool) ([]string, error) {
	var keys []string
	seen := map[string]bool{fold(t.GetTable()): true}
	for next := []*s4qlpb.CreateTable{t}; len(next) > 0; next = next[1:] {
		p := next[0]
		references, err := w.references(ctx, p.GetTable())
		if err != nil {
			return nil, err
		}
		for _, r := range references {
			c, err := w.table(ctx, r.Child)
			if err != nil {
				return nil, err
			}
			if c == nil {
				return nil, internalError("the table %v, which references %v, is gone", r.Child, p.GetTable())
			}
			if deletes && r.OnDelete != s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION {
				if r.OnDelete == s4qlpb.DeleteAction_DELETE_ACTION_CASCADE && !seen[fold(r.Child)] {
					seen[fold(r.Child)] = true
					next = append(next, c)
				}
				continue
			}
			keys = append(keys, fmt.Sprintf("%v (%v) REFERENCES %v (%v)", r.Child, columnList(c, r.Columns), p.GetTable(), columnList(p, r.Parent)))
		}
	}
	return keys, nil
}

// columnList of the columns of the table t at the positions, by name.
func columnList(t *s4qlpb.CreateTable, positions []int) string {
	names := make([]string, len(positions))
	for i, position := range positions {
		names[i] = t.GetColumns()[position].GetName()
	}
	return strings.Join(names, ", ")
}

// setsForeignKey reports whether an update of the table t that sets the columns at positions sets one of a
// foreign key of t, or one that a foreign key references.
func setsForeignKey(ctx context.Context, w writer, t *s4qlpb.CreateTable, positions []int) (bool, error) {
	for _, k := range t.GetForeignKeys() {
		if slices.ContainsFunc(k.GetColumns(), func(c uint32) bool { return slices.Contains(positions, int(c)) }) {
			return true, nil
		}
	}
	references, err := w.references(ctx, t.GetTable())
	return slices.ContainsFunc(references, func(r core.Reference) bool {
		return slices.ContainsFunc(r.Parent, func(c int) bool { return slices.Contains(positions, c) })
	}), err
}

// actions runs the actions ON DELETE of the foreign keys that reference the rows that a delete deletes: it
// deletes each of their children, whose own children follow at once, or sets its columns of the key to NULL.
// The keys come in the order of [core.Tx.References], and the children of one in that of [core.Tx.Children].
// The rows that are left do not depend on the order of the keys, since the pass refuses two keys that
// set a column to NULL that another action reads or writes, and [foreignKeys] one that sets a column
// to NULL that a key references.
type actions struct {
	w writer
	// tables holds what the actions have looked up, by the folded name of the table.
	tables map[string]actionTable
	// deleted and nulled count the rows that the actions deleted, and those that they set to NULL.
	deleted, nulled int64
	bugs            foreignKeyBugs
}

// actionTable is a table whose rows the actions change or whose rows they follow.
type actionTable struct {
	// key holds the positions of the columns of its primary key.
	key []int
	// references holds the keys that reference the table and have an action.
	references []core.Reference
}

// newActions of the foreign keys that reference the table t, or nil if none has one.
func newActions(ctx context.Context, w writer, t *s4qlpb.CreateTable, b foreignKeyBugs) (*actions, error) {
	a := &actions{w: w, tables: map[string]actionTable{}, bugs: b}
	if found, err := a.look(ctx, t); err != nil || len(found.references) == 0 || b.foreignActionsLost {
		// With the planted bug foreignActionsLost, none is run.
		return nil, err
	}
	return a, nil
}

// of the table with the name, which the actions look up once.
func (a *actions) of(ctx context.Context, name string) (actionTable, error) {
	if t, ok := a.tables[fold(name)]; ok {
		return t, nil
	}
	t, err := a.w.table(ctx, name)
	if err != nil {
		return actionTable{}, err
	}
	if t == nil {
		return actionTable{}, internalError("the table %v of a foreign key is gone", name)
	}
	return a.look(ctx, t)
}

// look up the keys that reference the table t.
func (a *actions) look(ctx context.Context, t *s4qlpb.CreateTable) (actionTable, error) {
	references, err := a.w.references(ctx, t.GetTable())
	if err != nil {
		return actionTable{}, err
	}
	found := actionTable{key: primaryKey(t), references: slices.DeleteFunc(references, func(r core.Reference) bool {
		return r.OnDelete == s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION
	})}
	a.tables[fold(t.GetTable())] = found
	return found, nil
}

// after the delete of the row of the table with the name, which is at the depth, 0 for a row that the
// statement itself deleted: run the actions of the keys that reference it.
func (a *actions) after(ctx context.Context, name string, row []*s4qlpb.Value, depth int) error {
	t, err := a.of(ctx, name)
	if err != nil {
		return err
	}
	if len(t.references) > 0 && depth >= maxActionDepth {
		// SQLite gives the error before it looks for a child.
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "triggers nested too deep", Offset: -1,
			Advice: fmt.Sprint("the DELETE goes through more than ", maxActionDepth, " rows that each reference the one before; delete the rows at the end of the chain first")}
	}
	for _, r := range t.references {
		if err := a.act(ctx, r, valuesAt(row, r.Parent), depth); err != nil {
			return err
		}
	}
	return nil
}

// act on the children of the reference r that have the values of a deleted row, which was at the depth.
func (a *actions) act(ctx context.Context, r core.Reference, values []*s4qlpb.Value, depth int) error {
	child, err := a.of(ctx, r.Child)
	if err != nil {
		return err
	}
	first := true
	for row, err := range a.w.children(ctx, r, values) {
		if (a.bugs.foreignFirstChild || a.bugs.foreignNullsNext && r.OnDelete == s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL) && !first {
			// The planted bugs. An error can say that the first child was left as it was.
			return nil
		}
		first = false
		if err := cmp.Or(err, ctx.Err()); err != nil {
			return err
		}
		// With the planted bug foreignNullDeletes, the row is deleted below.
		if r.OnDelete == s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL && !a.bugs.foreignNullDeletes {
			row = slices.Clone(row)
			for _, position := range r.Columns {
				if a.bugs.foreignNullsNext {
					// The planted bug.
					position = (position + 1) % len(row)
				}
				row[position] = null()
			}
			if err := a.w.upsert(ctx, r.Child, row); err != nil {
				return err
			}
			a.nulled++
			continue
		}
		found, err := a.w.delete(ctx, r.Child, valuesAt(row, child.key))
		if err != nil {
			return err
		}
		if !found {
			return internalError("the row of a key that an action found is gone")
		}
		a.deleted++
		if a.bugs.foreignOneLevel {
			// The planted bug.
			continue
		}
		if err := a.after(ctx, r.Child, row, depth+1); err != nil {
			return err
		}
	}
	// The context can have ended since the last child.
	return ctx.Err()
}

// foreignKeys of the table t, which does not have them yet: the keys as the storage holds them. It fails with
// "not supported" for a key that SQLite would take and then fail on, or never enforce: one whose parent is
// not there, or does not have its columns, or has them of another type or not unique together. And it fails
// for a key that sets a column to NULL that another key references, since the rows that stay would depend on
// the order of the actions, which SQLite does not promise. The columns of an added column's keys are the last
// of t.
func foreignKeys(ctx context.Context, w writer, t *s4qlpb.CreateTable, keys []stmt.ForeignKey) ([]*s4qlpb.ForeignKey, error) {
	var made []*s4qlpb.ForeignKey
	of := columnPositions(t)
	for _, k := range keys {
		parent := t
		if k.Parent.Fold() != fold(t.GetTable()) {
			var err error
			if parent, err = w.table(ctx, k.Parent.Value); err != nil {
				return nil, err
			}
			if parent == nil {
				advice := "create both without this key and then add its column with ALTER TABLE ADD COLUMN"
				if len(k.Columns) > 1 || slices.Contains(primaryKey(t), of[k.Columns[0].Fold()]) {
					advice = "one of the two keys must have one column that is not in the PRIMARY KEY, since only such a key can be added later, with ALTER TABLE ADD COLUMN"
				}
				return nil, &stmt.NotSupportedError{Offset: k.Parent.Offset, What: fmt.Sprintf("FOREIGN KEY to the table %v, which does not exist; create it first, and where the two reference each other, "+advice, k.Parent.Value)}
			}
		}
		refuse := func(n stmt.Name, what string, args ...any) error {
			return &stmt.NotSupportedError{Offset: n.Offset, What: fmt.Sprintf(what, args...)}
		}
		data := s4qlpb.ForeignKey_builder{Parent: new(parent.GetTable()), OnDelete: new(storedAction(k.OnDelete))}
		if !k.OfColumn {
			data.TableConstraint = new(true)
		}
		parentOf := columnPositions(parent)
		referenced := make([]int, len(k.ParentColumns))
		for i, n := range k.ParentColumns {
			position, ok := parentOf[n.Fold()]
			if !ok {
				return nil, refuse(n, "FOREIGN KEY to the column %v, which the table %v does not have; name columns of its PRIMARY KEY or of a UNIQUE", n.Value, parent.GetTable())
			}
			child := of[k.Columns[i].Fold()]
			from, to := t.GetColumns()[child], parent.GetColumns()[position]
			if columnClass(from.GetType()) != columnClass(to.GetType()) {
				return nil, refuse(n, "FOREIGN KEY from the column %v of the type %v to %v of the type %v; give the two the same type", from.GetName(), typeName(from.GetType()), to.GetName(), typeName(to.GetType()))
			}
			referenced[i] = position
			data.Columns = append(data.Columns, uint32(child))
			data.ParentColumns = append(data.ParentColumns, to.GetName())
		}
		unique, err := uniqueTogether(ctx, w, parent, referenced, "")
		if err != nil {
			return nil, err
		}
		if !unique {
			return nil, refuse(k.Parent, "FOREIGN KEY to columns of the table %v that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", parent.GetTable())
		}
		nulled, err := setsNull(parent, t, keys, referenced)
		if err != nil {
			return nil, err
		}
		if nulled != "" {
			return nil, refuse(k.Parent, "FOREIGN KEY to the column %v, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before the DELETE, in the same transaction, set the column to NULL with an UPDATE", nulled)
		}
		made = append(made, data.Build())
	}
	return made, nil
}

// setsNull gives the name of the first of the columns of the table parent at the positions that a foreign key
// of it with ON DELETE SET NULL sets to NULL, or "". The keys of the table t, which is being made, are keys.
func setsNull(parent, t *s4qlpb.CreateTable, keys []stmt.ForeignKey, positions []int) (string, error) {
	for _, position := range positions {
		c := parent.GetColumns()[position]
		if parent == t {
			for _, k := range keys {
				if k.OnDelete == stmt.SetNull && slices.ContainsFunc(k.Columns, func(n stmt.Name) bool { return n.Fold() == fold(c.GetName()) }) {
					return c.GetName(), nil
				}
			}
		}
		for _, k := range parent.GetForeignKeys() {
			if k.GetOnDelete() == s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL && slices.Contains(k.GetColumns(), uint32(position)) {
				return c.GetName(), nil
			}
		}
	}
	return "", nil
}

// storedAction is the action a as the storage holds it.
func storedAction(a stmt.DeleteAction) s4qlpb.DeleteAction {
	switch a {
	case stmt.Cascade:
		return s4qlpb.DeleteAction_DELETE_ACTION_CASCADE
	case stmt.SetNull:
		return s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL
	}
	return s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION
}

// uniqueTogether reports whether the columns of the table t at the positions are, in any order, all the
// columns of its primary key, of a constraint of uniqueness, or of a unique index other than the one named
// without.
func uniqueTogether(ctx context.Context, r reader, t *s4qlpb.CreateTable, positions []int, without string) (bool, error) {
	sets := []uniqueSet{{columns: primaryKey(t)}}
	for _, u := range t.GetUnique() {
		set := uniqueSet{}
		for _, c := range u.GetColumns() {
			set.columns = append(set.columns, int(c))
		}
		sets = append(sets, set)
	}
	if existing, err := r.table(ctx, t.GetTable()); err != nil {
		return false, err
	} else if existing != nil {
		of, err := uniqueSets(ctx, r, t)
		if err != nil {
			return false, err
		}
		sets = append(sets, slices.DeleteFunc(of, func(s uniqueSet) bool { return s.index != "" && s.index == without })...)
	}
	return slices.ContainsFunc(sets, func(s uniqueSet) bool { return sameColumns(positions, s.columns) }), nil
}

// referencedByOthers is s4ql's "not supported" for a DROP TABLE of the table t that foreign keys of other
// tables reference, at the name of the statement, or nil. SQLite drops it, and then fails every statement
// that must look at the parent.
func referencedByOthers(ctx context.Context, w writer, t *s4qlpb.CreateTable, name stmt.Name) error {
	references, err := w.references(ctx, t.GetTable())
	if err != nil {
		return err
	}
	var children []string
	for _, r := range references {
		if fold(r.Child) != fold(t.GetTable()) && !slices.Contains(children, r.Child) {
			children = append(children, r.Child)
		}
	}
	if children == nil {
		return nil
	}
	advice := "; drop %[1]v first, and to make this table again and keep the rows, in one transaction read those of both, drop %[1]v and then this table, create this table with its indexes and then %[1]v, and insert the rows in that order"
	cycle, err := cycleOf(ctx, w, t)
	if err != nil {
		return err
	}
	if cycle != nil {
		first, err := breaking(ctx, w, cycle)
		if err != nil {
			return err
		}
		advice = ", as %v " + map[bool]string{true: "does", false: "do"}[len(children) == 1] + ", while this table references that one too; first " + strings.ReplaceAll(first, "%", "%%")
	}
	return &stmt.NotSupportedError{Offset: name.Offset, What: fmt.Sprintf("DROP TABLE of a table that a FOREIGN KEY references"+advice, strings.Join(children, " and "))}
}

// tableKey is a foreign key of a table.
type tableKey struct {
	table *s4qlpb.CreateTable
	key   *s4qlpb.ForeignKey
}

// cycleOf gives the foreign keys that lead from the table t over other tables, one or more, back to t, or nil
// if none do.
func cycleOf(ctx context.Context, w writer, t *s4qlpb.CreateTable) ([]tableKey, error) {
	type step struct {
		table *s4qlpb.CreateTable
		path  []tableKey
	}
	seen := map[string]bool{}
	for next := []step{{table: t}}; len(next) > 0; next = next[1:] {
		at := next[0]
		for _, k := range at.table.GetForeignKeys() {
			name := fold(k.GetParent())
			path := append(slices.Clip(at.path), tableKey{at.table, k})
			if name == fold(t.GetTable()) && len(at.path) > 0 {
				return path, nil
			}
			if name == fold(t.GetTable()) || seen[name] {
				continue
			}
			seen[name] = true
			parent, err := w.table(ctx, k.GetParent())
			if err != nil {
				return nil, err
			}
			if parent == nil {
				return nil, internalError("the table %v that %v references is gone", k.GetParent(), at.table.GetTable())
			}
			next = append(next, step{parent, path})
		}
	}
	return nil, nil
}

// breaking says how to break a cycle of foreign keys: by the drop of the column of one of them. There is one,
// since a CREATE TABLE references only tables that exist, so the last key of a cycle was written in an ALTER
// TABLE ADD COLUMN, and neither the primary key nor a constraint of the table holds its column. It takes the
// last key where that can go, which references the table that the statement drops and so must go anyway, and
// otherwise the one that takes the fewest statements.
func breaking(ctx context.Context, w writer, cycle []tableKey) (string, error) {
	var fewest []string
	for i, k := range cycle {
		d := drops{w: w, gone: map[string]bool{}}
		dropped, err := d.column(ctx, k.table, int(k.key.GetColumns()[0]))
		if err != nil {
			return "", err
		}
		if dropped && (fewest == nil || i == len(cycle)-1 || len(d.statements) < len(fewest)) {
			fewest = d.texts()
		}
	}
	if fewest == nil {
		return "", internalError("a cycle of foreign keys of which none is of a column that can be dropped")
	}
	return "break the cycle with " + strings.Join(fewest, " and then "), nil
}

// drops are statements that drop columns, indexes, and tables with all that must go before, each once, for an
// advice.
type drops struct {
	w          writer
	statements []dropOf
	// gone holds the texts of the statements, also of those that a later drop of their table replaced.
	gone map[string]bool
}

// dropOf is a statement that drops the table of the name, or a column or an index of it.
type dropOf struct {
	table, text string
}

// add the statement, unless it is there.
func (d *drops) add(s dropOf) {
	if !d.gone[s.text] {
		d.gone[s.text] = true
		d.statements = append(d.statements, s)
	}
}

// texts of the statements.
func (d *drops) texts() []string {
	texts := make([]string, len(d.statements))
	for i, s := range d.statements {
		texts[i] = s.text
	}
	return texts
}

// column adds the drop of the column at the position of the table t, after that of every foreign key that
// references it and of its indexes, and reports whether it did, which it does not where a constraint holds the
// column. It ends, since a key is younger than the column that it references.
func (d *drops) column(ctx context.Context, t *s4qlpb.CreateTable, position int) (bool, error) {
	drop := dropOf{t.GetTable(), fmt.Sprint("ALTER TABLE ", identifier(t.GetTable()), " DROP COLUMN ", identifier(t.GetColumns()[position].GetName()))}
	if d.gone[drop.text] {
		return true, nil
	}
	held, err := columnHolders(ctx, d.w, t, position)
	if err != nil || held.constraint != "" {
		return false, err
	}
	keys, err := keysOn(ctx, d.w, t, position)
	if err != nil {
		return false, err
	}
	for _, k := range keys {
		if err := d.key(ctx, t, k); err != nil {
			return false, err
		}
	}
	for _, index := range held.indexes {
		d.add(dropOf{t.GetTable(), "DROP INDEX " + identifier(index)})
	}
	d.add(drop)
	return true, nil
}

// key adds the drop of the first column of the foreign key r, which references the table t, or that of its
// table where a constraint holds the column, after that of every foreign key of another table that references
// this one.
func (d *drops) key(ctx context.Context, t *s4qlpb.CreateTable, r core.Reference) error {
	child, err := d.w.table(ctx, r.Child)
	if err != nil {
		return err
	}
	if child == nil {
		return internalError("the table %v that references %v is gone", r.Child, t.GetTable())
	}
	drop := dropOf{child.GetTable(), "DROP TABLE " + identifier(child.GetTable())}
	if d.gone[drop.text] {
		return nil
	}
	if dropped, err := d.column(ctx, child, r.Columns[0]); dropped || err != nil {
		return err
	}
	references, err := d.w.references(ctx, child.GetTable())
	if err != nil {
		return err
	}
	for _, r := range references {
		if fold(r.Child) != fold(child.GetTable()) {
			if err := d.key(ctx, child, r); err != nil {
				return err
			}
		}
	}
	// The table takes its columns and indexes with it.
	d.statements = slices.DeleteFunc(d.statements, func(s dropOf) bool { return s.table == drop.table })
	d.add(drop)
	return nil
}

// indexReferenced is s4ql's "not supported" for a DROP INDEX of the unique index ix whose columns a foreign
// key references, and which nothing else of the table keeps unique, at the name of the statement, or nil.
// SQLite drops it, and then gives `foreign key mismatch` for every statement that must look at the parent.
func indexReferenced(ctx context.Context, w writer, ix *s4qlpb.CreateIndex, name stmt.Name) error {
	if !ix.GetUnique() {
		return nil
	}
	references, err := w.references(ctx, ix.GetTable())
	if err != nil || len(references) == 0 {
		return err
	}
	t, err := w.table(ctx, ix.GetTable())
	if err != nil {
		return err
	}
	for _, r := range references {
		unique, err := uniqueTogether(ctx, w, t, r.Parent, ix.GetIndex())
		if err != nil {
			return err
		}
		if !unique {
			return &stmt.NotSupportedError{Offset: name.Offset, What: fmt.Sprintf("DROP INDEX of the unique index of the columns that a FOREIGN KEY of %v references; first write another CREATE UNIQUE INDEX on them, or drop %v", r.Child, r.Child)}
		}
	}
	return nil
}
