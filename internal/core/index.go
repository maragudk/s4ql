package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math/bits"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// MaxIndexColumns is the largest number of columns of an index. A scan pins the columns of the key
// of an index with one term of a condition each, the key of an index is its columns and then those
// of the primary key, of which there are at most 250, and SQLite refuses a condition that is nested
// deeper than a thousand levels.
const MaxIndexColumns = 250

// index of a table of the database, as the cache holds it: an index of SQLite on the columns.
type index struct {
	// name as the index was created, or the name that SQLite gives the index of a constraint of
	// uniqueness, which comes and goes with its table.
	name string
	// unique reports whether the index is unique.
	unique bool
	// columns of the index, in the order of the index.
	columns []KeyColumn
	// key is that of [table.scanKey], or nil before it is asked for.
	key []KeyColumn
}

// KeyColumn is one column of the key of an index or of a primary key: the position of the column in
// the table, and whether the key holds it in descending order.
type KeyColumn struct {
	Position   int
	Descending bool
}

// IndexKey is the key that a scan by the index ix of the table t reads in the order of, as SQLite
// stores an index of a table without a rowid: the columns of the index, each in its direction, and
// then the primary-key columns that the index does not hold, in key order and ascending. The key of
// no index, a nil ix, is the primary key. It is the one definition of the key of an index: a scan
// pins and bounds the columns of this key, in this order. It takes a table and an index that
// [Tx.CreateTable] and [Tx.CreateIndex] accept.
func IndexKey(t *s4qlpb.CreateTable, ix *s4qlpb.CreateIndex) []KeyColumn {
	var columns []KeyColumn
	for _, c := range ix.GetColumns() {
		columns = append(columns, KeyColumn{Position: int(c.GetColumn()), Descending: c.GetDescending()})
	}
	primaryKey := make([]int, len(t.GetPrimaryKey()))
	for i, position := range t.GetPrimaryKey() {
		primaryKey[i] = int(position)
	}
	return indexKey(primaryKey, columns, bugs{})
}

// indexKey of the index on the columns of a table whose primary key has the columns at the
// positions primaryKey, as [IndexKey] says, with the planted bugs. Under the planted bug shortKey,
// the key of an index is its columns alone, without the primary-key columns that it does not hold.
func indexKey(primaryKey []int, columns []KeyColumn, bugs bugs) []KeyColumn {
	key := slices.Clone(columns)
	if bugs.shortKey && columns != nil {
		// The planted bug.
		return key
	}
	for _, position := range primaryKey {
		if !slices.ContainsFunc(columns, func(c KeyColumn) bool { return c.Position == position }) {
			key = append(key, KeyColumn{Position: position})
		}
	}
	return key
}

// scanKey is the key that a scan by the index ix of the table reads in the order of, as
// [IndexKey] says, with the planted bugs. The key of no index is the primary key. The table keeps it, and nobody changes it.
func (t *table) scanKey(ix *index, bugs bugs) []KeyColumn {
	kept, columns := &t.scanned, []KeyColumn(nil)
	if ix != nil {
		kept, columns = &ix.key, ix.columns
	}
	if bugs.shortKey {
		return indexKey(t.key, columns, bugs)
	}
	if *kept == nil {
		*kept = slices.Clip(indexKey(t.key, columns, bugs))
	}
	return *kept
}

// index of the table with the given name, compared as SQLite compares names, or nil if the table
// has none. It fails as [table.checkIndexed] does.
func (t *table) index(name string) (*index, error) {
	if err := t.checkIndexed(); err != nil {
		return nil, err
	}
	folded := fold(name)
	for _, ix := range t.indexes {
		if fold(ix.name) == folded {
			return ix, nil
		}
	}
	return nil, nil
}

// createIndex that describes the index ix of the table, as a commit object holds it: a column in
// ascending order is without the field for its direction.
func (t *table) createIndex(ix *index) *s4qlpb.CreateIndex {
	ci := s4qlpb.CreateIndex_builder{Index: new(ix.name), Table: new(t.name)}
	for _, c := range ix.columns {
		column := s4qlpb.IndexColumn_builder{Column: new(uint32(c.Position))}
		if c.Descending {
			column.Descending = new(true)
		}
		ci.Columns = append(ci.Columns, column.Build())
	}
	if ix.unique {
		ci.Unique = new(true)
	}
	return ci.Build()
}

// indexMessages describe the indexes of the table t, in the order in which they were created:
// those of [definitions], which nothing changes. It fails as [table.checkIndexed] does.
func (c *conn) indexMessages(t *table) ([]*s4qlpb.CreateIndex, error) {
	if err := t.checkIndexed(); err != nil {
		return nil, err
	}
	if t.indexMessages == nil {
		cis := make([]*s4qlpb.CreateIndex, len(t.indexes))
		for i, ix := range t.indexes {
			cis[i] = c.definitions.index(t.createIndex(ix))
		}
		t.indexMessages = cis
	}
	return t.indexMessages, nil
}

// newIndex of the table from the data of a create index, or an error that says which of its columns
// the table does not have. The writer of commit objects accepts the create index: it has at least
// one column, and none twice.
func (t *table) newIndex(ci *s4qlpb.CreateIndex) (*index, error) {
	ix := &index{name: ci.GetIndex(), unique: ci.GetUnique()}
	for _, c := range ci.GetColumns() {
		if c.GetColumn() >= uint32(len(t.columns)) {
			return nil, fmt.Errorf("column %v of the table %q, which has %v columns", c.GetColumn(), t.name, len(t.columns))
		}
		ix.columns = append(ix.columns, KeyColumn{Position: int(c.GetColumn()), Descending: c.GetDescending()})
	}
	return ix, nil
}

// createIndexSQL is the statement that creates the index ix of the table in the cache: an index of
// SQLite on the columns of ix, each in its direction, that is unique if ix is, not partial, on no
// expression, and with no collation, which is all that [conn.loadIndexes] reads back.
func (t *table) createIndexSQL(ix *index) string {
	terms := make([]string, len(ix.columns))
	for i, c := range ix.columns {
		terms[i] = quote(t.columns[c.Position].name)
		if c.Descending {
			terms[i] += " desc"
		}
	}
	create := "create index main."
	if ix.unique {
		create = "create unique index main."
	}
	return fmt.Sprint(create, quote(ix.name), " on ", quote(t.name), " (", strings.Join(terms, ", "), ")")
}

// loadIndexes of the table t from the schema of the cache, unless t has them: its indexes in the
// order in which they were created, first those of its constraints of uniqueness, which [conn.load] has
// read, and the name that SQLite gives the index of its primary key, which a scan names to read the
// table in the order of its key. It refuses an index that this package does not make with
// [ErrCacheVersion]: one that is partial, on an expression, with a collation, with a column twice, or
// with a reserved name. It then compares the text that
// SQLite keeps for each index in sqlite_schema with the text of [table.createIndexSQL] for what it
// read, as [conn.load] does for the table, which refuses whatever else a statement can declare,
// such as a collation that is named although it is the default one, or the name of the table in
// another case of its letters. A table that it refuses stays without its indexes, and the next call
// that needs them refuses it again.
//
// It runs when a call first needs the indexes of the table, which is before the call writes a row
// of the table, scans it, or reads an index of it: see [conn.lookUp]. The upsert of a row to a table
// with a unique index is another statement than to one without, so no row is written to a table whose
// indexes it has not read.
//
// The order of creation is the order of the rowids in sqlite_schema. SQLite gives a new row of a
// table the rowid after the largest one in the table (https://sqlite.org/autoinc.html), so an index
// that is created later than another that still exists has the larger rowid, also after other
// indexes and tables were dropped. It makes the indexes of the constraints of a table with the table, in
// the order of [table.unique]. The index of the primary key of a table without a rowid is the
// table itself, and has a name and no row there.
func (c *conn) loadIndexes(t *table) error {
	if t.indexed {
		return nil
	}
	var primary string
	var names []string
	var indexes []*index
	uniques := map[string]bool{}
	if err := c.readSchema(`select l.name, l."unique", l.origin, l.partial, s.rowid from pragma_index_list(?1, 'main') as l
		left join main.sqlite_schema as s on s.type = 'index' and s.name = l.name order by s.rowid`, func(s *sqlite.Stmt) error {
		name, schemaless := s.ColumnText(0), s.ColumnType(4) == sqlite.TypeNull
		if s.ColumnText(2) == "pk" && schemaless && primary == "" {
			primary = name
			return nil
		}
		if s.ColumnText(2) == "u" && !schemaless && len(names) == 0 && len(indexes) < len(t.unique) {
			ix := &index{name: name, unique: true}
			for _, position := range t.unique[len(indexes)] {
				ix.columns = append(ix.columns, KeyColumn{Position: position})
			}
			indexes = append(indexes, ix)
			return nil
		}
		if s.ColumnText(2) != "c" || s.ColumnInt64(3) != 0 || schemaless || reserved(name) {
			return foreign("its table %q has the index %q, which is partial, of a constraint, or of a reserved name", t.name, name)
		}
		names = append(names, name)
		uniques[name] = s.ColumnInt64(1) != 0
		return nil
	}, t.name); err != nil {
		return err
	}
	if primary == "" {
		return foreign("its table %q has no index of its primary key", t.name)
	}
	if len(indexes) != len(t.unique) {
		return foreign("its table %q has %v indexes of its %v constraints of uniqueness", t.name, len(indexes), len(t.unique))
	}

	for _, name := range names {
		ix := &index{name: name, unique: uniques[name]}
		held := make([]bool, len(t.columns))
		// The statement of the index comes with each column of it, and the statement has no "order by",
		// so that SQLite sorts nothing: a record of a sorter would hold the statement beside the other
		// columns, which can be longer than the length limit where the statement alone is not.
		// pragma_index_xinfo gives the columns in the order of seqno, and the order is checked.
		var sql string
		var seqno int64
		if err := c.readSchema(`select cid, "desc", coll, key, seqno, (select sql from main.sqlite_schema where type = 'index' and name = ?1) from pragma_index_xinfo(?1, 'main')`, func(s *sqlite.Stmt) error {
			if s.ColumnInt64(4) != seqno {
				return fmt.Errorf("%w: pragma_index_xinfo gives the column %v of the index %q of its table %q where the column %v is next", ErrCacheVersion, s.ColumnInt64(4), name, t.name, seqno)
			}
			if seqno == 0 {
				sql = s.ColumnText(5)
			}
			seqno++
			if s.ColumnInt64(3) == 0 {
				// A column of the primary key, which SQLite adds to the key of the index.
				return nil
			}
			position := s.ColumnInt64(0)
			switch {
			case position < 0 || position >= int64(len(t.columns)):
				return foreign("the index %q of its table %q is on an expression", name, t.name)
			case s.ColumnText(2) != "BINARY":
				return foreign("the index %q of its table %q has the collation %q", name, t.name, s.ColumnText(2))
			case held[position]:
				return foreign("the index %q of its table %q holds the column %q twice", name, t.name, t.columns[position].name)
			}
			held[position] = true
			ix.columns = append(ix.columns, KeyColumn{Position: int(position), Descending: s.ColumnInt64(1) != 0})
			return nil
		}, name); err != nil {
			return err
		}
		// An index of SQLite has a column of its own, and one on an expression is refused above, so ix
		// has columns.
		if sql != kept(t.createIndexSQL(ix)) {
			return foreign("the index %q of its table %q is not declared as s4ql declares an index of its columns", name, t.name)
		}
		indexes = append(indexes, ix)
	}
	t.indexes, t.primary, t.indexed = indexes, primary, true
	return nil
}

