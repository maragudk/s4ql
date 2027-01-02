package core

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// Reader is a connection to the cache that runs read transactions, one at a time. [DB.Reader]
// opens it, and its owner closes it with [Reader.Close]. The read transactions of different readers
// run in parallel, so the readers that are open are the read transactions that can run at once, and
// nothing but their owners limits their number.
//
// A reader is not safe for concurrent use. A stop of the instance ends the read transaction of
// every reader, and [DB.Close] closes the connection of every reader, also one whose read
// transaction is open; [Reader.Close] of such a reader then has nothing left to close.
type Reader struct {
	d *DB
	c *conn
	// tx is the read transaction that is open, and closed whether [Reader.Close] has closed the
	// reader. [DB.mu] guards both.
	tx     *ReadTx
	closed bool
}

// Reader opens a connection to the cache for read transactions. It does not need the instance to
// serve, which [Reader.Read] does. It fails with the error of the stop on an instance that has
// stopped.
//
// A cache that cannot be opened is an error of the cache as any other while the instance runs: a
// local I/O failure, which includes a file that cannot be opened for want of a file descriptor and
// a file that is gone, stops the instance, and the error wraps [ErrStopped] and [ErrLocal].
func (d *DB) Reader(ctx context.Context) (*Reader, error) {
	// The connection opens without the mutex, which nothing holds across a call that can take
	// long. The count of the readers that are opening is what [DB.Close] waits for meanwhile.
	d.mu.Lock()
	if err := d.stopped; err != nil {
		d.mu.Unlock()
		return nil, err
	}
	d.opening++
	d.mu.Unlock()
	d.host.Yield(ctx, "core: a reader before its open")

	// Nothing waits between the open and the list, so that no task is ended between them with a
	// connection that nothing knows of. A reader opens the cache that the write connection made and
	// never makes one: a cache whose file is gone, such as one deleted under the instance, is a file
	// that cannot be opened, and not a new empty cache without the tables.
	c, err := openConn(sqlite.OpenExistingVFS, d.path, d.options)
	if err == nil {
		if err = c.exec("pragma query_only = on"); err != nil {
			_ = c.close(false)
		}
	}

	d.mu.Lock()
	stopped := d.stopped
	switch {
	case err != nil:
	case stopped != nil:
		// The instance stopped meanwhile, and its close does not know the connection: it is closed
		// here, before the count lets that close return.
		_ = c.close(d.keepLogLocked())
	default:
		d.readers = append(d.readers, c)
	}
	d.opening--
	if d.closing && d.opening == 0 {
		d.wakeLocked()
	}
	d.mu.Unlock()
	switch {
	case err != nil:
		return nil, d.cacheError(ctx, "open a reader", err)
	case stopped != nil:
		return nil, stopped
	}
	return &Reader{d: d, c: c}, nil
}

// ReadTx is a read transaction. It sees one consistent state of the cache: the state after one
// commit object, whatever is committed while it is open. Read transactions run in parallel, one
// on each [Reader]. It ends with [ReadTx.Close], and must end with it.
//
// A read transaction is not safe for concurrent use. If the instance stops for good while a read
// transaction is open, every call of the transaction fails.
type ReadTx struct {
	d        *DB
	rd       *Reader
	c        *conn
	position format.Name
	done     bool
	// waitRelease is set when [ReadTx.end] ran while a call still used the connection, so the last
	// call to leave frees the reader. [DB.mu] guards it.
	waitRelease bool
	// read counts the rows that the transaction has read from the cache.
	read int64
}

