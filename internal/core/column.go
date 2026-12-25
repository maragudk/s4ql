package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// maxColumns is SQLite's default limit for the number of columns of a table.
const maxColumns = 2000

// needsNoRows reports whether only a table without rows takes the column when it is added, because
// it does not say what an older row holds there: a column that does not take NULL and has no
// default, or DEFAULT NULL, and a column whose default is an operation or a call, which is computed
// for each row that leaves the column out. SQLite refuses each on a table with rows. Every other
// column gives the older rows a value that is fixed with it: its literal, or NULL.
func (c column) needsNoRows() bool {
	if c.dflt == nil || c.dflt.GetLiteral().HasNull() {
		return !c.nullable
	}
	return !c.dflt.HasLiteral()
}

// position of the column with the given name in the table, compared as SQLite compares names, or -1.
func (t *table) position(name string) int {
	folded := fold(name)
	return slices.IndexFunc(t.columns, func(c column) bool { return fold(c.name) == folded })
}

// addColumn col to the table t in the cache, after its last column, with the given foreign keys of that
// column alone. SQLite changes no row for it: it
// reads a row that ends before the column as its default, which is a literal if the table has a
// row, so no such row ever needs a default that SQLite cannot compute. The caller has checked that
// the table has no column of the name, and that col does not need an empty table that t is not.
//
// SQLite puts the text of the column into the statement that it keeps for the table after the last
// column, before the constraints of the table, so the statement is what [table.createSQL] writes
// for a table that was created with the column. addColumn looks the table up again, which checks
// that, and gives the table with the column.
//
// It fails with an error that wraps [ErrInvalid] and [ErrTooLongForCache] for a table whose statement
// with the column is so long that SQLite refuses it under the length limit.
//
// Since the table is strict, SQLite then checks every row of it with `pragma quick_check`, so each
// addition reads the whole table once, also at replay. SQLite gives no error for a read that fails
// there. The step fails for it all the same, as [sqlite.Stmt.Step] says, so the instance stops.
func (c *conn) addColumn(t *table, col column, keys []foreignKey) (*table, error) {
	with := &table{name: t.name, columns: append(slices.Clone(t.columns), col), key: t.key, inKey: append(slices.Clone(t.inKey), false), unique: t.unique, uniqueBefore: t.uniqueBefore}
	// The keys of the column come after those of every other column, and before those of several.
	single := 0
	for single < len(t.foreignKeys) && len(t.foreignKeys[single].columns) == 1 {
		single++
	}
	with.foreignKeys = slices.Concat(t.foreignKeys[:single], keys, t.foreignKeys[single:])
	sql, err := with.createSQL(c.bugs.cacheActs)
	if err != nil {
		return nil, err
	}
	// Under the length limit, which [conn.changeSchema] lifts, SQLite refuses the row of sqlite_schema
	// that it writes the statement into, beside `table`, the name twice, and the number of a page, if
	// that is longer. The rest of the row is at most 24 bytes and the names.
	if row := len(sql) - len("main.") + 2*len(t.name) + 24; row > c.limit {
		return nil, fmt.Errorf("%w: %w: a table whose statement in the cache is %v bytes with the column, in a row of %v, where the limit is %v", ErrInvalid, ErrTooLongForCache, len(sql)-len("main."), row, c.limit)
	}
	var b strings.Builder
	b.WriteString("alter table main.")
	b.WriteString(quote(t.name))
	b.WriteString(" add column ")
	if err := col.declare(&b, false, false, keys, c.bugs.cacheActs); err != nil {
		return nil, err
	}
	if err := c.changeSchema(b.String()); err != nil {
		return nil, err
	}
	if len(keys) > 0 {
		// The numbers of the keys of several columns change.
		if err := c.recordForeignKeys(with); err != nil {
			return nil, err
		}
	}
	if c.bugs.addedNull && col.nullable {
		// The planted bug.
		if err := c.exec(fmt.Sprint("update main.", quote(t.name), " set ", quote(col.name), " = null")); err != nil {
			return nil, err
		}
	}
	if c.bugs.dropKept {
		// The planted bug.
		if err := c.restoreKept(t, col); err != nil {
			return nil, err
		}
	}
	added, err := c.lookUp(t.name)
	if err != nil {
		return nil, err
	}
	if added == nil {
		return nil, fmt.Errorf("%w: its table %q is gone after a column was added to it", ErrCacheVersion, t.name)
	}
	return added, nil
}