// lookUpIndex of the database with the given name, compared as SQLite compares names, with its
// table, or nil if there is none. A table and an index share their names, so at most one of
// [conn.lookUp] and lookUpIndex finds something under a name.
func (c *conn) lookUpIndex(name string) (*table, *index, error) {
	if reserved(name) {
		return nil, nil, nil
	}
	var owner string
	var found bool
	if err := c.query("select tbl_name from main.sqlite_schema where type = 'index' and name = ?1 collate nocase limit 1", func(s *sqlite.Stmt) error {
		owner, found = s.ColumnText(0), true
		return nil
	}, name); err != nil || !found {
		return nil, nil, err
	}
	t, err := c.lookUp(owner)
	if err != nil {
		return nil, nil, err
	}
	if t == nil {
		return nil, nil, fmt.Errorf("%w: its index %q is on the table %q, which cannot be found", ErrCacheVersion, name, owner)
	}
	ix, err := t.index(name)
	if err != nil {
		return nil, nil, err
	}
	if ix == nil {
		return nil, nil, fmt.Errorf("%w: its index %q is listed and cannot be found on its table %q", ErrCacheVersion, name, t.name)
	}
	return t, ix, nil
}

// indexNames of the database, in the order in which the indexes were created, as
// [conn.loadIndexes] reads it.
func (c *conn) indexNames() ([]string, error) {
	var names []string
	err := c.query("select name from main.sqlite_schema where type = 'index' order by rowid", func(s *sqlite.Stmt) error {
		if name := s.ColumnText(0); !reserved(name) {
			names = append(names, name)
		}
		return nil
	})
	return names, err
}

// createIndex ix of the table t in the cache, which builds it from the rows of the table. SQLite
// keeps the statement in its schema, without the name of the schema, and a connection under the
// length limit cannot load a schema with a longer text, so an index whose statement is longer than
// the limit is refused before anything changes, with an error that wraps [ErrInvalid] and
// [ErrTooLongForCache], as
// [conn.create] refuses such a table. A statement within the limit runs as [conn.changeSchema]
// says, since SQLite formats the statement that writes the index into its schema under the limit
// too. A unique index of a table whose rows have the same values fails as [conn.uniqueError] says, and
// SQLite undoes the statement alone.
func (c *conn) createIndex(t *table, ix *index) error {
	sql := t.createIndexSQL(ix)
	if kept := len(sql) - len("main."); kept > c.limit {
		return fmt.Errorf("%w: %w: an index whose statement in the cache is %v bytes, where the limit is %v", ErrInvalid, ErrTooLongForCache, kept, c.limit)
	}
	return c.uniqueError(t, c.changeSchema(sql))
}

// dropIndex ix from the cache.
func (c *conn) dropIndex(ix *index) error {
	return c.changeSchema(fmt.Sprint("drop index main.", quote(ix.name)))
}

// checkCreateIndex is one that a commit object can hold. Its error wraps [ErrInvalid].
func checkCreateIndex(ci *s4qlpb.CreateIndex) error {
	if err := format.CheckCreateIndex(ci); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(ci.GetColumns()) > MaxIndexColumns {
		return invalidf("an index of %v columns, where the limit is %v", len(ci.GetColumns()), MaxIndexColumns)
	}
	return nil
}

// CreateIndex from its name, its table, and its columns, as positions in the columns of the table,
// each with its direction, and whether it is unique. It is built from the rows that the table
// holds, and holds every row that is written from then on.
//
// It fails with the first of these, which is the order of SQLite's errors for a create index: an
// error that wraps [ErrNoTable] if there is no such table, [ErrReservedName] for a name that
// starts with "s4ql_" or "sqlite_", [ErrTableExists] if a table has the name, and [ErrIndexExists]
// if an index has it, each compared as SQLite compares names, and then [ErrInvalid] for an index
// that the database cannot hold: one without a name or without columns, with a column twice, with
// more than 250 columns, with a column that the table does not have, or whose statement in the
// cache is longer than the length limit, which wraps [ErrTooLongForCache] too, and last with a
// [*UniqueError] for a unique index of a table with two rows that have the same values. After each of
// these the transaction goes on.
func (tx *Tx) CreateIndex(ctx context.Context, ci *s4qlpb.CreateIndex) error {
	const operation = "create index"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, ci.GetTable())
	if err != nil {
		return err
	}
	if reserved(ci.GetIndex()) {
		return fmt.Errorf("%w: %q", ErrReservedName, ci.GetIndex())
	}
	if err := tx.unused(ctx, operation, ci.GetIndex()); err != nil {
		return err
	}
	if err := checkCreateIndex(ci); err != nil {
		return err
	}
	ix, err := t.newIndex(ci)
	if err != nil {
		return invalidf("an index on %v", err)
	}
	if err := tx.c.createIndex(t, ix); err != nil {
		var duplicate *UniqueError
		if errors.Is(err, ErrInvalid) || errors.As(err, &duplicate) {
			// The cache refused the index before it changed anything, or SQLite undid the statement.
			return err
		}
		return tx.fail(ctx, operation, err)
	}
	if tx.createdIndexes == nil {
		tx.createdIndexes = map[string]bool{}
	}
	tx.createdIndexes[fold(ix.name)] = true
	return nil
}

// unused checks that no table and no index has the given name, compared as SQLite compares names,
// which a table and an index share. Its error wraps [ErrTableExists] or [ErrIndexExists].
func (tx *Tx) unused(ctx context.Context, operation, name string) error {
	existing, err := tx.c.lookUp(name)
	if err != nil {
		return tx.fail(ctx, operation, err)
	}
	if existing != nil {
		return fmt.Errorf("%w: %q", ErrTableExists, existing.name)
	}
	_, ix, err := tx.c.lookUpIndex(name)
	if err != nil {
		return tx.fail(ctx, operation, err)
	}
	if ix != nil {
		return fmt.Errorf("%w: %q", ErrIndexExists, ix.name)
	}
	return nil
}

// DropIndex with the given name. Its table and the rows of its table stay. It fails with an error
// that wraps [ErrNoIndex] if there is none, and [ErrReferenced] if a foreign key needs it: if it is unique,
// and the only one of the table with the parent columns of the key.
func (tx *Tx) DropIndex(ctx context.Context, name string) error {
	const operation = "drop index"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, ix, err := tx.c.lookUpIndex(name)
	if err != nil {
		return tx.fail(ctx, operation, err)
	}
	if ix == nil {
		return fmt.Errorf("%w: %q", ErrNoIndex, name)
	}
	if ix.unique {
		references, err := tx.c.references(t)
		if err != nil {
			return tx.fail(ctx, operation, err)
		}
		for _, r := range references {
			if len(t.uniqueSets(r.columns, ix)) == 0 {
				return fmt.Errorf("%w: the index %q, by the table %q", ErrReferenced, ix.name, r.child.name)
			}
		}
	}
	if err := tx.c.dropIndex(ix); err != nil {
		return tx.fail(ctx, operation, err)
	}
	if folded := fold(ix.name); tx.createdIndexes[folded] {
		// The transaction created the index, so dropping it leaves what was there before: nothing, or
		// the drop of the index that the transaction dropped first.
		delete(tx.createdIndexes, folded)
	} else {
		tx.droppedIndexes = append(tx.droppedIndexes, ix.name)
	}
	return nil
}