// Read starts a read transaction on the reader. It does not wait: it fails at once with an error
// that wraps [ErrNoLease] or [ErrStopped] on an instance that does not serve, with the error of ctx
// if ctx is done, with [ErrReaderBusy] while the read transaction that the reader started before is
// open, with [ErrReaderClosed] on a reader that is closed, and with an error that wraps [ErrBusy]
// if the cache is locked.
//
// Before the state that the transaction sees is fixed, the lease is checked against both clocks of
// the host: less than the duration of the lease has passed since the instance sent its last
// renewal, by its wall clock and by its monotonic clock, and both must show it. At the moment of
// that check no other instance holds the lease, so the cache holds the newest state of the
// database, and the state that is fixed later is that state or a newer one. A check after the
// state is fixed would not do alone: an instance that fixed the state while it did not hold the
// lease can take the lease and catch up before the check. The lease is checked once more then, so
// that a read on an instance that has stopped serving meanwhile is refused and not served late.
//
// With each check, the read looks at what the write connection has made of the position of the
// cache: the position that it last committed or caught up to, or the one that it commits now. While
// the instance serves, only its write connection moves the cache. Another instance on the same
// cache moves it only while this one does not serve, and the catch-up before this one serves again
// records where the cache then is. A reader whose connection is to the file that the write
// connection writes to therefore sees one of the positions of the two looks. Any other position
// means that the file at the path of the cache is another, as when the files of the cache were
// deleted and another instance made a new cache there, and the instance stops for it as for a local
// I/O failure, with an error that wraps [ErrStopped] and [ErrLocal]. If the write connection
// committed more than once between the two checks, or a catch-up between them found the cache
// elsewhere, the state can be at a position that neither look named, so the read fixes its state
// again.
func (rd *Reader) Read(ctx context.Context) (_ *ReadTx, err error) {
	const operation = "read"
	d, c := rd.d, rd.c
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.host.Yield(ctx, "core: a read before it starts")
	r := &ReadTx{d: d, rd: rd, c: c}
	d.mu.Lock()
	err = d.readServingLocked()
	switch {
	case err != nil:
	case rd.tx != nil:
		err = ErrReaderBusy
	default:
		rd.tx = r
	}
	before := d.cache
	d.mu.Unlock()
	if err != nil {
		return nil, d.refused(ctx, operation, err)
	}
	// End only a transaction that began and whose rollback has not already failed.
	var begun bool
	defer func() {
		if err != nil {
			if endErr := r.end(ctx, begun); errors.Is(endErr, errRollbackOpen) {
				err = endErr
			}
		}
	}()
	// A connection that is closed refuses the read: with the stop, or with [ErrReaderClosed].
	if err := d.use(c); err != nil {
		return nil, err
	}
	defer d.unuse(c)

	if d.bugs.unlockedCounter {
		// The planted data race.
		d.racy++
	}

	for {
		d.host.Yield(ctx, "core: a read before the state of the cache is fixed")
		var schema int64
		if r.position, schema, begun, err = c.snapshot(); err != nil {
			return nil, d.cacheError(ctx, operation, err)
		}
		d.host.Yield(ctx, "core: a read before the check of the lease")
		d.mu.Lock()
		err = d.readServingLocked()
		now := d.cache
		d.mu.Unlock()
		if err != nil {
			return nil, d.refused(ctx, operation, err)
		}
		if d.bugs.fixedOnce {
			// The planted bug.
			before = now
		}
		// The file of the write connection is always at the position that the write connection
		// last committed or caught up to, or at the one that it commits now, and the read fixed its
		// state at one moment between the two looks. With at most two changes between them, one
		// commit, every position of that time is one of the two looks. A catch-up that found the
		// cache elsewhere counts as more, by [DB.caughtUp].
		if now.moves-before.moves <= 2 {
			// The planted bug positionTrusted skips the comparison.
			if !before.holds(r.position) && !now.holds(r.position) && !d.bugs.positionTrusted {
				return nil, d.stop(ctx, fmt.Errorf("%w: %v: the cache is at %v, where this instance has it at %v or %v, so the file at its path is not the one that the instance writes to, as after the files of the cache were deleted or replaced", ErrLocal, operation, r.position, now.at, now.next))
			}
			if d.bugs.numberEarly {
				// The planted bug may fix the state only here.
				err = c.refresh()
			} else {
				err = c.refreshTo(schema)
			}
			if err != nil {
				return nil, d.cacheError(ctx, operation, err)
			}
			return r, nil
		}
		// The write connection moved the cache more than once meanwhile, or a catch-up found it
		// elsewhere, so the state that the read fixed can be at a position that neither look named. The read fixes its state again, after
		// the check that passed just now, which counts for it as the one before.
		begun = false
		if err := c.rollback(); err != nil {
			return nil, d.cacheError(ctx, operation, err)
		}
		before = now
	}
}