// holder of the column at position, which keeps it in the table, or "" for a column that can be dropped:
// the primary key, a constraint of uniqueness, a foreign key that was not written with the column alone, or
// an index. The table has its indexes, as [conn.lookUp] gives it.
func (t *table) holder(position int) string {
	if t.inKey[position] {
		return "the primary key"
	}
	if slices.ContainsFunc(t.unique, func(columns []int) bool { return slices.Contains(columns, position) }) {
		return "a constraint of uniqueness"
	}
	if slices.ContainsFunc(t.foreignKeys, func(k foreignKey) bool { return k.tableConstraint && slices.Contains(k.columns, position) }) {
		return "a foreign key of the table"
	}
	for _, ix := range t.indexes {
		if slices.ContainsFunc(ix.columns, func(c KeyColumn) bool { return c.Position == position }) {
			return fmt.Sprintf("the index %q", ix.name)
		}
	}
	return ""
}

// without the column at position, which nothing holds: the table with its other columns, whose positions
// after it are one less everywhere, and without the foreign keys of the column.
func (t *table) without(position int) *table {
	shift := func(positions []int) []int {
		shifted := slices.Clone(positions)
		for i, p := range shifted {
			if p > position {
				shifted[i]--
			}
		}
		return shifted
	}
	left := &table{name: t.name, columns: slices.Delete(slices.Clone(t.columns), position, position+1), key: shift(t.key), inKey: slices.Delete(slices.Clone(t.inKey), position, position+1), uniqueBefore: t.uniqueBefore}
	for _, columns := range t.unique {
		left.unique = append(left.unique, shift(columns))
	}
	for _, k := range t.foreignKeys {
		if slices.Contains(k.columns, position) {
			continue
		}
		k.columns = shift(k.columns)
		left.foreignKeys = append(left.foreignKeys, k)
	}
	return left
}

// dropColumn at position from the table t in the cache, with its values and the foreign keys that were
// written with it. The caller has checked that nothing holds it, as [table.holder] says.
//
// SQLite takes the column out of the statement that it keeps for the table, and writes every row again
// without its value, and with a value for every other column: a row that ended before an added column
// then holds the default that it had there. So the row can be too long where it was not. SQLite refuses
// that as too big under the length limit, and under its largest limit for a replay, where such a row is
// one that a later change of the commit object deletes or writes again: the transaction that dropped the
// column had no such row. dropColumn looks the table up again, which checks that its statement is what
// [table.createSQL] writes for a table that never had the column.
func (c *conn) dropColumn(t *table, position int, replay bool) error {
	if c.bugs.dropKept {
		// The planted bug.
		if err := c.keepColumn(t, position); err != nil {
			return err
		}
	}
	sql := fmt.Sprint("alter table main.", quote(t.name), " drop column ", quote(t.columns[position].name))
	left := t.without(position)
	if replay {
		if err := c.changeSchema(sql); err != nil {
			return err
		}
	} else {
		c.forget()
		if err := c.c.Exec(sql); err != nil {
			return err
		}
		c.forget()
	}
	if len(t.foreignKeys) > 0 {
		// The numbers of the keys after those of the column change.
		if c.bugs.dropActionsStale {
			// The planted bug.
			for i := range left.foreignKeys {
				left.foreignKeys[i].onDelete = t.foreignKeys[i].onDelete
			}
		}
		if err := c.recordForeignKeys(left); err != nil {
			return err
		}
	}
	if c.bugs.dropDefaultLost {
		// The planted bug.
		c.loseDefault(left, position)
	}
	dropped, err := c.lookUp(t.name)
	if err != nil {
		return err
	}
	if dropped == nil || len(dropped.columns) != len(left.columns) {
		return fmt.Errorf("%w: its table %q is not without the column %q after it was dropped", ErrCacheVersion, t.name, t.columns[position].name)
	}
	return nil
}