// saveIndexes of the transaction in the savepoint sp.
func (tx *Tx) saveIndexes(sp *savepoint) {
	sp.droppedIndexes, sp.createdIndexes = slices.Clone(tx.droppedIndexes), maps.Clone(tx.createdIndexes)
}

// restoreIndexes of the transaction from the savepoint sp, which ends.
func (tx *Tx) restoreIndexes(sp *savepoint) {
	tx.droppedIndexes, tx.createdIndexes = sp.droppedIndexes, sp.createdIndexes
}

// forgetIndexes of the table t, which the transaction is about to drop: those that it created are
// gone with the table, and leave nothing in its commit object. It fails as [table.checkIndexed]
// does.
func (tx *Tx) forgetIndexes(t *table) error {
	if err := t.checkIndexed(); err != nil {
		return err
	}
	for _, ix := range t.indexes {
		delete(tx.createdIndexes, fold(ix.name))
	}
	return nil
}

// spoolCreatedIndexes writes the indexes that the transaction created and that are there, in the
// order in which it created them, and returns their number.
func (tx *Tx) spoolCreatedIndexes(w *format.CommitWriter) (int, error) {
	if len(tx.createdIndexes) == 0 {
		return 0, nil
	}
	names, err := tx.c.indexNames()
	if err != nil {
		return 0, err
	}
	var written int
	for _, name := range names {
		if !tx.createdIndexes[fold(name)] {
			continue
		}
		t, ix, err := tx.c.lookUpIndex(name)
		if err != nil {
			return 0, err
		}
		if ix == nil {
			return 0, fmt.Errorf("%w: its index %q is listed and cannot be found", ErrCacheVersion, name)
		}
		created := t.createIndex(ix)
		if tx.d.bugs.uniqueForgotten {
			// The planted bug.
			created.ClearUnique()
		}
		if tx.d.bugs.dropIndexStale {
			// The planted bug.
			staleIndex(created, tx.schema, tx.changed(t.name).place, len(t.columns))
		}
		if err := w.CreateIndex(created); err != nil {
			return 0, err
		}
		written++
	}
	if written != len(tx.createdIndexes) {
		return 0, fmt.Errorf("%w: it holds %v of the %v indexes that the transaction created", ErrCacheVersion, written, len(tx.createdIndexes))
	}
	return written, nil
}

// readIndexes returns the indexes of the table with the given name, in the order in which they were
// created, or an error that wraps [ErrNoTable].
func readIndexes(ctx context.Context, tx readTx, name string) ([]*s4qlpb.CreateIndex, error) {
	const operation = "indexes"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, err := tableFor(ctx, tx, operation, name)
	if err != nil {
		return nil, err
	}
	cis, err := tx.conn().indexMessages(t)
	return cis, tx.fail(ctx, operation, err)
}

// readIndex returns the index with the given name, or an error that wraps [ErrNoIndex].
func readIndex(ctx context.Context, tx readTx, name string) (*s4qlpb.CreateIndex, error) {
	const operation = "index"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, ix, err := tx.conn().lookUpIndex(name)
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	if ix == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoIndex, name)
	}
	return t.createIndex(ix), nil
}

// Indexes of the table with the given name, as the transaction sees them, in the order in which
// they were created, which is the same on every instance. The messages are shared, as [ReadTx.Table] says. It fails with an error that wraps
// [ErrNoTable] if there is no such table.
func (tx *Tx) Indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	return readIndexes(ctx, tx, name)
}

// Index with the given name, as the transaction sees it, or an error that wraps [ErrNoIndex].
func (tx *Tx) Index(ctx context.Context, name string) (*s4qlpb.CreateIndex, error) {
	return readIndex(ctx, tx, name)
}

// Indexes of the table with the given name, in the order in which they were created, which is the
// same on every instance. The messages are shared, as [ReadTx.Table] says, and so is the slice. It fails with an error that wraps [ErrNoTable] if there is no such table.
func (r *ReadTx) Indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	return readIndexes(ctx, r, name)
}

// Index with the given name, or an error that wraps [ErrNoIndex].
func (r *ReadTx) Index(ctx context.Context, name string) (*s4qlpb.CreateIndex, error) {
	return readIndex(ctx, r, name)
}

// applyCreateIndex of a commit object to the cache.
func applyCreateIndex(c *conn, ci *s4qlpb.CreateIndex) (int, error) {
	if reserved(ci.GetIndex()) {
		return 0, brokenf("it creates the index %q, whose name is reserved", ci.GetIndex())
	}
	t, err := existingTable(c, ci.GetTable(), "creates an index on")
	if err != nil {
		return 0, err
	}
	existing, err := c.lookUp(ci.GetIndex())
	if err != nil {
		return 0, err
	}
	if existing != nil {
		return 0, brokenf("it creates the index %q, and the table %q exists", ci.GetIndex(), existing.name)
	}
	_, other, err := c.lookUpIndex(ci.GetIndex())
	if err != nil {
		return 0, err
	}
	if other != nil {
		return 0, brokenf("it creates the index %q, and the index %q exists", ci.GetIndex(), other.name)
	}
	if len(ci.GetColumns()) > MaxIndexColumns {
		return 0, brokenf("it creates the index %q of %v columns, where the limit is %v", ci.GetIndex(), len(ci.GetColumns()), MaxIndexColumns)
	}
	ix, err := t.newIndex(ci)
	if err != nil {
		return 0, brokenf("it creates the index %q on %v", ci.GetIndex(), err)
	}
	return 1, c.createIndex(t, ix)
}

// applyDropIndex of a commit object to the cache.
func applyDropIndex(c *conn, name string) (int, error) {
	_, ix, err := c.lookUpIndex(name)
	if err != nil {
		return 0, err
	}
	if ix == nil {
		return 0, brokenf("it drops the index %q, which does not exist", name)
	}
	return 1, c.dropIndex(ix)
}

// IndexScan says what a scan by an index, or by the primary key, reads: the rows whose values in
// the leading columns of the key are Equal, and whose value in the column after those is within
// Lower and Upper.
//
// The key of an index is its columns and then the primary-key columns that it does not hold, as
// SQLite stores an index, so every key is of one row, and Equal and the bounds can reach into the
// primary-key columns at its end. The key of the primary key is its columns.
//
// Every value is compared as SQLite compares the values of the column. The bounds are stated by
// value, whatever the direction of the column in the index: Lower is the smallest value that the
// scan lets through, and Upper the largest, also for a column that the index holds in descending
// order. A row whose value in the bounded column is NULL is within no bound, as in SQL, and a
// column is pinned to NULL by a NULL in Equal, which finds the rows whose value is NULL.
//
// A scan with Order sorts the rows that it reads, and gives them in the order of the columns of
// Order, and not in the order of the key: see [IndexScan.Order].
type IndexScan struct {
	// Index is the name of the index, or empty for the primary key.
	Index string
	// Equal are the values of the leading columns of the key, in the order of the key: none, some,
	// or all of them.
	Equal []*s4qlpb.Value
	// Lower and Upper bound the column of the key after those of Equal. A bound without a value
	// bounds nothing.
	Lower, Upper Bound
	// Backward gives the rows in the reverse of the order of the key. For a scan with Order, it turns
	// the order of the rows that are equal in every column of Order: see there.
	Backward bool
	// Order, if it is not empty, makes the cache sort the rows of the scan: by the value of the first
	// column of Order, and among rows that are equal in it by the next, each ascending, or descending
	// if it says so, as SQLite orders the values of a column: NULL before every value ascending, and
	// after every value descending. Rows that are equal in every column of Order come in the order of
	// the primary key, or in its reverse if Backward, so the order of the rows is total. The cache
	// reads every row within Equal and the bounds before it gives the first, and sorts them outside
	// the memory of Go, in files of its own once they are many: see [ReadTx.ScanIndex]. A scan by the
	// primary key whose Equal pins the whole key reads one row at most, and nothing is sorted.
	Order []KeyColumn
	// In, if it is not empty, makes the scan read the rows whose value in the column at InAt of the key
	// is one of In, which are distinct and in ascending order. Equal then pins the columns of the key
	// around that one, which is not after the first that Equal leaves out, and the bounds are on the
	// column after all of these. Only a scan with Order takes In: the rows of any other are those of one
	// scan for each value. One of more than [maxScanValues] values reads the rows from the first
	// value to the last and gives those of In. Columns, if it is not nil, has the column.
	In   []*s4qlpb.Value
	InAt int
	// Ranges, if it is not empty, makes the scan read the rows of several parts of the key, at most [MaxScanRanges] with [MaxRangeValues], in place
	// of those that Equal and the bounds say, which are then empty, as is In. No row may be in two of them, or the scan gives
	// it twice. Only a scan with Order takes Ranges: the rows of any other are those of one scan for each.
	Ranges []KeyRange
	// Columns, if it is not nil, are the positions in the table of the columns that the scan asks for, in ascending order. A
	// row still has a place for each column of the table, which is nil for one that the scan does not ask for, and nil is no
	// value, not even NULL. If the key of the index holds every one of them, the cache answers from the index alone, and looks
	// up no row of the table.
	Columns []int
}

// KeyRange is a part of the key of an index, as Equal, Lower, and Upper of an [IndexScan] say it.
type KeyRange struct {
	Equal        []*s4qlpb.Value
	Lower, Upper Bound
}