// readServingLocked checks the lease at both ends of fixing a snapshot.
func (d *DB) readServingLocked() error {
	if d.bugs.leaseKept && d.holder && d.serving && !d.unresolved && d.stopped == nil {
		// The planted bug trusts the holder flag until a lost renewal.
		return nil
	}
	return d.servingLocked()
}

// holds reports whether the file of the write connection can be at the position while p is what
// the write connection has made of it.
func (p cachePosition) holds(position format.Name) bool {
	return position == p.at || position == p.next
}

// cachePosition is what the write connection has made of the position of the cache: the state of
// the cache that a read on a file that the write connection writes to can see.
type cachePosition struct {
	// at is the position that the write connection last committed to the cache, or that a catch-up
	// left it at.
	at format.Name
	// next is the position of the transaction of the cache that the write connection commits now,
	// and at after the commit. A read can see it before it is at. After a commit that failed, it can
	// stay a position that the cache never had until the next change.
	next format.Name
	// moves counts the changes of at and next, where a catch-up that found the cache elsewhere
	// counts as three.
	moves uint64
}

// moving records that the write connection commits a transaction of the cache that moves the
// cache to the position next.
func (d *DB) moving(next format.Name) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cache.next = next
	d.cache.moves++
}

// moved records that the write connection committed the transaction of the cache that moved the
// cache to the position at.
func (d *DB) moved(at format.Name) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cache = cachePosition{at: at, next: at, moves: d.cache.moves + 1}
}

// caughtUp records that a catch-up left the cache at the position at. A catch-up runs while the
// instance does not serve, and the cache can have moved meanwhile by any number of commits: those
// that the catch-up applied, and those of another instance that held the lease on the same cache.
// A cache never comes back to a position that it left, since each commit object names the one
// before it, so it moved if and only if at is not where the write connection last had it. The
// count then goes up by more than the two changes of one commit, and a read whose two checks are on
// either side of the catch-up fixes its state again.
func (d *DB) caughtUp(at format.Name) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.bugs.positionKept && d.cache.moves != 0 {
		// The planted bug keeps the position from the previous lease.
		return
	}
	moves := d.cache.moves + 1
	if at != d.cache.at {
		moves += 2
	}
	d.cache = cachePosition{at: at, next: at, moves: moves}
}

// Close the reader: end its read transaction, if one is open, and close its connection to the
// cache. It gives the error of the end of that transaction, and of the close of the connection, but
// not the error of a stop of the instance that came before it: it is the close of a connection.
// After [DB.Close], which has closed the connection, it has nothing left to close. It fails with
// [ErrReaderInUse], and closes nothing, while a call of the read transaction of the reader runs,
// such as a loop over [ReadTx.Scan]. Closing a closed reader does nothing.
func (rd *Reader) Close(ctx context.Context) error {
	d, c := rd.d, rd.c
	d.mu.Lock()
	switch {
	case rd.closed:
		d.mu.Unlock()
		return nil
	case c.users > 0:
		d.mu.Unlock()
		return ErrReaderInUse
	}
	rd.closed = true
	tx := rd.tx
	d.mu.Unlock()

	var endErr error
	if tx != nil {
		endErr = tx.end(ctx, true)
	}

	// The connection closes under the mutex, as in [DB.closeIdleLocked], so that [DB.Close] does not
	// return while a read connection that it takes for closed is still closing, and so that no two
	// connections that have read the cache close at once: the close of the last one deletes the
	// write-ahead log only if it can lock the cache alone, and two closes at once can keep each
	// other from it. A connection that has not read the cache holds no lock on it, as one that
	// [DB.Reader] closes after a failed open.
	d.mu.Lock()
	d.readers = slices.DeleteFunc(d.readers, func(other *conn) bool { return other == c })
	var closeErr error
	if !c.closed {
		c.closed = true
		closeErr = c.close(d.keepLogLocked())
	}
	d.mu.Unlock()
	return errors.Join(endErr, d.cacheError(ctx, "close a reader", closeErr))
}

