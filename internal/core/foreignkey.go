package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// The foreign keys of the database. The cache declares each one to SQLite, deferred and without an
// action, and keeps its actions in the table s4ql_foreign_keys: SQLite then counts the rows that a write
// leaves without a parent, which [Tx.ForeignKeysBroken] reads, and changes no row of its own, so that
// every change of a row goes through a call of the transaction and into its commit object. [Tx.Commit]
// refuses to leave a row without its parent. [Tx.References], [Tx.Children], and [Tx.ChildKeys] give what the
// actions are to change.

// foreignKey of a table, the child: a row whose child columns are all other than NULL has those values in
// the parent columns of a row of the parent.
type foreignKey struct {
	// columns holds the positions of the child columns, in the order of the key.
	columns []int
	// parent is the name of the parent, as it was created, and parentColumns the names of its columns, one
	// for each of columns.
	parent        string
	parentColumns []string
	onDelete      s4qlpb.DeleteAction
	onUpdate      s4qlpb.UpdateAction
	// tableConstraint is whether the key was written after the columns, and not with its one column.
	tableConstraint bool
}

// foreignKeyTableSQL is the statement that makes the table s4ql_foreign_keys, which holds the actions of
// each foreign key of the database, and whether it was written as a constraint of the table, which the
// declaration of a key of one column does not show: a key is found by the name of its child and its number in
// [table.foreignKeys], from 0. The parent finds the keys that reference it.
const foreignKeyTableSQL = `create table main.s4ql_foreign_keys (
			child text not null,
			id integer not null,
			parent text not null,
			on_delete text not null,
			on_update text not null,
			table_constraint integer not null,
			primary key (child, id)
		) strict, without rowid`

// deleteActions are the actions of a foreign key as the table s4ql_foreign_keys holds them.
var deleteActions = map[s4qlpb.DeleteAction]string{
	s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION: "no action",
	s4qlpb.DeleteAction_DELETE_ACTION_CASCADE:   "cascade",
	s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL:  "set null",
}

// updateActions are the actions of a foreign key for an update as the table s4ql_foreign_keys holds them.
var updateActions = map[s4qlpb.UpdateAction]string{
	s4qlpb.UpdateAction_UPDATE_ACTION_UNSPECIFIED: "no action",
	s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE:     "cascade",
}

// newForeignKeys from the data of the keys of a create table, in the order in which the cache declares
// them: those that were written with a column, in the order of the columns, and then the others in the order
// given.
func newForeignKeys(keys []*s4qlpb.ForeignKey) []foreignKey {
	var made []foreignKey
	for _, k := range keys {
		columns := make([]int, len(k.GetColumns()))
		for i, position := range k.GetColumns() {
			columns[i] = int(position)
		}
		made = append(made, foreignKey{columns: columns, parent: k.GetParent(), parentColumns: slices.Clone(k.GetParentColumns()), onDelete: k.GetOnDelete(), onUpdate: k.GetOnUpdate(), tableConstraint: k.GetTableConstraint()})
	}
	slices.SortStableFunc(made, func(a, b foreignKey) int {
		switch {
		case a.tableConstraint && b.tableConstraint:
			return 0
		case a.tableConstraint:
			return 1
		case b.tableConstraint:
			return -1
		}
		// A key of an added column has no columns yet.
		return slices.Compare(a.columns, b.columns)
	})
	return made
}

// data of the key, as a commit object holds it: without the child columns for a key of an added column.
func (k foreignKey) data(added bool) *s4qlpb.ForeignKey {
	data := s4qlpb.ForeignKey_builder{Parent: new(k.parent), ParentColumns: slices.Clone(k.parentColumns), OnDelete: new(k.onDelete)}
	if k.onUpdate != s4qlpb.UpdateAction_UPDATE_ACTION_UNSPECIFIED {
		data.OnUpdate = new(k.onUpdate)
	}
	if k.tableConstraint {
		data.TableConstraint = new(true)
	}
	if !added {
		for _, position := range k.columns {
			data.Columns = append(data.Columns, uint32(position))
		}
	}
	return data.Build()
}

// referencesSQL is what the cache declares of the key after its child columns, with its actions if acts,
// which only a planted bug sets.
func (k foreignKey) referencesSQL(acts bool) string {
	names := make([]string, len(k.parentColumns))
	for i, name := range k.parentColumns {
		names[i] = quote(name)
	}
	action := ""
	if acts {
		// The planted bug.
		action = " on delete " + deleteActions[k.onDelete] + " on update " + updateActions[k.onUpdate]
	}
	return fmt.Sprint(" references ", quote(k.parent), " (", strings.Join(names, ", "), ")", action, " deferrable initially deferred")
}