// MaxScanRanges is the largest number of [IndexScan.Ranges]. Each is a select of its own in the statement of the scan, of
// which SQLite takes 500.
const MaxScanRanges = 100

// MaxRangeValues is the largest number of the values of [IndexScan.Ranges] together, with two for the bounds of each. SQLite
// takes 32,766 parameters.
const MaxRangeValues = 1 << 14

// part is the scan of the range r alone.
func (scan IndexScan) part(r KeyRange) IndexScan {
	scan.Equal, scan.Lower, scan.Upper, scan.Ranges = r.Equal, r.Lower, r.Upper, nil
	return scan
}

// maxScanValues is the largest number of the values of [IndexScan.In] that the statement of a scan binds.
// SQLite takes 32,766 parameters, of which the columns of a key and the bounds need the rest.
const maxScanValues = 1 << 14

// pinned is the number of the leading columns of the key that the scan holds to a value or to one of In.
func (scan IndexScan) pinned() int {
	if len(scan.In) > 0 {
		return len(scan.Equal) + 1
	}
	return len(scan.Equal)
}

// equalAt is the place in the key of the column that the value at i of Equal pins.
func (scan IndexScan) equalAt(i int) int {
	if len(scan.In) > 0 && i >= scan.InAt {
		return i + 1
	}
	return i
}

// has reports whether the value v is one of In.
func (scan IndexScan) has(v *s4qlpb.Value) bool {
	_, found := slices.BinarySearchFunc(scan.In, v, compareValues)
	return found
}

// compareValues of one column that are not NULL, as SQLite orders them.
func compareValues(a, b *s4qlpb.Value) int {
	switch a.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return cmp.Compare(a.GetInteger(), b.GetInteger())
	case s4qlpb.Value_Real_case:
		return cmp.Compare(a.GetReal(), b.GetReal())
	case s4qlpb.Value_Text_case:
		return strings.Compare(a.GetText(), b.GetText())
	}
	return bytes.Compare(a.GetBlob(), b.GetBlob())
}

// checkColumns checks that the positions of [IndexScan.Columns] are in table order.
func (t *table) checkColumns(columns []int) error {
	for i, position := range columns {
		if position < 0 || position >= len(t.columns) || i > 0 && position <= columns[i-1] {
			return invalidf("the column at %v of the table %q is out of range or out of order among its %v columns", position, t.name, len(t.columns))
		}
	}
	return nil
}

// checkScan of the table by the given key: Equal pins no more columns than the key has, with a
// valid value for each, as [table.checkValue] checks it, so NULL only for a column that takes it;
// and a bound is on a column of the key, and its value is valid for it and not NULL, which no value
// is above or below. It checks each of Ranges in the same way.
func (t *table) checkScan(key []KeyColumn, scan IndexScan, limit int) error {
	if err := t.checkColumns(scan.Columns); err != nil {
		return err
	}
	if len(scan.Ranges) > 0 {
		if len(scan.Order) == 0 || len(scan.Ranges) > MaxScanRanges || len(scan.Equal)+len(scan.In) > 0 || scan.Lower.Value != nil || scan.Upper.Value != nil {
			return invalidf("a scan of %v ranges of a key of the table %q, without an order, beside another condition, or more than %v", len(scan.Ranges), t.name, MaxScanRanges)
		}
		values := 0
		for _, r := range scan.Ranges {
			if err := t.checkScan(key, scan.part(r), limit); err != nil {
				return err
			}
			values += len(r.Equal) + 2
		}
		if values > MaxRangeValues {
			return invalidf("a scan of ranges with %v values of a key of the table %q, more than %v", values, t.name, MaxRangeValues)
		}
		return nil
	}
	pinned := scan.pinned()
	if pinned > len(key) {
		return invalidf("a scan that pins %v columns of a key of the table %q, which has %v", pinned, t.name, len(key))
	}
	if len(scan.In) > 0 && (len(scan.Order) == 0 || scan.InAt < 0 || scan.InAt > len(scan.Equal)) {
		return invalidf("a scan for one of %v values in the column at %v of a key of the table %q, without an order or beyond its pinned columns", len(scan.In), scan.InAt, t.name)
	}
	if len(scan.In) > 0 && scan.Columns != nil && !slices.Contains(scan.Columns, int(key[scan.InAt].Position)) {
		return invalidf("a scan for one of %v values in the column at %v of a key of the table %q, which it does not ask for", len(scan.In), scan.InAt, t.name)
	}
	for i, v := range scan.Equal {
		if err := t.checkValue(key[scan.equalAt(i)].Position, v, limit); err != nil {
			return err
		}
	}
	for i, v := range scan.In {
		if v.HasNull() {
			return invalidf("a scan for NULL as one of several values, on the table %q", t.name)
		}
		if err := t.checkValue(key[scan.InAt].Position, v, limit); err != nil {
			return err
		}
		if i > 0 && compareValues(scan.In[i-1], v) >= 0 {
			return invalidf("a scan for values that are not in ascending order, on the table %q", t.name)
		}
	}
	for _, b := range []Bound{scan.Lower, scan.Upper} {
		switch {
		case b.Value == nil:
			continue
		case pinned == len(key):
			return invalidf("a scan with a bound after the last of the %v columns of a key of the table %q", len(key), t.name)
		case b.Value.WhichKind() == s4qlpb.Value_Null_case:
			return invalidf("a scan with a bound that is NULL, on the column %q of the table %q", t.columns[key[pinned].Position].name, t.name)
		}
		if err := t.checkValue(key[pinned].Position, b.Value, limit); err != nil {
			return err
		}
	}
	if len(scan.Order) > len(t.columns) {
		return invalidf("a scan in the order of %v columns of the table %q, which has %v", len(scan.Order), t.name, len(t.columns))
	}
	for _, c := range scan.Order {
		if c.Position < 0 || c.Position >= len(t.columns) {
			return invalidf("a scan in the order of the column at %v of the table %q, which has %v columns", c.Position, t.name, len(t.columns))
		}
	}
	return nil
}

// scanConditions writes to q the WHERE of a scan of the table on the columns of its key, if it has any, and
// gives the arguments of its parameters after args, those of the text before it: a term for each value of Equal, and one for each
// bound on the column after them. The terms compare values, so the direction of a column in the key
// changes none of them: SQLite turns a bound on a descending column into the right end of the
// range of the index. Under the planted bug turnDescBound, the lower and the upper bound of a
// column that the key holds descending change places.
func (t *table) scanConditions(q *sqlText, key []KeyColumn, scan IndexScan, args []any, bugs bugs) []any {
	if bugs.turnDescBound && scan.pinned() < len(key) && key[scan.pinned()].Descending {
		// The planted bug.
		scan.Lower, scan.Upper = scan.Upper, scan.Lower
	}
	next := " where "
	// column at i of the key, at the start of a term.
	column := func(i int) *sqlText {
		q.add(next).name(t.columns[key[i].Position].name)
		next = " and "
		return q
	}
	// parameter for the value v.
	parameter := func(v *s4qlpb.Value) {
		args = append(args, v)
		q.add("?").number(len(args))
	}
	for i, v := range scan.Equal {
		column(scan.equalAt(i))
		if v.WhichKind() == s4qlpb.Value_Null_case {
			q.add(" is null")
			continue
		}
		q.add(" = ")
		parameter(v)
	}
	switch n := len(scan.In); {
	case n > maxScanValues:
		column(scan.InAt).add(" between ")
		parameter(scan.In[0])
		q.add(" and ")
		parameter(scan.In[n-1])
	case n > 0:
		// NULL, which no value equals, fills the list up to a power of two, so that the lists of all lengths
		// need few statements.
		null := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
		column(scan.InAt).add(" in (")
		for i := range 1 << bits.Len(uint(n-1)) {
			if i > 0 {
				q.add(", ")
			}
			if i < n {
				parameter(scan.In[i])
			} else {
				parameter(null)
			}
		}
		q.add(")")
	}
	for _, b := range []struct {
		Bound
		op string
	}{{scan.Lower, " >"}, {scan.Upper, " <"}} {
		if b.Value == nil {
			continue
		}
		column(scan.pinned()).add(b.op)
		if !b.Open {
			q.add("=")
		}
		q.add(" ")
		parameter(b.Value)
	}
	return args
}

// scanFrom writes to q the FROM and the WHERE, if it has one, of a scan of the table by its index ix, or by its
// primary key if ix is nil, whose key by [table.scanKey] is key, and gives the arguments of its parameters after args,
// with the planted bugs of [table.scanConditions].
func (t *table) scanFrom(q *sqlText, ix *index, key []KeyColumn, scan IndexScan, args []any, bugs bugs) []any {
	by := t.primary
	if ix != nil {
		by = ix.name
	}
	q.add(" from main.").name(t.name).add(" indexed by ").name(by)
	return t.scanConditions(q, key, scan, args, bugs)
}