// Position of the cache in the state that the transaction sees: the name of the last commit object
// that the state holds, or [format.EmptyLog].
func (r *ReadTx) Position() format.Name {
	return r.position
}

// Serving returns nil if the instance serves now, as [Reader.Read] requires it before it starts a
// read transaction: it holds the lease, its cache is caught up, and the lease is valid by both
// clocks. Otherwise it returns the error of the stop, or one that wraps [ErrNoLease]. It is the
// check before each statement of a read transaction that spans statements, so that such a
// statement is refused as a read of its own would be, and still sees the state that the transaction
// fixed when it started. The other calls of a read transaction do not look at the clocks. It fails
// with [ErrTxDone] on a transaction that has ended.
func (r *ReadTx) Serving(ctx context.Context) error {
	if r.done {
		return ErrTxDone
	}
	r.d.mu.Lock()
	err := r.d.servingLocked()
	r.d.mu.Unlock()
	if err != nil {
		return r.d.refused(ctx, "read", err)
	}
	return nil
}

// readTx is the transaction lifecycle of [ReadTx] and [Tx] under which the shared read operations
// run.
type readTx interface {
	conn() *conn
	check(ctx context.Context, operation string) error
	leave(ctx context.Context)
	fail(ctx context.Context, operation string, err error) error
	open() bool
	Aborted() error
	rowsRead() *int64
}

// check that the transaction can go on, and use its connection for the call, which gives it back
// with [ReadTx.leave].
func (r *ReadTx) check(ctx context.Context, _ string) error {
	if r.done {
		return ErrTxDone
	}
	if err := r.d.stoppedError(); err != nil {
		return err
	}
	if err := r.d.use(r.c); err != nil {
		return err
	}
	r.c.enterBudget(ctx)
	return nil
}

// leave a call of the transaction, which [ReadTx.check] began. If the transaction ended while the
// call ran, the last call to leave settles the connection and frees the reader for the next
// transaction.
func (r *ReadTx) leave(_ context.Context) {
	r.c.leaveBudget()
	d := r.d
	d.mu.Lock()
	if r.waitRelease && r.c.users == 1 {
		r.waitRelease = false
		d.mu.Unlock()
		r.c.settle()
		d.mu.Lock()
		r.rd.tx = nil
	}
	// A call that finds nothing to clean up gives back the connection in the critical section in
	// which it looked, as [Tx.leave] does.
	d.unuseLocked(r.c)
	d.mu.Unlock()
}

// fail turns an error of the cache during the given operation into the error to return.
func (r *ReadTx) fail(ctx context.Context, operation string, err error) error {
	return r.d.cacheError(ctx, operation, err)
}

func (r *ReadTx) conn() *conn      { return r.c }
func (r *ReadTx) open() bool       { return !r.done }
func (r *ReadTx) rowsRead() *int64 { return &r.read }

// Aborted gives the error with which a scan stops at its next row: because the transaction has
// ended, or because the instance has stopped. It is nil while a scan goes on.
func (r *ReadTx) Aborted() error {
	if r.done {
		return ErrTxDone
	}
	return r.d.stoppedError()
}

// tableFor returns the table with the given name and its indexes, as [conn.lookUp] gives it, or an
// error that wraps [ErrNoTable].
func tableFor(ctx context.Context, tx readTx, operation, name string) (*table, error) {
	t, err := tx.conn().lookUp(name)
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	if t == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoTable, name)
	}
	return t, nil
}

