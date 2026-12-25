package core

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// replayed is what [replay] applied from one commit object.
type replayed struct {
	// changes is the number of changes: each table or index created or dropped, each column added,
	// each table or column renamed, each row upserted, and each row deleted.
	changes int
	// annotations that the commit object holds, which replay does not use.
	annotations int
	// bytes of the commit object that were read.
	bytes int64
}

// countingReader counts the bytes that it reads.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// replay the commit object with the given name, read from body, into the cache through c: apply
// its changes in one transaction of the cache, record its name as the position of the cache in the
// same transaction, and commit that transaction only after the reader has reported the end of the
// commit object, which is when its bytes are known to match its name. It applies results, and runs
// no SQL but its own.
//
// The commit object must be the one after the position of the cache: its parent is that position.
// It calls tick, if it is not nil, before each change, and stops with its error. It rolls back
// through wrapRollback, if it is not nil, which must call the rollback that it is given once.
//
// Its error wraps [format.ErrNewerVersion], [format.ErrMalformed], or [format.ErrNameMismatch] as
// the reader reports them; [errEnforcement] if SQLite's enforcement of foreign keys, which is off while it
// applies the commit object, cannot be switched; [errCacheMoved] for a commit object whose parent is not the position of
// the cache; and [ErrLogBroken] for a commit object that the reader accepts and that
// does not fit the cache: a table that is there already or is not there, a primary key of more
// columns than a write takes, a column position outside the table, a row or a key that does not fit
// the table, a value of the wrong storage class, a row to change or delete that is not there, a
// column to add that the table has, that is one too many, or that the rows of the table have no value
// for, a rename of a table or a column that is not there or to a name that is taken or reserved, an index on a table that is not there or on a column outside the table, an index whose name a
// table or an index has or that is reserved, an index to drop that is not there, and two rows with the same
// values in the columns of a constraint of uniqueness or of a unique index. The cache is right
// up to the parent, so such a commit object is wrong, and applying a part of it would leave the
// cache in a state that the log never had. An error of body, of tick, or of the cache is passed on
// as it is. After any error, the committed state of the cache is as it was.
//
// An error of the rollback that stops the instance, as [mustStop] says, takes precedence over all
// these errors: the transaction stayed open, or a read of the cache failed. The connection must not
// be used again.
func replay(c *conn, name format.Name, body io.Reader, tick func() error, bugs bugs, wrapRollback func(rollback func() error)) (done replayed, err error) {
	counted := &countingReader{r: body}
	r := format.NewCommitReader(counted, name)
	// ticked is whether tick ended the replay, and not the commit object.
	var ticked bool
	next := r.Next
	if bugs.recompute != nil {
		// The planted bug.
		next = recomputed(r, *bugs.recompute)
	}

	// SQLite enforces no foreign key while it applies the commit object, whose changes are in an order in
	// which a key can be broken between two of them, or have no parent yet: the writer has checked them.
	// A deferred key does not help. SQLite refuses the statement that writes a row of a child, and not the
	// commit, while the parent or the unique index of its columns is not there, and a commit object holds its
	// new indexes last. The planted bug keysInReplay leaves it on.
	if err := c.enforce(bugs.keysInReplay); err != nil {
		return done, err
	}
	defer func() {
		if enforceErr := c.enforce(true); enforceErr != nil && !c.c.Autocommit() {
			// The rollback has left the transaction open, and given the error for it.
			return
		} else if enforceErr != nil {
			err = enforceErr
		}
	}()
	if err := c.c.Exec("begin immediate"); err != nil {
		return done, err
	}
	defer func() {
		done.bytes = counted.n
		if err == nil {
			return
		}
		c.forget()
		if bugs.replayCommitsEarly && !ticked && isFromBody(err) {
			// The planted bug: what was applied before the commit object broke off is kept.
			_ = c.c.Exec("commit")
			return
		}
		rollback := func() error {
			rollbackErr := c.rollback()
			if mustStop(rollbackErr) && (!bugs.ignoreRollbackOpen || !errors.Is(rollbackErr, errRollbackOpen)) {
				// Only the rollback error is wrapped. The original error may invite a retry,
				// as it does under the planted bug.
				err = fmt.Errorf("%w, after: %v", rollbackErr, err)
			}
			return rollbackErr
		}
		if wrapRollback != nil {
			wrapRollback(rollback)
			return
		}
		_ = rollback()
	}()

	position, err := c.position()
	if err != nil {
		return done, err
	}
	header, err := r.Header()
	if err != nil {
		return done, err
	}
	parent, err := format.NameFromBytes(header.GetParent())
	if err != nil {
		return done, err
	}
	if parent != position {
		return done, authentic(r, fmt.Errorf("%w: the commit object %v has the parent %v, and the cache is at %v", errCacheMoved, name, parent, position))
	}

	// out holds the rows that a later row of the commit object must write again.
	out := &displaced{c: c, refuses: bugs.swapRefused}
	// again holds the renames of the planted bug renamedTwice.
	var again []func() error
	for {
		change, annotation, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if bugs.unchecked && errors.Is(err, format.ErrNameMismatch) {
			// The planted bug.
			break
		}
		if err != nil {
			return done, err
		}
		if annotation != nil {
			done.annotations++
			continue
		}
		if ur := change.GetUpsertRows(); bugs.replayFirstColumn && ur != nil {
			// The planted bug.
			if err := dropByFirstColumn(c, ur); err != nil {
				return done, err
			}
		}
		if tick != nil {
			if err := tick(); err != nil {
				ticked = true
				return done, err
			}
		}
		if rc := change.GetRenameColumn(); bugs.renamedTwice && rc != nil {
			// The planted bug.
			again = append(again, renameAgain(c, rc))
		}
		n, err := apply(c, change, out)
		if err != nil {
			kind := bugs.classify(err)
			if kind == kindLocal && bugs.localAsBroken {
				// The planted bug.
				kind = kindOther
			}
			if kind != kindOther || errors.Is(err, ErrCacheVersion) {
				return done, err
			}
			if !errors.Is(err, ErrLogBroken) {
				err = fmt.Errorf("%w: %w", ErrLogBroken, err)
			}
			return done, authentic(r, fmt.Errorf("commit object %v: %w", name, err))
		}
		done.changes += n
	}

	for _, rename := range again {
		if err := rename(); err != nil {
			return done, err
		}
	}
	if err := out.end(); err != nil {
		if !errors.Is(err, ErrLogBroken) {
			return done, err
		}
		return done, authentic(r, fmt.Errorf("commit object %v: %w", name, err))
	}
	if err := c.setPosition(name); err != nil {
		return done, err
	}
	c.forget()
	if err := c.c.Exec("commit"); err != nil {
		return done, err
	}
	return done, nil
}

