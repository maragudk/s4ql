package engine

import (
	"cmp"
	"context"
	"errors"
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
// the engine runs the actions of ON DELETE and of ON UPDATE, and what they change is in the commit object as any other
// change is.

// maxActionDepth is how deep SQLite nests the actions of one statement, which it runs as triggers: its limit
// SQLITE_MAX_TRIGGER_DEPTH.
const maxActionDepth = 1000

// checkForeignKeys of the statement of the sink s, which has run in w: SQLite's `FOREIGN KEY constraint
// failed` if a row lacks the row that it references. The bugs b are those planted in the check.
func checkForeignKeys(ctx context.Context, w writer, s sink, b foreignKeyBugs) error {
	broken, err := w.foreignKeysBroken(ctx)
	if err != nil || !broken {
		return err
	}
	if passed, err := b.passes(ctx, w, s); passed || err != nil {
		return err
	}
	return foreignKeyFailed()
}

// foreignKeyFailed is SQLite's `FOREIGN KEY constraint failed`.
func foreignKeyFailed() error {
	return &sqlerr.Error{Code: sqlerr.CodeConstraint, ExtendedCode: sqlerr.CodeConstraintForeignKey, Message: "FOREIGN KEY constraint failed", Offset: -1}
}

// meet reports whether a and b have a position in common.
func meet(a, b []int) bool {
	return slices.ContainsFunc(a, func(position int) bool { return slices.Contains(b, position) })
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
		return meet(r.Parent, positions)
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
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "triggers nested too deep", Offset: -1}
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

// cascades runs the actions ON UPDATE CASCADE of the foreign keys that reference the rows that an update, also
// one of DO UPDATE, changes: right after each row, it gives the children of its old values the new ones, and
// goes on with the children of each of those, before the statement comes to its next row, as SQLite does. The keys
// come in the order of [core.Tx.References], and the children of one in the order of their primary key.
type cascades struct {
	w writer
	// table is the folded name of the table of the statement, and sets the positions of the columns that it sets.
	table string
	sets  []int
	// tables holds what the cascades have looked up, by the folded name of the table.
	tables map[string]cascadeTable
	// changed counts the rows that the cascades changed, a row as often as they did.
	changed int64
	// found holds the primary keys of the rows that the statement found, and at the one that it changes now. found
	// is nil for an upsert, which finds each of its rows when it comes to it.
	found keySet
	at    []*s4qlpb.Value
	bugs  foreignKeyBugs
	// again holds the old and the new row of each row of the statement, for the planted bug updateTwice.
	again [][2][]*s4qlpb.Value
	// deletes runs the actions ON DELETE for the planted bug updateDeletes, or is nil.
	deletes *actions
}

// cascadeTable is a table whose rows the cascades change.
type cascadeTable struct {
	table *s4qlpb.CreateTable
	// key holds the positions of the columns of its primary key.
	key []int
	// references holds the keys that reference the table and cascade.
	references []core.Reference
}

// newCascades of the foreign keys that reference a column at one of the positions sets of the table t, or nil if
// none of them cascades.
func newCascades(ctx context.Context, w writer, t *s4qlpb.CreateTable, sets []int, b foreignKeyBugs) (*cascades, error) {
	c := &cascades{w: w, table: fold(t.GetTable()), sets: sets, tables: map[string]cascadeTable{}, bugs: b}
	if b.updateDeletes {
		// The planted bug.
		var err error
		if c.deletes, err = newActions(ctx, w, t, b); err != nil {
			return nil, err
		}
	}
	found, err := c.look(ctx, t)
	if err != nil || b.updateSkipped || b.updateLost || !slices.ContainsFunc(found.references, func(r core.Reference) bool { return meet(r.Parent, sets) }) {
		// With the planted bugs updateSkipped and updateLost, none is run.
		return nil, err
	}
	return c, nil
}

// of the table with the name, which the cascades look up once.
func (c *cascades) of(ctx context.Context, name string) (cascadeTable, error) {
	if t, ok := c.tables[fold(name)]; ok {
		return t, nil
	}
	t, err := c.w.table(ctx, name)
	if err != nil {
		return cascadeTable{}, err
	}
	if t == nil {
		return cascadeTable{}, internalError("the table %v of a foreign key is gone", name)
	}
	return c.look(ctx, t)
}

// look up the keys that reference the table t.
func (c *cascades) look(ctx context.Context, t *s4qlpb.CreateTable) (cascadeTable, error) {
	references, err := c.w.references(ctx, t.GetTable())
	if err != nil {
		return cascadeTable{}, err
	}
	found := cascadeTable{table: t, key: primaryKey(t), references: slices.DeleteFunc(references, func(r core.Reference) bool {
		return r.OnUpdate != s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE
	})}
	c.tables[fold(t.GetTable())] = found
	return found, nil
}

// reached gives the folded names of the tables that the cascades can change.
func (c *cascades) reached(ctx context.Context) (map[string]bool, error) {
	type change struct {
		name string
		sets []int
	}
	names, seen := map[string]bool{}, map[string]bool{}
	for next := []change{{c.table, c.sets}}; len(next) > 0; next = next[1:] {
		t, err := c.of(ctx, next[0].name)
		if err != nil {
			return nil, err
		}
		for _, r := range t.references {
			if of := fmt.Sprint(fold(r.Child), r.Columns); meet(r.Parent, next[0].sets) && !seen[of] {
				seen[of], names[fold(r.Child)] = true, true
				next = append(next, change{r.Child, r.Columns})
			}
		}
	}
	return names, nil
}

// afterRow of the statement, which was old and is row now. c is nil where nothing cascades.
func (c *cascades) afterRow(ctx context.Context, old, row []*s4qlpb.Value) error {
	if c == nil {
		return nil
	}
	if c.bugs.updateTwice {
		c.again = append(c.again, [2][]*s4qlpb.Value{old, row})
	}
	if c.deletes != nil && !slices.EqualFunc(valuesAt(old, c.tables[c.table].key), valuesAt(row, c.tables[c.table].key), equalValues) {
		// The planted bug.
		return c.deletes.after(ctx, c.table, old, 0)
	}
	return c.after(ctx, c.table, c.sets, old, row, 0)
}

// counted is how many rows a statement that changed n rows, with the cascades c, counts, which are n
// without a planted bug.
func (c *cascades) counted(ctx context.Context, n int64) (int64, error) {
	if c == nil {
		return n, nil
	}
	for _, rows := range c.again {
		// The planted bug updateTwice.
		if err := c.after(ctx, c.table, c.sets, rows[0], rows[1], 0); err != nil {
			return n, err
		}
	}
	if c.bugs.updateCounted {
		return n + c.changed, nil
	}
	return n, nil
}

// after a change of the row old of the table with the name to row, which set the columns at the positions sets and
// is at the depth, 0 for a row that the statement itself changed: run the cascades of the keys that reference
// it.
func (c *cascades) after(ctx context.Context, name string, sets []int, old, row []*s4qlpb.Value, depth int) error {
	t, err := c.of(ctx, name)
	if err != nil {
		return err
	}
	for _, r := range t.references {
		// The planted bug updateLoops goes on where no referenced column gets another value.
		loops := c.bugs.updateLoops && fold(r.Child) == fold(name) && depth > 0
		if !loops && !meet(r.Parent, sets) {
			continue
		}
		if depth >= maxActionDepth {
			// SQLite gives the error before it compares the values and looks for a child.
			return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "triggers nested too deep", Offset: -1}
		}
		was, now := valuesAt(old, r.Parent), valuesAt(row, r.Parent)
		if changes, err := changesChildren(was, now); err != nil {
			return err
		} else if !changes {
			if !loops {
				continue
			}
			was = now
		}
		if err := c.cascade(ctx, r, was, now, depth); err != nil {
			return err
		}
	}
	return nil
}

