package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store"
)

// Tx is a write transaction. One runs at a time for each database: [DB.Begin] waits for the one
// before it. It changes the cache in a transaction of the cache's write connection, so it reads
// its own writes, and nothing else sees them until [Tx.Commit] has committed them. It ends with
// [Tx.Commit] or [Tx.Rollback], and must end with one of them.
//
// A transaction is not safe for concurrent use. If the instance stops serving while a transaction
// is open, every call of the transaction fails, and it is not committed. If the instance has lost
// its lease, it ends the transaction unless it is committing, so that it can take the lease back:
// every later call then fails with an error that wraps [ErrTxLeaseLost], and Rollback returns nil,
// unless the instance has stopped, whose error they all give then. See [DB.endForLease]. After a
// call fails with an error of the cache, the transaction can only be rolled back.
type Tx struct {
	d *DB
	c *conn
	// parent is the position of the cache when the transaction began: the head of the log that its
	// commit object follows.
	parent format.Name

	// tables that the transaction has changed and that are there now, by the fold of the name that each
	// has now, and all that it has changed, in the order in which it first changed them: a table that it
	// dropped is only in order.
	tables map[string]*txTable
	order  []*txTable
	// schema holds what the transaction has done to the schema of the tables, in the order in which it
	// did it, over all tables, without the changes of most tables that it created and dropped, as
	// [Tx.pruneSchema] says.
	schema []schemaChange
	// free is [conn.free] as it was when the transaction began, which a rollback brings back.
	free []freeKeys
	// notes holds the annotations, which a commit object holds after all its changes.
	notes       *spool
	annotations int

	// droppedIndexes are the names of the indexes that existed when the transaction began and that
	// it dropped, in the order in which it dropped them, and createdIndexes the folded names of the
	// indexes that it created and that exist. An index that went with its table when the
	// transaction dropped the table is in neither.
	droppedIndexes []string
	createdIndexes map[string]bool

	// read counts the rows that the scans and the gets of the transaction have read from the cache.
	read int64

	// saved is the state at the savepoint that is open, or nil.
	saved *savepoint

	// failed is the error after which the transaction can only be rolled back.
	failed error
	done   bool

	// ending is set when [Tx.Commit] or [Tx.Rollback] begins, after which the lease task leaves the
	// transaction alone, lease when the lease task has ended it, and waitRelease when [Tx.end] ran
	// while a call still used the connection so the last call to leave gives back the writer lock.
	// [DB.mu] guards all three.
	ending      bool
	lease       *leaseEnd
	waitRelease bool
}

// leaseEnd is the end of a write transaction by the lease task, because the instance lost its
// lease: see [DB.endForLease]. It is guarded by [DB.mu].
type leaseEnd struct {
	// err is the error of every later call of the transaction, and reason why the instance did not
	// serve, in a word.
	err    error
	reason string
	// at is when the lease task ended the transaction, by the monotonic clock.
	at time.Duration
	// waited is whether a call of the transaction ran then, which ends the transaction when it
	// leaves, and done whether the end is under way or over: the roll back of the transaction of
	// the cache, and the release of the writer lock.
	waited, done bool
}

// savepoint is what [Tx.RollbackTo] restores of a transaction, beside the cache, which SQLite's
// savepoint restores: what it had done to each table, and the number of its annotations.
type savepoint struct {
	// tables are copies of the entries of [Tx.order], in their order, and schema a copy of [Tx.schema].
	tables []txTable
	schema []schemaChange
	// free is [conn.free] at the savepoint.
	free        []freeKeys
	annotations int
	// droppedIndexes and createdIndexes are copies of those of the transaction.
	droppedIndexes []string
	createdIndexes map[string]bool
}

// schemaChange is a change of the schema of a table that a transaction made: a create, a drop, or a
// rename of the table, or an added, a renamed, or a dropped column, as the commit object holds it.
type schemaChange struct {
	// table is the place of the table in [Tx.order].
	table  int
	change *s4qlpb.Change
}

// txTable is what a transaction has done to one table, which keeps its entry when it is renamed. With
// the changes of the table in [Tx.schema], it is all that the transaction needs to write its changes of
// the table when it commits.
type txTable struct {
	// place of the entry in [Tx.order].
	place int
	// folded is the fold of the name that the table has now, or had when the transaction dropped it.
	folded string
	// created is whether the transaction created the table. All its rows are new.
	created bool
	// dropped is whether the transaction dropped the table.
	dropped bool
	// touched and existed are the names of the two temporary tables that hold primary keys of the
	// rows that the transaction upserted or deleted in a table that existed when it began: touched
	// all of them, and existed those of the rows that existed then. Both are empty if there are
	// none. The keys are in the cache, not in memory, so that a transaction can change any number of
	// rows. A temporary table holds a key and nothing else, so that SQLite never refuses a key there
	// as too big when it took the row in the table: see [Tx.touch]. Both are of [conn.takeKeys], with the
	// shape of it.
	touched, existed, shape string
}

// Begin a write transaction, waiting until no other is open. It fails at once, and whenever the
// instance stops serving while it waits, with an error that wraps [ErrNoLease] or [ErrStopped],
// with the error of the wait if ctx is done first, and with one that wraps [ErrBusy] if the cache
// is locked.
func (d *DB) Begin(ctx context.Context) (*Tx, error) {
	if err := d.acquireServing(ctx, d.writerLock); err != nil {
		return nil, d.refused(ctx, "begin", err)
	}
	if err := d.use(d.w); err != nil {
		d.writerLock.Release(ctx)
		return nil, err
	}
	if err := d.w.exec("begin immediate"); err != nil {
		if d.bugs.beginStopsLate {
			// The planted bug.
			d.unuse(d.w)
			d.writerLock.Release(ctx)
			d.host.Yield(ctx, "core: a begin between the writer lock and the stop")
			return nil, d.cacheError(ctx, "begin", err)
		}
		return nil, d.beginError(ctx, err)
	}
	parent, err := d.w.position()
	if err == nil {
		err = d.w.refresh()
	}
	if err != nil {
		if rollbackErr := d.w.rollback(); mustStop(rollbackErr) {
			err = rollbackErr
		}
		return nil, d.beginError(ctx, err)
	}

	// The transaction is recorded, and the connection given back, in the critical section that finds
	// the instance serving, so that the lease task, which ends the transaction when the instance has
	// lost its lease, either finds it or finds no transaction that can still begin.
	tx := &Tx{d: d, c: d.w, parent: parent, tables: map[string]*txTable{}, free: d.w.savedKeys()}
	d.mu.Lock()
	err = d.usableLocked()
	if err == nil {
		d.writing = tx
		d.w.users--
	}
	d.mu.Unlock()
	if err != nil {
		if rollbackErr := d.w.rollback(); mustStop(rollbackErr) {
			return nil, d.refused(ctx, "begin", d.beginError(ctx, rollbackErr))
		}
		d.unuse(d.w)
		d.writerLock.Release(ctx)
		return nil, d.refused(ctx, "begin", err)
	}
	return tx, nil
}

// beginError turns an error of the cache in [DB.Begin] into the error to return, gives back the write
// connection, and frees the writer lock, also if the logger panics. The stop for a local failure comes
// before the lock is free, so that no other writer begins, and commits, on a cache that has failed. An
// error that says that the cache is busy stops nothing, so no other writer waits while it is logged.
func (d *DB) beginError(ctx context.Context, err error) error {
	free := sync.OnceFunc(func() {
		d.unuse(d.w)
		d.writerLock.Release(ctx)
	})
	defer free()
	if classify(err) == kindBusy && !mustStop(err) {
		free()
	}
	return d.cacheError(ctx, "begin", err)
}

// Position of the cache when the transaction began: the name of the commit object whose state the
// transaction started from, or [format.EmptyLog].
func (tx *Tx) Position() format.Name {
	return tx.parent
}

// check that the transaction can go on with the given operation, and use its connection for the
// call, which gives it back with [Tx.leave].
func (tx *Tx) check(ctx context.Context, operation string) error {
	if err := tx.state(); err != nil {
		return err
	}
	if err := tx.d.usable(); err != nil {
		return tx.d.refused(ctx, operation, err)
	}
	if err := tx.use(); err != nil {
		return err
	}
	tx.c.enterBudget(ctx)
	return nil
}

// state of the transaction: [ErrTxDone] if it has ended, the error of the stop if the instance has
// stopped, the error of the end by the lease task, the error after which it can only be rolled back,
// or nil. The stop comes before the rest, so that every call after it carries its cause, but for the
// error after which the transaction can only be rolled back if that error carries the stop itself.
func (tx *Tx) state() error {
	tx.d.mu.Lock()
	defer tx.d.mu.Unlock()
	return tx.stateLocked()
}

// stateLocked is [Tx.state] with [DB.mu] held.
func (tx *Tx) stateLocked() error {
	if tx.done {
		return ErrTxDone
	}
	stopped, lease := tx.d.stopped, tx.lease
	switch {
	case stopped != nil && errors.Is(tx.failed, stopped):
		return tx.failed
	case stopped != nil:
		return stopped
	case lease != nil:
		return lease.err
	}
	return tx.failed
}

// Lost is nil unless the instance ended the transaction because it lost its lease. It is then the
// error that every call of the transaction gives until Commit or Rollback, unless the instance has
// stopped, whose error they give then; it wraps [ErrTxLeaseLost], and Lost goes on giving it after
// them.
func (tx *Tx) Lost() error {
	tx.d.mu.Lock()
	defer tx.d.mu.Unlock()
	if tx.lease == nil {
		return nil
	}
	return tx.lease.err
}

// use the connection of the transaction for a call, unless the lease task has ended the
// transaction, in the same critical section in which the lease task looks whether a call uses it.
func (tx *Tx) use() error {
	tx.d.mu.Lock()
	defer tx.d.mu.Unlock()
	if tx.lease != nil {
		return tx.lease.err
	}
	return tx.d.useLocked(tx.c)
}

// useToEnd is [Tx.use] for [Tx.Commit] and [Tx.Rollback], which marks the transaction as ending
// first, so that the lease task does not end it under them. It fails with the error of the end by
// the lease task, before it marks anything, if there was one.
func (tx *Tx) useToEnd() error {
	tx.d.mu.Lock()
	defer tx.d.mu.Unlock()
	if tx.lease != nil {
		return tx.lease.err
	}
	tx.ending = true
	if err := tx.d.useLocked(tx.c); err != nil {
		return err
	}
	tx.c.pushBudget(nil)
	return nil
}

// leave a call of the transaction, which [Tx.check] began. If the lease task or the caller has
// ended the transaction while the call ran, the last call to leave cleans up the connection and
// gives back the writer lock.
//
// A call that finds nothing to clean up gives back the connection in the critical section in which
// it looked. So the lease task and [Tx.end], which look under the same mutex whether a call uses the
// connection, either are seen by the last call, which then cleans up, or see that no call is left,
// and clean up themselves. Exactly one side gives back the writer lock.
func (tx *Tx) leave(ctx context.Context) {
	tx.c.leaveBudget()
	d := tx.d
	d.mu.Lock()
	last := tx.c.users == 1
	switch {
	case last && tx.lease != nil && !tx.lease.done:
		tx.lease.done = true
		d.mu.Unlock()
		tx.endForLease(ctx)
	case last && tx.waitRelease:
		tx.waitRelease = false
		d.mu.Unlock()
		tx.c.settle()
		d.unuse(tx.c)
		d.writerLock.Release(ctx)
	default:
		if d.bugs.leaveInTwoLooks {
			// The planted bug. The goroutine can stand still for any time between the two.
			d.mu.Unlock()
			d.host.Yield(ctx, "core: a call of a write transaction between its two looks")
			_ = d.host.Sleep(ctx, time.Duration(d.host.Uint64()%uint64(time.Second)))
			d.mu.Lock()
		}
		d.unuseLocked(tx.c)
		d.mu.Unlock()
	}
}