// isFromBody reports whether err is an error of reading a commit object, and none of the cache or
// of the checks of [replay].
func isFromBody(err error) bool {
	return classify(err) == kindOther && !isSQLite(err) && !errors.Is(err, ErrLogBroken) && !errors.Is(err, ErrCacheVersion) && !errors.Is(err, errCacheMoved)
}

// errCacheMoved is wrapped by the error of [replay] for a cache that is not at the parent of the
// commit object, of which replay then applies nothing.
var errCacheMoved = errors.New("the cache is not at the parent of the commit object")

// authentic returns refusal if the bytes of the commit object that r reads match its name, which r
// knows at the end. Until then nothing that r handed out can be trusted, so a commit object that
// was damaged on its way must not be refused for what it seems to hold. If r fails before its end,
// authentic returns that error.
func authentic(r *format.CommitReader, refusal error) error {
	for {
		_, _, err := r.Next()
		if errors.Is(err, io.EOF) {
			return refusal
		}
		if err != nil {
			return err
		}
	}
}

// displaced holds the primary keys of the rows that a replay took out of their tables because an
// upserted row has their unique values, and that no later row of the commit object has written yet. The
// rows of a commit object can pass through a state in which two have the same unique values, as where
// two rows exchange theirs, and no order of them avoids that. In the state that the commit leaves no two
// have, so each row that was in the way is one that the commit object writes after it, with all its
// columns, and at its end none is left. The keys of each table are in a temporary table of the cache, so
// that a commit can change any number of rows.
type displaced struct {
	c *conn
	// tables are the names of the temporary tables, by the folded names of the tables of the keys, and
	// temps how many there were.
	tables map[string]string
	temps  int
	// refuses is the planted bug swapRefused.
	refuses bool
}

// upsert the row into the table t, which has a constraint of uniqueness or a unique index, and take out
// each row with another key that has its unique values. It fails as [conn.upsert] does.
func (d *displaced) upsert(t *table, row []*s4qlpb.Value) error {
	key := t.keyOf(row)
	existed, err := d.c.exists(t, key)
	if err != nil {
		return err
	}
	err = d.c.upsert(t, row, existed)
	var duplicate *UniqueError
	if errors.As(err, &duplicate) && !d.refuses {
		if err := d.displace(t, row); err != nil {
			return err
		}
		err = d.c.upsert(t, row, existed)
	}
	if err != nil {
		return err
	}
	name, ok := d.tables[fold(t.name)]
	if !ok {
		return nil
	}
	return d.c.exec(fmt.Sprint("delete from temp.", quote(name), " where (", keyColumns("", len(t.key)), ") = (", placeholders(len(t.key)), ")"), values(key)...)
}