// scanSQL writes to q the statement of a scan of the table by its index ix, or by its primary key if ix is
// nil, which [table.checkScan] has accepted, with the planted bugs of [table.scanConditions], and gives the
// arguments of its parameters, and whether SQLite sorts its rows. It fails as [table.checkIndexed]
// does, and then writes nothing.
//
// SQLite must read exactly that index, and seek exactly the bounds. The statement therefore names
// the index with "indexed by", which leaves SQLite no other, and names the index of the primary
// key to read the table itself: "not indexed" does nothing on a table without a rowid. Its only
// conditions are those of the scan, on a prefix of the key of the index without a gap, which SQLite
// uses in full to seek. It orders by the columns of the key that the scan does not pin, each in its
// direction in the key, or each in the other for a scan backward, which is the order in which
// SQLite reads the index, so it sorts nothing: unless those columns are more than
// [maxOrderedTerms], and it then reads the same rows and sorts them.
//
// A scan with Order orders by the terms of [table.sortTerms] instead, which SQLite sorts by,
// whatever the index. One with Ranges is a "union all" of the statements of its ranges, each of which seeks its own
// bounds. An OR of them would leave it to SQLite whether it seeks them or reads the whole index.
func (t *table) scanSQL(q *sqlText, ix *index, scan IndexScan, bugs bugs) ([]any, bool, error) {
	if err := t.checkIndexed(); err != nil {
		return nil, false, err
	}
	key := t.scanKey(ix, bugs)
	if len(scan.Ranges) > 0 {
		var args []any
		for i, r := range scan.Ranges {
			if i > 0 {
				q.add(" union all ")
			}
			q.add("select ")
			t.sortColumns(q, scan, t.sortedBy(scan))
			args = t.scanFrom(q, ix, key, scan.part(r), args, bugs)
		}
		t.sortPlaces(q, scan)
		return args, true, nil
	}
	q.add("select ")
	t.sortColumns(q, scan, nil)
	args := t.scanFrom(q, ix, key, scan, nil, bugs)
	if len(scan.Order) > 0 {
		t.sortTerms(q, scan)
		return args, true, nil
	}
	next := " order by "
	for i := len(scan.Equal); i < len(key); i++ {
		q.add(next).name(t.columns[key[i].Position].name)
		next = ", "
		if key[i].Descending != scan.Backward {
			q.add(" desc")
		}
	}
	return args, scan.sorts(key), nil
}

// sorts reports whether SQLite may sort the rows of the scan by the key: for an Order, and for more than [maxOrderedTerms] columns
// that the scan does not pin.
func (s IndexScan) sorts(key []KeyColumn) bool {
	return len(s.Order) > 0 || len(key)-len(s.Equal) > maxOrderedTerms
}

// sortTerms writes to q the ORDER BY of the statement of a scan with Order: a term for each column of Order,
// in its direction, and then one for each column of the primary key that Order does not name,
// ascending, or descending for a scan backward, so that no two rows are equal in all of them. A
// column that Order names orders the rows already, so a further term for it would order nothing,
// and the statement has no more terms than the table has columns, which SQLite takes.
//
// Each term of a column of Order is the column after a unary plus, which is no column of an index
// to SQLite. So SQLite sorts the rows of every such statement in one sort of all of them, also
// where the index holds the rows in the order of some or all of the terms, and reads every row of
// the scan before it gives the first: a scan with Order costs a sort, and what it reads does not
// depend on how much of it is consumed. The one exception is a scan by the primary key that pins
// the whole key: SQLite knows that it reads one row at most, and sorts nothing. A plus changes
// neither the value nor, in a table whose columns have no collation, the order of the values.
func (t *table) sortTerms(q *sqlText, scan IndexScan) {
	next := " order by "
	term := func(before string, position int, descending bool) {
		q.add(next, before).name(t.columns[position].name)
		next = ", "
		if descending {
			q.add(" desc")
		}
	}
	for _, c := range scan.Order {
		term("+", c.Position, c.Descending)
	}
	for _, position := range t.key {
		if !scan.orders(position) {
			term("", position, scan.Backward)
		}
	}
}

// sortedBy gives the positions of the columns that the terms of the ORDER BY of a scan with Order are of, in the order of
// [table.sortTerms].
func (t *table) sortedBy(scan IndexScan) []int {
	var by []int
	for _, c := range scan.Order {
		by = append(by, c.Position)
	}
	for _, position := range t.key {
		if !scan.orders(position) {
			by = append(by, position)
		}
	}
	return by
}

// sortPlaces writes to q the ORDER BY of the statement of a scan with Ranges: the terms of [table.sortTerms], each as the
// place of its column in the select list of [table.sortColumns], which is what SQLite takes after a "union all".
func (t *table) sortPlaces(q *sqlText, scan IndexScan) {
	by := t.sortedBy(scan)
	selected := t.selected(scan, by)
	next := " order by "
	for i, position := range by {
		q.add(next).number(slices.Index(selected, position) + 1)
		next = ", "
		if i < len(scan.Order) && scan.Order[i].Descending || i >= len(scan.Order) && scan.Backward {
			q.add(" desc")
		}
	}
}

// orders reports whether Order names the column at the position.
func (scan IndexScan) orders(position int) bool {
	return slices.ContainsFunc(scan.Order, func(c KeyColumn) bool { return c.Position == position })
}

// selected gives the positions of the columns that the statement of a scan selects: those that the scan asks for, and then
// those of also that are not among them.
func (t *table) selected(scan IndexScan, also []int) []int {
	if scan.Columns != nil && len(also) == 0 {
		return scan.Columns
	}
	columns := slices.Clone(scan.Columns)
	if scan.Columns == nil {
		for position := range t.columns {
			columns = append(columns, position)
		}
	}
	for _, position := range also {
		if !slices.Contains(columns, position) {
			columns = append(columns, position)
		}
	}
	return columns
}

// sortColumns writes to q the select list of the statement of a scan: every column that it asks for, in the
// order of the table, which is `*` for a scan of all of them without Order, and then those of also. For a scan with Order, each column of
// Order is selected as the term by which the statement orders by it, as [table.sortTerms] writes
// it, the column after a unary plus, which has the value of the column. SQLite then keeps the value once in what it sorts, as the
// ordering term and the selected column at once, and not twice, so what it sorts for a row is no
// longer than the row is in the table, but for a real that holds an integer, which the table keeps
// in fewer bytes.
func (t *table) sortColumns(q *sqlText, scan IndexScan, also []int) {
	if len(scan.Order) == 0 && (scan.Columns == nil || len(scan.Columns) == len(t.columns)) {
		q.add("*")
		return
	}
	columns := t.selected(scan, also)
	if len(columns) == 0 {
		q.add("null")
	}
	for i, position := range columns {
		if i > 0 {
			q.add(", ")
		}
		if scan.orders(position) {
			q.add("+")
		}
		q.name(t.columns[position].name)
	}
}

// countSQL writes to q the statement that counts the rows of the scan of [table.scanSQL], by the same
// conditions on the same index, and gives the arguments of its parameters, which are the same.
//
// It counts the values of the first column of the primary key, which no row has NULL in, and not
// count(*): SQLite runs a count(*) without conditions in one instruction of its virtual machine,
// which reads the whole table and which the progress handler of [sqlite.Stmt.StepContext] cannot
// stop, and a count of a column in a loop of instructions, which it stops.
func (t *table) countSQL(q *sqlText, ix *index, scan IndexScan, bugs bugs) []any {
	q.add("select count(").name(t.columns[t.key[0]].name).add(")")
	return t.scanFrom(q, ix, t.scanKey(ix, bugs), scan, nil, bugs)
}

// scanIndex reads the rows of the table by its index ix, or by its primary key if ix is nil, as
// scan says, which [table.checkScan] has accepted, in the order of the key or its reverse. It adds
// one to read, if that is not nil, for each row that the cache gives. A scan with Order has read
// every row within its bounds when it gives its first row, and still adds one for each row that it
// gives: [conn.unread] counts the rest. The statement must be given back, by [indexSteps.close], also
// when a panic or [runtime.Goexit] ends the reading of the rows: a statement that stays stepped
// would hold its transaction's snapshot and locks, and the connection could not close.
//
// SQLite stops the first step of the scan once ctx has ended, as [conn.start] says, and the rows
// then end with the error of ctx. The steps after the first read rows from the index or from the sort,
// one or several in one call, and run to their end.
func (c *conn) scanIndex(ctx context.Context, t *table, ix *index, scan IndexScan, read *int64) *indexSteps {
	return &indexSteps{ctx: ctx, c: c, t: t, ix: ix, scan: scan, read: read, columns: scan.Columns}
}

// indexSteps are the rows of a scan as [conn.scanIndex] reads them, one for each call of next. Whoever makes them calls
// close, also after the end and after an error.
type indexSteps struct {
	ctx  context.Context
	c    *conn
	t    *table
	ix   *index
	scan IndexScan
	read *int64
	// columns are those that the scan asks for. From the first call of next on, scan has those that its statement reads.
	columns []int
	// s is the statement of the scan from the first call of next on, and nil once it is given back.
	s       *cacheStmt
	started bool
	// With reuse the next step can overwrite the previous row in buffer.
	reuse  bool
	buffer []*s4qlpb.Value
	// With holds, s stays here after the last row, for [indexSteps.again]: shape is that of the scan that its text is of, of the
	// columns that it gives, and sorting whether SQLite sorts its rows. rests is whether s is at rest.
	holds, rests, sorting bool
	shape                 scanShape
	of                    []int
	// stale are the first arguments of s, for the planted bug heldValues.
	stale []sqlite.Value
	// ahead and left are those of [Cursor.ReadAhead], given is the number of the rows that the steps have given, in all their scans, and
	// more is whether the statement can have rows after those in batch. Without ahead, each call of SQLite reads one row, and no batch.
	ahead int
	left  *int64
	given int
	batch *sqlite.Batch
	more  bool
	// dropped counts the rows that were read into batch and not given.
	dropped int64
}