// changesChildren reports whether a row whose values that a key references were was, and are now, can have
// children, and whether the values differ, as SQLite's IS compares them.
func changesChildren(was, now []*s4qlpb.Value) (bool, error) {
	if slices.ContainsFunc(was, (*s4qlpb.Value).HasNull) {
		return false, nil
	}
	for i := range was {
		if now[i].HasNull() {
			return true, nil
		}
		if n, err := compare(was[i], now[i]); n != 0 || err != nil {
			return true, err
		}
	}
	return false, nil
}

// cascade gives the children of the reference r that have the values was the values now, for a row at the
// depth.
func (c *cascades) cascade(ctx context.Context, r core.Reference, was, now []*s4qlpb.Value, depth int) error {
	child, err := c.of(ctx, r.Child)
	if err != nil {
		return err
	}
	if c.bugs.updateColumns {
		// The planted bug.
		now = slices.Clone(now)
		now[0], now[len(now)-1] = now[len(now)-1], now[0]
	}
	// The columns of the key in the order of the table, in which SQLite checks NOT NULL.
	order := slices.Sorted(slices.Values(r.Columns))
	return c.w.childKeys(ctx, r, was, func(children keySet) error {
		first := true
		for key, err := range children.all(ctx) {
			if err := cmp.Or(err, ctx.Err()); err != nil {
				return err
			}
			if c.bugs.updateFirstChild && !first {
				// The planted bug.
				return nil
			}
			first = false
			old, err := c.w.get(ctx, r.Child, key, nil)
			if err != nil {
				return err
			}
			if old == nil {
				// A cascade from a child before it gave the row another key, and SQLite goes on without it. If
				// it still references what is gone, the statement fails at its end.
				continue
			}
			row := slices.Clone(old)
			for i, position := range r.Columns {
				row[position] = now[i]
			}
			for _, position := range order {
				if row[position].HasNull() && (slices.Contains(child.key, position) || !child.table.GetColumns()[position].GetNullable()) {
					return notNullFailed(child.table.GetTable(), child.table.GetColumns()[position].GetName())
				}
			}
			if err := c.write(ctx, child, key, row); err != nil {
				if e, ok := errors.AsType[*sqlerr.Error](err); ok && e.Code == sqlerr.CodeConstraint && c.bugs.updateCollides {
					// The planted bug.
					continue
				}
				return err
			}
			c.changed++
			if c.bugs.updateOneLevel {
				// The planted bug.
				continue
			}
			if err := c.after(ctx, r.Child, r.Columns, old, row, depth+1); err != nil {
				return err
			}
		}
		// The context can have ended since the last child.
		return ctx.Err()
	})
}

