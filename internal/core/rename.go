package core

import (
	"context"
	"errors"
	"fmt"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// renameColumn at position of the table t in the cache to name, which no other column of t has. SQLite
// changes no row for it. It writes the name into the statements that it keeps for the table, for its
// indexes, and for each table with a foreign key to the column, in double quotes as the core writes every
// name, so that each is what [table.createSQL] or [table.createIndexSQL] writes for the renamed column.
// [conn.renamed] checks that, and gives the table by its new form.
//
// It fails with an error that wraps [ErrInvalid] and [ErrTooLongForCache] as [conn.tooLongForSchema] says,
// after it has changed the cache.
func (c *conn) renameColumn(t *table, position int, name string) (*table, error) {
	if err := c.rename(fmt.Sprint("alter table main.", quote(t.name), " rename column ", quote(t.columns[position].name), " to ", quote(name))); err != nil {
		return nil, err
	}
	return c.renamed(t.name)
}

// renameTable t in the cache to name, which no table and no index has, as [conn.renameColumn] renames a
// column. SQLite writes the name into the statements of the indexes of the table and of each table that
// references it, also while it does not enforce the foreign keys, and gives the indexes of its constraints
// their new names. The record of the foreign keys follows here.
func (c *conn) renameTable(t *table, name string) (*table, error) {
	if c.bugs.renameLegacy {
		// The planted bug.
		if err := c.exec("pragma legacy_alter_table = on"); err != nil {
			return nil, err
		}
	}
	if err := c.rename(fmt.Sprint("alter table main.", quote(t.name), " rename to ", quote(name))); err != nil {
		return nil, err
	}
	for _, column := range []string{"child", "parent"} {
		if column == "parent" && c.bugs.parentKept {
			// The planted bug.
			continue
		}
		if err := c.exec(fmt.Sprint("update main.s4ql_foreign_keys set ", column, " = ? where ", column, " = ? collate nocase"), name, t.name); err != nil {
			return nil, err
		}
	}
	return c.renamed(name)
}

// rename by the statement sql, and check that the schema is not too long then. A row of the record of the
// foreign keys is shorter than that of its table in the schema, which has the same names.
func (c *conn) rename(sql string) error {
	if err := c.changeSchema(sql); err != nil {
		return err
	}
	return c.tooLongForSchema()
}

// renamed is the table of the given name, after it or one of its columns was renamed, read again with its
// indexes and with each table that references it, which checks the statement that SQLite now keeps for each
// of them.
func (c *conn) renamed(name string) (*table, error) {
	t, err := c.lookUp(name)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, fmt.Errorf("%w: its table %q is gone after a rename", ErrCacheVersion, name)
	}
	if _, err := c.references(t); err != nil {
		return nil, err
	}
	return t, nil
}

// tooLongForSchema fails with an error that wraps [ErrInvalid] and [ErrTooLongForCache] if the schema of the
// cache holds a table or an index whose row in sqlite_schema may be longer than the length limit. Under
// that limit, which [conn.changeSchema] lifts, SQLite writes the row of every table again for a rename and
// refuses a longer one, and a connection cannot read a schema that holds a longer statement. A row is the
// statement, `table` or `index`, two names, and the number of a page, which with their header are at most
// 24 bytes and the names.
func (c *conn) tooLongForSchema() error {
	var found error
	if err := c.queryUnlimited("select type, name, octet_length(sql) + octet_length(name) + octet_length(tbl_name) + 24 as n from main.sqlite_schema where n > ? limit 1", func(s *sqlite.Stmt) error {
		found = fmt.Errorf("%w: %w: the %v %q, whose row in the schema of the cache is %v bytes, where the limit is %v", ErrInvalid, ErrTooLongForCache, s.ColumnText(0), s.ColumnText(1), s.ColumnInt64(2), c.limit)
		return nil
	}, int64(c.limit)); err != nil {
		return err
	}
	return found
}

// RenameColumn of a table. Whatever names the column follows: the primary key, the constraints, the indexes,
// and the foreign keys of the table, and the foreign keys that reference the column. No row changes. A
// rename of a column to the name that it has does nothing, and one to another case of its letters is a
// rename as any other.
//
// It fails with the first of these: an error that wraps [ErrNoTable] if there is no such table,
// [ErrInvalid] for a position that the table does not have or a name that a column cannot have,
// [ErrColumnExists] if another column of the table has the name, compared as SQLite compares names, and
// [ErrInvalid] and [ErrTooLongForCache] if a statement of the cache that names the column would be too long
// for the length limit. After each of these the transaction goes on without the rename.
func (tx *Tx) RenameColumn(ctx context.Context, rc *s4qlpb.RenameColumn) error {
	const operation = "rename column"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, rc.GetTable())
	if err != nil {
		return err
	}
	rc = s4qlpb.RenameColumn_builder{Table: new(t.name), Column: columnOf(rc), Name: new(rc.GetName())}.Build()
	if err := format.CheckRenameColumn(rc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if rc.GetColumn() >= uint32(len(t.columns)) {
		return invalidf("a rename of column %v of the table %q, which has %v columns", rc.GetColumn(), t.name, len(t.columns))
	}
	position := int(rc.GetColumn())
	if at := t.position(rc.GetName()); at >= 0 && at != position {
		return fmt.Errorf("%w: %q", ErrColumnExists, t.columns[at].name)
	}
	if t.columns[position].name == rc.GetName() {
		return nil
	}
	if err := tx.rename(ctx, operation, func() error {
		_, err := tx.c.renameColumn(t, position, rc.GetName())
		return err
	}); err != nil {
		return err
	}
	tx.changedSchema(tx.changed(t.name), s4qlpb.Change_builder{RenameColumn: rc}.Build())
	return nil
}