// scanShape is what the text of the statement of a scan depends on, beside the table. Only scans of a shape that is set have the
// same text.
type scanShape struct {
	set      bool
	ix       *index
	columns  []int
	backward bool
	// equal is the number of the values of Equal, and nulls has the bit of each that is NULL.
	equal int
	nulls uint64
	// lower and upper are whether there is the bound, and whether it is open.
	lower, upper [2]bool
}

// shapeOf the scan by the index ix, which is not set for a scan that no other shares its statement with by this.
func shapeOf(ix *index, scan IndexScan) scanShape {
	if len(scan.Order)+len(scan.In)+len(scan.Ranges) > 0 || len(scan.Equal) > 64 {
		return scanShape{}
	}
	bound := func(b Bound) [2]bool { return [2]bool{b.Value != nil, b.Value != nil && b.Open} }
	s := scanShape{set: true, ix: ix, columns: scan.Columns, backward: scan.Backward, equal: len(scan.Equal), lower: bound(scan.Lower), upper: bound(scan.Upper)}
	for i, v := range scan.Equal {
		if v.HasNull() {
			s.nulls |= 1 << i
		}
	}
	return s
}

// alike reports whether a scan of the shape o has the text of one of the shape s.
func (s scanShape) alike(o scanShape, bugs bugs) bool {
	if bugs.heldShape {
		// The planted bug.
		o.lower[1], o.upper[1], o.backward = s.lower[1], s.upper[1], s.backward
	}
	return s.set && o.set && s.ix == o.ix && s.backward == o.backward && s.equal == o.equal && s.nulls == o.nulls && s.lower == o.lower && s.upper == o.upper &&
		sameColumns(s.columns, o.columns)
}

// sameColumns reports whether [IndexScan.Columns] a and b ask for the same columns: nil for all of them, and an empty one for none.
func sameColumns(a, b []int) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

// again makes the steps, whose rows have ended, those of another scan of the table.
func (i *indexSteps) again(ix *index, scan IndexScan) {
	if !sameColumns(i.columns, scan.Columns) {
		i.buffer = nil
	}
	i.ix, i.scan, i.columns, i.started, i.more = ix, scan, scan.Columns, false, false
}

// next row of the scan, or nil after the last. It is not called again after that or after an error.
func (i *indexSteps) next() ([]*s4qlpb.Value, error) {
	var few fewValues
	read, ok, err := i.step(&few)
	var row []*s4qlpb.Value
	if ok {
		row, err = rowOf(read, len(i.t.columns), i.scan.Columns, i.buffer)
	}
	if err != nil {
		if i.s != nil {
			_ = i.s.Finalize()
			i.s = nil
		}
		return nil, err
	}
	if row == nil {
		if i.rests = i.holds; i.rests {
			return nil, nil
		}
		s := i.s
		i.s = nil
		return nil, i.c.keep(s)
	}
	i.given++
	if i.read != nil {
		*i.read++
	}
	if i.buffer == nil {
		row = askedOnly(row, i.scan.Columns, i.columns)
		if i.reuse {
			i.buffer = row
		}
	}
	return row, nil
}

// step to the next row, whose values it gives, in few if they fit, and report whether there is one.
func (i *indexSteps) step(few *fewValues) ([]sqlite.Value, bool, error) {
	if !i.started {
		i.started = true
		return i.first(few)
	}
	width := widthOf(len(i.t.columns), i.scan.Columns)
	read := few.take(width)
	if i.batch == nil {
		ok, err := i.s.StepRow(read)
		return read, ok, err
	}
	for !i.batch.Next(read) {
		if !i.more {
			return nil, false, nil
		}
		var err error
		// The error of a row comes before the rows that were read ahead of it. It is a failure of the cache, which can have ended the
		// transaction in SQLite, so nothing may read in it any more.
		if i.more, err = i.s.StepRows(i.batch, width, i.most()); err != nil {
			return nil, false, err
		}
		i.rests = !i.more
	}
	return read, true, nil
}

// most rows that the next call of SQLite reads: no more than the caller still takes, where that is known, and otherwise one more than
// it has taken, if that is more than it asked for. So what is read for nothing is less than what was taken, and a scan that goes
// on reads more at a time.
func (i *indexSteps) most() int {
	n := min(max(i.ahead, i.given+1), MaxReadAhead)
	if i.left != nil {
		n = int(max(1, min(int64(n), *i.left)))
	}
	return n
}

// first starts the statement of the scan and steps it to its first row, whose values it gives, in few if they fit. A statement whose step
// fails stays in s.
func (i *indexSteps) first(few *fewValues) ([]sqlite.Value, bool, error) {
	args, sorting, err := i.statement()
	if err != nil {
		return nil, false, err
	}
	i.rests = false
	width := widthOf(len(i.t.columns), i.scan.Columns)
	read := few.take(width)
	if i.ahead == 0 {
		i.giveBatch()
	} else if i.batch == nil {
		i.batch = i.c.takeBatch()
	}
	if i.ahead > 0 && !sorting {
		i.more, err = i.s.StartRows(i.ctx, args, i.batch, width, i.most())
		clear(args)
		i.rests = err == nil && !i.more
		return read, err == nil && i.batch.Next(read), err
	}
	// SQLite reads every row in the first step of a scan that it sorts, which [conn.start] takes alone, and the batch has those after it.
	ok, err := i.c.start(i.ctx, i.s.Stmt, args, sorting, read)
	clear(args)
	i.more = ok
	return read, ok, err
}

// statement puts that of the scan in s, at rest, and gives the values of its parameters, as [conn.bound] does, and whether SQLite
// sorts its rows.
func (i *indexSteps) statement() ([]sqlite.Value, bool, error) {
	var shape scanShape
	if i.holds && !i.c.bugs.turnDescBound {
		shape = shapeOf(i.ix, i.scan)
	}
	if i.s != nil && i.shape.alike(shape, i.c.bugs) {
		i.scan.Columns = i.of
		values, err := i.c.boundScan(i.scan)
		if i.c.bugs.heldValues {
			// The planted bug.
			copy(values, i.stale)
		}
		return values, i.sorting, err
	}
	i.close()
	i.scan.Columns = i.c.readColumns(i.t, i.ix, i.columns, i.scan.sorts(i.t.scanKey(i.ix, i.c.bugs)))
	q := i.c.text()
	args, sorting, err := i.t.scanSQL(q, i.ix, i.scan, i.c.bugs)
	if err != nil {
		return nil, false, err
	}
	s, err := i.c.prepareText(q)
	if err != nil {
		return nil, false, err
	}
	i.s, i.rests, i.shape, i.of, i.sorting = s, true, shape, i.scan.Columns, sorting
	values, err := i.c.bound(args)
	if i.c.bugs.heldValues {
		i.stale = slices.Clone(values)
	}
	return values, sorting, err
}

// close gives the statement of the scan back, unless next has.
func (i *indexSteps) close() {
	i.giveBatch()
	s := i.s
	if s == nil {
		return
	}
	i.s = nil
	if i.rests {
		_ = i.c.keep(s)
		return
	}
	_ = i.c.rest(s)
}

// giveBatch gives the batch back, if there is one.
func (i *indexSteps) giveBatch() {
	if i.batch != nil {
		i.dropped += int64(i.batch.Left())
		i.batch.Clear()
		i.c.batches = append(i.c.batches, i.batch)
		i.batch = nil
	}
}

// takeBatch gives an empty batch, which [indexSteps.giveBatch] gives back.
func (c *conn) takeBatch() *sqlite.Batch {
	if n := len(c.batches); n > 0 {
		b := c.batches[n-1]
		c.batches = c.batches[:n-1]
		return b
	}
	return sqlite.NewBatch()
}

// boundScan is [conn.bound] of the arguments of the scan, which is one of a [scanShape], as [table.scanConditions] gives them.
func (c *conn) boundScan(scan IndexScan) ([]sqlite.Value, error) {
	c.args = c.args[:0]
	add := func(v *s4qlpb.Value) error {
		if v == nil || v.HasNull() {
			return nil
		}
		b, err := boundValue(v)
		c.args = append(c.args, b)
		return err
	}
	for _, v := range scan.Equal {
		if err := add(v); err != nil {
			return nil, err
		}
	}
	if err := add(scan.Lower.Value); err != nil {
		return nil, err
	}
	err := add(scan.Upper.Value)
	return c.args, err
}

// start the statement s of a scan with args, and report whether it has a row, whose values are in row then. It is the step
// that reads the most: SQLite reads and sorts every row of the scan in it if the scan is sorting,
// with Order, or if its key has more than [maxOrderedTerms] columns that the scan does not pin. So SQLite stops it
// once ctx has ended, with [sqlite.Stmt.Start], and it then fails with the error of ctx. The
// statement only reads, so the transaction of the connection and its writes stay: SQLite rolls
// nothing back for a read that it stops.
//
// The step of a scan that sorts, for which sorting is set, runs under SQLite's largest length
// limit, as [conn.unlimited] says. The limit of the connection holds for args.
func (c *conn) start(ctx context.Context, s *sqlite.Stmt, args []sqlite.Value, sorting bool, row []sqlite.Value) (bool, error) {
	if !sorting {
		return s.Start(ctx, args, row)
	}
	if err := s.Bind(args); err != nil {
		return false, err
	}
	var ok bool
	err := c.unlimited(func() error {
		var err error
		ok, err = s.Start(ctx, nil, row)
		return err
	})
	return ok, err
}

