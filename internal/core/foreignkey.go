package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// The foreign keys of the database. The cache declares each one to SQLite, deferred and without an
// action, and keeps its action in the table s4ql_foreign_keys: SQLite then counts the rows that a write
// leaves without a parent, which [Tx.ForeignKeysBroken] reads, and changes no row of its own, so that
// every change of a row goes through a call of the transaction and into its commit object. [Tx.Commit]
// refuses to leave a row without its parent. [Tx.References] and [Tx.NextChild] give what a caller needs to
// run the actions.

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
}

// foreignKeyTableSQL is the statement that makes the table s4ql_foreign_keys, which holds the action of
// each foreign key of the database: a key is found by the name of its child and its number in
// [table.foreignKeys], from 0. The parent finds the keys that reference it.
const foreignKeyTableSQL = `create table main.s4ql_foreign_keys (
			child text not null,
			id integer not null,
			parent text not null,
			on_delete text not null,
			primary key (child, id)
		) strict, without rowid`

// deleteActions are the actions of a foreign key as the table s4ql_foreign_keys holds them.
var deleteActions = map[s4qlpb.DeleteAction]string{
	s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION: "no action",
	s4qlpb.DeleteAction_DELETE_ACTION_CASCADE:   "cascade",
	s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL:  "set null",
}

// newForeignKeys from the data of the keys of a create table, in the order in which the cache declares
// them: those of one column, in the order of their columns, and then the others.
func newForeignKeys(keys []*s4qlpb.ForeignKey) []foreignKey {
	var made []foreignKey
	for _, k := range keys {
		columns := make([]int, len(k.GetColumns()))
		for i, position := range k.GetColumns() {
			columns[i] = int(position)
		}
		made = append(made, foreignKey{columns: columns, parent: k.GetParent(), parentColumns: slices.Clone(k.GetParentColumns()), onDelete: k.GetOnDelete()})
	}
	slices.SortStableFunc(made, func(a, b foreignKey) int {
		switch single := len(a.columns) == 1; {
		case single && len(b.columns) == 1:
			return a.columns[0] - b.columns[0]
		case single:
			return -1
		case len(b.columns) == 1:
			return 1
		}
		return 0
	})
	return made
}

// data of the key, as a commit object holds it: without the child columns for a key of an added column.
func (k foreignKey) data(added bool) *s4qlpb.ForeignKey {
	data := s4qlpb.ForeignKey_builder{Parent: new(k.parent), ParentColumns: slices.Clone(k.parentColumns), OnDelete: new(k.onDelete)}
	if !added {
		for _, position := range k.columns {
			data.Columns = append(data.Columns, uint32(position))
		}
	}
	return data.Build()
}

// referencesSQL is what the cache declares of the key after its child columns, with its action if acts,
// which only a planted bug sets.
func (k foreignKey) referencesSQL(acts bool) string {
	names := make([]string, len(k.parentColumns))
	for i, name := range k.parentColumns {
		names[i] = quote(name)
	}
	action := ""
	if acts {
		// The planted bug.
		action = " on delete " + deleteActions[k.onDelete]
	}
	return fmt.Sprint(" references ", quote(k.parent), " (", strings.Join(names, ", "), ")", action, " deferrable initially deferred")
}