// write the row of the table child that had the primary key: over it, or, under another key, as an update
// does. It refuses to give another key to a row that the statement found and has not come to, which SQLite
// then leaves as it is, without an error.
func (c *cascades) write(ctx context.Context, child cascadeTable, key, row []*s4qlpb.Value) error {
	name, to := child.table.GetTable(), valuesAt(row, child.key)
	if slices.EqualFunc(key, to, equalValues) {
		return c.w.upsert(ctx, name, row)
	}
	if c.found != nil && fold(name) == c.table {
		later := 0
		for i := 0; i < len(key) && later == 0; i++ {
			var err error
			if later, err = compare(key[i], c.at[i]); err != nil {
				return err
			}
		}
		if later > 0 {
			found, err := c.found.has(ctx, key)
			if err != nil {
				return err
			}
			if found {
				return cascadeMovesFound(name)
			}
		}
	}
	if _, err := c.w.delete(ctx, name, key); err != nil {
		return err
	}
	_, err := c.w.insertNew(ctx, name, row, core.Conflict{})
	return err
}

// cascadeMovesFound is s4ql's "not supported" for an update of the table for whose row ON UPDATE CASCADE gives
// another key to a row that the update has found and not changed yet.
func cascadeMovesFound(table string) error {
	return fmt.Errorf("%w: UPDATE of several rows of the table %v where ON UPDATE CASCADE from one of them changes the primary key of another before the UPDATE comes to it", stmt.ErrNotSupported, table)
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
				return nil, &stmt.NotSupportedError{Offset: k.Parent.Offset, What: fmt.Sprintf("FOREIGN KEY to the table %v, which does not exist", k.Parent.Value)}
			}
		}
		refuse := func(n stmt.Name, what string, args ...any) error {
			return &stmt.NotSupportedError{Offset: n.Offset, What: fmt.Sprintf(what, args...)}
		}
		data := s4qlpb.ForeignKey_builder{Parent: new(parent.GetTable()), OnDelete: new(storedAction(k.OnDelete))}
		if k.OnUpdate == stmt.UpdateCascade {
			data.OnUpdate = new(s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE)
		}
		if !k.OfColumn {
			data.TableConstraint = new(true)
		}
		parentOf := columnPositions(parent)
		referenced := make([]int, len(k.ParentColumns))
		for i, n := range k.ParentColumns {
			position, ok := parentOf[n.Fold()]
			if !ok {
				return nil, refuse(n, "FOREIGN KEY to the column %v, which the table %v does not have", n.Value, parent.GetTable())
			}
			child := of[k.Columns[i].Fold()]
			from, to := t.GetColumns()[child], parent.GetColumns()[position]
			if columnClass(from.GetType()) != columnClass(to.GetType()) {
				return nil, refuse(n, "FOREIGN KEY from the column %v of the type %v to %v of the type %v", from.GetName(), typeName(from.GetType()), to.GetName(), typeName(to.GetType()))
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
			return nil, refuse(k.Parent, "FOREIGN KEY to columns of the table %v that are not unique together", parent.GetTable())
		}
		nulled, err := setsNull(parent, t, keys, referenced)
		if err != nil {
			return nil, err
		}
		if nulled != "" {
			return nil, refuse(k.Parent, "FOREIGN KEY to the column %v, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL", nulled)
		}
		made = append(made, data.Build())
	}
	if n, crossed, err := crossing(ctx, w, t, made); err != nil || crossed != "" {
		return nil, cmp.Or[error](err, &stmt.NotSupportedError{Offset: keys[n].Parent.Offset, What: crossed})
	}
	return made, nil
}