// keysOf the column at position: the foreign keys that were written with it, in their order, which the cache
// declares with it too.
func (t *table) keysOf(position int) []foreignKey {
	var keys []foreignKey
	for _, k := range t.foreignKeys {
		if !k.tableConstraint && k.columns[0] == position {
			keys = append(keys, k)
		}
	}
	return keys
}

// loadForeignKeys reads the foreign keys of the table t, whose columns are read, but for their actions, from
// what SQLite read of its statement. pragma_foreign_key_list numbers the key declared last 0. What the
// pragma does not show, [conn.load] finds in the statement.
func (c *conn) loadForeignKeys(t *table) error {
	last := int64(-1)
	return c.readSchema(`select id, "table", "from", "to" from pragma_foreign_key_list(?, 'main') order by id desc, seq`, func(s *sqlite.Stmt) error {
		if id := s.ColumnInt64(0); id != last {
			last = id
			t.foreignKeys = append(t.foreignKeys, foreignKey{parent: s.ColumnText(1)})
		}
		k := &t.foreignKeys[len(t.foreignKeys)-1]
		position := t.position(s.ColumnText(2))
		if position < 0 || s.ColumnType(3) == sqlite.TypeNull {
			return foreign("its table %q is not declared as s4ql declares a table of its columns, for a foreign key without its columns", t.name)
		}
		k.columns = append(k.columns, position)
		k.parentColumns = append(k.parentColumns, s.ColumnText(3))
		return nil
	}, t.name)
}

// loadActions reads the actions of the foreign keys of the table t, which are read, and how each was written,
// from the table s4ql_foreign_keys, which must hold one row for each.
func (c *conn) loadActions(t *table) error {
	n := 0
	if err := c.readSchema("select id, parent, on_delete, table_constraint, on_update from main.s4ql_foreign_keys where child = ? collate nocase order by id", func(s *sqlite.Stmt) error {
		id := s.ColumnInt64(0)
		if id != int64(n) || n >= len(t.foreignKeys) || s.ColumnText(1) != t.foreignKeys[n].parent {
			return foreign("its record of foreign key %v of the table %q is not of a key of the table", id, t.name)
		}
		for action, name := range deleteActions {
			if name == s.ColumnText(2) {
				t.foreignKeys[n].onDelete = action
			}
		}
		if t.foreignKeys[n].onDelete == s4qlpb.DeleteAction_DELETE_ACTION_UNSPECIFIED {
			return foreign("foreign key %v of its table %q has the action %q", id, t.name, s.ColumnText(2))
		}
		known := false
		for action, name := range updateActions {
			if name == s.ColumnText(4) {
				t.foreignKeys[n].onUpdate, known = action, true
			}
		}
		if !known {
			return foreign("foreign key %v of its table %q has the action %q for an update", id, t.name, s.ColumnText(4))
		}
		constraint := s.ColumnInt64(3)
		if constraint != 0 && constraint != 1 || constraint == 0 && len(t.foreignKeys[n].columns) > 1 {
			return foreign("foreign key %v of its table %q, of %v columns, has the table constraint %v", id, t.name, len(t.foreignKeys[n].columns), constraint)
		}
		t.foreignKeys[n].tableConstraint = constraint == 1
		n++
		return nil
	}, t.name); err != nil {
		return err
	}
	if n != len(t.foreignKeys) {
		return foreign("it records %v of the %v foreign keys of its table %q", n, len(t.foreignKeys), t.name)
	}
	return nil
}

// recordForeignKeys of the table t in the table s4ql_foreign_keys, in place of those that it records.
func (c *conn) recordForeignKeys(t *table) error {
	if err := c.exec("delete from main.s4ql_foreign_keys where child = ? collate nocase", t.name); err != nil {
		return err
	}
	for i, k := range t.foreignKeys {
		constraint := int64(0)
		if k.tableConstraint {
			constraint = 1
		}
		if err := c.exec("insert into main.s4ql_foreign_keys (child, id, parent, on_delete, on_update, table_constraint) values (?, ?, ?, ?, ?, ?)", t.name, int64(i), k.parent, deleteActions[k.onDelete], updateActions[k.onUpdate], constraint); err != nil {
			return err
		}
	}
	return nil
}