// keysOf the column at position: the foreign keys of that column alone, in their order, which the cache
// declares with the column.
func (t *table) keysOf(position int) []foreignKey {
	var keys []foreignKey
	for _, k := range t.foreignKeys {
		if len(k.columns) == 1 && k.columns[0] == position {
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

// loadActions reads the actions of the foreign keys of the table t, which are read, from the table
// s4ql_foreign_keys, which must hold one for each.
func (c *conn) loadActions(t *table) error {
	n := 0
	if err := c.readSchema("select id, parent, on_delete from main.s4ql_foreign_keys where child = ? collate nocase order by id", func(s *sqlite.Stmt) error {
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
		if err := c.exec("insert into main.s4ql_foreign_keys (child, id, parent, on_delete) values (?, ?, ?, ?)", t.name, int64(i), k.parent, deleteActions[k.onDelete]); err != nil {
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

// references to the table t, in the order of the folded names of their children, as bytes, and then in the
// reverse of [table.foreignKeys], in which SQLite acts on the keys of one child. It reads them once for t, which the connection forgets when the schema changes.
func (c *conn) references(t *table) ([]reference, error) {
	if t.referenced {
		return t.references, nil
	}
	type found struct {
		child string
		id    int64
	}
	var all []found
	if err := c.query("select child, id from main.s4ql_foreign_keys where parent = ? collate nocase order by id desc", func(s *sqlite.Stmt) error {
		all = append(all, found{child: s.ColumnText(0), id: s.ColumnInt64(1)})
		return nil
	}, t.name); err != nil {
		return nil, err
	}
	slices.SortStableFunc(all, func(a, b found) int { return strings.Compare(fold(a.child), fold(b.child)) })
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
}

// References to the table with the given name, in an order that is the same on every instance: that of the
// names of the children, as bytes, without regard to the case of their ASCII letters, and for one child
// first the keys of several columns, the last declared first, and then those of one column, from its last
// column to its first. It fails with an error that wraps [ErrNoTable] if there is no such table.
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
		references[i] = Reference{Child: r.child.name, Columns: slices.Clone(r.key.columns), Parent: slices.Clone(r.columns), OnDelete: r.key.onDelete}
	}
	return references, nil
}

// NextChild is a row of the child of the reference r that has the given values in the child columns, or nil
// if there is none. The caller changes each row that it gets so that it has the values no more, and gives its
// primary key as after with the next call, nil with the first. The table can change in other ways between two
// calls: a call leaves no cursor open. The rows come in the order of an index of the child, or its primary
// key, whose first columns are the child columns, and in the order of the primary key where there is none.
// The values are one for each column, and one that is NULL has no child. It counts the row as read. It fails
// with an error that wraps [ErrNoTable] if there is no such table, and with [ErrInvalid] for columns, values,
// or a key that the table does not have, and for a row after that still has the values. Without such an index,
// it reads the rows between two children, and stops with the error of ctx once ctx has ended.
func (tx *Tx) NextChild(ctx context.Context, r Reference, of, after []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	const operation = "next child"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, r.Child)
	if err != nil {
		return nil, err
	}
	if len(r.Columns) == 0 || len(of) != len(r.Columns) || slices.ContainsFunc(r.Columns, func(p int) bool { return p < 0 || p >= len(t.columns) }) {
		return nil, invalidf("the children in the table %q of %v values of the columns %v", t.name, len(of), r.Columns)
	}
	if after != nil {
		if err := t.checkKey(after, tx.c.limit); err != nil {
			return nil, err
		}
	}
	for i, v := range of {
		if v.HasNull() {
			return nil, nil
		}
		if err := t.checkValue(r.Columns[i], v, tx.c.limit); err != nil {
			return nil, err
		}
	}
	args := values(of)
	if after != nil && !t.leadsWith(r.Columns) {
		args = append(args, values(after)...)
	}
	// SQLite sorts the rows where no index on the child columns has them in the order of a key of more
	// than maxOrderedTerms columns, as conn.unlimited says.
	var row []*s4qlpb.Value
	if err := tx.c.unlimited(func() error {
		return tx.c.queryContext(ctx, t.childSQL(r.Columns, after != nil), func(s *sqlite.Stmt) error {
			var err error
			row, err = readRow(s, 0, len(t.columns))
			return err
		}, args...)
	}); err != nil {
		ok, err := tx.c.harmless(ctx, tx.open(), err)
		if ok {
			return nil, err
		}
		return nil, tx.fail(ctx, operation, err)
	}
	if row == nil {
		return nil, nil
	}
	if after != nil && slices.EqualFunc(t.keyOf(row), after, func(a, b *s4qlpb.Value) bool { return proto.Equal(a, b) }) {
		return nil, invalidf("a child in the table %q that its caller left as it was", t.name)
	}
	tx.read++
	return row, nil
}

// leadsWith reports whether the first columns of the primary key of the table or of one of its indexes are
// the columns at positions, in any order.
func (t *table) leadsWith(positions []int) bool {
	leads := func(key []KeyColumn) bool {
		return len(key) >= len(positions) && !slices.ContainsFunc(key[:len(positions)], func(c KeyColumn) bool { return !slices.Contains(positions, c.Position) })
	}
	key := make([]KeyColumn, len(t.key))
	for i, position := range t.key {
		key[i] = KeyColumn{Position: position}
	}
	return leads(key) || slices.ContainsFunc(t.indexes, func(ix *index) bool { return leads(ix.columns) })
}

// childSQL is the statement of [Tx.NextChild] for the child columns at positions, whose values are its first
// parameters, for a row after another if after. Where an index finds the rows, the first is the next, since
// the last has the values no more, and an order would make SQLite sort all of them for each. Otherwise it
// goes on behind the primary key of the last, which the parameters after the values hold.
func (t *table) childSQL(positions []int, after bool) string {
	conditions := make([]string, len(positions))
	for i, position := range positions {
		conditions[i] = fmt.Sprint("t.", quote(t.columns[position].name), " = ?", i+1)
	}
	order := ""
	if !t.leadsWith(positions) {
		key, marks := make([]string, len(t.key)), make([]string, len(t.key))
		for i, position := range t.key {
			key[i], marks[i] = "t."+quote(t.columns[position].name), fmt.Sprint("?", len(positions)+i+1)
		}
		if after {
			conditions = append(conditions, fmt.Sprint("(", strings.Join(key, ", "), ") > (", strings.Join(marks, ", "), ")"))
		}
		order = " order by " + strings.Join(key, ", ")
	}
	return fmt.Sprint("select * from main.", quote(t.name), " as t where ", strings.Join(conditions, " and "), order, " limit 1")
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
