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
	deletes := false
	// written are the columns that the rows of the statement get, and sets those of a row that is there.
	var written, sets []int
	switch s := s.(type) {
	case *insert:
		t, written = s.table, allPositions(s.table)
	case *upsert:
		t, written = s.table, allPositions(s.table)
		if !s.nothing {
			sets = s.set.positions
		}
	case *update:
		t, written, sets = s.table, s.positions, s.positions
	case *remove:
		t, deletes = s.table, true
	default:
		return internalError("a statement of type %T broke a foreign key", s)
	}
	advice, err := keyAdvice(ctx, w, t, written, sets, deletes)
	if err != nil {
		return err
	}
	return foreignKeyFailed(advice)
}

// allPositions of the columns of the table t.
func allPositions(t *s4qlpb.CreateTable) []int {
	positions := make([]int, len(t.GetColumns()))
	for i := range positions {
		positions[i] = i
	}
	return positions
}

// foreignKeyFailed is SQLite's `FOREIGN KEY constraint failed`, with the advice.
func foreignKeyFailed(advice string) error {
	return &sqlerr.Error{Code: sqlerr.CodeConstraint, ExtendedCode: sqlerr.CodeConstraintForeignKey, Message: "FOREIGN KEY constraint failed", Offset: -1, Advice: advice}
}

// keyAdvice names the keys that a statement on the table t can break, which SQLite's message does not: those
// of t with one of the columns written, and those that reference t for one that changes its columns sets or deletes
// rows, with those of the tables that the actions change.
func keyAdvice(ctx context.Context, w writer, t *s4qlpb.CreateTable, written, sets []int, deletes bool) (string, error) {
	var parts, of, to []string
	for _, k := range t.GetForeignKeys() {
		if text := keyText(t, k); !slices.Contains(of, text) && slices.ContainsFunc(k.GetColumns(), func(p uint32) bool { return slices.Contains(written, int(p)) }) {
			of = append(of, text)
		}
	}
	if sets != nil {
		given, left, err := keysOfUpdate(ctx, w, t, sets)
		if err != nil {
			return "", err
		}
		for _, k := range given {
			if !slices.Contains(of, k) {
				of = append(of, k)
			}
		}
		to = left
	}
	if deletes {
		var err error
		if to, err = keysOfDelete(ctx, w, t); err != nil {
			return "", err
		}
	}
	if of != nil {
		parts = append(parts, "a row with the values must be in the table that is referenced when the statement ends: "+strings.Join(of, ", "))
	}
	if to != nil {
		parts = append(parts, "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: "+strings.Join(to, ", "))
	}
	return strings.Join(parts, "; and "), nil
}

// keyText names the foreign key k of the table t.
func keyText(t *s4qlpb.CreateTable, k *s4qlpb.ForeignKey) string {
	columns := make([]int, len(k.GetColumns()))
	for i, position := range k.GetColumns() {
		columns[i] = int(position)
	}
	return fmt.Sprintf("%v (%v) REFERENCES %v (%v)", t.GetTable(), columnList(t, columns), k.GetParent(), strings.Join(k.GetParentColumns(), ", "))
}