// columnOf the rename rc, or nil if it says none.
func columnOf(rc *s4qlpb.RenameColumn) *uint32 {
	if !rc.HasColumn() {
		return nil
	}
	return new(rc.GetColumn())
}

// RenameTable to a name that no table and no index has. Its rows, its columns, and its indexes stay, and
// the foreign keys that reference it follow, its own among them.
//
// It fails with the first of these: an error that wraps [ErrNoTable] if there is no such table,
// [ErrInvalid] and [ErrTooLongForCache] for a name that is longer than the length limit, [ErrTableExists]
// if a table has the new name, also the table itself in another case of the letters, and [ErrIndexExists]
// if an index has it, compared as SQLite compares names, [ErrReservedName] for a name that starts with
// "s4ql_" or "sqlite_", [ErrInvalid] for a name that a table cannot have, and [ErrInvalid] and
// [ErrTooLongForCache] if a statement of the cache that names the table would be too long for the length
// limit. After each of these the transaction goes on without the rename.
func (tx *Tx) RenameTable(ctx context.Context, rt *s4qlpb.RenameTable) error {
	const operation = "rename table"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, rt.GetTable())
	if err != nil {
		return err
	}
	name := rt.GetName()
	if len(name) > tx.c.limit {
		return fmt.Errorf("%w: %w: a table name of %v bytes, where the limit is %v", ErrInvalid, ErrTooLongForCache, len(name), tx.c.limit)
	}
	if err := tx.unused(ctx, operation, name); err != nil {
		return err
	}
	if reserved(name) {
		return fmt.Errorf("%w: %q", ErrReservedName, name)
	}
	rt = s4qlpb.RenameTable_builder{Table: new(t.name), Name: new(name)}.Build()
	if err := format.CheckRenameTable(rt); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := tx.rename(ctx, operation, func() error {
		_, err := tx.c.renameTable(t, name)
		return err
	}); err != nil {
		return err
	}
	e := tx.changed(t.name)
	tx.changedSchema(e, s4qlpb.Change_builder{RenameTable: rt}.Build())
	if tx.d.bugs.renamedEntryKept {
		// The planted bug.
		return nil
	}
	delete(tx.tables, e.folded)
	e.folded = fold(name)
	tx.tables[e.folded] = e
	return nil
}

// rename runs f, which renames a table or a column in the cache, in a savepoint of its own, so that the
// transaction is as it was after a refusal that wraps [ErrTooLongForCache].
func (tx *Tx) rename(ctx context.Context, operation string, f func() error) error {
	const savepoint = "s4ql_rename"
	if err := tx.c.c.Exec("savepoint " + savepoint); err != nil {
		return tx.fail(ctx, operation, err)
	}
	refused := f()
	if refused != nil && !errors.Is(refused, ErrTooLongForCache) {
		return tx.fail(ctx, operation, refused)
	}
	if refused != nil {
		// The schema of the cache changes back, so nothing that was looked up or prepared stays.
		tx.c.forget()
		if err := tx.c.c.Exec("rollback to " + savepoint); err != nil {
			return tx.fail(ctx, operation, err)
		}
	}
	if err := tx.c.c.Exec("release " + savepoint); err != nil {
		return tx.fail(ctx, operation, err)
	}
	return refused
}

// applyRenameColumn to the cache, for [apply].
func applyRenameColumn(c *conn, rc *s4qlpb.RenameColumn) (int, error) {
	t, err := existingTable(c, rc.GetTable(), "renames a column of")
	if err != nil {
		return 0, err
	}
	if rc.GetColumn() >= uint32(len(t.columns)) {
		return 0, brokenf("it renames column %v of the table %q, which has %v columns", rc.GetColumn(), t.name, len(t.columns))
	}
	position := int(rc.GetColumn())
	if at := t.position(rc.GetName()); at >= 0 && at != position {
		return 0, brokenf("it renames the column %q of the table %q to %q, and the table has the column %q", t.columns[position].name, t.name, rc.GetName(), t.columns[at].name)
	}
	_, err = c.renameColumn(t, position, rc.GetName())
	return 1, err
}

// applyRenameTable to the cache, for [apply].
func applyRenameTable(c *conn, rt *s4qlpb.RenameTable) (int, error) {
	t, err := existingTable(c, rt.GetTable(), "renames")
	if err != nil {
		return 0, err
	}
	name := rt.GetName()
	if reserved(name) {
		return 0, brokenf("it renames the table %q to %q, which is reserved", t.name, name)
	}
	existing, err := c.lookUp(name)
	if err != nil {
		return 0, err
	}
	if existing != nil {
		return 0, brokenf("it renames the table %q to %q, and the table %q exists", t.name, name, existing.name)
	}
	_, ix, err := c.lookUpIndex(name)
	if err != nil {
		return 0, err
	}
	if ix != nil {
		return 0, brokenf("it renames the table %q to %q, and the index %q exists", t.name, name, ix.name)
	}
	_, err = c.renameTable(t, name)
	return 1, err
}