// endForLease rolls back the transaction of the cache, gives back its connection, and frees the
// writer lock, for a transaction that the lease task has ended: see [DB.endForLease]. The caller
// uses the connection, as the only one, and has set [leaseEnd.done].
func (tx *Tx) endForLease(ctx context.Context) {
	d := tx.d
	tx.c.settle()
	tx.c.free = tx.free
	var err error
	if tx.c.c.Autocommit() {
		// SQLite has rolled the transaction of the cache back for an error, such as an I/O error of a
		// call that ran, which stopped the instance or stops it now, as in [Tx.Rollback]. The
		// transaction is rolled back, and there is nothing left to roll back.
		_ = d.cacheError(ctx, "rollback", errTxEnded)
	} else {
		err = d.cacheError(ctx, "rollback", tx.c.rollback())
	}
	d.mu.Lock()
	d.writing = nil
	e := *tx.lease
	d.mu.Unlock()
	d.unuse(tx.c)
	d.writerLock.Release(ctx)

	outcome, level := "rolled_back", slog.LevelInfo
	if err != nil {
		outcome, level = "failed", slog.LevelWarn
	}
	d.event(ctx, level, eventTxEnded, slog.String(attrOutcome, outcome), slog.String(attrReason, e.reason),
		slog.String(attrParent, tx.parent.String()), slog.Bool(attrTxWaited, e.waited),
		slog.Duration(attrDurationTotal, d.host.Monotonic()-e.at), errAttr(err))
}

// Serving returns nil if the instance serves now, as [DB.Begin] requires it: it holds the lease, its
// cache is caught up, and the lease is valid by both clocks. Otherwise it returns the error of the
// stop, or one that wraps [ErrNoLease]. It is the check before each statement of a transaction that
// spans statements, so that such a statement is refused as a statement of its own would be. The other
// calls of a transaction that is open do not look at the clocks, because its commit is judged by its
// manifest swap. It also fails with [ErrTxDone] on a transaction that has ended, and with the error
// after which the transaction can only be rolled back.
//
// It looks at the transaction and at the instance at one moment: an instance that has ended the
// transaction can serve again by the next.
func (tx *Tx) Serving(ctx context.Context) error {
	d := tx.d
	d.mu.Lock()
	if err := tx.stateLocked(); err != nil {
		d.mu.Unlock()
		return err
	}
	if d.bugs.servingInTwoLooks {
		// The planted bug.
		d.mu.Unlock()
		d.host.Yield(ctx, "core: the check of a statement between its two looks")
		d.mu.Lock()
	}
	err := d.servingLocked()
	d.mu.Unlock()
	if err != nil {
		return tx.d.refused(ctx, "statement", err)
	}
	return nil
}

// Savepoint marks the state of the transaction, which [Tx.RollbackTo] restores and [Tx.Release]
// keeps, so that a statement in a transaction of several statements can fail without an effect, as
// SQLite's statement does. One savepoint is open at a time. It fails as the calls that change the
// transaction do, and with an error that wraps [ErrInvalid] while a savepoint is open.
func (tx *Tx) Savepoint(ctx context.Context) error {
	const operation = "savepoint"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	if tx.saved != nil {
		return invalidf("a savepoint while one is open")
	}
	if err := tx.c.exec("savepoint s4ql_statement"); err != nil {
		return tx.fail(ctx, operation, err)
	}
	sp := &savepoint{annotations: tx.annotations, free: tx.c.savedKeys()}
	tx.saveIndexes(sp)
	for _, e := range tx.order {
		sp.tables = append(sp.tables, *e)
	}
	sp.schema = slices.Clone(tx.schema)
	tx.saved = sp
	return nil
}

// Release the savepoint that is open: the transaction keeps what it did since. It does not need the
// instance to serve, because nothing is read or written then. It fails with an error that wraps
// [ErrInvalid] if no savepoint is open, with [ErrTxDone] on a transaction that has ended, with the
// error after which the transaction can only be rolled back, and with the error of the stop on an
// instance that has stopped, without running. After an error of the cache, the transaction can only
// be rolled back.
func (tx *Tx) Release(ctx context.Context) error {
	const operation = "release"
	if err := tx.checkOpen(); err != nil {
		return err
	}
	defer tx.leave(ctx)
	if tx.saved == nil {
		return invalidf("a release without a savepoint")
	}
	tx.saved = nil
	return tx.fail(ctx, operation, tx.c.exec("release s4ql_statement"))
}

// RollbackTo the savepoint that is open, and end it: the transaction is as it was at
// [Tx.Savepoint], in the cache and in what it commits. It does not need the instance to serve. It
// fails as [Tx.Release] does. An annotation cannot be taken back, so a rollback to a savepoint
// before which the transaction had fewer annotations fails the transaction, which can then only be
// rolled back.
func (tx *Tx) RollbackTo(ctx context.Context) error {
	const operation = "rollback to"
	if err := tx.checkOpen(); err != nil {
		return err
	}
	defer tx.leave(ctx)
	sp := tx.saved
	if sp == nil {
		return invalidf("a rollback to no savepoint")
	}
	tx.saved = nil
	if tx.annotations != sp.annotations {
		tx.failed = fmt.Errorf("the transaction can only be rolled back, after: %w", invalidf("a rollback to a savepoint before an annotation"))
		return tx.failed
	}
	// The schema of the cache may change back, so nothing that was looked up or prepared stays.
	tx.c.forget()
	if err := tx.c.c.Exec("rollback to s4ql_statement"); err != nil {
		return tx.fail(ctx, operation, err)
	}
	if err := tx.c.c.Exec("release s4ql_statement"); err != nil {
		return tx.fail(ctx, operation, err)
	}
	tx.c.forget()
	tx.c.free = sp.free
	changed := tx.order
	tx.tables = make(map[string]*txTable, len(sp.tables))
	tx.order = make([]*txTable, len(sp.tables))
	for i := range sp.tables {
		e := sp.tables[i]
		tx.order[i] = &e
		if !e.dropped {
			tx.tables[e.folded] = &e
		}
	}
	if tx.d.bugs.renameUndoneKept {
		// The planted bug.
		for _, c := range tx.schema[min(len(sp.schema), len(tx.schema)):] {
			if (c.change.HasRenameColumn() || c.change.HasRenameTable()) && c.table < len(sp.tables) {
				sp.schema = append(sp.schema, c)
			}
		}
	}
	if since := tx.schema[min(len(sp.schema), len(tx.schema)):]; tx.d.bugs.dropNotRolledBack && hasDrop(since) {
		// The planted bug.
		tx.keepChanged(changed)
		sp.schema = append(sp.schema, since...)
	}
	tx.schema = sp.schema
	tx.restoreIndexes(sp)
	return nil
}

// checkOpen is [Tx.check] for a call that needs only the connection, and not the instance to serve.
func (tx *Tx) checkOpen() error {
	if err := tx.state(); err != nil {
		return err
	}
	if err := tx.use(); err != nil {
		return err
	}
	tx.c.pushBudget(nil)
	return nil
}

// fail leaves the transaction rollback-only after a cache error. A local
// I/O failure also stops the instance. A temporary space refusal on a
// scan or inside a statement savepoint leaves the transaction usable.
func (tx *Tx) fail(ctx context.Context, operation string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sqlite.ErrTempLimit) {
		// A scan changes nothing. A write needs its savepoint to undo
		// earlier changes. In both cases the transaction must still exist.
		if tx.c.c.Autocommit() {
			err = errTxEnded
		} else if tx.saved != nil || operation == "scan" {
			return tx.d.cacheError(ctx, operation, err)
		}
	}
	if tx.d.bugs.writeFailsTxOnly && isWriteFailure(err) {
		// The planted bug.
		err = fmt.Errorf("%w: %v: %w", ErrLocal, operation, err)
	} else {
		err = tx.d.cacheError(ctx, operation, err)
	}
	if tx.failed == nil {
		tx.failed = fmt.Errorf("the transaction can only be rolled back, after: %w", err)
	}
	return err
}

func (tx *Tx) conn() *conn      { return tx.c }
func (tx *Tx) open() bool       { return !tx.done }
func (tx *Tx) rowsRead() *int64 { return &tx.read }

// Aborted is nil while rows that a statement of the transaction read can still be given, those of a scan
// and those that it holds outside the cache, such as those of a [ReadSpool]. Otherwise it is the error
// with which they end at the next row: [ErrTxDone] once the transaction has ended, the error of the stop
// once the instance has stopped, or an error that wraps [ErrTxLeaseLost] once the instance has lost its
// lease and has ended the transaction or is about to. The stop comes before the lease, as in [Tx.state].
// A lease that has only run out by the clocks ends no rows.
func (tx *Tx) Aborted() error {
	if tx.done {
		return ErrTxDone
	}
	if tx.d.bugs.scanLeaseOverStop {
		// The planted bug.
		if lost := tx.Lost(); lost != nil {
			return lost
		}
	}
	// A scan is a call that the caller can keep running for long, so it looks at each row. One that is
	// running when the instance stops is aborted, as one of a read is.
	tx.d.mu.Lock()
	defer tx.d.mu.Unlock()
	switch {
	case tx.d.stopped != nil:
		return tx.d.stopped
	case tx.lease != nil:
		return tx.lease.err
	case !tx.d.holder && !tx.d.bugs.rowsUntilMarked:
		// (With rowsUntilMarked, the planted bug.) The lease task logs the loss before it ends the
		// transaction, which takes as long as the logger does.
		return fmt.Errorf("%w: %v", ErrTxLeaseLost, "not_holder")
	}
	return nil
}

// table with the given name and its indexes, as [conn.lookUp] gives it, or an error that wraps
// [ErrNoTable].
func (tx *Tx) table(ctx context.Context, operation, name string) (*table, error) {
	return tableFor(ctx, tx, operation, name)
}

// changed is what the transaction has done to the table with the given name, which is there and which it
// is about to change, or has just created.
func (tx *Tx) changed(name string) *txTable {
	folded := fold(name)
	e, ok := tx.tables[folded]
	if !ok {
		e = &txTable{place: len(tx.order), folded: folded}
		tx.tables[folded] = e
		tx.order = append(tx.order, e)
	}
	return e
}