// keysOfUpdate are the keys that an update of the columns sets of the table t can break through the rows that
// reference its rows: given holds those of the tables that a cascade gives new values, other than the one
// that cascades, and left those to a table whose values change that do not cascade. A key that cascades
// is in given only where the cascades come back to one of its two tables in a way that can break it.
func keysOfUpdate(ctx context.Context, w writer, t *s4qlpb.CreateTable, sets []int) (given, left []string, err error) {
	type change struct {
		table *s4qlpb.CreateTable
		sets  []int
	}
	// cascading are the keys that cascade: from the columns of the parent to those of the child, with the folded
	// names of the two and the primary key of the child. The text of two keys can be the same, and key is not.
	type cascade struct {
		parent, child, text, key string
		from, to, childKey       []int
	}
	var cascading []cascade
	seen := map[string]bool{}
	changes := []change{{t, sets}}
	for n := 0; n < len(changes); n++ {
		p := changes[n]
		references, err := w.references(ctx, p.table.GetTable())
		if err != nil {
			return nil, nil, err
		}
		for _, r := range references {
			if !meet(r.Parent, p.sets) {
				continue
			}
			c, err := childOf(ctx, w, r, p.table)
			if err != nil {
				return nil, nil, err
			}
			text := fmt.Sprintf("%v (%v) REFERENCES %v (%v)", r.Child, columnList(c, r.Columns), p.table.GetTable(), columnList(p.table, r.Parent))
			of := fmt.Sprintf("%v %v %q %v %q", r.OnUpdate, r.Columns, fold(r.Child), r.Parent, fold(p.table.GetTable()))
			if seen[of] {
				continue
			}
			seen[of] = true
			if r.OnUpdate != s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE {
				// Another key of the same columns can cascade, which keeps this one whole.
				if !slices.ContainsFunc(references, func(o core.Reference) bool { return o.OnUpdate != r.OnUpdate && sameColumnsAs(o, r) }) {
					left = append(left, text)
				}
				continue
			}
			var childKey []int
			for _, position := range c.GetPrimaryKey() {
				childKey = append(childKey, int(position))
			}
			cascading = append(cascading, cascade{fold(p.table.GetTable()), fold(r.Child), text, of, r.Parent, r.Columns, childKey})
			for _, k := range c.GetForeignKeys() {
				if other := keyText(c, k); !sameKeyAs(c, k, p.table, r) && !slices.Contains(given, other) && slices.ContainsFunc(k.GetColumns(), func(p uint32) bool { return slices.Contains(r.Columns, int(p)) }) {
					given = append(given, other)
				}
			}
			changes = append(changes, change{c, r.Columns})
		}
	}
	// after are the keys that cascade on from k.
	after := func(k cascade) []cascade {
		var on []cascade
		for n := -1; n < len(on); n++ {
			by := k
			if n >= 0 {
				by = on[n]
			}
			for _, o := range cascading {
				if o.parent == by.child && meet(o.from, by.to) && !slices.ContainsFunc(on, func(x cascade) bool { return x.key == o.key }) {
					on = append(on, o)
				}
			}
		}
		return on
	}
	for _, k := range cascading {
		// A cascade on from that of k moves a child that k has yet to come to, which k then leaves out.
		breaks := slices.ContainsFunc(after(k), func(o cascade) bool { return o.child == k.child && meet(o.to, k.childKey) })
		for _, by := range cascading {
			// The cascade of k, or of a key that the same change of the row sets off, comes back to the row with
			// another value.
			beside := by.parent == k.parent && slices.ContainsFunc(changes, func(c change) bool {
				return fold(c.table.GetTable()) == k.parent && meet(k.from, c.sets) && meet(by.from, c.sets)
			})
			breaks = breaks || beside && slices.ContainsFunc(append(after(by), by), func(o cascade) bool { return o.child == k.parent && meet(o.to, k.from) })
		}
		if breaks && !slices.Contains(given, k.text) {
			given = append(given, k.text)
		}
	}
	return given, left, nil
}

// childOf is the table of the reference r to the table parent.
func childOf(ctx context.Context, w writer, r core.Reference, parent *s4qlpb.CreateTable) (*s4qlpb.CreateTable, error) {
	c, err := w.table(ctx, r.Child)
	if err == nil && c == nil {
		err = internalError("the table %v, which references %v, is gone", r.Child, parent.GetTable())
	}
	return c, err
}

// sameColumnsAs reports whether a and b, two references to one table, are of one child and pair its columns with
// the same columns of the parent, in any order.
func sameColumnsAs(a, b core.Reference) bool {
	if fold(a.Child) != fold(b.Child) || len(a.Columns) != len(b.Columns) {
		return false
	}
	for i, column := range a.Columns {
		if j := slices.Index(b.Columns, column); j < 0 || a.Parent[i] != b.Parent[j] {
			return false
		}
	}
	return true
}

// sameKeyAs is [sameColumnsAs] for the foreign key k of the table t and the reference r to the table parent.
func sameKeyAs(t *s4qlpb.CreateTable, k *s4qlpb.ForeignKey, parent *s4qlpb.CreateTable, r core.Reference) bool {
	if fold(k.GetParent()) != fold(parent.GetTable()) {
		return false
	}
	of := core.Reference{Child: t.GetTable()}
	positions := columnPositions(parent)
	for i, column := range k.GetColumns() {
		of.Columns = append(of.Columns, int(column))
		of.Parent = append(of.Parent, positions[fold(k.GetParentColumns()[i])])
	}
	return sameColumnsAs(of, r)
}

// meet reports whether a and b have a position in common.
func meet(a, b []int) bool {
	return slices.ContainsFunc(a, func(position int) bool { return slices.Contains(b, position) })
}