// reference to a table by a foreign key of its child.
type reference struct {
	child *table
	key   foreignKey
	// columns holds the positions of the parent columns in the parent, one for each child column.
	columns []int
}

// references to the table t, from the child that was created last to the first, and for one child in the reverse
// of [table.foreignKeys]. SQLite gives a new row of sqlite_schema the rowid after the largest one, so a table
// that is created later than another that still exists has the larger rowid. It reads them once for t, which the
// connection forgets when the schema changes.
func (c *conn) references(t *table) ([]reference, error) {
	if t.referenced {
		return t.references, nil
	}
	type found struct {
		child string
		id    int64
	}
	var all []found
	if err := c.query("select k.child, k.id from main.s4ql_foreign_keys as k left join main.sqlite_schema as s on s.type = 'table' and s.name = k.child collate nocase where k.parent = ? collate nocase order by s.rowid desc, k.id desc", func(s *sqlite.Stmt) error {
		all = append(all, found{child: s.ColumnText(0), id: s.ColumnInt64(1)})
		return nil
	}, t.name); err != nil {
		return nil, err
	}
	var references []reference
	for _, f := range all {
		child, err := c.lookUpWithoutIndexes(f.child)
		if err != nil {
			return nil, err
		}
		if child == nil || f.id < 0 || f.id >= int64(len(child.foreignKeys)) {
			return nil, foreign("it records foreign key %v of the table %q, which does not have it", f.id, f.child)
		}
		r := reference{child: child, key: child.foreignKeys[f.id]}
		for _, name := range r.key.parentColumns {
			position := t.position(name)
			if position < 0 {
				return nil, foreign("its table %q references the column %q of the table %q, which does not have it", child.name, name, t.name)
			}
			r.columns = append(r.columns, position)
		}
		references = append(references, r)
	}
	t.references, t.referenced = references, true
	return references, nil
}

// constrained reports whether the table has a foreign key or is the parent of one.
func (c *conn) constrained(t *table) (bool, error) {
	if len(t.foreignKeys) > 0 {
		return true, nil
	}
	references, err := c.references(t)
	return len(references) > 0, err
}

// resolveForeignKeys of the table t, which is to have the given keys: each parent is there, or is t, and
// has each parent column, with the type of its child column, and those columns are, in any order, the
// primary key or all the columns of a constraint of uniqueness or a unique index. It gives the parent and
// its columns the names that the parent has for them. Its error wraps [ErrInvalid].
func (c *conn) resolveForeignKeys(t *table, keys []foreignKey) error {
	for i := range keys {
		k := &keys[i]
		parent := t
		if fold(k.parent) != fold(t.name) {
			var err error
			if parent, err = c.lookUp(k.parent); err != nil {
				return err
			}
			if parent == nil {
				return invalidf("a foreign key of the table %q to the table %q, which does not exist", t.name, k.parent)
			}
		}
		k.parent = parent.name
		positions := make([]int, len(k.parentColumns))
		for j, name := range k.parentColumns {
			position := parent.position(name)
			if position < 0 {
				return invalidf("a foreign key of the table %q to the column %q of the table %q, which does not have it", t.name, name, parent.name)
			}
			if of := parent.columns[position].typ; affinity(of) != affinity(t.columns[k.columns[j]].typ) {
				return invalidf("a foreign key of the table %q from the column %q to the column %q of the table %q, which is of another type", t.name, t.columns[k.columns[j]].name, name, parent.name)
			}
			positions[j], k.parentColumns[j] = position, parent.columns[position].name
		}
		if len(parent.uniqueSets(positions, nil)) == 0 {
			return invalidf("a foreign key of the table %q to columns of the table %q that are not unique together", t.name, parent.name)
		}
	}
	return nil
}

// affinity is the type, with INT and INTEGER as one.
func affinity(typ s4qlpb.Type) s4qlpb.Type {
	if typ == s4qlpb.Type_TYPE_INT {
		return s4qlpb.Type_TYPE_INTEGER
	}
	return typ
}