// displace deletes each row of the table t with another key than row that has the unique values of
// row, and keeps its key.
func (d *displaced) displace(t *table, row []*s4qlpb.Value) error {
	name, ok := d.tables[fold(t.name)]
	if !ok {
		d.temps++
		name = fmt.Sprint("s4ql_aside_", d.temps)
		if err := d.c.createKeyTable(t, name, nil); err != nil {
			return err
		}
		if d.tables == nil {
			d.tables = map[string]string{}
		}
		d.tables[fold(t.name)] = name
	}
	for _, ix := range t.indexes {
		if !ix.unique {
			continue
		}
		var conditions []string
		args := values(t.keyOf(row))
		for _, c := range ix.columns {
			args = append(args, row[c.Position])
			conditions = append(conditions, fmt.Sprint(quote(t.columns[c.Position].name), " = ?", len(args)))
		}
		// "=" finds no row for a NULL, which is no value of another row. The keys are read before their rows
		// are deleted, since SQLite builds a record of what RETURNING gives, which can be longer than the
		// length limit where the row is not: a table keeps a real that holds an integer in fewer bytes.
		var keys [][]*s4qlpb.Value
		if err := d.c.query(fmt.Sprint("select ", t.columnList(t.key), " from main.", quote(t.name), " where ", strings.Join(conditions, " and "),
			" and (", t.columnList(t.key), ") is not (", placeholders(len(t.key)), ")"), func(s *sqlite.Stmt) error {
			key, err := readRow(s, 0, len(t.key))
			keys = append(keys, key)
			return err
		}, args...); err != nil {
			return err
		}
		for _, key := range keys {
			if _, err := d.c.delete(t, key); err != nil {
				return err
			}
			if err := d.c.exec(fmt.Sprint("insert into temp.", quote(name), " values (", placeholders(len(t.key)), ")"), values(key)...); err != nil {
				return err
			}
		}
	}
	return nil
}

// drop the keys of the table t, which the commit object drops, or fail as [displaced.end] does.
func (d *displaced) drop(t *table) error {
	name, ok := d.tables[fold(t.name)]
	if !ok {
		return nil
	}
	n, err := d.c.count(fmt.Sprint("select 1 from temp.", quote(name), " limit 1"))
	if err != nil {
		return err
	}
	if n > 0 {
		return brokenf("it writes a row of the table %q with the unique values of another row, which it does not change", t.name)
	}
	delete(d.tables, fold(t.name))
	d.c.forget()
	return d.c.c.Exec("drop table temp." + quote(name))
}

// end of the commit object: it fails with [ErrLogBroken] for a row that was taken out and that no later
// row of the commit object wrote again, and drops the temporary tables.
func (d *displaced) end() error {
	for folded := range d.tables {
		t, err := d.c.lookUp(folded)
		if err != nil {
			return err
		}
		if err := d.drop(t); err != nil {
			return err
		}
	}
	return nil
}

// apply one change to the cache, and return how many tables, indexes, and rows it changed. out holds the
// rows that the changes before it took out.
func apply(c *conn, change *s4qlpb.Change, out *displaced) (int, error) {
	switch change.WhichKind() {
	case s4qlpb.Change_CreateTable_case:
		ct := change.GetCreateTable()
		if reserved(ct.GetTable()) {
			return 0, brokenf("it creates the table %q, whose name is reserved", ct.GetTable())
		}
		if len(ct.GetPrimaryKey()) > maxKeyColumns {
			return 0, brokenf("it creates the table %q with a primary key of %v columns, where the limit is %v", ct.GetTable(), len(ct.GetPrimaryKey()), maxKeyColumns)
		}
		for _, u := range ct.GetUnique() {
			if len(u.GetColumns()) > maxKeyColumns {
				return 0, brokenf("it creates the table %q with a constraint of uniqueness of %v columns, where the limit is %v", ct.GetTable(), len(u.GetColumns()), maxKeyColumns)
			}
		}
		existing, err := c.lookUp(ct.GetTable())
		if err != nil {
			return 0, err
		}
		if existing != nil {
			return 0, brokenf("it creates the table %q, and the table %q exists", ct.GetTable(), existing.name)
		}
		_, ix, err := c.lookUpIndex(ct.GetTable())
		if err != nil {
			return 0, err
		}
		if ix != nil {
			return 0, brokenf("it creates the table %q, and the index %q exists", ct.GetTable(), ix.name)
		}
		return 1, c.create(newTable(ct))

	case s4qlpb.Change_DropTable_case:
		t, err := existingTable(c, change.GetDropTable().GetTable(), "drops")
		if err != nil {
			return 0, err
		}
		if err := out.drop(t); err != nil {
			return 0, err
		}
		return 1, c.drop(t)

	case s4qlpb.Change_AddColumn_case:
		return applyAddColumn(c, change.GetAddColumn())

	case s4qlpb.Change_RenameColumn_case:
		return applyRenameColumn(c, change.GetRenameColumn())

	case s4qlpb.Change_RenameTable_case:
		return applyRenameTable(c, change.GetRenameTable())

	case s4qlpb.Change_UpsertRows_case:
		return applyUpsertRows(c, change.GetUpsertRows(), out)

	case s4qlpb.Change_DeleteRows_case:
		dr := change.GetDeleteRows()
		t, err := existingTable(c, dr.GetTable(), "deletes rows of")
		if err != nil {
			return 0, err
		}
		for i, key := range dr.GetPrimaryKeys() {
			if err := t.checkKey(key.GetValues(), c.limit); err != nil {
				return 0, brokenf("key %v that it deletes: %v", i, err)
			}
			found, err := c.delete(t, key.GetValues())
			if err != nil {
				return 0, err
			}
			if !found {
				return 0, brokenf("it deletes a row of the table %q that is not there, key %v of its batch", t.name, i)
			}
		}
		return len(dr.GetPrimaryKeys()), nil

	case s4qlpb.Change_CreateIndex_case:
		return applyCreateIndex(c, change.GetCreateIndex())

	case s4qlpb.Change_DropIndex_case:
		return applyDropIndex(c, change.GetDropIndex().GetIndex())
	}
	// The reader hands out no change of another kind.
	return 0, brokenf("it holds a change of kind %v", change.WhichKind())
}