// unread is the number of rows that a scan of the table read and did not give, when the loop over
// it stopped after it had given the given number: for a scan with Order, the rows of the scan, which
// the cache counts by the same conditions on the same index, in the same transaction, less those,
// and for every other scan none. The cache read them all to sort them, and does not say how many
// they were, and to step through the rest would cost a call for each. The statement of the scan is
// at rest when it is called. A count that fails gives its error, and no rows. SQLite stops the count
// once ctx has ended, and it then fails with the error of ctx, as [conn.start] says.
func (c *conn) unread(ctx context.Context, t *table, ix *index, scan IndexScan, given int64) (int64, error) {
	if len(scan.Order) == 0 {
		return 0, nil
	}
	var rows int64
	parts := []IndexScan{scan}
	if len(scan.Ranges) > 0 {
		parts = nil
		for _, r := range scan.Ranges {
			parts = append(parts, scan.part(r))
		}
	}
	for _, part := range parts {
		q := c.text()
		args := t.countSQL(q, ix, part, c.bugs)
		err := c.queryContext(ctx, q, func(s *sqlite.Stmt) error {
			rows += s.ColumnInt64(0)
			return nil
		}, args...)
		if err != nil {
			return 0, err
		}
	}
	return max(rows-given, 0), nil
}

// scanned is the table with the given name and its index that scan names, or nil for the primary
// key, for a scan that [table.checkScan] accepts on a connection with the given limit. Its error
// wraps [ErrNoIndex] if the table has no such index, and [ErrInvalid] or [ErrTooBig] as checkScan
// says.
func scanned(t *table, scan IndexScan, limit int, bugs bugs) (*index, error) {
	var ix *index
	if scan.Index != "" {
		var err error
		if ix, err = t.index(scan.Index); err != nil {
			return nil, err
		}
		if ix == nil {
			return nil, fmt.Errorf("%w: %q on the table %q", ErrNoIndex, scan.Index, t.name)
		}
	}
	return ix, t.checkScan(t.scanKey(ix, bugs), scan, limit)
}

// ScanIndex is [ReadTx.Scan] by an index of the table, or by its primary key, in the order of
// [IndexScan]. The cache seeks the bounds in that index. [ReadTx.RowsRead] counts the rows it
// gives. For a plain scan with more than 63 unpinned key columns, SQLite sorts the rows and reads
// every row within the bounds before it gives the first, even if the loop stops early.
//
// The sequence ends with an error that wraps [ErrNoTable] if there is no such table, [ErrNoIndex]
// if the table has no such index, and [ErrTooBig] for a text or a blob longer than SQLite takes.
// It wraps [ErrInvalid] for a scan that pins more columns than the key has, a bound after the last
// column of the key or that is NULL, a value that the column does not hold, a column of Order that
// the table does not have, or an In without Order, in a column beyond those that Equal pins, or with values that
// are NULL or not in ascending order, each once.
//
// A scan with Order gives the same rows in the order of the columns of Order: see
// [IndexScan.Order]. SQLite sorts them, in one sort of every row within the bounds, which it reads
// before it gives the first, whatever the index: [table.sortTerms] writes the statement so. The
// sort is SQLite's, outside the memory of Go: it holds the rows in memory up to the size of its
// page cache, and in temporary files beyond that, so a scan of any number of rows needs no more
// memory of Go than one row at a time. RowsRead counts every row that the sort read, also when the
// loop over the sequence stops early.
//
// SQLite stops the sort once ctx has ended, within 10,000 instructions of its virtual machine,
// however many rows it sorts, and the sequence then ends with the error of ctx, [context.Canceled]
// or [context.DeadlineExceeded], and no row. The transaction goes on. A stop after which the
// transaction of the cache has ended, which only an error that SQLite rolled it back for does, is a
// local failure instead: the sequence ends with an error that wraps [ErrLocal], and the instance
// stops.
func (r *ReadTx) ScanIndex(ctx context.Context, name string, scan IndexScan) iter.Seq2[[]*s4qlpb.Value, error] {
	return readScanIndex(ctx, r, name, scan)
}

// ScanPlan is the statement that [ReadTx.ScanIndex] runs for the scan, and SQLite's plan for it on
// the connection of the transaction: the details of the rows of "explain query plan", in their
// order. It fails as ScanIndex does. It reads no row, and is for tests, which check with it that the
// cache searches exactly the index and the bounds of the scan.
func (r *ReadTx) ScanPlan(ctx context.Context, name string, scan IndexScan) (string, []string, error) {
	const operation = "scan"
	if err := r.check(ctx, operation); err != nil {
		return "", nil, err
	}
	defer r.leave(ctx)
	t, err := tableFor(ctx, r, operation, name)
	if err != nil {
		return "", nil, err
	}
	ix, err := scanned(t, scan, r.c.limit, r.c.bugs)
	if err != nil {
		return "", nil, err
	}
	scan.Columns = r.c.readColumns(t, ix, scan.Columns, scan.sorts(t.scanKey(ix, r.c.bugs)))
	const explain = "explain query plan "
	q := r.c.text().add(explain)
	if _, _, err := t.scanSQL(q, ix, scan, r.c.bugs); err != nil {
		return "", nil, err
	}
	sql := string(q.b[len(explain):])
	var plan []string
	err = r.c.queryText(q, func(s *sqlite.Stmt) error {
		plan = append(plan, s.ColumnText(3))
		return nil
	})
	return sql, plan, r.d.cacheError(ctx, operation, err)
}

// RowsRead is the number of rows that the transaction has read from the cache so far: one for each
// row that a scan stepped to, whether or not the loop over the scan went on to use it, and one for
// each row that [ReadTx.Get] found, and one for each object of [ReadTx.Objects]. It depends only on the
// rows of the database and on the calls, so a test can pin how many rows a query reads.
//
// It counts the rows that SQLite gave, but for those that a [Cursor] read ahead and did not give, and not the entries of an index that SQLite looked at to
// find them. The two are the same while SQLite seeks every bound of a scan, which the statement of
// [table.scanSQL] is written for and which the tests check with SQLite's plan of it.
//
// A scan whose key has more than 63 columns that the scan does not pin is the exception: SQLite
// sorts its rows, as [table.scanSQL] says, and reads every row within the bounds of the scan
// before it gives the first. A loop over such a scan that stops early has made SQLite read them
// all, and RowsRead counts only the rows that the loop stepped to.
//
// A scan with [IndexScan.Order] is sorted too, and RowsRead counts every row that it read to sort,
// which is every row within its bounds, however early the loop over it stops: once the scan has
// given its first row, or has ended without one. When the loop stops early, the cache counts the
// rows of the scan once more, by the index alone, to know how many those were. It does not count
// them when the loop ends by a panic, after the loop ended the transaction, or after the context
// has ended, which also stops a count that runs: RowsRead then has the rows that the loop stepped
// to.
func (r *ReadTx) RowsRead() int64 {
	return r.read
}

// ScanIndex is [Tx.Scan] by an index of the table, or by its primary key, as the transaction sees
// the rows, and as [ReadTx.ScanIndex] reads and fails, also where SQLite sorts the rows and so
// reads every row within the bounds before it gives the first, and as it stops the sort when ctx
// ends: the sequence then ends with the error of ctx, which does not fail the transaction, and the
// transaction's writes stay, unless the transaction of the cache has ended under the stop, which
// stops the instance and fails the transaction. The transaction must not create or drop an index
// or a table while it scans. A loop over a scan with Order that writes rows of the table and then
// stops early makes [Tx.RowsRead] count the rows as they are when it stops.
func (tx *Tx) ScanIndex(ctx context.Context, name string, scan IndexScan) iter.Seq2[[]*s4qlpb.Value, error] {
	return readScanIndex(ctx, tx, name, scan)
}

// IndexCursor is [ReadTx.ScanIndex] as a [Cursor]. The first call of its Next starts the scan.
func (r *ReadTx) IndexCursor(ctx context.Context, name string, scan IndexScan) *Cursor {
	return &Cursor{ctx: ctx, tx: r, name: name, scan: scan, reads: true}
}

// IndexCursor is [Tx.ScanIndex] as a [Cursor]. The first call of its Next starts the scan.
func (tx *Tx) IndexCursor(ctx context.Context, name string, scan IndexScan) *Cursor {
	return &Cursor{ctx: ctx, tx: tx, name: name, scan: scan}
}

// readScanRange reads the rows of the table whose primary key is within lower and upper.
func readScanRange(ctx context.Context, tx readTx, name string, lower, upper Bound) iter.Seq2[[]*s4qlpb.Value, error] {
	return readScan(ctx, tx, name, func(t *table) (*index, IndexScan, error) {
		return nil, IndexScan{Lower: lower, Upper: upper}, t.checkBounds(tx.conn().limit, lower, upper)
	})
}

// readScanIndex reads the rows of the table by the index or primary key that scan names.
func readScanIndex(ctx context.Context, tx readTx, name string, scan IndexScan) iter.Seq2[[]*s4qlpb.Value, error] {
	return loop(&Cursor{ctx: ctx, tx: tx, name: name, scan: scan})
}

// readScan of the table with the given name by the index, or the primary key, and as the scan says
// that plan gives for the table, or ends the sequence with the error of plan. It is a loop over a
// [Cursor].
func readScan(ctx context.Context, tx readTx, name string, plan func(t *table) (*index, IndexScan, error)) iter.Seq2[[]*s4qlpb.Value, error] {
	return loop(&Cursor{ctx: ctx, tx: tx, name: name, plan: plan})
}