// crossing says which two of the keys made of the table t, which is being made or gets a column with them, can
// give one of its columns different values for one UPDATE, and the number n of the later of the two in made, or
// gives "" if none can: where both cascade, and the column has its values from two columns of one table, over any
// number of keys. SQLite leaves the value of the one or the other, by the order of the keys. Two keys that have a
// column from the same column of a table, such as that of a tenant, give it the same value.
func crossing(ctx context.Context, w writer, t *s4qlpb.CreateTable, made []*s4qlpb.ForeignKey) (n int, what string, err error) {
	cascades := func(k *s4qlpb.ForeignKey) bool { return k.GetOnUpdate() == s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE }
	for n, last := range made {
		for _, other := range made[:n] {
			if !cascades(last) || !cascades(other) {
				continue
			}
			for i, column := range last.GetColumns() {
				j := slices.Index(other.GetColumns(), column)
				if j < 0 {
					continue
				}
				a, err := origins(ctx, w, t, made, origin{last.GetParent(), last.GetParentColumns()[i]})
				if err != nil {
					return n, "", err
				}
				b, err := origins(ctx, w, t, made, origin{other.GetParent(), other.GetParentColumns()[j]})
				if err != nil {
					return n, "", err
				}
				for _, x := range a {
					for _, y := range b {
						if fold(x.table) == fold(y.table) && fold(x.column) != fold(y.column) {
							return n, fmt.Sprintf("ON UPDATE CASCADE of two FOREIGN KEYs that give the column %v the values of %v and %v of the table %v",
								t.GetColumns()[column].GetName(), y.column, x.column, x.table), nil
						}
					}
				}
			}
		}
	}
	return 0, "", nil
}

// origin is a column of a table, by the names.
type origin struct {
	table, column string
}

// origins are the column first and all from which it has its values over keys that cascade an update, where the
// keys of the table t are made.
func origins(ctx context.Context, w writer, t *s4qlpb.CreateTable, made []*s4qlpb.ForeignKey, first origin) ([]origin, error) {
	all := []origin{first}
	for n := 0; n < len(all); n++ {
		at, keys := t, slices.Concat(t.GetForeignKeys(), made)
		if fold(all[n].table) != fold(t.GetTable()) {
			var err error
			if at, err = w.table(ctx, all[n].table); err != nil {
				return nil, err
			}
			if at == nil {
				return nil, internalError("the table %v of a foreign key is gone", all[n].table)
			}
			keys = at.GetForeignKeys()
		}
		position := uint32(columnPositions(at)[fold(all[n].column)])
		for _, k := range keys {
			i := slices.Index(k.GetColumns(), position)
			if i < 0 || k.GetOnUpdate() != s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE {
				continue
			}
			from := origin{k.GetParent(), k.GetParentColumns()[i]}
			if !slices.ContainsFunc(all, func(o origin) bool { return fold(o.table) == fold(from.table) && fold(o.column) == fold(from.column) }) {
				all = append(all, from)
			}
		}
	}
	return all, nil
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

// referencesByName are the foreign keys that reference the table t, in the order of the names of their tables, for
// a message, which then does not depend on the order in which the tables were created.
func referencesByName(ctx context.Context, w writer, t *s4qlpb.CreateTable) ([]core.Reference, error) {
	references, err := w.references(ctx, t.GetTable())
	slices.SortStableFunc(references, func(a, b core.Reference) int { return strings.Compare(fold(a.Child), fold(b.Child)) })
	return references, err
}

// referencedByOthers is s4ql's "not supported" for a DROP TABLE of the table t that foreign keys of other
// tables reference, at the name of the statement, or nil. SQLite drops it, and then fails every statement
// that must look at the parent.
func referencedByOthers(ctx context.Context, w writer, t *s4qlpb.CreateTable, name stmt.Name) error {
	references, err := w.references(ctx, t.GetTable())
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(references, func(r core.Reference) bool { return fold(r.Child) != fold(t.GetTable()) }) {
		return nil
	}
	return &stmt.NotSupportedError{Offset: name.Offset, What: "DROP TABLE of a table that a FOREIGN KEY references"}
}

// indexReferenced is s4ql's "not supported" for a DROP INDEX of the unique index ix whose columns a foreign
// key references, and which nothing else of the table keeps unique, at the name of the statement, or nil.
// SQLite drops it, and then gives `foreign key mismatch` for every statement that must look at the parent.
func indexReferenced(ctx context.Context, w writer, ix *s4qlpb.CreateIndex, name stmt.Name) error {
	if !ix.GetUnique() {
		return nil
	}
	t, err := w.table(ctx, ix.GetTable())
	if err != nil {
		return err
	}
	references, err := referencesByName(ctx, w, t)
	if err != nil {
		return err
	}
	for _, r := range references {
		unique, err := uniqueTogether(ctx, w, t, r.Parent, ix.GetIndex())
		if err != nil {
			return err
		}
		if !unique {
			return &stmt.NotSupportedError{Offset: name.Offset, What: fmt.Sprintf("DROP INDEX of the unique index of the columns that a FOREIGN KEY of %v references", r.Child)}
		}
	}
	return nil
}