// pruneSchema takes the changes of the tables that the transaction created and dropped again out of
// [Tx.schema]. All those of such a table stay if a change that stays has a foreign key to a name that the
// table had at any time. No table that is there references a dropped one, but a table that has since been
// dropped can have been given a column that did, and a name can have been that of another table when it was
// referenced, for which the changes stay without need.
func (tx *Tx) pruneSchema() {
	// had are the places of the tables that had each name, and parents what the changes of each table
	// reference.
	had, parents := map[string][]int{}, map[int][]string{}
	for _, c := range tx.schema {
		for _, name := range []string{c.change.GetCreateTable().GetTable(), c.change.GetRenameTable().GetName()} {
			if name != "" {
				had[fold(name)] = append(had[fold(name)], c.table)
			}
		}
		for _, k := range slices.Concat(c.change.GetCreateTable().GetForeignKeys(), c.change.GetAddColumn().GetForeignKeys()) {
			parents[c.table] = append(parents[c.table], fold(k.GetParent()))
		}
	}
	stays := map[int]bool{}
	var stay func(place int)
	stay = func(place int) {
		if stays[place] {
			return
		}
		stays[place] = true
		for _, name := range parents[place] {
			owners := had[name]
			// Once is enough, also where many tables had the name.
			delete(had, name)
			for _, parent := range owners {
				stay(parent)
			}
		}
	}
	for _, e := range tx.order {
		if !e.created || !e.dropped {
			stay(e.place)
		}
	}
	tx.schema = slices.DeleteFunc(tx.schema, func(c schemaChange) bool { return !stays[c.table] })
}

// changedSchema records the change of the schema of the table of e, which the transaction has made.
func (tx *Tx) changedSchema(e *txTable, change *s4qlpb.Change) {
	tx.schema = append(tx.schema, schemaChange{table: e.place, change: change})
}

// maxKeyColumns is the largest number of columns of a primary key, and of a constraint of uniqueness: see
// [checkCreateTable].
const maxKeyColumns = 250

// checkCreateTable is one that a commit object can hold and the cache can make. Its error wraps
// [ErrInvalid] or [ErrReservedName].
func checkCreateTable(ct *s4qlpb.CreateTable) error {
	if err := format.CheckCreateTable(ct); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if reserved(ct.GetTable()) {
		return fmt.Errorf("%w: %q", ErrReservedName, ct.GetTable())
	}
	if len(ct.GetColumns()) > maxColumns {
		return invalidf("a table of %v columns, where the limit is %v", len(ct.GetColumns()), maxColumns)
	}
	// A row is found by a condition with a term for each column of its primary key, or of a constraint of
	// uniqueness for a row that has the values of another, and SQLite
	// refuses a condition that is nested deeper than a thousand levels, which a few hundred terms
	// are.
	if len(ct.GetPrimaryKey()) > maxKeyColumns {
		return invalidf("a primary key of %v columns, where the limit is %v", len(ct.GetPrimaryKey()), maxKeyColumns)
	}
	for _, u := range ct.GetUnique() {
		if len(u.GetColumns()) > maxKeyColumns {
			return invalidf("a constraint of uniqueness of %v columns, where the limit is %v", len(u.GetColumns()), maxKeyColumns)
		}
	}
	for _, c := range ct.GetColumns() {
		if _, err := typeSQL(c.GetType()); err != nil {
			return err
		}
	}
	return nil
}

// CreateTable from its name, its columns, and its primary key. It fails with an error that wraps
// [ErrTableExists] if a table has the name, and [ErrIndexExists] if an index has it, compared as
// SQLite compares names, with [ErrReservedName] for a name that starts with "s4ql_" or "sqlite_",
// and with [ErrInvalid] for a table that the database cannot hold, also with [ErrTooLongForCache]
// for one whose statement in the cache is longer than the length limit, and for one with a foreign key
// whose parent does not exist or does not have the parent columns, unique together and of the types of the
// child columns.
func (tx *Tx) CreateTable(ctx context.Context, ct *s4qlpb.CreateTable) error {
	const operation = "create table"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	if err := checkCreateTable(ct); err != nil {
		return err
	}
	if err := tx.unused(ctx, operation, ct.GetTable()); err != nil {
		return err
	}
	t := newTable(ct)
	if err := tx.c.resolveForeignKeys(t, t.foreignKeys); err != nil {
		if errors.Is(err, ErrInvalid) {
			return err
		}
		return tx.fail(ctx, operation, err)
	}
	if err := tx.c.create(t); err != nil {
		if errors.Is(err, ErrInvalid) {
			// The cache refused the table before it changed anything.
			return err
		}
		return tx.fail(ctx, operation, err)
	}
	e := tx.changed(ct.GetTable())
	e.created = true
	// The commit object holds the table as the cache gives it back, without a field that is set to
	// its zero value, such as a nullable of false, and with copies of the defaults.
	tx.changedSchema(e, s4qlpb.Change_builder{CreateTable: t.createTable()}.Build())
	return nil
}

// DropTable with the given name, with all its rows, all its indexes, and its foreign keys. It fails with an
// error that wraps [ErrNoTable] if there is none, and [ErrReferenced] if a foreign key of another table
// references it. The rows of a table that references itself go in steps, and between two of them the drop
// stops with the error of ctx once ctx has ended, and leaves the transaction as it was.
func (tx *Tx) DropTable(ctx context.Context, name string) error {
	const operation = "drop table"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return err
	}
	references, err := tx.c.references(t)
	if err != nil {
		return tx.fail(ctx, operation, err)
	}
	for _, r := range references {
		if r.child.name != t.name {
			return fmt.Errorf("%w: the table %q, by the table %q", ErrReferenced, t.name, r.child.name)
		}
	}
	if len(references) > 0 {
		if err := tx.emptyBeforeDrop(ctx, operation, t, references); err != nil {
			return err
		}
	}
	if err := tx.forgetIndexes(t); err != nil {
		return tx.fail(ctx, operation, err)
	}
	e := tx.changed(t.name)
	if err := tx.c.drop(t); err != nil {
		return tx.fail(ctx, operation, err)
	}
	if err := tx.dropTouched(e); err != nil {
		return tx.fail(ctx, operation, err)
	}
	e.dropped = true
	delete(tx.tables, e.folded)
	tx.changedSchema(e, s4qlpb.Change_builder{DropTable: s4qlpb.DropTable_builder{Table: new(t.name)}.Build()}.Build())
	if e.created {
		tx.pruneSchema()
	}
	return nil
}

// recording reports whether the transaction records the keys that it touches in the table t, which
// it does for a table that existed when it began.
func (tx *Tx) recording(t *table) bool {
	e, ok := tx.tables[fold(t.name)]
	return !ok || !e.created
}

// touch the row of the table t with the given primary key, after the transaction upserted or
// deleted it, if the table existed when the transaction began: the key is recorded as touched,
// unless it is already, and, the first time, also as one of a row that existed, if the row existed
// before the change. The first record of a key stays, so it says whether the row existed when the
// transaction began.
//
// A key is recorded after the change, and only when SQLite took the change, so that a change that
// SQLite refuses leaves no record. A temporary table holds the key alone, and SQLite's record of a
// key is never larger than the record of a row with that key, so SQLite takes the key whenever it
// took the change, and does not refuse it as too big where a row of SQLite's own table would fit. For
// that, a zero is recorded without its sign, which the key of a delete can have where the row has none,
// since SQLite's record of -0.0 is the longer one.
func (tx *Tx) touch(t *table, key []*s4qlpb.Value, existed bool) error {
	e := tx.changed(t.name)
	if e.created {
		return nil
	}
	key = slices.Clone(key)
	for i, v := range key {
		if v.HasReal() && v.GetReal() == 0 {
			key[i] = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
	}
	if e.touched == "" {
		touched, shape, err := tx.c.takeKeys(t, nil)
		if err != nil {
			return err
		}
		existed, _, err := tx.c.takeKeys(t, nil)
		if err != nil {
			return err
		}
		e.touched, e.existed, e.shape = touched, existed, shape
	}
	first, err := tx.c.count(fmt.Sprint("insert or ignore into temp.", quote(e.touched), " values (", placeholders(len(t.key)), ") returning 1"), values(key)...)
	if err != nil || first == 0 || !existed {
		return err
	}
	return tx.c.exec(fmt.Sprint("insert into temp.", quote(e.existed), " values (", placeholders(len(t.key)), ")"), values(key)...)
}

// maxFreeKeys is the most temporary tables of keys that a connection keeps for later statements, where the two of a
// set in another order count as one.
const maxFreeKeys = 32

// takeKeys gives the name of an empty temporary table that holds primary keys of the table t, as
// [keyTableSQL] says, and its shape, with which [conn.giveKeys] takes it back. It is one that an earlier
// statement or transaction gave back, if there is one of the shape. Making a table and dropping it takes
// SQLite longer than the keys of a small statement, and has SQLite prepare every statement of the
// connection again.
func (c *conn) takeKeys(t *table, by []KeyColumn) (name, shape string, err error) {
	first, sorted, err := keyTableSQL(t, by)
	if err != nil {
		return "", "", err
	}
	shape = first + "\x00" + sorted
	for i, k := range slices.Backward(c.free) {
		if k.shape == shape {
			c.free = slices.Delete(c.free, i, i+1)
			return k.name, shape, nil
		}
	}
	c.keyTables++
	name = fmt.Sprint("s4ql_keys_", c.keyTables)
	if err := c.c.Exec("create table temp." + quote(name) + first); err != nil {
		return "", "", err
	}
	if sorted != "" {
		if err := c.c.Exec("create table temp." + quote(name+sortedSuffix) + sorted); err != nil {
			// The set is not made, so its first table goes.
			return "", "", cmp.Or(c.c.Exec("drop table temp."+quote(name)), err)
		}
	}
	return name, shape, nil
}

// freeKeys is a temporary table that [conn.giveKeys] keeps, by its name and its shape.
type freeKeys struct {
	name, shape string
}

// tables are the names of the table and of the one beside it, if the shape has one.
func (k freeKeys) tables() []string {
	if strings.HasSuffix(k.shape, "\x00") {
		return []string{k.name}
	}
	return []string{k.name, k.name + sortedSuffix}
}

// giveKeys empties the temporary table of [conn.takeKeys], and keeps it for the next one that takes the
// shape, in place of the one that was given back first if the connection keeps enough of them.
func (c *conn) giveKeys(name, shape string) error {
	given := freeKeys{name: name, shape: shape}
	for _, name := range given.tables() {
		if c.bugs.keysLeft {
			// The planted bug.
			break
		}
		if err := c.exec("delete from temp." + quote(name)); err != nil {
			return err
		}
	}
	if len(c.free) >= maxFreeKeys {
		first := c.free[0]
		c.free = slices.Delete(c.free, 0, 1)
		for _, name := range first.tables() {
			if err := c.c.Exec("drop table temp." + quote(name)); err != nil {
				return err
			}
		}
	}
	c.free = append(c.free, given)
	return nil
}

// savedKeys is a copy of [conn.free]. The temporary tables are part of the transaction, so a rollback
// undoes each create, drop, and delete since the copy was made, and the copy says again which are there and
// empty.
func (c *conn) savedKeys() []freeKeys {
	return slices.Clone(c.free)
}

// sortedSuffix ends the name of the second table of a set of [Tx.KeysBy].
const sortedSuffix = "_sorted"

// createKeyTable makes the temporary table of the given name that holds primary keys of the table t, as
// [keyTableSQL] says.
func (c *conn) createKeyTable(t *table, name string) error {
	sql, _, err := keyTableSQL(t, nil)
	if err != nil {
		return err
	}
	return c.c.Exec("create table temp." + quote(name) + sql)
}

// keyTableSQL is what follows the name in the CREATE TABLE of a temporary table that holds primary keys of
// the table t, and nothing else: for a nil by, a column k0, k1, and so on, of the type of each column of the
// key, in key order, which are its primary key. For a set of [Tx.KeysBy] in the order by, it has a
// column c0, c1, and so on, of the type of each column of by, whose columns of the primary key are
// unique, and sorted is the same for the table beside it, whose column n numbers the
// keys k0, k1, and so on in their order.
func keyTableSQL(t *table, by []KeyColumn) (first, sorted string, err error) {
	typed := func(b *strings.Builder, prefix string, positions []int) error {
		for i, position := range positions {
			typ, err := typeSQL(t.columns[position].typ)
			if err != nil {
				return err
			}
			fmt.Fprint(b, prefix, i, " ", typ, ", ")
		}
		return nil
	}
	var b strings.Builder
	b.WriteString(" (")
	if by == nil {
		if err := typed(&b, "k", t.key); err != nil {
			return "", "", err
		}
		b.WriteString("primary key (")
		b.WriteString(keyColumns("", len(t.key)))
		b.WriteString(")) strict, without rowid")
		return b.String(), "", nil
	}
	positions := make([]int, len(by))
	for i, column := range by {
		positions[i] = column.Position
	}
	if err := typed(&b, "c", positions); err != nil {
		return "", "", err
	}
	_, keyed := orderColumns(t, by)
	fmt.Fprint(&b, "unique (", keyed, ")) strict")
	var s strings.Builder
	s.WriteString(" (n integer primary key, ")
	if err := typed(&s, "k", t.key); err != nil {
		return "", "", err
	}
	return b.String(), strings.TrimSuffix(s.String(), ", ") + ") strict", nil
}

// dropTouched gives back the temporary tables of the keys that the transaction touched in the table of
// e, if there are any.
func (tx *Tx) dropTouched(e *txTable) error {
	if e.touched == "" {
		return nil
	}
	for _, name := range []string{e.touched, e.existed} {
		if err := tx.c.giveKeys(name, e.shape); err != nil {
			return err
		}
	}
	e.touched, e.existed, e.shape = "", "", ""
	return nil
}

// refusedRow is the error of a write that SQLite refused with err, which wraps [ErrTooBig] if SQLite
// refused it as too big, and is a [*UniqueError] if it did for the unique values of another row, and
// nil otherwise. SQLite undoes such a statement alone, by the forms that [conn.mayBeTooBig] says, so
// the transaction can go on. If SQLite has ended the transaction all the same, the error is none of a
// row, and [Tx.fail] fails the transaction.
func (c *conn) refusedRow(err error) error {
	if err != nil && c.c.Autocommit() {
		return nil
	}
	if isTooBig(err) {
		return fmt.Errorf("%w: %v", ErrTooBig, err)
	}
	var duplicate *UniqueError
	if errors.As(err, &duplicate) {
		return duplicate
	}
	return nil
}

// keyColumns of a temporary table of touched keys: k0, k1, and so on, each after the prefix.
func keyColumns(prefix string, n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprint(prefix, "k", i)
	}
	return strings.Join(names, ", ")
}