// hasRows reports whether the table holds a row.
func (c *conn) hasRows(t *table) (bool, error) {
	n, err := c.count(fmt.Sprint("select 1 from main.", quote(t.name), " limit 1"))
	return n > 0, err
}

// AddColumn to a table, after its last column. Every row of the table then has the default of the
// column there, or NULL if it has none, and every row that is written from then on a value of its own.
//
// It fails with the first of these: an error that wraps [ErrNoTable] if there is no such table,
// [ErrInvalid] for a column that a table cannot hold or one more than 2,000 columns,
// [ErrColumnExists] if the table has a column of the name, compared as SQLite compares names,
// [ErrInvalid] for a foreign key as [Tx.CreateTable] refuses it,
// [ErrTableHasRows] for a column that only a table without rows takes, and, on a table with rows, for one
// with a foreign key and a default other than NULL, [ErrTableEmptied] for a column that only a table without
// rows takes on a table without rows that held some when the transaction began, and [ErrInvalid] and
// [ErrTooLongForCache] for a table whose statement in the cache would be too long for the length
// limit. It fails with [ErrTooBig] if a row that the transaction wrote is larger than SQLite takes
// with the default of the column. After each of these the transaction goes on without the column.
func (tx *Tx) AddColumn(ctx context.Context, ac *s4qlpb.AddColumn) error {
	const operation = "add column"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, ac.GetTable())
	if err != nil {
		return err
	}
	if c := ac.GetColumn(); c != nil {
		c = withoutNegativeZero(s4qlpb.CreateTable_builder{Columns: []*s4qlpb.Column{c}}.Build()).GetColumns()[0]
		ac = s4qlpb.AddColumn_builder{Table: new(t.name), Column: c, ForeignKeys: ac.GetForeignKeys()}.Build()
	}
	if err := format.CheckAddColumn(ac); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	col := newColumn(ac.GetColumn())
	if len(t.columns) == maxColumns {
		return invalidf("a table of %v columns, where the limit is %v", len(t.columns)+1, maxColumns)
	}
	if t.position(col.name) >= 0 {
		return fmt.Errorf("%w: %q", ErrColumnExists, col.name)
	}
	keys := newForeignKeys(ac.GetForeignKeys())
	for i := range keys {
		keys[i].columns = []int{len(t.columns)}
	}
	with := *t
	with.columns = append(slices.Clone(t.columns), col)
	if err := tx.c.resolveForeignKeys(&with, keys); err != nil {
		if errors.Is(err, ErrInvalid) {
			return err
		}
		return tx.fail(ctx, operation, err)
	}
	if len(keys) > 0 && col.dflt != nil && !col.dflt.GetLiteral().HasNull() {
		// The rows that the table has would reference the row of the default.
		rows, err := tx.c.hasRows(t)
		if err != nil {
			return tx.fail(ctx, operation, err)
		}
		if rows {
			return fmt.Errorf("%w: the column %q of the table %q, which references another", ErrTableHasRows, col.name, t.name)
		}
	}
	if col.needsNoRows() {
		rows, err := tx.c.hasRows(t)
		if err != nil {
			return tx.fail(ctx, operation, err)
		}
		if rows {
			return fmt.Errorf("%w: the column %q of the table %q", ErrTableHasRows, col.name, t.name)
		}
		emptied, err := tx.emptied(t)
		if err != nil {
			return tx.fail(ctx, operation, err)
		}
		if tx.d.bugs.emptiedTakes {
			// The planted bug.
			emptied = false
		}
		if emptied {
			return fmt.Errorf("%w: the column %q of the table %q", ErrTableEmptied, col.name, t.name)
		}
	}
	return tx.addColumn(ctx, operation, t, col, keys)
}

// emptied reports whether the table t held a row when the transaction began that is gone, or was
// gone for a time: whether the transaction has recorded the key of one. For a table without rows,
// that is whether it held any. A table that the transaction created held none.
func (tx *Tx) emptied(t *table) (bool, error) {
	e, ok := tx.tables[fold(t.name)]
	if !ok || e.existed == "" {
		return false, nil
	}
	n, err := tx.c.count(fmt.Sprint("select 1 from temp.", quote(e.existed), " limit 1"))
	return n > 0, err
}