// keysOfDelete are the keys to the table t that a delete of its rows can break: those without an action ON
// DELETE, also those to the tables whose rows a delete from t deletes with its own. The actions of the others
// leave no row without its parent.
func keysOfDelete(ctx context.Context, w writer, t *s4qlpb.CreateTable) ([]string, error) {
	var keys []string
	seen := map[string]bool{fold(t.GetTable()): true}
	for next := []*s4qlpb.CreateTable{t}; len(next) > 0; next = next[1:] {
		p := next[0]
		references, err := w.references(ctx, p.GetTable())
		if err != nil {
			return nil, err
		}
		for _, r := range references {
			c, err := childOf(ctx, w, r, p)
			if err != nil {
				return nil, err
			}
			if r.OnDelete != s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION {
				if r.OnDelete == s4qlpb.DeleteAction_DELETE_ACTION_CASCADE && !seen[fold(r.Child)] {
					seen[fold(r.Child)] = true
					next = append(next, c)
				}
				continue
			}
			text := fmt.Sprintf("%v (%v) REFERENCES %v (%v)", r.Child, columnList(c, r.Columns), p.GetTable(), columnList(p, r.Parent))
			if !slices.Contains(keys, text) && !slices.ContainsFunc(references, func(o core.Reference) bool { return o.OnDelete != r.OnDelete && sameColumnsAs(o, r) }) {
				keys = append(keys, text)
			}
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
			return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "triggers nested too deep", Offset: -1,
				Advice: fmt.Sprint("the change goes on through ", maxActionDepth, " rows that each reference the one before; in one transaction, set a column of the FOREIGN KEY in the middle of the chain to NULL, UPDATE the value, and change the rest of the chain in the same way")}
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
			old, err := c.w.get(ctx, r.Child, key)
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
	return fmt.Errorf("%w: UPDATE of several rows of the table %v where ON UPDATE CASCADE from one of them changes the primary key of another before the UPDATE comes to it, which SQLite then leaves out without an error; in one transaction, UPDATE the rows one at a time, each by its primary key, which can have changed since the UPDATE before",
		stmt.ErrNotSupported, table)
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
			return nil, refuse(k.Parent, "FOREIGN KEY to the column %v, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before a DELETE that does not read the columns of that FOREIGN KEY, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", nulled)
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
							return n, fmt.Sprintf("ON UPDATE CASCADE of two FOREIGN KEYs that give the column %v the values of %v and %v of the table %v, where an UPDATE of both would leave one or the other by the order of the keys; leave it out of both, and to change a value that rows reference, with an UPDATE that neither sets nor reads the referencing columns itself, in one transaction read the keys of those rows, set their columns to NULL, UPDATE the value, and set the columns to the new one, where a row that references itself may have a new key by then, and if other rows reference those columns, do the same for them first; where they are NOT NULL and no row references another column of the row, insert a copy of the row with the new value, and with other values in any other unique column, set the columns to the new value, delete the old row, and give the new one its other unique values",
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
// an advice, which then does not depend on the order in which the tables were created.
func referencesByName(ctx context.Context, w writer, t *s4qlpb.CreateTable) ([]core.Reference, error) {
	references, err := w.references(ctx, t.GetTable())
	slices.SortStableFunc(references, func(a, b core.Reference) int { return strings.Compare(fold(a.Child), fold(b.Child)) })
	return references, err
}

// referencedByOthers is s4ql's "not supported" for a DROP TABLE of the table t that foreign keys of other
// tables reference, at the name of the statement, or nil. SQLite drops it, and then fails every statement
// that must look at the parent.
func referencedByOthers(ctx context.Context, w writer, t *s4qlpb.CreateTable, name stmt.Name) error {
	references, err := referencesByName(ctx, w, t)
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
// TABLE ADD COLUMN, and neither the primary key nor a constraint of the table holds its column. Of the
// keys that can go without the drop of a table, or of all where there is none, it takes the last, since it
// references the table that the statement drops, or else the one that takes the fewest statements.
func breaking(ctx context.Context, w writer, cycle []tableKey) (string, error) {
	var best *drops
	for i, k := range cycle {
		d := &drops{w: w, gone: map[string]bool{}}
		dropped, err := d.column(ctx, k.table, int(k.key.GetColumns()[0]))
		if err != nil {
			return "", err
		}
		if !dropped {
			continue
		}
		switch {
		case best == nil, best.tables && !d.tables:
			best = d
		case d.tables == best.tables && (i == len(cycle)-1 || len(d.statements) < len(best.statements)):
			best = d
		}
	}
	if best == nil {
		return "", internalError("a cycle of foreign keys of which none is of a column that can be dropped")
	}
	return "break the cycle with " + strings.Join(best.statements, " and then "), nil
}

// drops are statements that drop columns, indexes, and tables with all that must go before, each once, for an
// advice.
type drops struct {
	w          writer
	statements []string
	// gone holds the statements, so that each comes once, and no table or column is looked at again.
	gone map[string]bool
	// tables reports whether one of the statements drops a table.
	tables bool
}

// add the statement, unless it is there.
func (d *drops) add(statement string) {
	if !d.gone[statement] {
		d.gone[statement] = true
		d.statements = append(d.statements, statement)
	}
}

// column adds the drop of the column at the position of the table t, after that of every foreign key that
// references it and of its indexes, and reports whether it did, which it does not where a constraint holds the
// column. It ends, since a key is younger than the column that it references.
func (d *drops) column(ctx context.Context, t *s4qlpb.CreateTable, position int) (bool, error) {
	drop := fmt.Sprint("ALTER TABLE ", identifier(t.GetTable()), " DROP COLUMN ", identifier(t.GetColumns()[position].GetName()))
	if d.gone[drop] {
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
		d.add("DROP INDEX " + identifier(index))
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
	drop := "DROP TABLE " + identifier(child.GetTable())
	if d.gone[drop] {
		return nil
	}
	if dropped, err := d.column(ctx, child, r.Columns[0]); dropped || err != nil {
		return err
	}
	references, err := referencesByName(ctx, d.w, child)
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
	// A column of the table that is dropped before stays in the list: what comes in between can need it.
	d.add(drop)
	d.tables = true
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