// loop over the rows of a cursor, which each run of the sequence starts from its beginning.
func loop(from *Cursor) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		c := new(*from)
		// A panic in the loop, or in the scan, gives the statement back, and does not count the rows that a sort read
		// and did not give.
		defer c.release()
		for {
			row, err := c.Next()
			if err != nil {
				yield(nil, err)
				return
			}
			if row == nil {
				return
			}
			if !yield(row, nil) {
				c.Close()
				return
			}
		}
	}
}

// Cursor over the rows of a scan of a transaction, which gives one row for each call of [Cursor.Next].
// Its rows, its errors, and what it counts are those of the sequence of [ReadTx.ScanIndex], whose loop
// runs over a Cursor.
//
// From the first call of Next to [Cursor.Close], to the end of its rows, or to the call of Next after
// an error, it uses the connection of the transaction as a loop over the sequence does while its body
// runs: the transaction can be closed meanwhile, and its reader stays busy. The cursors of a transaction
// are closed in the reverse order of their first calls of Next, but for those of one statement, which share
// its [SpoolUsage] and are closed in any order. A Cursor is not safe for concurrent use.
type Cursor struct {
	ctx  context.Context
	tx   readTx
	name string
	// plan gives the index and the scan for the table, or is nil for scan, by the index that it names.
	plan func(t *table) (*index, IndexScan, error)
	// reads is whether the transaction only reads, and holds, ahead, and left are what [Cursor.Hold] and [Cursor.ReadAhead] set.
	reads, holds bool
	ahead        int
	left         *int64
	// dropped counts the rows that [Cursor.Dropped] gives, but for those of rows.
	dropped int64

	started bool
	// entered is set while the cursor uses the connection of the transaction, which release gives back.
	entered bool
	// ended is set once the rows have ended, with an error or without one, and gave while the last call
	// of Next gave a row.
	ended, gave bool
	// failed is whether the rows ended with an error.
	failed bool
	reuse  bool
	t      *table
	ix     *index
	scan   IndexScan
	rows   *indexSteps
	steps  indexSteps
	// in is the position of the column of a scan for more values than its statement binds, or -1, and
	// given the number of the rows that the statement gave.
	in    int
	given int64
}

const scanOperation = "scan"

// ReuseRow lets [Cursor.Next] overwrite the previous row on each call. Call it before the
// first row, only when nothing changes a row or keeps a value past the next call or close.
func (c *Cursor) ReuseRow() {
	c.reuse = true
}

// MaxReadAhead is the largest number of rows that [Cursor.ReadAhead] lets a cursor take at once.
const MaxReadAhead = sqlite.MaxBatch

// ReadAhead lets the cursor of a transaction that only reads take the first rows, up to the given number, from the cache at once, and
// then each time as many as it has given and one more, if that is more, up to [MaxReadAhead]. Call it before the first row of a scan.
// The rows, and what [ReadTx.RowsRead] counts, stay the same, but a failure of the cache at a row comes before the rows that
// were read with it.
//
// If left is not nil, the caller keeps in it how many more rows it takes of each scan that has as many, and at least one. The
// cursor then never reads a row that the caller does not ask for, so no failure of the cache comes at such a row. Without left,
// and with rows at 1, a cursor that is closed early has read ahead fewer rows than it gave: see [Cursor.Dropped].
func (c *Cursor) ReadAhead(rows int, left *int64) {
	if c.reads {
		c.ahead, c.left = min(rows, MaxReadAhead), left
	}
}

// Dropped is the number of rows that the closed cursor read ahead and did not give. [ReadTx.RowsRead] does not count them, but for
// those of a scan with [IndexScan.Order], which reads every row before it gives one.
func (c *Cursor) Dropped() int64 { return c.dropped }

// Hold makes the cursor of a transaction that only reads keep the connection of the transaction, its table, and its statement after
// its last row, until it is closed, for the scans of [Cursor.Again], whose Columns stay as they are until then. Call it before the
// first row. After an error it holds nothing for them.
func (c *Cursor) Hold() {
	c.holds = c.reads
}

// Again starts the cursor over as the one of another scan of its table. If its rows have not ended, it closes it first.
func (c *Cursor) Again(scan IndexScan) {
	if !c.waits() {
		c.Close()
	}
	c.scan, c.started, c.ended, c.failed, c.gave, c.given = scan, false, false, false, false, 0
}

// waits reports whether the rows of a cursor that holds have ended without an error, so that it still holds its statement.
func (c *Cursor) waits() bool {
	return c.holds && c.ended && !c.failed && c.rows != nil && c.rows.s != nil
}

// Next row of the scan, or nil after the last, and after an error, when it gives back what the cursor holds.
func (c *Cursor) Next() ([]*s4qlpb.Value, error) {
	gave := c.gave
	c.gave = false
	if c.ended {
		if !c.waits() {
			c.release()
		}
		return nil, nil
	}
	row, err := c.next(gave)
	c.gave = row != nil
	if row == nil {
		c.ended, c.failed = true, err != nil
	}
	if row == nil && err == nil && !c.waits() {
		c.release()
	}
	return row, err
}

// next is [Cursor.Next] of rows that have not ended. gave is whether the call before gave a row.
func (c *Cursor) next(gave bool) ([]*s4qlpb.Value, error) {
	ctx, tx := c.ctx, c.tx
	if !c.started {
		c.started = true
		if err := c.start(); err != nil {
			return nil, err
		}
	} else if gave && !tx.open() {
		// The transaction has ended, so do not step the statement again.
		return nil, tx.Aborted()
	}
	conn := tx.conn()
	for {
		row, err := c.rows.next()
		ok, err := conn.harmless(ctx, tx.open(), err)
		if ok {
			// SQLite stopped a read for the context, which left the transaction as it was.
			return nil, err
		}
		if err != nil {
			if _, ok := tx.(*Tx); ok && conn.bugs.scanEndsAtError {
				// The planted bug.
				return nil, nil
			}
			return nil, tx.fail(ctx, scanOperation, err)
		}
		if row == nil {
			return nil, nil
		}
		if err := tx.Aborted(); err != nil {
			return nil, err
		}
		c.given++
		if c.in >= 0 && !c.scan.has(row[c.in]) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		}
		return row, nil
	}
}

// start the scan: find its table and its index, and make the rows of its statement.
func (c *Cursor) start() error {
	ctx, tx := c.ctx, c.tx
	conn := tx.conn()
	if c.entered {
		// It holds the table and the connection.
		if err := tx.Aborted(); err != nil {
			return err
		}
	} else {
		if err := tx.check(ctx, scanOperation); err != nil {
			return err
		}
		c.entered = true
		t, err := tableFor(ctx, tx, scanOperation, c.name)
		if err != nil {
			return err
		}
		c.t = t
	}
	t := c.t
	var err error
	if c.plan != nil {
		c.ix, c.scan, err = c.plan(t)
	} else {
		c.ix, err = scanned(t, c.scan, conn.limit, conn.bugs)
	}
	if err != nil {
		return err
	}
	c.in = -1
	if len(c.scan.In) > maxScanValues {
		c.in = int(t.scanKey(c.ix, conn.bugs)[c.scan.InAt].Position)
	}
	if c.rows != nil {
		c.rows.again(c.ix, c.scan)
	} else {
		c.steps = indexSteps{ctx: ctx, c: conn, t: t, ix: c.ix, scan: c.scan, read: tx.rowsRead(), columns: c.scan.Columns, reuse: c.reuse, holds: c.holds}
		c.rows = &c.steps
	}
	c.rows.ahead, c.rows.left = c.ahead, c.left
	return nil
}

// Close the cursor, which gives back the statement of the scan and the connection. If the rows have
// not ended, it is a loop over the sequence that stops early, and it counts the rows that a scan with
// [IndexScan.Order] read and did not give. Closing a closed cursor does nothing.
func (c *Cursor) Close() {
	defer c.release()
	if !c.gave || c.ended {
		return
	}
	c.gave = false
	c.rows.close()
	ctx, tx := c.ctx, c.tx
	if !tx.open() || ctx.Err() != nil {
		return
	}
	// The rows have ended, so an error of the count cannot be given through them. A local failure still
	// stops the instance, and fails a write transaction, while the error of the context does not.
	conn := tx.conn()
	unread, err := conn.unread(ctx, c.t, c.ix, c.scan, c.given)
	*tx.rowsRead() += unread
	if ok, err := conn.harmless(ctx, tx.open(), err); !ok {
		_ = tx.fail(ctx, scanOperation, err)
	}
}

// Abandon the cursor when a panic ends the reading of its rows: it is [Cursor.Close] without the
// count.
func (c *Cursor) Abandon() {
	c.release()
}

// release what the cursor holds, once.
func (c *Cursor) release() {
	c.ended = true
	if !c.entered {
		return
	}
	c.entered = false
	defer c.tx.leave(c.ctx)
	if rows := c.rows; rows != nil {
		c.rows = nil
		rows.close()
		c.dropped += rows.dropped
	}
}

// RowsRead is the number of rows that the transaction has read from the cache so far for its
// caller: by its scans and by [Tx.Get], and not by its writes or its commit. It counts them as
// [ReadTx.RowsRead] does, also for a scan whose rows SQLite sorts: of a scan with
// [IndexScan.Order] it counts every row within the bounds, and of one whose key SQLite cannot
// compare with the order of an index only the rows that the loop stepped to.
func (tx *Tx) RowsRead() int64 {
	return tx.read
}