// addColumn col to the table t, which takes it, with the foreign keys of it, for [Tx.AddColumn], in a savepoint of its own, so
// that the transaction is as it was after a refusal that wraps [ErrTooLongForCache] or [ErrTooBig].
func (tx *Tx) addColumn(ctx context.Context, operation string, t *table, col column, keys []foreignKey) error {
	const savepoint = "s4ql_add_column"
	if err := tx.c.c.Exec("savepoint " + savepoint); err != nil {
		return tx.fail(ctx, operation, err)
	}
	e := tx.changed(t.name)
	added, err := tx.c.addColumn(t, col, keys)
	if err == nil {
		err = tx.widen(e, added)
	}
	refused := refusedRow(err)
	if errors.Is(err, ErrTooLongForCache) {
		refused = err
	}
	if err != nil && refused == nil {
		return tx.fail(ctx, operation, err)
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
	if refused != nil {
		return refused
	}
	ac := s4qlpb.AddColumn_builder{Table: new(added.name), Column: added.columns[len(added.columns)-1].data()}
	for _, k := range added.keysOf(len(added.columns) - 1) {
		ac.ForeignKeys = append(ac.ForeignKeys, k.data(true))
	}
	tx.changedSchema(added.name, s4qlpb.Change_builder{AddColumn: ac.Build()}.Build())
	return nil
}

// widen writes again, whole, each row of the table t that the transaction wrote before it added the
// last column of t, and that may be larger with the column than SQLite takes, which fails as too big
// for one that is.
//
// The commit object holds such a row with a value for every column, and a replay writes it whole.
// The cache holds it as it was written, without the column, so SQLite has not refused it, and
// without this a commit could not be replayed. Every other row of the table is in the log as it was
// before the column, and SQLite reads it whatever its size with the column is.
//
// Each row is written by an execution of its own, as a replay writes it, since an update of several rows
// can take one that is some bytes larger than the limit, which SQLite refuses when it is written alone.
func (tx *Tx) widen(e *txTable, t *table) error {
	where := ""
	switch {
	case e.created:
	case e.touched != "":
		where = fmt.Sprint("(", t.columnList(t.key), ") in (select ", keyColumns("", len(t.key)), " from temp.", quote(e.touched), ") and ")
	default:
		return nil
	}
	var keys [][]*s4qlpb.Value
	if err := tx.c.query(fmt.Sprint("select ", t.columnList(t.key), " from main.", quote(t.name), " where ", where, t.sizeSQL(t.all()), " > ", tx.c.limit), func(s *sqlite.Stmt) error {
		key, err := readRow(s, 0, len(t.key))
		keys = append(keys, key)
		return err
	}); err != nil {
		return err
	}
	name := quote(t.columns[len(t.columns)-1].name)
	for _, key := range keys {
		if err := tx.c.exec(fmt.Sprint("update main.", quote(t.name), " as t set ", name, " = ", name, " where ", t.keyCondition("t")), values(key)...); err != nil {
			return err
		}
	}
	return nil
}

// sizeSQL is an expression of SQLite that is at least the size of the columns at positions in
// SQLite's record of a row, with its header: a value takes its bytes, or at most 8 for a number, and
// at most 9 in the header, which starts with at most 9 of its own. It is a balanced sum, since SQLite
// refuses an expression that is a thousand deep.
func (t *table) sizeSQL(positions []int) string {
	if len(positions) == 1 {
		return fmt.Sprint("coalesce(octet_length(", quote(t.columns[positions[0]].name), "), 0) + 30")
	}
	half := len(positions) / 2
	return fmt.Sprint("(", t.sizeSQL(positions[:half]), " + ", t.sizeSQL(positions[half:]), ")")
}

// DropColumn at position, from 0, in the columns of a table, with its values, its default, and the foreign
// keys that were written with it. The position of every column after it is one less from then on.
//
// It fails with the first of these: an error that wraps [ErrNoTable] if there is no such table, [ErrInvalid]
// for a position that the table does not have, [ErrColumnHeld] for a column that the primary key, a
// constraint of uniqueness, an index, or a foreign key that was not written with the column holds, and
// [ErrTooBig] if a row, which ended before an added column, is larger than SQLite takes with the default of that column. After each of these
// the transaction goes on with the column.
func (tx *Tx) DropColumn(ctx context.Context, name string, position int) error {
	const operation, savepoint = "drop column", "s4ql_drop_column"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return err
	}
	if position < 0 || position >= len(t.columns) {
		return invalidf("the column at position %v of the table %q, which has %v columns", position, t.name, len(t.columns))
	}
	if holder := t.holder(position); holder != "" {
		return fmt.Errorf("%w: the column %q of the table %q, by %v", ErrColumnHeld, t.columns[position].name, t.name, holder)
	}
	if err := tx.c.c.Exec("savepoint " + savepoint); err != nil {
		return tx.fail(ctx, operation, err)
	}
	err = tx.c.dropColumn(t, position, false)
	refused := refusedRow(err)
	if err != nil && refused == nil {
		return tx.fail(ctx, operation, err)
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
	if refused != nil {
		return refused
	}
	tx.changed(t.name)
	if tx.d.bugs.dropForgotten {
		// The planted bug.
		return nil
	}
	if tx.d.bugs.dropNeighbour {
		// The planted bug.
		position = t.neighbour(position)
	}
	tx.changedSchema(t.name, s4qlpb.Change_builder{DropColumn: s4qlpb.DropColumn_builder{Table: new(t.name), Column: new(uint32(position))}.Build()}.Build())
	return nil
}

// applyDropColumn to the cache, for [apply].
func applyDropColumn(c *conn, dc *s4qlpb.DropColumn) (int, error) {
	t, err := existingTable(c, dc.GetTable(), "drops a column of")
	if err != nil {
		return 0, err
	}
	if dc.GetColumn() >= uint32(len(t.columns)) {
		return 0, brokenf("it drops column %v of the table %q, which has %v columns", dc.GetColumn(), t.name, len(t.columns))
	}
	position := int(dc.GetColumn())
	if holder := t.holder(position); holder != "" {
		return 0, brokenf("it drops the column %q of the table %q, which %v holds", t.columns[position].name, t.name, holder)
	}
	return 1, c.dropColumn(t, position, true)
}

// applyAddColumn to the cache, for [apply]. It computes nothing: the rows that the table holds read
// the column as the literal of its default, or as NULL.
func applyAddColumn(c *conn, ac *s4qlpb.AddColumn) (int, error) {
	t, err := existingTable(c, ac.GetTable(), "adds a column to")
	if err != nil {
		return 0, err
	}
	col := newColumn(ac.GetColumn())
	if len(t.columns) >= maxColumns {
		return 0, brokenf("it adds the column %q to the table %q, which has %v columns, where the limit is %v", col.name, t.name, len(t.columns), maxColumns)
	}
	if at := t.position(col.name); at >= 0 {
		return 0, brokenf("it adds the column %q to the table %q, which has the column %q", col.name, t.name, t.columns[at].name)
	}
	if col.needsNoRows() {
		rows, err := c.hasRows(t)
		if err != nil {
			return 0, err
		}
		if rows {
			return 0, brokenf("it adds the column %q to the table %q, whose rows have no value for it", col.name, t.name)
		}
	}
	keys := newForeignKeys(ac.GetForeignKeys())
	for i := range keys {
		keys[i].columns = []int{len(t.columns)}
	}
	if _, err := c.addColumn(t, col, keys); err != nil {
		return 0, err
	}
	if c.bugs.addedRecomputed && col.dflt != nil {
		// The planted bug.
		other := " - 1"
		if col.typ == s4qlpb.Type_TYPE_TEXT || col.typ == s4qlpb.Type_TYPE_BLOB {
			other = " || x'78'"
		}
		name := quote(col.name)
		if err := c.exec(fmt.Sprint("update main.", quote(t.name), " set ", name, " = cast(", name, other, " as ", typeNames[col.typ], ")")); err != nil {
			return 0, err
		}
	}
	return 1, nil
}
