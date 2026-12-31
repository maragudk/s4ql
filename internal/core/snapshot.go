package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core/internal/testonly"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// ErrSnapshotBroken is wrapped by the error of a load of a snapshot whose objects are whole and that does
// not fit together or into a cache: a row that is there twice or that its column does not take, a foreign
// key that finds no unique columns, or a table that this package does not make.
var ErrSnapshotBroken = errors.New("the snapshot is broken")

// putObject stores an object of a snapshot under its name: size bytes, which body gives from its start, and
// again after a seek.
type putObject = func(name format.Name, size int64, body io.ReadSeeker) error

// getObject gives the bytes of the object of a snapshot with the given name.
type getObject = func(ctx context.Context, name format.Name) (io.ReadCloser, error)

// fetchObject hands the bytes of the object of a snapshot with the given name to use, and returns the error of
// use. It may call use again after an error, with the bytes of another download, so use must leave nothing
// behind when it fails.
type fetchObject = func(ctx context.Context, name format.Name, use func(body io.Reader) error) error

// once is a [fetchObject] that calls get once for each object.
func once(get getObject) fetchObject {
	return func(ctx context.Context, name format.Name, use func(body io.Reader) error) error {
		body, err := get(ctx, name)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		return use(body)
	}
}

// WriteSnapshot of the state that the read transaction sees, for tests: see [ReadTx.writeSnapshot].
func WriteSnapshot(ctx context.Context, r *ReadTx, partSize int, put func(name format.Name, size int64, body io.Reader) error, _ testonly.Key) (format.Name, error) {
	name, _, err := r.writeSnapshot(ctx, partSize, func(name format.Name, size int64, body io.ReadSeeker) error { return put(name, size, body) })
	return name, err
}

// LoadSnapshot into the cache at path, for tests: see [snapshotLoad.run]. The cache must be empty, or not be
// there, and no instance may use it. An instance that opens it afterwards starts from the commit of the
// snapshot.
func LoadSnapshot(ctx context.Context, path string, options Options, name format.Name, get getObject, _ testonly.Key) error {
	s, err := OpenScratch(nil, path, options)
	if err != nil {
		return err
	}
	err = loadSnapshot(ctx, s.d.w, name, get)
	// As with [DB.closeCache], the write-ahead log is left as it is after a local failure.
	if closeErr := s.d.w.close(classify(err) == kindLocal); err == nil {
		err = closeErr
	}
	return err
}