// Upsert a row into the table with the given name: insert it, or replace the row with the same
// primary key. The row has a value for each column of the table, in their order: a value of the
// column's type, or NULL for a column that takes NULL. A real that is -0.0 keeps its
// sign, as SQLite stores it, and is the key of 0.0. It fails with an error that wraps [ErrNoTable] if
// there is no such table, with [ErrInvalid] for a row that the table cannot hold, and with
// [ErrTooBig] for a text or a blob, or a row, that is larger than SQLite takes, and with a
// [*UniqueError] for a row that has the values of a row with another key in the columns of a
// constraint of uniqueness or of a unique index, after which the transaction goes on without the row.
func (tx *Tx) Upsert(ctx context.Context, name string, row []*s4qlpb.Value) error {
	const operation = "upsert"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return err
	}
	if err := t.checkRow(row, tx.c.limit); err != nil {
		return err
	}
	key := t.keyOf(row)
	var existed bool
	updates, err := tx.c.updates(t)
	if err != nil {
		return tx.fail(ctx, operation, err)
	}
	if tx.recording(t) || updates {
		if existed, err = tx.c.exists(t, key); err != nil {
			return tx.fail(ctx, operation, err)
		}
	}
	if err := tx.c.upsert(t, row, existed); err != nil {
		if refused := tx.c.refusedRow(err); refused != nil {
			return refused
		}
		return tx.fail(ctx, operation, err)
	}
	return tx.fail(ctx, operation, tx.touch(t, key, existed))
}

// Conflict says what an insert does with a row that has the values of another row of its table in the
// columns of the primary key, of a constraint of uniqueness, or of a unique index. The zero Conflict
// fails the insert with a [*UniqueError].
type Conflict struct {
	// Target holds the columns, as positions in the table, of one of them, in any order, where the
	// insert does nothing, or is empty. SQLite looks for a row with these values before it checks any
	// other constraint, for which the insert fails.
	Target []int
	// Any makes the insert do nothing for each of them. Target is then empty.
	Any bool
}

// Insert a row into the table with the given name, and report whether it did, which it does not where on
// has it do nothing: see [Conflict]. The row is as for [Tx.Upsert]. It fails as Upsert fails, also
// with [ErrTooBig] for a row that is larger than SQLite takes when the table has a row with its key:
// SQLite builds the record of a row of a WITHOUT ROWID table before it looks for its key, so it
// refuses such a row as too big before it finds the key, though after the constraints and the indexes
// that it checks before the key. Where a row has the values of others for several constraints, the
// error is that of the first in SQLite's order: the indexes created last come first, and then the
// constraints of the table, the last before the others, the primary key at its place among them. After
// ErrTooBig and a UniqueError the transaction goes on without the row.
func (tx *Tx) Insert(ctx context.Context, name string, row []*s4qlpb.Value, on Conflict) (bool, error) {
	const operation = "insert"
	if err := tx.check(ctx, operation); err != nil {
		return false, err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return false, err
	}
	if err := t.checkRow(row, tx.c.limit); err != nil {
		return false, err
	}
	if on.Any && len(on.Target) > 0 || slices.ContainsFunc(on.Target, func(p int) bool { return p < 0 || p >= len(t.columns) }) {
		return false, invalidf("an insert into the table %q of %v columns with the conflict %+v", t.name, len(t.columns), on)
	}
	inserted, err := tx.c.insert(t, row, on)
	if err != nil {
		if refused := tx.c.refusedRow(err); refused != nil {
			return false, refused
		}
		return false, tx.fail(ctx, operation, err)
	}
	if !inserted {
		return false, nil
	}
	// The table had no row with the key, so none existed before the change.
	return true, tx.fail(ctx, operation, tx.touch(t, t.keyOf(row), false))
}

// Delete the row with the given primary key from the table with the given name, and report
// whether there was one. The key has a value for each primary-key column, in key order. It fails
// with an error that wraps [ErrNoTable] if there is no such table, with [ErrInvalid] for a key that
// is not one of the table, and with [ErrTooBig] for a text or a blob that is longer than SQLite
// takes, after which the transaction goes on.
func (tx *Tx) Delete(ctx context.Context, name string, key []*s4qlpb.Value) (bool, error) {
	const operation = "delete"
	if err := tx.check(ctx, operation); err != nil {
		return false, err
	}
	defer tx.leave(ctx)
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		return false, err
	}
	if err := t.checkKey(key, tx.c.limit); err != nil {
		return false, err
	}
	found, err := tx.c.delete(t, key)
	if err != nil {
		return false, tx.fail(ctx, operation, err)
	}
	// The delete of a row that is not there changes no row, so no key is recorded. It still counts
	// as a change of the table, for the order of the tables in the commit object.
	if !found {
		tx.changed(t.name)
		return false, nil
	}
	if err := tx.touch(t, key, true); err != nil {
		return false, tx.fail(ctx, operation, err)
	}
	return true, nil
}

// KeySet is a set of primary keys of one table, which a write transaction holds in a temporary table
// of the cache, so that it can hold any number of keys. It lasts for the call of [Tx.Keys] or
// [Tx.KeysBy] that gives it.
type KeySet struct {
	tx *Tx
	t  *table
	// by is the order of a set of [Tx.KeysBy], the columns of the table whose values [KeySet.Add]
	// takes, and nil for a set of [Tx.Keys], which is in the order of the primary key.
	by []KeyColumn
	// add, first, and next are the statements of [KeySet.Add] and [KeySet.All], each on the
	// temporary table of the set, add without its source, which [conn.rowSQL] gives. For a set with by,
	// first is unused and next reads the sorted table.
	add, first, next string
	// has is the statement of [KeySet.Has].
	has string
	// sorted is the temporary table of a set with by, in which the first read of [KeySet.All]
	// numbers its keys in their order with the statement sort, and in which next reads them.
	sorted, sort string
	// isSorted is whether sort has run, after which the set takes no key.
	isSorted bool
	// gone is set when the call of [Tx.Keys] ends, which drops the set.
	gone bool
}

// Keys runs f with an empty set of primary keys of the table with the given name, and drops the set
// when f returns. It gives the error of f, and otherwise the error of the drop. It fails before f
// with an error that wraps [ErrNoTable] if there is no such table, and as the calls that change the
// transaction do. f must not end the transaction, nor roll it back to a savepoint.
//
// The set is for a statement that changes the rows that it finds, as SQLite's UPDATE and DELETE do:
// the statement adds the keys of the rows that it finds while it scans the table, and then reads
// them back from the set and changes the row of each. SQLite leaves undefined what a cursor gives
// when its table changes under it, and this way no cursor is open on a table that changes: while
// the scan runs, only the set changes, which the scan does not read, and [KeySet.All] reads each key
// with a statement that has ended before the row of the key changes. The set is in the cache, so
// neither holds rows in memory, and the rows that the statement writes never come back to it.
func (tx *Tx) Keys(ctx context.Context, name string, f func(*KeySet) error) error {
	return tx.keys(ctx, name, nil, f)
}

// KeysBy runs f as [Tx.Keys] does, with an empty set of primary keys of the table with the given
// name whose [KeySet.All] gives them in another order: by the values of the columns by of the row of
// each key, each ascending, or descending if it says so, as SQLite orders the values of a column, so
// NULL before every value ascending and after every value descending. The columns by are columns of
// the table, each once, and they hold every column of the primary key, as the key of an index does
// that [IndexKey] gives, so that the order is total. [KeySet.Add] takes the values of the columns
// by, and the set takes no key once All has begun. It fails before f with an error that wraps
// [ErrInvalid] for columns by that are not such columns.
//
// It is for a statement that changes its rows in the order in which a scan by an index finds them,
// as SQLite's UPDATE does when it changes each row as it finds it: the order does not depend on the
// order in which the keys are added.
func (tx *Tx) KeysBy(ctx context.Context, name string, by []KeyColumn, f func(*KeySet) error) error {
	if by == nil {
		by = []KeyColumn{}
	}
	return tx.keys(ctx, name, by, f)
}