// uniqueSets of the table that are the columns at positions, in any order: its primary key, its
// constraints of uniqueness, and its unique indexes but without.
func (t *table) uniqueSets(positions []int, without *index) [][]int {
	sets := append([][]int{t.key}, t.unique...)
	// The first indexes are those of the constraints.
	for _, ix := range t.indexes[min(len(t.unique), len(t.indexes)):] {
		if ix == without || !ix.unique {
			continue
		}
		var set []int
		for _, column := range ix.columns {
			set = append(set, column.Position)
		}
		sets = append(sets, set)
	}
	return slices.DeleteFunc(sets, func(set []int) bool {
		return len(set) != len(positions) || slices.ContainsFunc(set, func(p int) bool { return !slices.Contains(positions, p) })
	})
}

// errEnforcement is the error of a connection whose enforcement of foreign keys could not be switched,
// which stops the instance: see [DB.cacheError].
var errEnforcement = errors.New("the enforcement of foreign keys by the cache cannot be switched")

// enforce switches SQLite's enforcement of foreign keys on or off for the connection, which must be
// outside a transaction, where SQLite would ignore it without an error. So it reads the setting back.
func (c *conn) enforce(on bool) error {
	want := int64(0)
	if on {
		want = 1
	}
	if err := c.c.Exec(fmt.Sprint("pragma foreign_keys = ", want)); err != nil {
		return fmt.Errorf("%w: %w", errEnforcement, err)
	}
	got := int64(-1)
	if err := c.query("pragma foreign_keys", func(s *sqlite.Stmt) error {
		got = s.ColumnInt64(0)
		return nil
	}); err != nil {
		return fmt.Errorf("%w: %w", errEnforcement, err)
	}
	if got != want {
		return fmt.Errorf("%w: it is %v, not %v", errEnforcement, got, want)
	}
	return nil
}

// Reference to a table, the parent, by a foreign key of a table, its child.
type Reference struct {
	// Child is the name of the child.
	Child string
	// Columns holds the positions of the child columns in the child, in the order of the key, and Parent
	// those of the parent columns in the parent, one for each of Columns.
	Columns, Parent []int
	// OnDelete says what a delete of a row of the parent does to the rows of the child that have its
	// values.
	OnDelete s4qlpb.DeleteAction
	// OnUpdate says what an update of the parent columns of a row of the parent does to them.
	OnUpdate s4qlpb.UpdateAction
}

// References to the table with the given name, in SQLite's order, which is the same on every instance: from the
// child that was created last to the first, and for one child first the keys that were written after its columns,
// the last declared first, and then those that were written with a column, from its last column to its first. It
// fails with an error that wraps [ErrNoTable] if there is no such table.
func (tx *Tx) References(ctx context.Context, name string) ([]Reference, error) {
	const operation = "references"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return nil, err
	}
	found, err := tx.c.references(t)
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	references := make([]Reference, len(found))
	for i, r := range found {
		references[i] = Reference{Child: r.child.name, Columns: slices.Clone(r.key.columns), Parent: slices.Clone(r.columns), OnDelete: r.key.onDelete, OnUpdate: r.key.onUpdate}
	}
	return references, nil
}

// Children of the reference r that have the given values in the child columns, one row after another. The
// table can change between two rows, since no cursor is open then. But the transaction must not end or be
// rolled back to a savepoint in between, and a savepoint set in between must not outlast the sequence, since
// a rollback to it would bring the [KeySet] back. Each row must be gone, or have the values no more, before
// the next is asked for, and a row that lost the values earlier is left out. The rows come in the order of an
// index of the child, or its primary key, that finds them alone, as [table.leadsWith] says, and in the order
// of the primary key where there is none. The values are one for each column, and one that is NULL has no
// child. Each row counts as read. The sequence ends with an error that wraps [ErrNoTable] if there is
// no such table, with one that wraps [ErrInvalid] for columns or values that the table does not have, and
// where an index gives a row twice, and with the error of ctx once ctx has ended.
//
// Without such an index, a search for each row could read all the rows before it again. So the primary keys
// of the children are read once, into a [KeySet], and then each row by its key.
func (tx *Tx) Children(ctx context.Context, r Reference, of []*s4qlpb.Value) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		t, row, err := tx.child(ctx, r, of, nil)
		more := true
		switch {
		case err != nil || row == nil:
		case t.leadsWith(r.Columns) != "":
			for err == nil && row != nil {
				tx.read++
				if more = yield(row, nil); !more {
					return
				}
				last := row
				_, row, err = tx.child(ctx, r, of, nil)
				if row != nil && slices.EqualFunc(t.keyOf(row), t.keyOf(last), func(a, b *s4qlpb.Value) bool { return proto.Equal(a, b) }) {
					err = invalidf("a child in the table %q that is left as it was", t.name)
				}
			}
		default:
			err = tx.Keys(ctx, r.Child, func(k *KeySet) error {
				if err := k.addChildren(ctx, r.Columns, of); err != nil {
					return err
				}
				for key, err := range k.All(ctx) {
					if err != nil {
						return err
					}
					_, row, err := tx.child(ctx, r, of, key)
					if err != nil {
						return err
					}
					if row == nil {
						continue
					}
					tx.read++
					if more = yield(row, nil); !more {
						return nil
					}
				}
				return nil
			})
		}
		// The sequence cannot give an error of the drop of the set after its end.
		if err := cmp.Or(err, ctx.Err()); err != nil && more {
			yield(nil, err)
		}
	}
}