// existingTable with the given name, which the commit object does something to, as doing says.
func existingTable(c *conn, name, doing string) (*table, error) {
	t, err := c.lookUp(name)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, brokenf("it %v the table %q, which does not exist", doing, name)
	}
	return t, nil
}

// applyUpsertRows to the cache. If the batch lists every column of the table, each row is
// inserted, or replaces the row with the same primary key. If it lists only some, each row is
// there already, and only the listed columns change. A batch for a table with a constraint of
// uniqueness or a unique index must list every column, since a row that is there may have been taken
// out: see [displaced].
func applyUpsertRows(c *conn, ur *s4qlpb.UpsertRows, out *displaced) (int, error) {
	t, err := existingTable(c, ur.GetTable(), "upserts rows of")
	if err != nil {
		return 0, err
	}
	positions := make([]int, len(ur.GetColumns()))
	// parameter of each column of the table that the batch lists, from 1, or 0.
	parameter := make([]int, len(t.columns))
	for i, position := range ur.GetColumns() {
		if position >= uint32(len(t.columns)) {
			return 0, brokenf("it upserts column %v of the table %q, which has %v columns", position, t.name, len(t.columns))
		}
		positions[i] = int(position)
		parameter[position] = i + 1
	}

	// The reader refuses a column that is listed twice, so a batch with as many columns as the
	// table lists them all.
	full := len(positions) == len(t.columns)
	unique := t.hasUnique()
	if unique && !full {
		return 0, brokenf("it changes some columns of rows of the table %q, which has unique values", t.name)
	}
	var sql string
	if full {
		sql = fmt.Sprint("insert or replace into main.", quote(t.name), " (", t.columnList(positions), ") values (", placeholders(len(positions)), ")")
	} else {
		var sets, conditions []string
		for position, c := range t.columns {
			switch {
			case t.inKey[position] && parameter[position] == 0:
				return 0, brokenf("it changes some columns of rows of the table %q without the primary-key column %q", t.name, c.name)
			case t.inKey[position]:
				conditions = append(conditions, fmt.Sprint(quote(c.name), " = ?", parameter[position]))
			case parameter[position] != 0:
				sets = append(sets, fmt.Sprint(quote(c.name), " = ?", parameter[position]))
			}
		}
		if len(sets) == 0 {
			// Only the primary key is listed, so nothing changes, and the row must still be there.
			sql = fmt.Sprint("select 1 from main.", quote(t.name), " where ", strings.Join(conditions, " and "))
		} else {
			sql = fmt.Sprint("update main.", quote(t.name), " set ", strings.Join(sets, ", "), " where ", strings.Join(conditions, " and "), " returning 1")
		}
	}

	for i, row := range ur.GetRows() {
		for j, v := range row.GetValues() {
			if err := t.checkValue(positions[j], v, c.limit); err != nil {
				return 0, brokenf("row %v that it upserts: %v", i, err)
			}
		}
		if unique {
			ordered := make([]*s4qlpb.Value, len(positions))
			for j, v := range row.GetValues() {
				ordered[positions[j]] = v
			}
			if err := out.upsert(t, ordered); err != nil {
				return 0, err
			}
			continue
		}
		n, err := c.count(sql, values(row.GetValues())...)
		if err != nil {
			return 0, err
		}
		if !full && n != 1 {
			return 0, brokenf("it changes some columns of a row of the table %q that is not there, row %v of its batch", t.name, i)
		}
	}
	return len(ur.GetRows()), nil
}