// keys is [Tx.Keys] for a nil by, and [Tx.KeysBy] otherwise.
func (tx *Tx) keys(ctx context.Context, name string, by []KeyColumn, f func(*KeySet) error) error {
	const operation = "keys"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	t, err := tx.table(ctx, operation, name)
	if err != nil {
		tx.leave(ctx)
		return err
	}
	if by != nil {
		if err := t.checkOrder(by); err != nil {
			tx.leave(ctx)
			return err
		}
	}
	temp, shape, err := tx.c.takeKeys(t, by)
	if err != nil {
		tx.leave(ctx)
		return tx.fail(ctx, operation, err)
	}
	tx.leave(ctx)

	k := &KeySet{tx: tx, t: t, by: by}
	if by == nil {
		columns := keyColumns("", len(t.key))
		from := fmt.Sprint(" from temp.", quote(temp))
		k.add = fmt.Sprint("insert or ignore into temp.", quote(temp), " ")
		k.has = fmt.Sprint("select 1", from, " where (", columns, ") = (", placeholders(len(t.key)), ")")
		k.first = fmt.Sprint("select ", columns, from, " order by ", columns, " limit 1")
		k.next = fmt.Sprint("select ", columns, from, " where (", columns, ") > (", placeholders(len(t.key)), ") order by ", columns, " limit 1")
	} else {
		k.sorted = temp + sortedSuffix
		terms, keyed := orderColumns(t, by)
		k.add = fmt.Sprint("insert or ignore into temp.", quote(temp), " ")
		k.sort = fmt.Sprint("insert into temp.", quote(k.sorted), " select row_number() over (order by ", terms, "), ", keyed, " from temp.", quote(temp))
		k.next = fmt.Sprint("select n, ", keyColumns("", len(t.key)), " from temp.", quote(k.sorted), " where n > ? order by n limit 1")
	}
	err = f(k)
	k.gone = true
	return cmp.Or(err, tx.dropKeys(ctx, temp, shape))
}

// checkOrder of a set of [Tx.KeysBy] of the table: by holds columns of the table, each once, and
// every column of the primary key.
func (t *table) checkOrder(by []KeyColumn) error {
	seen := make([]bool, len(t.columns))
	for _, c := range by {
		if c.Position < 0 || c.Position >= len(t.columns) || seen[c.Position] {
			return invalidf("an order of keys of the table %q by the columns %v", t.name, by)
		}
		seen[c.Position] = true
	}
	for _, position := range t.key {
		if !seen[position] {
			return invalidf("an order of keys of the table %q by the columns %v, without the key column %v", t.name, by, position)
		}
	}
	return nil
}

// orderColumns of a set of the table t in the order by, which [table.checkOrder] took, whose
// temporary table has the columns c0, c1, and so on, one for each column of by: the terms of the
// ORDER BY of its order, and its columns of the primary key, in key order.
func orderColumns(t *table, by []KeyColumn) (terms, keyed string) {
	names, order := make([]string, len(by)), make([]string, len(by))
	for i, c := range by {
		names[i] = fmt.Sprint("c", i)
		order[i] = names[i]
		if c.Descending {
			order[i] += " desc"
		}
	}
	key := make([]string, len(t.key))
	for i, position := range t.key {
		key[i] = names[slices.IndexFunc(by, func(c KeyColumn) bool { return c.Position == position })]
	}
	return strings.Join(order, ", "), strings.Join(key, ", ")
}

// dropKeys gives back the temporary table of a set, unless the transaction can only be rolled back, which
// empties it then.
func (tx *Tx) dropKeys(ctx context.Context, temp, shape string) error {
	if tx.checkOpen() != nil {
		// A stop is reported. The rollback of a transaction that can only be rolled back, or that
		// the lease task ended, empties the set.
		return tx.d.stoppedError()
	}
	defer tx.leave(ctx)
	return tx.fail(ctx, "drop keys", tx.c.giveKeys(temp, shape))
}

// Add the key to the set, unless the set has it. The key has a value for each primary-key column of
// the table, in key order, and for a set of [Tx.KeysBy] a value for each column of its order
// instead, in that order, which are the values of the row of the key. It fails as [Tx.Delete] does,
// and with an error that wraps [ErrInvalid] once the call of [Tx.Keys] has ended, and for a set of
// [Tx.KeysBy] once [KeySet.All] has begun.
func (k *KeySet) Add(ctx context.Context, key []*s4qlpb.Value) error {
	const operation = "add key"
	if k.gone {
		return invalidf("a key added to a set that is gone")
	}
	if k.isSorted {
		return invalidf("a key added to an ordered set that is read")
	}
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	if err := k.checkKey(key, tx.c.limit); err != nil {
		return err
	}
	if err := tx.c.exec(k.add+tx.c.rowSQL(key), values(key)...); err != nil {
		if refused := tx.c.refusedRow(err); refused != nil {
			return refused
		}
		return tx.fail(ctx, operation, err)
	}
	return nil
}

// Has reports whether the set, which is one of [Tx.Keys], has the key. It fails as [KeySet.Add] does.
func (k *KeySet) Has(ctx context.Context, key []*s4qlpb.Value) (bool, error) {
	const operation = "find key"
	if k.gone || k.by != nil {
		return false, invalidf("a key looked for in a set that is gone, or that is in an order of its own")
	}
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return false, err
	}
	defer tx.leave(ctx)
	if err := k.checkKey(key, tx.c.limit); err != nil {
		return false, err
	}
	n, err := tx.c.count(k.has, values(key)...)
	return n > 0, tx.fail(ctx, operation, err)
}

// checkKey that [KeySet.Add] takes: a valid value of the table for each column of the primary key,
// or of the order of a set of [Tx.KeysBy], as [table.checkValue] checks it.
func (k *KeySet) checkKey(key []*s4qlpb.Value, limit int) error {
	t := k.t
	if k.by == nil {
		return t.checkKey(key, limit)
	}
	if len(key) != len(k.by) {
		return invalidf("a key of %v values for an order of keys of the table %q by %v columns", len(key), t.name, len(k.by))
	}
	for i, v := range key {
		if err := t.checkValue(k.by[i].Position, v, limit); err != nil {
			return err
		}
	}
	return nil
}

// All keys of the set, in the order of the primary key, as SQLite compares keys. Each is read by a
// statement of its own, which has ended when All gives the key: the least key of the set that is
// greater than the one before it. So the transaction can change any table, the set among them,
// between two keys, and All gives a key that is added then if it is greater than the last. The
// sequence ends with an error if a read fails, and with one that wraps [ErrInvalid] once the call of
// [Tx.Keys] has ended.
//
// For a set of [Tx.KeysBy], All gives the keys in the order of the set, as KeysBy says. Its first
// read numbers the keys in that order, after which the set takes no key, and each key is read by a
// statement of its own, as above, so the transaction can change any table between two keys.
func (k *KeySet) All(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	if k.by != nil {
		return k.allSorted(ctx)
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var last []*s4qlpb.Value
		for {
			key, err := k.after(ctx, last)
			if err != nil {
				yield(nil, err)
				return
			}
			if key == nil || !yield(key, nil) {
				return
			}
			last = key
		}
	}
}

// allSorted is [KeySet.All] of a set of [Tx.KeysBy].
func (k *KeySet) allSorted(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		if err := k.numbered(ctx); err != nil {
			yield(nil, err)
			return
		}
		var n int64
		for {
			key, err := k.numberedAfter(ctx, &n)
			if err != nil {
				yield(nil, err)
				return
			}
			if key == nil || !yield(key, nil) {
				return
			}
		}
	}
}

// numbered numbers the keys of a set of [Tx.KeysBy] in its order, once.
func (k *KeySet) numbered(ctx context.Context) error {
	const operation = "sort keys"
	if k.gone {
		return invalidf("keys read from a set that is gone")
	}
	if k.isSorted {
		return nil
	}
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	// SQLite builds a record of what it sorts for each key, which can be longer than the length limit
	// where the key is not: see conn.unlimited. The keys that it writes are no longer than the rows
	// that they are of.
	if err := tx.c.unlimited(func() error { return tx.c.exec(k.sort) }); err != nil {
		return tx.fail(ctx, operation, err)
	}
	k.isSorted = true
	return nil
}

// numberedAfter gives the key of a set of [Tx.KeysBy] that is numbered next after *n, and sets *n to
// its number, or gives nil if there is none.
func (k *KeySet) numberedAfter(ctx context.Context, n *int64) ([]*s4qlpb.Value, error) {
	const operation = "read keys"
	if k.gone {
		return nil, invalidf("keys read from a set that is gone")
	}
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	var key []*s4qlpb.Value
	err := tx.c.query(k.next, func(s *sqlite.Stmt) error {
		*n = s.ColumnInt64(0)
		var err error
		key, err = readRow(s, 1, len(k.t.key))
		return err
	}, *n)
	return key, tx.fail(ctx, operation, err)
}

// after gives the least key of the set that is greater than last, or the least key if last is nil,
// or nil if there is none.
func (k *KeySet) after(ctx context.Context, last []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	const operation = "read keys"
	if k.gone {
		return nil, invalidf("keys read from a set that is gone")
	}
	tx := k.tx
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	sql, args := k.first, []any(nil)
	if last != nil {
		sql, args = k.next, values(last)
	}
	// SQLite sorts the set by a key of more than maxOrderedTerms columns, as conn.unlimited says.
	query := tx.c.query
	if len(k.t.key) > maxOrderedTerms {
		query = tx.c.queryUnlimited
	}
	var key []*s4qlpb.Value
	err := query(sql, func(s *sqlite.Stmt) error {
		var err error
		key, err = readRow(s, 0, len(k.t.key))
		return err
	}, args...)
	return key, tx.fail(ctx, operation, err)
}

// Annotate the transaction with a statement that it ran: its SQL text, and nothing else. The
// annotations go into the commit object after its changes, in the order in which they were made. Replay never uses them. It fails with an error that
// wraps [ErrInvalid] for text that is not valid UTF-8.
func (tx *Tx) Annotate(ctx context.Context, sql string) error {
	const operation = "annotate"
	if err := tx.check(ctx, operation); err != nil {
		return err
	}
	defer tx.leave(ctx)
	a := s4qlpb.Annotation_builder{Statement: s4qlpb.Statement_builder{Sql: new(sql)}.Build()}.Build()
	if err := format.CheckAnnotation(a); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if tx.notes == nil {
		var err error
		if tx.notes, err = tx.d.newSpool("annotations"); err != nil {
			return tx.spoolFailed(ctx, err)
		}
	}
	if err := tx.notes.writeAnnotation(a); err != nil {
		return tx.spoolFailed(ctx, err)
	}
	tx.annotations++
	return nil
}

// spoolFailed stops the instance for a failure of a spool file, and fails the transaction.
func (tx *Tx) spoolFailed(ctx context.Context, err error) error {
	err = tx.d.spoolError(ctx, err)
	if tx.failed == nil {
		tx.failed = err
	}
	return err
}

// Table with the given name, as the transaction sees it, or an error that wraps [ErrNoTable].
func (tx *Tx) Table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	return readTable(ctx, tx, name)
}

// Tables of the database, as the transaction sees them, in the order of their names as bytes.
func (tx *Tx) Tables(ctx context.Context) ([]*s4qlpb.CreateTable, error) {
	return readTables(ctx, tx)
}

// Objects of the schema, as the transaction sees them: see [ReadTx.Objects].
func (tx *Tx) Objects(ctx context.Context) ([]Object, error) {
	return readObjects(ctx, tx)
}