// writeSnapshot of the state that the transaction sees: a head and its parts, handed to put, the head last,
// after put has returned for every part. It returns the head and its name, and of a write that failed after it
// began the tables of the head that were done and no name. The snapshot is of the commit
// that is the position of the transaction, and there is none of an empty log, which it refuses with
// [ErrInvalid]. A part ends with the batch that takes it to partSize bytes.
//
// The bytes depend on the log up to the commit and on partSize alone, and on this version of s4ql: with
// [format.SnapshotPartSize], every cache at one commit gives the same names, whether an instance has written
// it, has replayed the log, or has started from a snapshot.
//
// It holds one batch of rows in memory, or one row if that is larger, and the schema. A part is in a spool
// file, since its name is the checksum of its bytes.
func (r *ReadTx) writeSnapshot(ctx context.Context, partSize int, put putObject) (format.Name, *s4qlpb.Snapshot, error) {
	bugs := r.d.bugs.snapshot
	header, err := r.snapshotHeader(ctx)
	if err != nil {
		return format.Name{}, nil, err
	}
	s := &s4qlpb.Snapshot{}
	s.SetHeader(header)

	cts, err := r.snapshotTables(ctx)
	if err != nil {
		return format.Name{}, s, err
	}
	if bugs.noTable && len(cts) > 0 {
		// The planted bug.
		cts = cts[:len(cts)-1]
	}
	for _, ct := range cts {
		// A table without rows has no row at which the write looks.
		if err := ctx.Err(); err != nil {
			return format.Name{}, s, err
		}
		r.d.host.Yield(ctx, "core: a snapshot before a table")
		if r.d.bugs.snapshotUnpinned {
			// The planted bug.
			if err := r.unpin(); err != nil {
				return format.Name{}, s, err
			}
		}
		cis, err := r.Indexes(ctx, ct.GetTable())
		if err != nil {
			return format.Name{}, s, err
		}
		// The indexes of the constraints of uniqueness come first, and the table holds those.
		st := s4qlpb.SnapshotTable_builder{Table: ct, Indexes: cis[len(ct.GetUnique()):]}.Build()
		change := bugs.schema(st)
		if err := r.writeSnapshotRows(ctx, st, change, partSize, put); err != nil {
			return format.Name{}, s, err
		}
		s.SetTables(append(s.GetTables(), st))
	}

	var b bytes.Buffer
	name, err := format.WriteSnapshot(&b, s)
	if err != nil {
		return format.Name{}, s, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := ctx.Err(); err != nil {
		return format.Name{}, s, err
	}
	if err := put(name, int64(b.Len()), bytes.NewReader(b.Bytes())); err != nil {
		return format.Name{}, s, err
	}
	return name, s, nil
}

// snapshotTables gives the tables that the transaction sees, in the order in which they were created, which
// [Tx.References] needs in a cache that starts from the snapshot too.
func (r *ReadTx) snapshotTables(ctx context.Context) ([]*s4qlpb.CreateTable, error) {
	const operation = "snapshot"
	if err := r.check(ctx, operation); err != nil {
		return nil, err
	}
	defer r.leave(ctx)
	list := r.c.listCreated
	if r.d.bugs.snapshot.tableOrder {
		// The planted bug.
		list = r.c.list
	}
	tables, err := list()
	return createTables(tables), r.fail(ctx, operation, err)
}

// snapshotHeader for the state that the transaction sees.
func (r *ReadTx) snapshotHeader(ctx context.Context) (*s4qlpb.SnapshotHeader, error) {
	const operation = "snapshot"
	if err := r.check(ctx, operation); err != nil {
		return nil, err
	}
	defer r.leave(ctx)
	if r.position == format.EmptyLog {
		return nil, invalidf("a snapshot of a log without a commit")
	}
	position, bugs := r.position, r.d.bugs.snapshot
	if bugs.position != nil {
		// The planted bug.
		position = (*bugs.position)(position)
	}
	h := s4qlpb.SnapshotHeader_builder{Version: new(uint32(format.SnapshotVersion)), Commit: position[:]}
	commits, logBytes, err := r.c.logSize()
	h.Commits, h.LogBytes = new(uint64(commits)), new(uint64(logBytes))
	return h.Build(), r.fail(ctx, operation, err)
}

// writeSnapshotRows of the table st in parts, which it hands to put and adds to st with the number of rows.
// change is nil but under a planted bug.
func (r *ReadTx) writeSnapshotRows(ctx context.Context, st *s4qlpb.SnapshotTable, change func([]*s4qlpb.Value) []*s4qlpb.Value, partSize int, put putObject) (err error) {
	d, table, columns := r.d, st.GetTable().GetTable(), len(st.GetTable().GetColumns())
	var sp *spool
	defer func() { sp.close() }()
	var w *format.SnapshotPartWriter

	// fail tells a refusal of the writer of the part from an error of the spool file. A disk that is full
	// costs the snapshot, and any other error of the file stops the instance.
	fail := func(err error) error {
		switch {
		case errors.Is(err, format.ErrMalformed):
			return fmt.Errorf("%w: a part of the table %q: %w", ErrInvalid, table, err)
		case isDiskFull(err):
			return fmt.Errorf("no room for the spool file of the snapshot: %w", err)
		}
		return d.spoolError(ctx, err)
	}
	// end the part, if there is one.
	end := func() error {
		if sp == nil {
			return nil
		}
		ref, err := w.Close()
		if err != nil {
			return fail(err)
		}
		if err := sp.rewind(); err != nil {
			return fail(err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		body := &spoolReader{s: sp}
		if err := put(format.Name(ref.GetName()), sp.size, body); body.err != nil {
			return fail(body.err)
		} else if err != nil {
			return err
		}
		sp.close()
		sp = nil
		st.SetParts(append(st.GetParts(), ref))
		return nil
	}

	var rows uint64
	for row, err := range r.Scan(ctx, table) {
		if err != nil {
			return err
		}
		if change != nil {
			row = change(row)
		}
		for taken := false; !taken; {
			// The scan does not look at the context after its first row, and a part may have been handed over since.
			if err := ctx.Err(); err != nil {
				return err
			}
			if sp == nil {
				if sp, err = d.newSpoolFile("snapshot"); err != nil {
					return fail(err)
				}
				w = format.NewSnapshotPartWriter(sp, table, columns, partSize)
			}
			if taken, err = w.Row(row); err != nil {
				return fail(err)
			}
			if taken {
				rows++
				continue
			}
			if err := end(); err != nil {
				return err
			}
			// The planted bug drops the first row of each part but the first.
			taken = d.bugs.snapshot.partCut
		}
	}
	if err := end(); err != nil {
		return err
	}
	if rows > 0 {
		st.SetRows(rows)
	}
	if d.bugs.snapshot.partOrder {
		// The planted bug.
		slices.Reverse(st.GetParts())
	}
	return nil
}

// loadSnapshot with the given name into the cache through c, as [snapshotLoad.run] does, with one download of
// each object through get.
func loadSnapshot(ctx context.Context, c *conn, name format.Name, get getObject) error {
	l := snapshotLoad{c: c, name: name, fetch: once(get), tick: ctx.Err}
	err := l.fetch(ctx, name, func(body io.Reader) (err error) {
		l.head, err = format.ReadSnapshot(body, name)
		return err
	})
	if err != nil {
		return fmt.Errorf("load the snapshot %v: %w", name, err)
	}
	return l.run(ctx)
}

// snapshotLoad is a load of the snapshot whose head has the given name into the cache of c.
type snapshotLoad struct {
	c    *conn
	name format.Name
	head *s4qlpb.Snapshot
	// fetch gives each part.
	fetch fetchObject
	// tick is called between two batches of rows and before each index. The load ends with its error.
	tick func() error
}

// partError is the error of a part of a snapshot.
type partError struct {
	table string
	name  format.Name
	err   error
}

func (e *partError) Error() string {
	return fmt.Sprintf("the table %q: the part %v: %v", e.table, e.name, e.err)
}

func (e *partError) Unwrap() error {
	return e.err
}

// run the load in one transaction of the cache: the tables, the rows, the indexes, and the position, which is
// the commit of the snapshot, with what the log counts up to it. The cache must be at [format.EmptyLog]. After an
// error it is there again, unless the commit was applied before the error, so a cache is never left between the two. It fails with an error that wraps
// [ErrInvalid] and [errCacheMoved] for a cache at another position. The transaction is committed only after
// every object has matched its name.
//
// It fetches the parts one after the other, in the order in which the head lists them, so in the order of the
// keys of the table. Each is loaded in a savepoint, so that a part whose download fails can be fetched and loaded
// again. The load holds the head and one batch of rows in memory.
//
// An error of a part is a [partError]. The error of an object that cannot be read as one is that of
// [maragu.dev/s4ql/internal/format], and one of a snapshot that does not fit together
// [ErrSnapshotBroken]. An error of the rollback that stops an instance, as [mustStop] says, takes precedence
// over these.
//
// The load checks what the cache can: the values against the types and the NULL of their columns, that no
// key is there twice, the unique sets and the unique indexes, and that each foreign key finds the unique
// columns that it references. As replay, it does not check that the rows satisfy the foreign keys, and it
// does not check that they come in the order of their keys: the cache holds them in that order anyway.
func (l *snapshotLoad) run(ctx context.Context) (err error) {
	c := l.c
	// SQLite would look for the parent of a row that is not loaded yet, as in [replay].
	if err := c.enforce(false); err != nil {
		return err
	}
	defer func() {
		// A rollback that left the transaction open has given the error for it.
		if enforceErr := c.enforce(true); enforceErr != nil && c.c.Autocommit() {
			err = enforceErr
		}
	}()
	if err := c.c.Exec("begin immediate"); err != nil {
		return err
	}
	// Another instance on the same cache can have changed its schema.
	c.forget()

	defer func() {
		if err == nil {
			return
		}
		c.forget()
		if rollbackErr := c.rollback(); mustStop(rollbackErr) {
			err = fmt.Errorf("%w, after: %v", rollbackErr, err)
		}
	}()

	position, err := c.position()
	if err != nil {
		return err
	}
	if position != format.EmptyLog {
		return fmt.Errorf("load the snapshot %v: %w: the cache is at %v, and a snapshot is loaded into an empty one: %w", l.name, ErrInvalid, position, errCacheMoved)
	}
	if err := l.tables(ctx); err != nil {
		return fmt.Errorf("load the snapshot %v: %w", l.name, err)
	}
	if err := l.tick(); err != nil {
		return err
	}
	c.forget()
	return c.c.Exec("commit")
}

// tables of the snapshot with their rows and indexes, and its position, into the empty cache, inside the
// transaction of [snapshotLoad.run].
func (l *snapshotLoad) tables(ctx context.Context) error {
	c, s := l.c, l.head
	for _, st := range s.GetTables() {
		if err := c.loadChange(s4qlpb.Change_builder{CreateTable: st.GetTable()}.Build()); err != nil {
			return err
		}
	}
	for _, st := range s.GetTables() {
		t, err := c.loaded(st)
		if err != nil {
			return err
		}
		parts := st.GetParts()
		if c.bugs.snapshot.loadReversed {
			// The planted bug.
			parts = slices.Clone(parts)
			slices.Reverse(parts)
		}
		for _, ref := range parts {
			if err := l.part(ctx, t, st.GetTable(), ref); err != nil {
				return &partError{table: t.name, name: format.Name(ref.GetName()), err: err}
			}
			if c.bugs.snapshot.loadCommitsEarly {
				// The planted bug.
				if err := errors.Join(c.setLoaded(s.GetHeader()), c.c.Exec("commit"), c.c.Exec("begin immediate")); err != nil {
					return err
				}
			}
		}
	}
	for _, st := range s.GetTables() {
		for _, ci := range st.GetIndexes() {
			if err := l.tick(); err != nil {
				return err
			}
			if err := c.loadChange(s4qlpb.Change_builder{CreateIndex: ci}.Build()); err != nil {
				return err
			}
		}
	}
	for _, st := range s.GetTables() {
		t, err := c.loaded(st)
		if err != nil {
			return err
		}
		if err := c.resolveForeignKeys(t, t.foreignKeys); err != nil {
			return snapshotError(err)
		}
	}
	return c.setLoaded(s.GetHeader())
}

// loaded is the table of st, which the load has created.
func (c *conn) loaded(st *s4qlpb.SnapshotTable) (*table, error) {
	t, err := c.lookUp(st.GetTable().GetTable())
	if err == nil && t == nil {
		err = fmt.Errorf("%w: the table %q that the load created is gone", ErrCacheVersion, st.GetTable().GetTable())
	}
	return t, err
}

// loadChange applies the change of the schema as [replay] does.
func (c *conn) loadChange(change *s4qlpb.Change) error {
	_, err := apply(c, change, nil)
	return snapshotError(err)
}

// part of the table t, which ct describes, that the head of the snapshot names with ref: fetch it, and load it in
// a savepoint, which each error rolls back.
func (l *snapshotLoad) part(ctx context.Context, t *table, ct *s4qlpb.CreateTable, ref *s4qlpb.SnapshotPartRef) error {
	c := l.c
	return l.fetch(ctx, format.Name(ref.GetName()), func(body io.Reader) error {
		if err := c.c.Exec("savepoint s4ql_part"); err != nil {
			return err
		}
		err := l.rows(t, format.NewSnapshotPartReader(body, ct, ref))
		switch {
		case err == nil || c.bugs.loadPartTwice:
			// (With loadPartTwice, the planted bug.)
		case classify(err) == kindLocal:
			// It ends the load, and SQLite may have rolled back the whole transaction.
			return err
		case c.c.Autocommit():
			return fmt.Errorf("%w, after: %v", errTxEnded, err)
		default:
			if rollbackErr := c.c.Exec("rollback to s4ql_part"); rollbackErr != nil {
				return fmt.Errorf("%w, after: %v", rollbackErr, err)
			}
		}
		if releaseErr := c.c.Exec("release s4ql_part"); releaseErr != nil {
			return releaseErr
		}
		return err
	})
}

// rows of the part that r reads, into the table t.
func (l *snapshotLoad) rows(t *table, r *format.SnapshotPartReader) error {
	c := l.c
	for {
		ur, err := r.Next()
		if errors.Is(err, io.EOF) || c.bugs.snapshot.loadUnchecked && errors.Is(err, format.ErrNameMismatch) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := l.tick(); err != nil {
			return err
		}
		if err := c.loadRows(t, ur); err != nil {
			if !errors.Is(err, ErrSnapshotBroken) {
				return err
			}
			// A part that was damaged on its way must not be refused for what it seems to hold, so
			// the rest is read first.
			for {
				if _, readErr := r.Next(); errors.Is(readErr, io.EOF) {
					return err
				} else if readErr != nil {
					return readErr
				}
			}
		}
	}
}

// loadRows of a batch into the table t. A row whose added column was never written can be longer with it
// than the limit of the connection, so the rows are inserted under SQLite's own.
func (c *conn) loadRows(t *table, ur *s4qlpb.UpsertRows) error {
	return c.unlimited(func() error {
		for _, row := range ur.GetRows() {
			if err := t.checkRow(row.GetValues(), c.limit); err != nil {
				return snapshotError(err)
			}
			if _, err := c.insert(t, row.GetValues(), Conflict{}); err != nil {
				return snapshotError(err)
			}
		}
		return nil
	})
}

// setLoaded sets the position of the cache to the commit of the snapshot with the header h.
func (c *conn) setLoaded(h *s4qlpb.SnapshotHeader) error {
	position, err := format.NameFromBytes(h.GetCommit())
	if err != nil {
		return err
	}
	if c.bugs.loadThenAll {
		// The planted bug.
		return nil
	}
	if c.bugs.snapshot.loadPosition != nil {
		// The planted bug.
		position = (*c.bugs.snapshot.loadPosition)(position)
	}
	return c.movePosition("head = ?1, commits = ?2, log_bytes = ?3", position.String(), int64(h.GetCommits()), int64(h.GetLogBytes()))
}

// snapshotError is err, of a change or a row of a snapshot that the cache does not take, as one that wraps
// [ErrSnapshotBroken]. A local failure of the cache, one of its layout, and a cache that is busy stay as they
// are.
func snapshotError(err error) error {
	if err == nil || classify(err) != kindOther || errors.Is(err, ErrCacheVersion) {
		return err
	}
	// The snapshot is broken, and not the log, where a check of replay says so.
	return fmt.Errorf("%w: %v", ErrSnapshotBroken, strings.TrimPrefix(err.Error(), ErrLogBroken.Error()+": "))
}

// snapshotBugs are the planted bugs of writing and loading a snapshot, a part of [bugs].
type snapshotBugs struct {
	// noTable, noIndex, noUnique, noDefault, noForeignKey, and noColumn leave out the last table, the last
	// index of each table, its last constraint of uniqueness, the default of its last column that has one,
	// its last foreign key, and its last column, if nothing but its rows needs it.
	noTable, noIndex, noUnique, noDefault, noForeignKey, noColumn bool
	// intInteger writes a column of the type int as one of the type integer.
	intInteger bool
	// tableOrder writes the tables, and indexOrder the indexes of a table, in the order of their names.
	tableOrder, indexOrder bool
	// swapped writes the values of the last two columns of a table that have one type in each other's place.
	swapped bool
	// addedNull writes NULL for the value in the last column of a table that is the default of the column,
	// as code would that reads the stored row of a column that was added later, and not its value.
	addedNull bool
	// partCut drops the first row of each part of a table but the first.
	partCut bool
	// partOrder lists the parts of a table from the last to the first.
	partOrder bool
	// position gives the commit that the head names for the one that it is of.
	position *func(format.Name) format.Name

	// loadPosition gives the commit that the load records for that of the snapshot.
	loadPosition *func(format.Name) format.Name
	// loadUnchecked takes a part whose bytes do not match its name.
	loadUnchecked bool
	// loadReversed loads the parts of a table from the last to the first.
	loadReversed bool
	// loadCommitsEarly commits after each part, with the position.
	loadCommitsEarly bool
}

// schema plants the bugs of the schema in the table st, and gives the change of each row that they need, or
// nil.
func (b snapshotBugs) schema(st *s4qlpb.SnapshotTable) (change func([]*s4qlpb.Value) []*s4qlpb.Value) {
	ct := st.GetTable()
	columns, last := ct.GetColumns(), len(ct.GetColumns())-1
	switch {
	case b.noIndex && len(st.GetIndexes()) > 0:
		st.SetIndexes(st.GetIndexes()[:len(st.GetIndexes())-1])
	case b.noUnique && len(ct.GetUnique()) > 0:
		ct.SetUnique(ct.GetUnique()[:len(ct.GetUnique())-1])
		if ct.GetUniqueBeforePrimaryKey() > uint32(len(ct.GetUnique())) {
			ct.ClearUniqueBeforePrimaryKey()
		}
	case b.noForeignKey && len(ct.GetForeignKeys()) > 0:
		ct.SetForeignKeys(ct.GetForeignKeys()[:len(ct.GetForeignKeys())-1])
	case b.noDefault:
		for _, c := range slices.Backward(columns) {
			if c.HasDefault() {
				c.ClearDefault()
				break
			}
		}
	case b.intInteger:
		for _, c := range columns {
			if c.GetType() == s4qlpb.Type_TYPE_INT {
				c.SetType(s4qlpb.Type_TYPE_INTEGER)
			}
		}
	case b.indexOrder:
		slices.SortFunc(st.GetIndexes(), func(a, b *s4qlpb.CreateIndex) int { return strings.Compare(a.GetIndex(), b.GetIndex()) })
	case b.noColumn && !columnUsed(st, uint32(last)):
		ct.SetColumns(columns[:last])
		return func(row []*s4qlpb.Value) []*s4qlpb.Value { return row[:last] }
	case b.swapped && last > 0 && columns[last].GetType() == columns[last-1].GetType() && columns[last].GetNullable() == columns[last-1].GetNullable():
		return func(row []*s4qlpb.Value) []*s4qlpb.Value {
			row = slices.Clone(row)
			row[last], row[last-1] = row[last-1], row[last]
			return row
		}
	case b.addedNull && columns[last].GetNullable() && columns[last].GetDefault().HasLiteral():
		return func(row []*s4qlpb.Value) []*s4qlpb.Value {
			if proto.Equal(row[last], columns[last].GetDefault().GetLiteral()) {
				row = slices.Clone(row)
				row[last] = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
			}
			return row
		}
	}
	return nil
}

// columnUsed reports whether the key, a constraint, or an index of the table uses the column.
func columnUsed(st *s4qlpb.SnapshotTable, column uint32) bool {
	ct := st.GetTable()
	return slices.Contains(ct.GetPrimaryKey(), column) ||
		slices.ContainsFunc(ct.GetUnique(), func(u *s4qlpb.UniqueConstraint) bool { return slices.Contains(u.GetColumns(), column) }) ||
		slices.ContainsFunc(ct.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool { return slices.Contains(k.GetColumns(), column) }) ||
		slices.ContainsFunc(st.GetIndexes(), func(ci *s4qlpb.CreateIndex) bool {
			return slices.ContainsFunc(ci.GetColumns(), func(c *s4qlpb.IndexColumn) bool { return c.GetColumn() == column })
		})
}

// PlantSnapshot sets a fault of writing or loading a snapshot, or of what the cache counts for one, for tests
// with the package key. move is for the faults of a position: it gives the commit that is recorded for the
// right one.
func PlantSnapshot(o *Options, name string, move func(format.Name) format.Name, _ testonly.Key) bool {
	b := &o.bugs.snapshot
	switch name {
	case "snapshotNoTable":
		b.noTable = true
	case "snapshotNoIndex":
		b.noIndex = true
	case "snapshotNoUnique":
		b.noUnique = true
	case "snapshotNoDefault":
		b.noDefault = true
	case "snapshotNoForeignKey":
		b.noForeignKey = true
	case "snapshotNoColumn":
		b.noColumn = true
	case "snapshotIntInteger":
		b.intInteger = true
	case "snapshotTableOrder":
		b.tableOrder = true
	case "snapshotIndexOrder":
		b.indexOrder = true
	case "snapshotSwapped":
		b.swapped = true
	case "snapshotAddedNull":
		b.addedNull = true
	case "snapshotPartCut":
		b.partCut = true
	case "snapshotPartOrder":
		b.partOrder = true
	case "snapshotStale":
		b.position = &move
	case "loadPosition":
		b.loadPosition = &move
	case "loadUnchecked":
		b.loadUnchecked = true
	case "loadReversed":
		b.loadReversed = true
	case "loadCommitsEarly":
		b.loadCommitsEarly = true
	case "commitsMiscounted":
		o.bugs.commitsMiscounted = true
	default:
		return false
	}
	return true
}