// ChildKeys runs f, as [Tx.Keys] does, with the set of the primary keys of the children of the reference r that
// have the given values in the child columns. It does not run f if there is none. The values are as for
// [Tx.Children], but f gets no rows, and the set stays as it was made, also where a row gets the
// values or another key, or goes, while f runs. The set costs a temporary table, so [Tx.Children] is for rows
// that each change ends as children.
func (tx *Tx) ChildKeys(ctx context.Context, r Reference, of []*s4qlpb.Value, f func(*KeySet) error) error {
	if _, row, err := tx.child(ctx, r, of, nil); err != nil || row == nil {
		return err
	}
	return tx.Keys(ctx, r.Child, func(k *KeySet) error {
		if err := k.addChildren(ctx, r.Columns, of); err != nil {
			return err
		}
		return f(k)
	})
}

// child of [Tx.Children]: the table of the children, and a row that has the values, or the one with the
// primary key at if it has them, or nil if there is none.
func (tx *Tx) child(ctx context.Context, r Reference, of, at []*s4qlpb.Value) (*table, []*s4qlpb.Value, error) {
	const operation = "child"
	if err := tx.check(ctx, operation); err != nil {
		return nil, nil, err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, r.Child)
	if err != nil {
		return nil, nil, err
	}
	if len(r.Columns) == 0 || len(of) != len(r.Columns) || slices.ContainsFunc(r.Columns, func(p int) bool { return p < 0 || p >= len(t.columns) }) {
		return nil, nil, invalidf("the children in the table %q of %v values of the columns %v", t.name, len(of), r.Columns)
	}
	for i, v := range of {
		if v.HasNull() {
			return t, nil, nil
		}
		if err := t.checkValue(r.Columns[i], v, tx.c.limit); err != nil {
			return nil, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var row []*s4qlpb.Value
	if err := tx.c.queryContext(ctx, t.childSQL(r.Columns, at != nil), func(s *sqlite.Stmt) error {
		var err error
		row, err = readRow(s, 0, len(t.columns))
		return err
	}, values(slices.Concat(of, at))...); err != nil {
		ok, err := tx.c.harmless(ctx, tx.open(), err)
		if ok {
			return nil, nil, err
		}
		return nil, nil, tx.fail(ctx, operation, err)
	}
	return t, row, nil
}

// emptyBeforeDrop deletes the rows of the table t, which the foreign keys references, all of its own,
// reference, before [Tx.DropTable] drops it. SQLite would delete them itself in the drop, to count the broken
// keys, and for each row look for its children: in the whole table where no index finds them, and in one step,
// which no context ends. So each such key gets an index first, and the rows go a few at a time. It stops with
// the error of ctx once ctx has ended, and then the transaction is as it was.
func (tx *Tx) emptyBeforeDrop(ctx context.Context, operation string, t *table, references []reference) error {
	const savepoint = "s4ql_empty_table"
	if err := tx.c.c.Exec("savepoint " + savepoint); err != nil {
		return tx.fail(ctx, operation, err)
	}
	for i, r := range references {
		if t.leadsWith(r.key.columns) != "" {
			continue
		}
		// The index goes with the table, or with the savepoint.
		if err := tx.c.changeSchema(fmt.Sprint("create index main.s4ql_children_", i, " on ", quote(t.name), " (", t.columnList(r.key.columns), ")")); err != nil {
			return tx.fail(ctx, operation, err)
		}
	}
	key := t.columnList(t.key)
	some := fmt.Sprint("delete from main.", quote(t.name), " where (", key, ") in (select ", key, " from main.", quote(t.name), " limit 100) returning 1")
	for {
		if err := ctx.Err(); err != nil {
			// The schema of the cache changes back, so nothing that was looked up or prepared stays.
			tx.c.forget()
			if err := tx.c.c.Exec("rollback to " + savepoint); err != nil {
				return tx.fail(ctx, operation, err)
			}
			if err := tx.c.c.Exec("release " + savepoint); err != nil {
				return tx.fail(ctx, operation, err)
			}
			return err
		}
		n, err := tx.c.count(some)
		if err != nil {
			return tx.fail(ctx, operation, err)
		}
		if n == 0 {
			break
		}
	}
	return tx.fail(ctx, operation, tx.c.c.Exec("release "+savepoint))
}

// addChildren adds the primary keys of the rows of the table that have the values of, none of them NULL, in
// the columns at positions. It stops with the error of ctx once ctx has ended: the read of the table is a
// statement of its own, since SQLite would roll the transaction back with a write that it stops.
func (k *KeySet) addChildren(ctx context.Context, positions []int, of []*s4qlpb.Value) error {
	const operation = "add children"
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	key := make([]string, len(k.t.key))
	for i, position := range k.t.key {
		key[i] = "t." + quote(k.t.columns[position].name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.c.queryContext(ctx, fmt.Sprint("select ", strings.Join(key, ", "), " from main.", quote(k.t.name), " as t", k.t.leadsWith(positions), " where ", k.t.equals(positions)), func(s *sqlite.Stmt) error {
		row, err := readRow(s, 0, len(key))
		if err != nil {
			return err
		}
		return tx.c.exec(k.add+tx.c.rowSQL(row), values(row)...)
	}, values(of)...); err != nil {
		ok, err := tx.c.harmless(ctx, tx.open(), err)
		if ok {
			return err
		}
		return tx.fail(ctx, operation, err)
	}
	return nil
}

// leadsWith gives the clause of FROM by which SQLite finds the rows with values in the columns at positions,
// in any order, and reads no other row: that of the primary key of the table or of one of its indexes whose
// first columns they are, or which is unique and has no other column. The columns of an index go on with
// those of the primary key that it does not have. It gives "" if there is none.
func (t *table) leadsWith(positions []int) string {
	// unique is the number of the first columns of the key that are unique, or 0.
	leads := func(key []KeyColumn, unique int) bool {
		n := slices.IndexFunc(key, func(c KeyColumn) bool { return !slices.Contains(positions, c.Position) })
		if n < 0 {
			n = len(key)
		}
		return n == len(positions) || unique > 0 && n >= unique
	}
	if leads(t.scanKey(nil, bugs{}), len(t.key)) {
		return " indexed by " + quote(t.primary)
	}
	for _, ix := range t.indexes {
		unique := 0
		if ix.unique {
			unique = len(ix.columns)
		}
		if leads(t.scanKey(ix, bugs{}), unique) {
			return " indexed by " + quote(ix.name)
		}
	}
	return ""
}

// childSQL is the statement of [Tx.child] for the child columns at positions, whose values are its first
// parameters, and if at for the row with the primary key that the parameters after them hold. It names the
// index, since SQLite can choose another that has some of the columns, and read its rows again for each child.
func (t *table) childSQL(positions []int, at bool) string {
	by := t.leadsWith(positions)
	if at {
		by, positions = " indexed by "+quote(t.primary), slices.Concat(positions, t.key)
	}
	return fmt.Sprint("select * from main.", quote(t.name), " as t", by, " where ", t.equals(positions), " limit 1")
}

// equals is the condition on the table as t that its columns at positions have the values of the parameters,
// in their order.
func (t *table) equals(positions []int) string {
	conditions := make([]string, len(positions))
	for i, position := range positions {
		conditions[i] = fmt.Sprint("t.", quote(t.columns[position].name), " = ?", i+1)
	}
	return strings.Join(conditions, " and ")
}

// ForeignKeysBroken reports whether the changes of the transaction have left a row of a table without the
// row of another that its foreign key references. [Tx.Commit] refuses such a transaction, so a caller
// takes back what broke a key, with [Tx.RollbackTo], or mends it. It reads a counter of SQLite, and no
// table. It fails as the calls that change the transaction do.
func (tx *Tx) ForeignKeysBroken(ctx context.Context) (bool, error) {
	if err := tx.check(ctx, "foreign keys"); err != nil {
		return false, err
	}
	defer tx.leave(ctx)
	return tx.c.c.BrokenForeignKeys(), nil
}