// Get the row with the given primary key from the table with the given name, as the transaction
// sees it, or nil if there is none. It fails as [Tx.Delete] does.
func (tx *Tx) Get(ctx context.Context, name string, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	return readGet(ctx, tx, name, key)
}

// Scan the rows of the table with the given name, as the transaction sees them, in the order of
// the primary key. The sequence ends with an error if the scan fails, which wraps [ErrNoTable] if
// there is no such table. The transaction must not change the table while it scans it, and must
// not drop any table: SQLite refuses the drop, and the transaction can then only be rolled back.
func (tx *Tx) Scan(ctx context.Context, name string) iter.Seq2[[]*s4qlpb.Value, error] {
	return tx.ScanRange(ctx, name, Bound{}, Bound{})
}

// ScanRange is [Tx.Scan] of the rows whose primary key is within the bounds lower and upper, which
// it checks as [ReadTx.ScanRange] does.
func (tx *Tx) ScanRange(ctx context.Context, name string, lower, upper Bound) iter.Seq2[[]*s4qlpb.Value, error] {
	return readScanRange(ctx, tx, name, lower, upper)
}

// Rollback the transaction: nothing of it is kept. Once the instance has stopped for a cause other
// than [DB.Close], it returns the error of the stop, also on a transaction that the instance ended
// because it lost its lease, and has ended the transaction all the same. Otherwise it returns nil on
// a transaction that the instance ended because it lost its lease, and on one whose connection
// [DB.Close] closed. On a transaction ended while a scan of it runs, such as from the body of a
// loop over the scan, the writer lock is given back only when the scan ends, so a [DB.Begin] in
// that body waits for itself.
func (tx *Tx) Rollback(ctx context.Context) error {
	if tx.done {
		return ErrTxDone
	}
	defer tx.end(ctx)
	if tx.useToEnd() != nil {
		// The lease task ended the transaction, or [DB.Close] closed the connection, which rolled the
		// transaction of the cache back.
		return tx.d.endError(nil)
	}
	defer tx.leave(ctx)
	if tx.c.c.Autocommit() {
		// The connection has lost the transaction of the cache to an error that SQLite rolled it back
		// for, such as an I/O error of a statement that writes, which stopped the instance or stops it
		// now: the error is that of the stop.
		tx.c.settle()
		return tx.d.endError(tx.d.cacheError(ctx, "rollback", errTxEnded))
	}
	if tx.d.bugs.rollbackIgnoresStop {
		// The planted bug.
		return tx.rollback(ctx)
	}
	return tx.d.endError(tx.rollback(ctx))
}

// rollback the transaction of the cache.
func (tx *Tx) rollback(ctx context.Context) error {
	tx.c.settle()
	tx.c.free = tx.free
	return tx.d.cacheError(ctx, "rollback", tx.c.rollback())
}

// end the transaction: give back what it holds, and let the next one in once no call still uses
// its connection.
func (tx *Tx) end(ctx context.Context) {
	if tx.done {
		return
	}
	tx.done = true
	tx.notes.close()
	d := tx.d
	d.mu.Lock()
	lost := tx.lease != nil
	if !lost {
		d.writing = nil
	}
	wait := !lost && tx.c.users > 0
	if wait {
		tx.waitRelease = true
	}
	d.mu.Unlock()
	if lost || wait {
		// The end by the lease task, or the last call that still uses the connection, gives back
		// the connection and the writer lock.
		return
	}
	if d.use(tx.c) == nil {
		tx.c.settle()
		d.unuse(tx.c)
	}
	d.writerLock.Release(ctx)
}

// spooled is the commit object of a transaction in its spool.
type spooled struct {
	spool *spool
	name  format.Name
	// changes is the number of tables and indexes created and dropped, of tables renamed, of columns added,
	// renamed, and dropped, and of rows upserted and deleted.
	changes int
}