// tableWithoutIndexesFor is [tableFor] without the indexes of the table, as
// [conn.lookUpWithoutIndexes] gives it, for a call that reads the definition of the table or one
// row by its key.
func tableWithoutIndexesFor(ctx context.Context, tx readTx, operation, name string) (*table, error) {
	t, err := tx.conn().lookUpWithoutIndexes(name)
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	if t == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoTable, name)
	}
	return t, nil
}

// readTable returns the table with the given name, or an error that wraps [ErrNoTable].
func readTable(ctx context.Context, tx readTx, name string) (*s4qlpb.CreateTable, error) {
	const operation = "table"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, err := tableWithoutIndexesFor(ctx, tx, operation, name)
	if err != nil {
		return nil, err
	}
	ct := tx.conn().message(t)
	if at := t.position(tx.conn().lost[fold(name)]); at >= 0 {
		// The planted bug dropDefaultLost.
		ct = proto.CloneOf(ct)
		ct.GetColumns()[at].ClearDefault()
	}
	return ct, nil
}

// readTables returns the tables of the database, in the order of their names as bytes.
func readTables(ctx context.Context, tx readTx) ([]*s4qlpb.CreateTable, error) {
	const operation = "tables"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	tables, err := tx.conn().list()
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	return createTables(tables), nil
}

// Object of the schema: a table, or an index, of a create index or of a constraint of uniqueness.
type Object struct {
	// Index is whether the object is an index.
	Index bool
	// Name of the object, as it was created, or as SQLite names the index of a constraint.
	Name string
	// Table is the name of the table, or of the table of the index, as it was created.
	Table string
}

// objects of the schema in the cache, as SQLite lists them, without those of the cache itself.
func (c *conn) objects() ([]Object, error) {
	var objects []Object
	err := c.query("select type, name, tbl_name from main.sqlite_schema", func(s *sqlite.Stmt) error {
		if o := (Object{Index: s.ColumnText(0) == "index", Name: s.ColumnText(1), Table: s.ColumnText(2)}); !reserved(o.Table) {
			objects = append(objects, o)
		}
		return nil
	})
	return objects, err
}

// readObjects returns the objects of the schema, and counts each as a row that the transaction read.
func readObjects(ctx context.Context, tx readTx) ([]Object, error) {
	const operation = "objects"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	objects, err := tx.conn().objects()
	if err != nil {
		return nil, tx.fail(ctx, operation, err)
	}
	*tx.rowsRead() += int64(len(objects))
	return objects, nil
}

func createTables(tables []*table) []*s4qlpb.CreateTable {
	cts := make([]*s4qlpb.CreateTable, len(tables))
	for i, t := range tables {
		cts[i] = t.createTable()
	}
	return cts
}

// readGet returns the row with the given primary key from the table with the given name, or nil if
// there is none.
func readGet(ctx context.Context, tx readTx, name string, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	const operation = "get"
	if err := tx.check(ctx, operation); err != nil {
		return nil, err
	}
	defer tx.leave(ctx)
	t, err := tableWithoutIndexesFor(ctx, tx, operation, name)
	if err != nil {
		return nil, err
	}
	c := tx.conn()
	if err := t.checkKey(key, c.limit); err != nil {
		return nil, err
	}
	if err := t.checkColumns(columns); err != nil {
		return nil, err
	}
	row, err := c.getColumns(t, key, columns)
	if row != nil {
		*tx.rowsRead()++
	}
	return row, tx.fail(ctx, operation, err)
}

// Table with the given name, or an error that wraps [ErrNoTable]. Every transaction of the instance that
// sees the same definition of the table gives the same message, so the caller changes only a copy of it.
func (r *ReadTx) Table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	return readTable(ctx, r, name)
}