// spoolCommit writes the commit object of the transaction to a spool: what the transaction did,
// and then its annotations.
//
// First come the drops of the indexes that were there when the transaction began
// and that it dropped, in the order in which it dropped them. An index that went with its table,
// which the transaction dropped, is not among them: the drop of the table drops it.
//
// Then come the changes of the schema of the tables, over all tables, in the order in which the
// transaction made them: the creates, the drops, and the renames of tables, and the added, renamed, and
// dropped columns. They have no net effect that could be written without that order, since a rename frees a
// name for another table or column, and changes the names in the foreign keys that are there when it is made
// and in no later one. So the tables that it created also have the same order on every instance, which that of
// [Tx.References] is. A table that the transaction created and dropped leaves nothing, unless a change that
// stays names it in a foreign key, as [Tx.pruneSchema] says.
//
// Then come the rows of each table that is there, under its last name and with all its last columns, in
// the order in which the transaction first changed the tables: every row of a table that the transaction
// created, and otherwise the keys of the rows that it changed, that were there when it began, and that
// are gone, and then the rows that it changed and that are there now. So a primary
// key appears at most once for each table, whatever names the table had.
//
// Last come the indexes that the transaction created and that are there now, in the order in which
// it created them, which is the order that they have among the indexes of their table on every
// instance, on the tables by their last names. An index that is created and dropped leaves nothing, and one that is dropped and
// created again is a drop and a create, and is then the last of its table's.
//
// Applied in this order to the state before the transaction, every change finds what it needs: a
// dropped index is there, because nothing before it has dropped its table; every change of the schema
// meets the tables and the names that it met in the transaction, but for fewer indexes and fewer
// tables that would hold a name; a change of a table finds the
// tables as the transaction left them before it, since replay makes the same changes in the same order; and the table and the
// columns of a created index are there, with all their rows, so that the index is built once. An
// added column finds the rows that its table held when the transaction began, and [Tx.AddColumn]
// refuses one that such rows do not take. A dropped column leaves those rows and the later ones with the
// same columns. The deleted rows of a table come before its upserted ones,
// since a new row can have the unique values of a deleted one. An upserted row can have those that
// another row has until a later one changes it, which [displaced] takes care of.
func (tx *Tx) spoolCommit(ctx context.Context) (_ *spooled, err error) {
	d := tx.d
	sp, err := d.newSpool("commit")
	if err != nil {
		return nil, d.spoolError(ctx, err)
	}
	defer func() {
		if err != nil {
			sp.close()
		}
	}()
	// fail tells an error of the cache from a refusal of the writer of the commit object and from
	// an error of the spool file.
	fail := func(err error) error {
		switch {
		case isSQLite(err) || errors.Is(err, ErrCacheVersion):
			return d.cacheError(ctx, "commit", err)
		case errors.Is(err, format.ErrMalformed):
			// The writer refuses a commit time that it cannot write, which is the wall clock's.
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		return d.spoolError(ctx, err)
	}
	// The random value is drawn once, here: every upload and every swap of the commit sends the
	// spooled bytes, so a retry finds the commit object as its own, and no other transaction's
	// commit object has its name.
	w, err := format.NewCommitWriter(sp, tx.parent, d.host.Wall(), d.commitRandom())
	if err != nil {
		return nil, fail(err)
	}
	out := &spooled{spool: sp}

	for _, name := range tx.droppedIndexes {
		if err := w.DropIndex(name); err != nil {
			return nil, fail(err)
		}
		out.changes++
	}

	schema, late := tx.plantSchema(), []schemaChange(nil)
	if d.bugs.addedAfterRows {
		// The planted bug.
		schema, late = tx.addedLast(schema)
	}
	if err := tx.spoolSchema(w, out, schema); err != nil {
		return nil, fail(err)
	}
	if err := tx.spoolRows(ctx, w, out); err != nil {
		return nil, fail(err)
	}
	if err := tx.spoolSchema(w, out, late); err != nil {
		return nil, fail(err)
	}

	created, err := tx.spoolCreatedIndexes(w)
	if err != nil {
		return nil, fail(err)
	}
	out.changes += created

	if tx.notes != nil {
		if err := tx.notes.annotations(w.Annotate); err != nil {
			return nil, fail(err)
		}
	}
	if out.name, err = w.Close(); err != nil {
		return nil, fail(err)
	}
	if err := sp.flush(); err != nil {
		return nil, fail(err)
	}
	return out, nil
}

// spoolSchema writes changes of the tables themselves, in their order.
func (tx *Tx) spoolSchema(w *format.CommitWriter, out *spooled, changes []schemaChange) error {
	for _, c := range changes {
		if err := w.Change(tx.d.bugs.forgetSchema(c.change)); err != nil {
			return err
		}
		out.changes++
	}
	return nil
}

// spoolRows writes the net effect of the transaction on the rows of each table that it changed, in the order
// in which it first changed the tables: every row of a table that it created, and the rows of any other that
// it touched, as [Tx.spoolTouched] says.
func (tx *Tx) spoolRows(ctx context.Context, w *format.CommitWriter, out *spooled) error {
	for _, e := range tx.order {
		var n int
		var err error
		switch {
		case e.dropped:
		case e.created:
			n, err = tx.spoolCreated(ctx, w, e)
		case e.touched != "":
			n, err = tx.spoolTouched(w, e)
		}
		out.changes += n
		if err != nil {
			return err
		}
	}
	return nil
}

// spoolCreated writes every row of the table of e, which the transaction created, and returns their number.
func (tx *Tx) spoolCreated(ctx context.Context, w *format.CommitWriter, e *txTable) (int, error) {
	t, err := tx.c.lookUp(e.folded)
	if err != nil {
		return 0, err
	}
	if t == nil {
		return 0, fmt.Errorf("%w: the table %q that the transaction created is gone", ErrCacheVersion, e.folded)
	}
	columns := positions(len(t.columns))
	var changes int
	// The scan of a commit runs to its end, whatever the context.
	for row, err := range tx.c.scan(context.WithoutCancel(ctx), t) {
		if err != nil {
			return 0, err
		}
		if err := w.UpsertRow(t.name, columns, tx.committed(t, row)); err != nil {
			return 0, err
		}
		changes++
	}
	return changes, nil
}

// plantSchema is [Tx.schema] with the planted bugs of the order in which a commit object holds it, and of
// what it leaves out.
func (tx *Tx) plantSchema() []schemaChange {
	b := tx.d.bugs
	schema := slices.Clone(tx.schema)
	if b.addedReversed {
		// The planted bug.
		schema = reversedByTable(schema, (*s4qlpb.Change).HasAddColumn)
	}
	if b.dropsReversed {
		// The planted bug.
		schema = reversedByTable(schema, (*s4qlpb.Change).HasDropColumn)
	}
	if b.renamesReversed {
		// The planted bug.
		schema = reversedByTable(schema, (*s4qlpb.Change).HasRenameColumn)
	}
	if b.schemaPerTable {
		// The planted bug.
		slices.SortStableFunc(schema, func(a, b schemaChange) int { return cmp.Compare(a.table, b.table) })
	}
	if b.renameForgotten {
		// The planted bug.
		schema = slices.DeleteFunc(schema, func(c schemaChange) bool { return c.change.HasRenameColumn() })
	}
	return schema
}

// commitRandom is a new random value for the header of a commit object, from the host's source of
// randomness.
func (d *DB) commitRandom() format.Random {
	var r format.Random
	binary.LittleEndian.PutUint64(r[:8], d.host.Uint64())
	binary.LittleEndian.PutUint64(r[8:], d.host.Uint64())
	return r
}

// positions from 0 to n-1, as a commit object lists columns.
func positions(n int) []uint32 {
	ps := make([]uint32, n)
	for i := range ps {
		ps[i] = uint32(i)
	}
	return ps
}

// spoolTouched writes the net effect on a table that existed when the transaction began and that
// it did not drop: the keys that it touched of rows that were there and are gone, and then the rows
// whose keys it touched and that are there. It returns the number of both.
func (tx *Tx) spoolTouched(w *format.CommitWriter, e *txTable) (int, error) {
	d := tx.d
	// The folded name of the table finds it, whatever case the transaction used.
	t, err := tx.c.lookUp(e.folded)
	if err != nil {
		return 0, err
	}
	if t == nil {
		return 0, fmt.Errorf("%w: a table that the transaction changed is gone", ErrCacheVersion)
	}

	on := make([]string, len(t.key))
	for i, position := range t.key {
		on[i] = fmt.Sprint("t.", quote(t.columns[position].name), " = k.k", i)
	}
	match := strings.Join(on, " and ")
	order := keyColumns("k.", len(t.key))
	columns := positions(len(t.columns))

	// The cross join makes the temporary table the outer loop, read in the order of its primary key,
	// so that SQLite sorts nothing for a key of up to maxOrderedTerms columns. SQLite sorts by a key
	// of more, in one record of the key and the row for each row, which runs under the largest length
	// limit, as conn.unlimited says.
	query := tx.c.query
	if len(t.key) > maxOrderedTerms {
		query = tx.c.queryUnlimited
	}
	var changes int
	writeDeletes := func() error {
		if d.bugs.forgetDelete {
			// The planted bug.
			return nil
		}
		deletes := fmt.Sprint("select ", order, " from temp.", quote(e.existed), " as k where not exists (select 1 from main.",
			quote(t.name), " as t where ", match, ") order by ", order)
		return query(deletes, func(s *sqlite.Stmt) error {
			key, err := readRow(s, 0, len(t.key))
			if err != nil {
				return err
			}
			changes++
			return w.DeleteRow(t.name, key)
		})
	}
	if !d.bugs.deletesLast {
		if err := writeDeletes(); err != nil {
			return 0, err
		}
	}
	upserts := fmt.Sprint("select t.* from temp.", quote(e.touched), " as k cross join main.", quote(t.name), " as t where ", match, " order by ", order)
	if err := query(upserts, func(s *sqlite.Stmt) error {
		row, err := readRow(s, 0, len(t.columns))
		if err != nil {
			return err
		}
		row = tx.committed(t, row)
		changes++
		if d.bugs.keyTwice {
			// The planted bug.
			if err := w.UpsertRow(t.name, columns, row); err != nil {
				return err
			}
		}
		return w.UpsertRow(t.name, columns, row)
	}); err != nil {
		return 0, err
	}
	if d.bugs.deletesLast {
		// The planted bug.
		if err := writeDeletes(); err != nil {
			return 0, err
		}
	}
	return changes, nil
}

// dropTemps gives back the temporary tables of the transaction, before the cache commits.
func (tx *Tx) dropTemps() error {
	for _, e := range tx.order {
		if err := tx.dropTouched(e); err != nil {
			return err
		}
	}
	return nil
}

// committed is the row of the table t as the commit object holds it: as the cache holds it.
func (tx *Tx) committed(t *table, row []*s4qlpb.Value) []*s4qlpb.Value {
	bugs := tx.d.bugs
	if !bugs.blobCut && !bugs.nullZero {
		return row
	}
	changed := make([]*s4qlpb.Value, len(row))
	for i, v := range row {
		changed[i] = v
		switch {
		case bugs.blobCut && v.WhichKind() == s4qlpb.Value_Blob_case:
			// The planted bug: a blob is cut at its first zero byte, as by code that takes it for a
			// string of C.
			if j := bytes.IndexByte(v.GetBlob(), 0); j >= 0 {
				changed[i] = s4qlpb.Value_builder{Blob: v.GetBlob()[:j:j]}.Build()
			}
		case bugs.nullZero && v.WhichKind() == s4qlpb.Value_Null_case:
			// The planted bug: a NULL is written as the zero value of the column's type, as by code
			// that reads a column into a value of Go without asking whether it is NULL.
			changed[i] = zeroValue(t.columns[i].typ)
		}
	}
	return changed
}

// zeroValue of the given type of a column: 0, 0.0, the empty text, or the empty blob.
func zeroValue(typ s4qlpb.Type) *s4qlpb.Value {
	switch typ {
	case s4qlpb.Type_TYPE_REAL:
		return s4qlpb.Value_builder{Real: new(0.0)}.Build()
	case s4qlpb.Type_TYPE_TEXT:
		return s4qlpb.Value_builder{Text: new("")}.Build()
	case s4qlpb.Type_TYPE_BLOB:
		return s4qlpb.Value_builder{Blob: []byte{}}.Build()
	default:
		return s4qlpb.Value_builder{Integer: new(int64(0))}.Build()
	}
}

// Commit the transaction. It returns nil if and only if the transaction is known to be committed.
//
// It writes the commit object of the transaction to a local file, uploads it under its name, which
// is its checksum, swaps the manifest for one whose head is that name, and then commits the
// transaction of the cache, which records that name as the position of the cache. The swap is the
// commit: the transaction is committed when the swap is applied, and not before. If the cache then
// fails to commit, Commit still returns nil, and the instance stops, so that no read starts on a
// cache that lacks the transaction. The same holds when the checkpoint of the cache that may follow
// the commit fails. A transaction that changed nothing writes no commit object,
// and commits if the lease is valid by the clocks, as a read does.
//
// If the swap ends without an answer, the instance asks the store until it knows: it sends the
// same swap again, and after a refusal, or a second attempt without an answer, it reads the manifest,
// and looks for the commit object in the log if another instance has taken the lease. While the store
// answers no write and the manifest that it reads is the one from before the swap, it goes on: a swap
// that is on its way can still be applied, and only another write rules that out. It goes on with all
// that when the instance stops meanwhile. It returns an error that wraps [ErrOutcomeUnknown], and no
// other error, only if ctx is done before it knows, or if it can never read a commit object of the
// log that would tell. The instance then serves nothing until it has found out,
// and finds out without the caller: see [DB.resumeLocked]. Every other error means that the
// transaction is not committed: it wraps [ErrNoLease] if the instance did not hold the lease any
// more, [ErrStopped] if the instance has stopped, and [ErrTooLarge] if the store refuses the commit
// object as too large, which it does at once, without trying again.
func (tx *Tx) Commit(ctx context.Context) (err error) {
	d := tx.d
	if tx.done {
		return ErrTxDone
	}
	defer tx.end(ctx)

	clock := d.stopwatch()
	ctx = clock.trace(ctx, spanCommit, false)
	outcome := "not_committed"
	report := commitReport{parent: tx.parent}
	attempts := 0
	defer func() {
		// A commit that succeeded is routine, and its event is only for debugging.
		level := slog.LevelDebug
		if err != nil || outcome == "committed_and_stopped" {
			level = slog.LevelWarn
		}
		var attrs []slog.Attr
		if clock.wanted(ctx, level) {
			attrs = report.attrs(outcome, attempts, clock.total(), err)
		}
		d.finish(ctx, &clock, level, eventCommit, err, attrs...)
	}()

	// The commit uses the connection until it knows its outcome, also while it finds that out after
	// a stop, because it then commits or rolls back the transaction of the cache. From here on, the
	// lease task does not end the transaction for the lease: the manifest swap decides.
	// The stop comes before the end by the lease task and before the error after which the
	// transaction can only be rolled back, as in [Tx.state].
	if err := tx.useToEnd(); err != nil {
		if d.bugs.commitLeaseOverStop {
			// The planted bug.
			return err
		}
		if stopped := d.stoppedError(); stopped != nil {
			return stopped
		}
		return err
	}
	defer tx.leave(ctx)
	if err := tx.state(); err != nil {
		_ = tx.rollback(ctx)
		return err
	}
	if tx.saved != nil {
		_ = tx.rollback(ctx)
		return fmt.Errorf("commit: not committed: %w", invalidf("a commit while a savepoint is open"))
	}
	if tx.c.c.BrokenForeignKeys() {
		// SQLite would refuse the commit of the cache, after the swap.
		_ = tx.rollback(ctx)
		return fmt.Errorf("commit: not committed: %w", invalidf("a commit with a row whose foreign key has no parent"))
	}
	if err := d.usable(); err != nil {
		_ = tx.rollback(ctx)
		return d.refused(ctx, "commit", err)
	}

	out, err := tx.spoolCommit(ctx)
	if err != nil {
		_ = tx.rollback(ctx)
		return fmt.Errorf("commit: %w", err)
	}
	defer out.spool.close()
	report.spooled, report.name, report.changes, report.annotations, report.bytes = true, out.name, out.changes, tx.annotations, out.spool.size
	report.phase(clock.phase(attrDurationSpool))

	if out.changes == 0 {
		if err := tx.rollback(ctx); err != nil {
			return fmt.Errorf("commit: %w", err)
		}
		d.mu.Lock()
		err := d.servingLocked()
		d.mu.Unlock()
		if err != nil {
			return d.refused(ctx, "commit", err)
		}
		outcome = "empty"
		return nil
	}

	// All that the cache still has to do after the swap is to commit.
	cacheErr := tx.dropTemps()
	if cacheErr == nil {
		cacheErr = tx.c.setPosition(out.name, out.spool.size)
	}
	if cacheErr != nil {
		cacheErr = d.cacheError(ctx, "commit", cacheErr)
		_ = tx.rollback(ctx)
		return fmt.Errorf("commit: %w", cacheErr)
	}
	if d.bugs.cacheFirst {
		// The planted bug: the cache has the transaction before the log does.
		d.moving(out.name)
		if err := tx.c.c.Exec("commit"); err != nil {
			return d.cacheError(ctx, "commit", err)
		}
		d.moved(out.name)
	}

	// The upload needs no lock, so the lease is renewed while a large commit object is on its way.
	if err := tx.upload(ctx, out, &attempts); err != nil {
		_ = tx.rollback(ctx)
		return fmt.Errorf("commit: not committed: %w", err)
	}
	report.phase(clock.phase(attrDurationUpload))

	result, err := tx.publish(ctx, out.name, &attempts)
	report.phase(clock.phase(attrDurationSwap))
	switch result {
	case published:
		d.host.Yield(ctx, "core: a commit between the manifest swap and the cache")
		outcome = "committed"
		if !d.bugs.cacheFirst {
			d.moving(out.name)
			if err := tx.commitCache(ctx); err != nil && !d.bugs.ignoreCacheError {
				_ = tx.c.c.Exec("rollback")
				_ = d.stop(ctx, fmt.Errorf("%w: the commit of the cache after the manifest swap: %w", ErrLocal, err))
				outcome = "committed_and_stopped"
			} else if err == nil {
				d.moved(out.name)
			}
		}
		// The transaction is committed in the log and in the cache, so a checkpoint that fails stops
		// the instance and still leaves the commit acknowledged. The phase of the cache includes it.
		if outcome == "committed" && d.checkpoint(ctx) != nil {
			outcome = "committed_and_stopped"
		}
		report.phase(clock.phase(attrDurationCache))
		return nil

	case unknown:
		_ = tx.rollback(ctx)
		outcome = "unknown"
		// The error wraps nothing else: every other error of a commit means "not committed".
		return fmt.Errorf("commit: %w: %v", ErrOutcomeUnknown, err)
	}
	_ = tx.rollback(ctx)
	return fmt.Errorf("commit: not committed: %w", err)
}

// commitReport is what the event of a commit says, kept as plain values until the event is logged,
// so that a commit whose event the logger drops builds no attributes.
type commitReport struct {
	parent format.Name
	// spooled is whether the commit object was written, and the fields up to bytes then say what it
	// holds.
	spooled              bool
	name                 format.Name
	changes, annotations int
	bytes                int64
	// phases that have ended, each as its duration.
	phases []slog.Attr
}

// phase that has ended.
func (r *commitReport) phase(a slog.Attr) {
	r.phases = append(r.phases, a)
}

// attrs of the event of the commit, which ended with the outcome after the attempts.
func (r *commitReport) attrs(outcome string, attempts int, total slog.Attr, err error) []slog.Attr {
	attrs := []slog.Attr{slog.String(attrParent, r.parent.String())}
	if r.spooled {
		attrs = append(attrs, slog.String(attrCommit, r.name.String()), slog.Int(attrChanges, r.changes),
			slog.Int(attrAnnotations, r.annotations), slog.Int64(attrBytes, r.bytes))
	}
	attrs = append(attrs, r.phases...)
	return append(attrs, slog.String(attrOutcome, outcome), slog.Int(attrAttempts, attempts), total, errAttr(err))
}

// spoolReader reads the spool of an object, and keeps the first error of its file, so that a
// failure of the file is told from a failure of what the bytes go to, such as an upload.
type spoolReader struct {
	s   *spool
	err error
}

func (r *spoolReader) Read(p []byte) (int, error) {
	n, err := r.s.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

func (r *spoolReader) Seek(offset int64, whence int) (int64, error) {
	n, err := r.s.Seek(offset, whence)
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

// upload the commit object under its name, with its checksum, if no object is there. An object
// that is there already is this commit object, left by an upload that reported a failure, if its
// content as it is read has the checksum that is the name, and the upload then counts as success.
// Content without it was damaged on its way, which another read can tell, or is another object,
// which only a tool outside s4ql can put there and which the log must never name: after ten reads
// in a row that do not have the checksum, the upload fails, and nothing is committed. An upload or
// a read that ends without an answer is sent again until ctx is done, which is harmless, because
// the object is named by its content and created only if absent. An upload that the store refuses
// as too large fails at once with [ErrTooLarge].
func (tx *Tx) upload(ctx context.Context, out *spooled, attempts *int) error {
	d := tx.d
	sum := store.Checksum(out.name)
	wait := retrySoon
	var mismatches, others int
	// exists is whether the store has said that an object is at the key, which stays there: no
	// object of the log is deleted.
	var exists bool
	for {
		if err := d.usable(); err != nil {
			return err
		}
		var err error
		if exists {
			var same bool
			if same, err = tx.uploaded(ctx, out); err == nil {
				if same {
					return nil
				}
				err = fmt.Errorf("the object at the key %v is not the commit object: its content does not have the checksum that is the commit object's name", d.commitKey(out.name))
				if others++; others == 10 {
					return err
				}
			}
		} else {
			if err := out.spool.rewind(); err != nil {
				return d.spoolError(ctx, err)
			}
			content := &spoolReader{s: out.spool}
			*attempts++
			rctx, cancel := d.host.WithTimeout(ctx, d.options.ObjectTimeout)
			_, err = d.store.Create(rctx, d.commitKey(out.name), content, &sum)
			cancel()
			switch {
			case content.err != nil:
				return d.spoolError(ctx, content.err)
			case err == nil:
				return nil
			case errors.Is(err, store.ErrExists):
				exists = true
				continue
			case errors.Is(err, store.ErrTooLarge):
				// Every attempt sends the same bytes, so none can succeed.
				return fmt.Errorf("%w: %v", ErrTooLarge, err)
			case errors.Is(err, store.ErrChecksum):
				// The bytes may have been damaged on their way once. Twice, it is the file.
				if mismatches++; mismatches == 2 {
					return d.spoolError(ctx, fmt.Errorf("the commit object read back from it does not have its checksum: %w", err))
				}
			}
		}
		if sleepErr := d.host.Sleep(ctx, wait); sleepErr != nil {
			return fmt.Errorf("upload of the commit object %v: %w", out.name, after(sleepErr, err))
		}
		wait = min(2*wait, retryAfter)
	}
}

// uploaded reports whether the object at the key of the commit object out is that commit object:
// whether its content has the length of the spool and the checksum that is the name. It reads
// at most one byte more than the spool holds.
func (tx *Tx) uploaded(ctx context.Context, out *spooled) (bool, error) {
	var same bool
	err := tx.d.fetchOnce(ctx, out.name, func(body io.Reader) error {
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(body, out.spool.size+1))
		same = n == out.spool.size && store.Checksum(h.Sum(nil)) == store.Checksum(out.name)
		return err
	})
	return same && err == nil, err
}

// publishing is what became of the manifest swap of a commit.
type publishing int

const (
	// unpublished: the commit object is not in the log, and never will be.
	unpublished publishing = iota
	// published: the commit object is in the log.
	published
	// unknown: the caller gave up, or the instance stopped, before the instance knew.
	unknown
)

// publish the commit object with the given name, which is uploaded: swap the manifest for one
// whose head it is, and find out what became of the swap. It holds the manifest lock from the
// first attempt until it knows, so no renewal is sent in between, and reads go on only for as long
// as the clocks say that the lease holds.
func (tx *Tx) publish(ctx context.Context, name format.Name, attempts *int) (publishing, error) {
	d := tx.d
	held := locks{d: d}
	defer held.release(ctx)
	if err := held.acquireManifest(ctx); err != nil {
		return unpublished, err
	}

	var f *flight
	var last error
	wait := retrySoon
	for {
		// An instance that has stopped sends no commit. One whose commit is sent and may be in the
		// log goes on finding out, because the caller is owed an answer for as long as it waits.
		if err := d.stoppedError(); err != nil && (f == nil || !f.unknown) {
			return unpublished, err
		}
		if f == nil {
			if !d.holds() {
				return unpublished, errLeaseLost
			}
			if d.man.Head != tx.parent {
				return unpublished, fmt.Errorf("the log is at %v, and the transaction began at %v", d.man.Head, tx.parent)
			}
			var err error
			if f, err = d.newFlight(name, true); err != nil {
				return unpublished, err
			}
		}
		if ctx.Err() != nil {
			if !f.unknown {
				// Every attempt was refused, or none was sent.
				return unpublished, after(endedError(ctx), last)
			}
			if d.bugs.ackUnknown {
				// The planted bug.
				return published, nil
			}
			// The instance serves nothing until it knows, or the application could look for the
			// transaction in a cache that lacks it, conclude that it is not committed, and repeat
			// it, while the request that is stuck commits the first one.
			d.mu.Lock()
			if !d.bugs.serveUnknown {
				d.serving, d.unresolved = false, true
			}
			d.wakeLocked()
			d.mu.Unlock()
			return unknown, after(endedError(ctx), last)
		}

		*attempts++
		result, err := d.send(ctx, f, nil)
		read := false
		switch result {
		case sendApplied:
			return published, nil
		case sendUnknown:
			// The same swap is sent again. If that is applied, the transaction is committed,
			// whether the first attempt arrived or not.
			last = err
			if f.attempts > 1 && !d.bugs.commitNeverReads {
				// (With commitNeverReads, the planted bug.) The store may answer reads alone for as long
				// as the caller waits, so the manifest is read too.
				read = true
			}
		case sendRefused:
			// A refusal does not say that an earlier attempt was applied: the store may refuse a
			// swap from the right version while another write to the manifest is on its way. So
			// the manifest is read.
			read = true
		}
		if read {
			*attempts++
			o, landed, m, err := d.observe(ctx)
			switch o {
			case observedNothing:
				last = err
			case observedUnchanged:
				// Nothing was applied. The same swap is sent again.
			case observedLanded:
				if landed == f {
					return published, nil
				}
				// A renewal of this instance was applied, from the version that every attempt of
				// the commit was sent from, so none of them can be applied any more. The instance
				// still holds the lease, so the commit is sent again from the new version, as a new
				// swap.
				f = nil
				continue
			case observedLost:
				if !f.unknown || d.bugs.lostMeansFailed {
					// Every attempt was refused. (With lostMeansFailed, the planted bug.)
					return unpublished, errLeaseLost
				}
				// An attempt may have been applied before the other instance took the lease, and
				// that instance may have committed on top of it, so the manifest alone does not
				// tell: the log does.
				return tx.inLog(ctx, m.Head, name)
			}
		}
		_ = d.host.Sleep(ctx, wait)
		wait = min(2*wait, retryAfter)
	}
}

// inLog finds out whether the commit object with the given name is in the log that ends at head,
// by walking the log back from head to the parent of the transaction. The instance no longer
// holds the lease. If the log holds a commit object that can never be read, nothing can tell, and
// the outcome stays unknown.
func (tx *Tx) inLog(ctx context.Context, head, name format.Name) (publishing, error) {
	d := tx.d
	wait := retrySoon
	for at := head; ; {
		switch at {
		case name:
			return published, nil
		case tx.parent, format.EmptyLog:
			return unpublished, errLeaseLost
		}
		var parent format.Name
		err := d.download(ctx, at, new(int), func(body io.Reader) error {
			var err error
			parent, err = parentOf(at, body, false)
			return err
		})
		if err == nil {
			at, wait = parent, retrySoon
			continue
		}
		if unreadable(err) {
			d.mu.Lock()
			d.unresolved = true
			d.mu.Unlock()
			return unknown, err
		}
		if ctx.Err() != nil {
			d.mu.Lock()
			d.unresolved = true
			d.mu.Unlock()
			return unknown, after(endedError(ctx), err)
		}
		_ = d.host.Sleep(ctx, wait)
		wait = min(2*wait, retryAfter)
	}
}

// after is the error err, with the error that came before it, if there is one.
func after(err, before error) error {
	if before == nil {
		return err
	}
	return fmt.Errorf("%w, after: %w", err, before)
}

// commitCache commits the transaction of the cache, after the manifest swap. Under buggify it
// fails as a cache can: after rolling back, or after committing, because SQLite can report an I/O
// error from a commit that is durable.
func (tx *Tx) commitCache(ctx context.Context) error {
	d := tx.d
	// SQLITE_IOERR.
	const ioError = 10
	if d.host.Buggify(ctx, "core: the cache fails to commit after the manifest swap") {
		if d.host.Uint64()%2 == 0 {
			_ = tx.c.c.Exec("rollback")
			return &sqlite.Error{Code: ioError, Message: "injected: the commit was rolled back"}
		}
		if err := tx.c.c.Exec("commit"); err != nil {
			return err
		}
		return &sqlite.Error{Code: ioError, Message: "injected: the commit went through and reported an error"}
	}
	return tx.c.exec("commit")
}