// Tables of the database, in the order of their names as bytes.
func (r *ReadTx) Tables(ctx context.Context) ([]*s4qlpb.CreateTable, error) {
	return readTables(ctx, r)
}

// Objects of the schema: every table, and every index, those of the constraints of uniqueness among
// them, under the names that SQLite gives the same schema. The index of a primary key is none of
// them, as SQLite does not list it for a table WITHOUT ROWID. Their order is not specified. RowsRead
// counts each of them. The slice holds all of them, so a loop over it goes on after the end of the
// transaction, unless it asks [ReadTx.Aborted] itself.
func (r *ReadTx) Objects(ctx context.Context) ([]Object, error) {
	return readObjects(ctx, r)
}

// Get the row with the given primary key from the table with the given name, or nil if there is
// none. The key has a value for each primary-key column, in key order. It fails with an error that
// wraps [ErrNoTable] if there is no such table, with [ErrInvalid] for a key that is not one of the
// table, and with [ErrTooBig] for a text or a blob that is longer than SQLite takes.
func (r *ReadTx) Get(ctx context.Context, name string, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	return readGet(ctx, r, name, key, nil)
}

// GetColumns is [ReadTx.Get] with the columns of [IndexScan.Columns]. Invalid positions fail with [ErrInvalid].
func (r *ReadTx) GetColumns(ctx context.Context, name string, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	return readGet(ctx, r, name, key, columns)
}

// Scan the rows of the table with the given name, in the order of the primary key. The sequence
// ends with an error if the scan fails, which wraps [ErrNoTable] if there is no such table.
func (r *ReadTx) Scan(ctx context.Context, name string) iter.Seq2[[]*s4qlpb.Value, error] {
	return r.ScanRange(ctx, name, Bound{}, Bound{})
}

// ScanRange is [ReadTx.Scan] of the rows whose primary key is within the bounds lower and upper, as
// SQLite compares the keys. A bound with a value is only for a table whose primary key is one
// column, and the sequence ends with an error that wraps [ErrInvalid] for one of another table and
// for a value that is not a key of the table, and with [ErrTooBig] for a text or a blob that is
// longer than SQLite takes, as [ReadTx.Get] fails for its key.
func (r *ReadTx) ScanRange(ctx context.Context, name string, lower, upper Bound) iter.Seq2[[]*s4qlpb.Value, error] {
	return readScanRange(ctx, r, name, lower, upper)
}

// Close the transaction, so that its reader can start the next. If it is called while a scan of
// the transaction runs, the reader stays busy until the scan ends. It returns the error of the
// stop once the instance has stopped, but for a stop by [DB.Close], and has ended the transaction
// all the same. It fails with [ErrTxDone] on a transaction that has ended.
func (r *ReadTx) Close(ctx context.Context) error {
	if r.done {
		return ErrTxDone
	}
	return r.d.endError(r.end(ctx, true))
}

// end the transaction, and free its reader for the next once no call still uses its connection.
// If rollback is true, the transaction of the cache still needs to be rolled back.
func (r *ReadTx) end(ctx context.Context, rollback bool) error {
	if r.done {
		return nil
	}
	r.done = true
	var err error
	// [DB.Close] may have closed the connection, which ended the transaction of the cache.
	used := rollback && r.d.use(r.c) == nil
	if used {
		r.c.settle()
		// Once SQLite has ended the transaction, only a local failure or a busy cache
		// matters. In particular, "no transaction is active" is harmless.
		err = r.c.rollback()
		if classify(err) == kindOther && !errors.Is(err, errRollbackOpen) {
			err = nil
		}
		err = r.d.cacheError(ctx, "read", err)
	}
	r.d.mu.Lock()
	if used {
		r.c.users--
		if r.d.closing {
			r.d.closeIdleLocked()
		}
	}
	if r.c.users > 0 {
		r.waitRelease = true
	} else {
		r.rd.tx = nil
	}
	r.d.mu.Unlock()
	return err
}
