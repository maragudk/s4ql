package core

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// cacheVersion is the version of the layout of the cache that this package makes and reads: the
// table s4ql_cache, which holds the position and what the log counts up to it, the table s4ql_foreign_keys, which holds the actions of each foreign key, one table
// for each table of the database, in which every column that does not take NULL is declared "not null", a
// column with a default declares it in the form of [defaultSQL], a literal or the bytes of a tree, each
// constraint of uniqueness is one of SQLite, and each foreign key is one of SQLite that is deferred and has
// no action, and one index of SQLite for each index of the database, unique where that is.
const cacheVersion = 9

// maxLength is SQLite's default limit for the length of a text, a blob, and a row, in bytes, which
// is also the largest that SQLite takes: SQLITE_MAX_LENGTH.
const maxLength = 1_000_000_000

// maxOrderedTerms is the most terms of an ORDER BY that SQLite compares with the order of an index:
// it sorts by more, also where the index holds the rows in their order.
const maxOrderedTerms = 63

// conn is a connection to the cache, with the prepared statements and the tables that the
// transaction that uses it has looked up. It is used by one goroutine at a time.
type conn struct {
	c          *sqlite.Conn
	spoolLimit int64
	fallback   *sqlite.TempBudget
	budgets    []*sqlite.TempBudget
	// rollbackSQL overrides the next ROLLBACK when set.
	rollbackSQL string
	// stmts that are prepared and at rest, by their SQL. They stay from one transaction to the next, as
	// [conn.settle] says.
	stmts map[string]*cacheStmt
	// built is the memory of the text that is built: see [conn.text].
	built sqlText
	// rested counts the calls of [conn.rest], and prepared those of [conn.prepare] that found no
	// statement at rest and prepared one, so that a test can pin what a call prepares.
	rested, prepared int
	// tables that were looked up, by their folded name. A nil table does not exist. They stay from one
	// transaction to the next while the schema stays as it is: see [conn.refresh].
	tables map[string]*table
	// schema is the version of the schema of the cache for which tables holds, or unknownSchema.
	schema int64
	// free are the names of the temporary tables of keys that are there and empty, those given back first first, and
	// keyTables counts those that were made: see [conn.takeKeys].
	free      []freeKeys
	keyTables int
	// definitions gives the messages of tables and indexes of the connections.
	definitions *definitions
	// limit is SQLite's limit on the connection for the length of a text, a blob, and a row.
	limit int
	// opening are the statements that begin each read, with what the last one read, or nil before the first: see
	// [conn.snapshot].
	opening *opening
	// busyPositions is that of [local], and positions counts what it goes by.
	busyPositions, positions int
	// args is the memory of [conn.bound].
	args []sqlite.Value
	// batches are those that no scan reads rows into now.
	batches []*sqlite.Batch
	// readSets is the most sets of columns of a table that the reads of a transaction ask for as they are, 16 but in tests: each
	// makes statements of its own. settled counts the calls of [conn.settle], of
	// which the end of a transaction has at least one. See [conn.readColumns].
	readSets, settled int
	// bugs planted in the instance of the connection: a copy of those of its [Options], which no
	// instance changes after its start.
	bugs bugs
	// kept and lost are the state of the planted bugs dropKept and dropDefaultLost, by the folded names of
	// the tables: the column whose values are kept, and the folded name of the one that lost its default.
	kept map[string]keptColumn
	lost map[string]string
	// schemaReads counts the statements with which [conn.load] and [conn.loadIndexes] have read
	// tables and their indexes from the schema of the cache, so that a test can pin what a call
	// reads of it.
	schemaReads int

	// users is the number of calls that use the connection now, and closed whether [DB.Close] or
	// [Reader.Close] has closed it. [DB.mu] guards both.
	users  int
	closed bool
}

// unknownSchema is no version of a schema: SQLite's versions fit in 32 bits.
const unknownSchema = -1

// cacheStmt is a statement that [conn.prepare] gives, with its SQL, by which [conn.rest] keeps it, and the
// value of [conn.rested] when it came to rest last.
type cacheStmt struct {
	*sqlite.Stmt
	sql string
	at  int
}

// openConn to the cache at path with open, [sqlite.OpenVFS] or [sqlite.OpenExistingVFS], through
// the SQLite VFS of [Options.VFS], with the busy timeout of [Options.BusyTimeout], after which
// SQLite reports a lock that it waited for as "busy", the length limit of the options, and without
// SQLite's automatic checkpoint.
func openConn(open func(path, vfs string) (*sqlite.Conn, error), path string, options Options) (*conn, error) {
	c, err := open(path, options.VFS)
	if err != nil {
		return nil, err
	}
	cn := &conn{c: c, stmts: map[string]*cacheStmt{}, tables: map[string]*table{}, schema: unknownSchema, definitions: options.definitions, limit: options.LengthLimit, readSets: 16, busyPositions: options.local.busyPositions, bugs: options.bugs}
	if n := options.local.readSets; n != nil {
		cn.readSets = *n
	}
	cn.spoolLimit = options.SpoolLimit
	cn.fallback = sqlite.NewTempBudget(options.SpoolLimit)
	if options.progressPeriod != 0 {
		c.SetProgressPeriod(options.progressPeriod)
	}
	if err := c.SetLengthLimit(cn.limit); err != nil {
		_ = c.Close()
		return nil, err
	}
	if err := c.Exec(fmt.Sprint("pragma busy_timeout = ", options.BusyTimeout.Milliseconds())); err != nil {
		_ = c.Close()
		return nil, err
	}
	// SQLite's automatic checkpoint drops its error, so the core runs every checkpoint itself:
	// see [DB.checkpoint]. The setting is per connection, and is off on every one.
	if err := c.Exec("pragma wal_autocheckpoint = 0"); err != nil {
		_ = c.Close()
		return nil, err
	}
	// The write-ahead log keeps its largest size until the last connection closes, and a load of a snapshot or a large
	// commit makes it as large as what it writes. With this, the first commit after a checkpoint that let the log start
	// again gives back what is above the limit. A failure to do so stops the instance, as any other on the cache.
	if err := c.Exec("pragma journal_size_limit = 67108864"); err != nil {
		_ = c.Close()
		return nil, err
	}
	// The value of a parameter changes no plan of the core's statements: a scan names its index, as
	// [table.scanSQL] says, and the others find a row by the primary key. Without this, SQLite prepares a statement
	// at rest again for a value of 0 or 1.
	if err := c.KeepPlans(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return cn, nil
}

// prepare the statement sql, or take it from those at rest. The caller hands it back with
// [conn.rest], or with [conn.keep] where it is at rest already.
func (c *conn) prepare(sql string) (*cacheStmt, error) {
	if s, ok := c.stmts[sql]; ok {
		delete(c.stmts, sql)
		return s, nil
	}
	c.prepared++
	s, err := c.c.Prepare(sql)
	if err != nil {
		return nil, err
	}
	return &cacheStmt{Stmt: s, sql: sql}, nil
}

// prepareText is [conn.prepare] of a text of [conn.text]. It finds a statement at rest by every byte of the
// text, and copies the text only for a statement that it prepares.
func (c *conn) prepareText(q *sqlText) (*cacheStmt, error) {
	if c.bugs.scansAlike {
		// The planted bug.
		return c.prepare(c.restingAlike(string(q.b)))
	}
	if s, ok := c.stmts[string(q.b)]; ok {
		delete(c.stmts, s.sql)
		return s, nil
	}
	return c.prepare(string(q.b))
}

// rest the statement s: reset it, let go of the values bound to it, and keep it for the next
// [conn.prepare] of its SQL, or finalize it if one for the same SQL is at rest already. It returns the error
// of the statement's last step, if that failed.
func (c *conn) rest(s *cacheStmt) error {
	if err := s.Reset(); err != nil {
		_ = s.Finalize()
		return err
	}
	s.ClearBindings()
	return c.keep(s)
}

// keep the statement s for the next [conn.prepare], as [conn.rest] does, where it is at rest already, as
// [sqlite.Stmt.Run] leaves it.
func (c *conn) keep(s *cacheStmt) error {
	if _, ok := c.stmts[s.sql]; ok {
		return s.Finalize()
	}
	c.rested++
	s.at = c.rested
	c.stmts[s.sql] = s
	// A transaction that runs many different statements keeps those that it used last.
	if len(c.stmts) >= 2*maxResting {
		c.trim(maxResting, 0)
	}
	if len(s.sql) > maxRestingLength {
		c.trim(maxRestingLong, maxRestingLength)
	}
	return nil
}

// forget every statement at rest and every table that was looked up, as after a change of the schema.
func (c *conn) forget() {
	for sql, s := range c.stmts {
		_ = s.Finalize()
		delete(c.stmts, sql)
	}
	c.forgetOpening()
	clear(c.tables)
	// A table that is looked up later in the transaction is of a schema that the transaction can still
	// roll back, whose version SQLite then gives to another schema.
	c.schema = unknownSchema
}

// refresh forgets the tables that were looked up, and the statements at rest, unless the schema of the
// cache is still the one that they are of. A transaction calls it first, once the state that it
// sees is fixed, or [conn.refreshTo] with the version that [conn.snapshot] gives. The version is in the
// file of the cache, and SQLite counts it up with every change of the schema, whichever connection or
// process makes it, so a table that stays is what the transaction would read. A change of the schema that
// the connection makes itself forgets them all at once, with [conn.forget].
//
// The text of a statement holds the names of the table and its columns and not their types, and SQLite
// prepares a statement at rest again when its schema has changed.
func (c *conn) refresh() error {
	var version int64
	if err := c.query(schemaSQL, func(s *sqlite.Stmt) error {
		version = s.ColumnInt64(0)
		return nil
	}); err != nil {
		return err
	}
	return c.refreshTo(version)
}

// refreshTo is [conn.refresh] where the version of the schema is known, in the state that the transaction sees.
func (c *conn) refreshTo(version int64) error {
	if version != c.schema {
		stale := maps.Clone(c.tables)
		c.forget()
		if c.bugs.schemaKept {
			// The planted bug.
			if err := c.keepStale(stale); err != nil {
				return err
			}
		}
	}
	c.schema = version
	return nil
}

// The most statements that a connection keeps at rest from one transaction to the next, and fewer than twice as
// many within one, the longest text of one, in bytes, the most with a longer text, which stay within a transaction alone,
// and the most tables. They bound the memory of a connection: a statement takes some kilobytes, and more with its text.
const (
	maxResting       = 128
	maxRestingLength = 8 << 10
	maxRestingLong   = 8
	maxTables        = 1 << 10
)

// finalize the statement at rest of the text.
func (c *conn) finalize(sql string) {
	_ = c.stmts[sql].Finalize()
	delete(c.stmts, sql)
}

// trim the statements at rest whose text is longer than so many bytes to the count, those that came to rest last.
func (c *conn) trim(count, longer int) {
	if len(c.stmts) <= count {
		return
	}
	var texts []string
	for sql := range c.stmts {
		if len(sql) > longer {
			texts = append(texts, sql)
		}
	}
	if len(texts) <= count {
		return
	}
	slices.SortFunc(texts, func(a, b string) int { return cmp.Compare(c.stmts[a].at, c.stmts[b].at) })
	for _, sql := range texts[:len(texts)-count] {
		c.finalize(sql)
	}
}

// settle at the end of a transaction. The statements at rest and the tables that were looked up stay for
// the next one, but for the statements that came to rest first, beyond maxResting, those with a text
// longer than maxRestingLength, and all tables beyond maxTables. The memory in which texts are built stays up
// to maxRestingLength, that of the arguments of a statement up to 1,024 of them, and up to 4 batches.
func (c *conn) settle() {
	c.settled++
	c.trim(0, maxRestingLength)
	c.trim(maxResting, 0)
	if len(c.tables) > maxTables {
		clear(c.tables)
	}
	if cap(c.built.b) > maxRestingLength {
		c.built.b = nil
	}
	if cap(c.args) > 1024 {
		c.args = nil
	}
	if len(c.batches) > 4 {
		c.batches = slices.Clone(c.batches[:4])
	}
}

// rollback the transaction. SQLite can end a transaction itself after a failed step, in which
// case ROLLBACK fails because there is nothing to roll back. A rollback that leaves the
// transaction open makes the connection unusable, since even the next BEGIN would fail. A rollback
// that ended the transaction can still give an error that [mustStop] reports, which the caller must
// not drop: SQLite can read the cache during a rollback, and a read that fails is a local failure.
func (c *conn) rollback() error {
	sql := "rollback"
	if c.rollbackSQL != "" {
		sql, c.rollbackSQL = c.rollbackSQL, ""
	}
	err := c.exec(sql)
	if err != nil && !c.c.Autocommit() {
		return fmt.Errorf("%w: %w", errRollbackOpen, err)
	}
	return err
}

// close the connection. With keepLog, the close runs no checkpoint and leaves the write-ahead log
// as it is, also when it is the last connection to the cache: see [DB.keepLogLocked].
func (c *conn) close(keepLog bool) error {
	c.forget()
	if keepLog {
		// It fails only on a closed connection, which the close then leaves as it is.
		if err := c.c.NoCheckpointOnClose(); err != nil {
			return err
		}
	}
	return c.c.Close()
}

// argument gives the value of a parameter for arg: an int64, a string, or a [*s4qlpb.Value]. A real keeps its bits as
// they are, since a REAL column keeps the sign of -0.0.
func argument(arg any) (sqlite.Value, error) {
	switch arg := arg.(type) {
	case int64:
		return sqlite.Value{Type: sqlite.TypeInteger, Integer: arg}, nil
	case string:
		return sqlite.Value{Type: sqlite.TypeText, Text: arg}, nil
	case *s4qlpb.Value:
		return boundValue(arg)
	default:
		return sqlite.Value{}, fmt.Errorf("cannot bind a %T", arg)
	}
}

// bind args to the parameters of s, from the first on, as [argument] takes them.
func bind(s *sqlite.Stmt, args ...any) error {
	var few fewValues
	values := few.take(len(args))
	for i, arg := range args {
		var err error
		if values[i], err = argument(arg); err != nil {
			return err
		}
	}
	return s.Bind(values)
}

// bound gives args as the values of the parameters of a statement, from the first on, as [argument] takes them, in
// memory of the connection, which the next call of bound or [conn.boundValues] uses again.
func (c *conn) bound(args []any) ([]sqlite.Value, error) {
	c.args = c.args[:0]
	for _, arg := range args {
		v, err := argument(arg)
		if err != nil {
			return nil, err
		}
		c.args = append(c.args, v)
	}
	return c.args, nil
}

// boundValues is [conn.bound] of values alone.
func (c *conn) boundValues(values []*s4qlpb.Value) ([]sqlite.Value, error) {
	c.args = c.args[:0]
	for _, value := range values {
		v, err := boundValue(value)
		if err != nil {
			return nil, err
		}
		c.args = append(c.args, v)
	}
	return c.args, nil
}

func boundValue(value *s4qlpb.Value) (sqlite.Value, error) {
	switch value.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return sqlite.Value{Type: sqlite.TypeInteger, Integer: value.GetInteger()}, nil
	case s4qlpb.Value_Real_case:
		return sqlite.Value{Type: sqlite.TypeFloat, Real: value.GetReal()}, nil
	case s4qlpb.Value_Text_case:
		return sqlite.Value{Type: sqlite.TypeText, Text: value.GetText()}, nil
	case s4qlpb.Value_Blob_case:
		return sqlite.Value{Type: sqlite.TypeBlob, Blob: value.GetBlob()}, nil
	case s4qlpb.Value_Null_case:
		return sqlite.Value{Type: sqlite.TypeNull}, nil
	default:
		return sqlite.Value{}, invalidf("a value of kind %v cannot be stored", value.WhichKind())
	}
}

// run the statement s, which it hands back, to its end with args as [conn.bound] gives them, and give the number of its rows, with
// the values of the first in first. An error of bound comes with them.
func (c *conn) run(s *cacheStmt, args []sqlite.Value, err error, first []sqlite.Value) (int, error) {
	if err != nil {
		_ = c.keep(s)
		return 0, err
	}
	n, err := s.Run(args, first)
	// The bytes of a large value do not stay for the connection.
	clear(args)
	if err != nil {
		_ = s.Finalize()
		return 0, err
	}
	return n, c.keep(s)
}

// exec the statement sql with args as [argument] takes them, and discard its rows.
func (c *conn) exec(sql string, args ...any) error {
	_, err := c.count(sql, args...)
	return err
}

// execText is [conn.exec] of a text of [conn.text].
func (c *conn) execText(q *sqlText, args ...any) error {
	_, err := c.countText(q, args...)
	return err
}

// count the rows that the statement sql returns, with args as [argument] takes them.
func (c *conn) count(sql string, args ...any) (int, error) {
	s, err := c.prepare(sql)
	if err != nil {
		return 0, err
	}
	return c.countRows(s, args)
}

// countText is [conn.count] of a text of [conn.text].
func (c *conn) countText(q *sqlText, args ...any) (int, error) {
	s, err := c.prepareText(q)
	if err != nil {
		return 0, err
	}
	return c.countRows(s, args)
}

// countRows of the statement s, which it hands back, with args as [argument] takes them.
func (c *conn) countRows(s *cacheStmt, args []any) (int, error) {
	values, err := c.bound(args)
	return c.run(s, values, err, nil)
}

// query the statement sql with args as [argument] takes them, and call row for each of its rows.
func (c *conn) query(sql string, row func(s *sqlite.Stmt) error, args ...any) error {
	s, err := c.prepare(sql)
	if err != nil {
		return err
	}
	return c.queryRows(unstopped, s, row, args)
}

// queryText is [conn.query] of a text of [conn.text].
func (c *conn) queryText(q *sqlText, row func(s *sqlite.Stmt) error, args ...any) error {
	s, err := c.prepareText(q)
	if err != nil {
		return err
	}
	return c.queryRows(unstopped, s, row, args)
}

// queryContext is [conn.queryText] of a statement that only reads, each of whose steps SQLite stops once
// ctx has ended, as [sqlite.Stmt.StepContext] says. It then fails with the error of ctx.
func (c *conn) queryContext(ctx context.Context, q *sqlText, row func(s *sqlite.Stmt) error, args ...any) error {
	s, err := c.prepareText(q)
	if err != nil {
		return err
	}
	return c.queryRows(ctx, s, row, args)
}

// queryUnlimited is [conn.query] of a statement that SQLite may sort, under SQLite's largest length
// limit, as [conn.unlimited] says.
func (c *conn) queryUnlimited(sql string, row func(s *sqlite.Stmt) error, args ...any) error {
	return c.unlimited(func() error { return c.query(sql, row, args...) })
}

// querySorted is [conn.queryText] of a statement that orders by the given number of terms, under SQLite's
// largest length limit, as [conn.unlimited] says, where SQLite sorts by so many.
func (c *conn) querySorted(terms int, q *sqlText, row func(s *sqlite.Stmt) error, args ...any) error {
	if terms <= maxOrderedTerms {
		return c.queryText(q, row, args...)
	}
	return c.unlimited(func() error { return c.queryText(q, row, args...) })
}

// unlimited runs f, which steps a statement that SQLite may sort, under SQLite's largest length
// limit, and puts the limit of the connection back after it, also when f fails. SQLite builds a
// record of what it sorts for each row, under the length limit, and that record is longer than the
// row is in its table where a real of the row holds an integer, which the table keeps in fewer
// bytes: without the larger limit, a row that the table holds under a small limit could not be
// sorted. The limit bounds nothing else in a statement that only reads.
func (c *conn) unlimited(f func() error) error {
	if c.limit == maxLength {
		return f()
	}
	// SetLengthLimit fails only on a closed connection or for a limit that is not positive, and the
	// limit of the connection is positive. On a closed connection, f fails too.
	_ = c.c.SetLengthLimit(maxLength)
	err := f()
	_ = c.c.SetLengthLimit(c.limit)
	return err
}

// unstopped is the context of a statement that nothing stops, for [conn.queryRows]: none.
var unstopped context.Context

// queryRows calls row for each row of the statement s, which it steps for ctx, as [sqlite.Stmt.StepContext] does, or
// for [unstopped], and hands back, with args as [argument] takes them.
func (c *conn) queryRows(ctx context.Context, s *cacheStmt, row func(s *sqlite.Stmt) error, args []any) error {
	values, err := c.bound(args)
	if err != nil {
		_ = c.keep(s)
		return err
	}
	ok, err := s.Start(ctx, values, nil)
	clear(values)
	for {
		if err != nil {
			_ = s.Finalize()
			return err
		}
		if !ok {
			return c.keep(s)
		}
		if err := row(s.Stmt); err != nil {
			_ = c.rest(s)
			return err
		}
		if ok, err = s.StepContext(ctx); !ok && err == nil {
			return c.rest(s)
		}
	}
}

// readSchema is [conn.query] for a statement of [conn.load] or of [conn.loadIndexes], which it
// counts.
func (c *conn) readSchema(sql string, row func(s *sqlite.Stmt) error, args ...any) error {
	c.schemaReads++
	return c.query(sql, row, args...)
}

// setUp the cache on the write connection: the write-ahead log, how hard SQLite syncs, and the
// table s4ql_cache with its one row. It is the first statement on the first connection to the
// cache, so it is what recovers the write-ahead log after a crash. It refuses a cache of another
// version with [ErrCacheVersion], and one that records another identity than the given one with
// [ErrCacheDatabase].
//
// With synchronous = full (https://sqlite.org/pragma.html#pragma_synchronous), SQLite syncs the
// write-ahead log at every commit, before the commit is in the index of the log, so a failed sync of
// the log fails the commit that needed it. The file of the cache is synced only by a checkpoint that
// copies the whole log, so a failed sync of the file fails no commit: it surfaces at the checkpoint
// that [DB.checkpoint] runs after a later commit. Under synchronous = normal SQLite would sync the
// log only at a checkpoint, and a commit whose frames never reached the disk would succeed.
func (c *conn) setUp(syncOff bool, identity string) error {
	if err := c.wal(); err != nil {
		return err
	}
	synchronous := "pragma synchronous = full"
	if syncOff {
		synchronous = "pragma synchronous = off"
	}
	if err := c.c.Exec(synchronous); err != nil {
		return err
	}

	if err := c.checkEncoding(); err != nil {
		return err
	}

	// A cache that has its table is only read, so that an instance of the same database opens it
	// while another one writes to it. A new cache gets its table in a transaction that holds the
	// write lock from its start, and that looks again whether the table is there: of two instances
	// that open one new cache at once, exactly one makes it, and the other then reads what the first
	// recorded.
	made, err := c.made()
	if err != nil {
		return err
	}
	if !made {
		if err := c.makeOnce(identity); err != nil {
			return err
		}
	}

	// The record and the schema are read in one read transaction, so that both are of one state of
	// the cache, also while another instance on the same cache commits to it: read apart, a commit of
	// the first table could land between them, and the cache would look empty and hold a table. The
	// open has no yield between two statements, so no test of the scheduler reaches that moment.
	if err := c.c.Exec("begin"); err != nil {
		return err
	}
	err = c.checkCache(identity)
	if endErr := c.c.Exec("rollback"); err == nil {
		err = endErr
	}
	return err
}

// makeOnce makes the cache in a transaction of its own, for an instance that has found no cache at the
// path, unless another instance has made it meanwhile.
func (c *conn) makeOnce(identity string) error {
	if err := c.c.Exec("begin immediate"); err != nil {
		if classify(err) == kindBusy {
			// The instance that holds the lock can have made the cache, and write to it already.
			if made, madeErr := c.made(); madeErr == nil && made {
				return nil
			}
		}
		return err
	}
	if err := c.make(identity); err != nil {
		_ = c.c.Exec("rollback")
		c.forget()
		return err
	}
	c.forget()
	if err := c.c.Exec("commit"); err != nil {
		_ = c.c.Exec("rollback")
		return err
	}
	return nil
}

// checkCache checks the record of the cache, as [record.check] does, and its schema, as
// [conn.checkObjects] does.
func (c *conn) checkCache(identity string) error {
	r, err := c.record()
	if err != nil {
		return err
	}
	if err := r.check(identity); err != nil {
		return err
	}
	position, err := r.position()
	if err != nil {
		return err
	}
	return c.checkObjects(position == format.EmptyLog)
}

// checkEncoding of the cache is UTF-8, the encoding of every text that the core writes, in which
// SQLite's BINARY order of text is the order of its bytes. SQLite gives a new file that encoding,
// so a cache in another is a file that something other than s4ql made.
//
// A build of SQLite with SQLITE_OMIT_UTF16, such as the one in a browser, has no PRAGMA encoding,
// which then gives no row. Such a build reads and writes every text in UTF-8, whatever the header of
// the file says, and fails to open a file whose schema is in UTF-16, as a malformed schema. A file
// whose header says UTF-16 and whose schema is empty would open, and get its text in UTF-8 under a
// header that says UTF-16, so the encoding is then read from the header itself, as
// [conn.headerEncoding] does.
func (c *conn) checkEncoding() error {
	var encoding string
	if err := c.query("pragma encoding", func(s *sqlite.Stmt) error {
		encoding = s.ColumnText(0)
		return nil
	}); err != nil {
		return err
	}
	if encoding == "" {
		var err error
		if encoding, err = c.headerEncoding(); err != nil {
			return err
		}
	}
	if encoding != "UTF-8" {
		return foreign("its text is in the encoding %v, not UTF-8", encoding)
	}
	return nil
}

// headerEncoding of the cache, by the name that PRAGMA encoding gives it, from the text encoding of
// the header of the file (https://sqlite.org/fileformat.html), which it reads from the first page
// in the table sqlite_dbpage, through the write-ahead log. A build of SQLite with UTF-16 takes the
// encoding from the two lowest bits of the field, and gives a new file, which has no page or a field
// of 0, UTF-8. The table gives the whole page as one blob, which may be longer than the length limit
// of the connection, so it is read under SQLite's largest, as [conn.unlimited] does.
func (c *conn) headerEncoding() (string, error) {
	var field []byte
	if err := c.queryUnlimited("select substr(data, 57, 4) from sqlite_dbpage where pgno = 1", func(s *sqlite.Stmt) error {
		field = s.ColumnBlob(0)
		return nil
	}); err != nil {
		return "", err
	}
	if field == nil {
		return "UTF-8", nil
	}
	if len(field) != 4 {
		return "", foreign("its first page has no header")
	}
	return [...]string{"UTF-8", "UTF-8", "UTF-16le", "UTF-16be"}[binary.BigEndian.Uint32(field)&3], nil
}

// checkObjects of the schema of the cache: each is one that this package makes or that SQLite makes
// itself, and anything else is refused with [ErrCacheVersion]. A table of the database and its
// indexes are checked here only by their kind and their name, since [conn.load] and
// [conn.loadIndexes] check them in full when a transaction first looks the table up, before it
// reads or writes a row of it. What it accepts:
//   - the tables s4ql_cache and s4ql_foreign_keys, which must both be there, declared exactly as
//     [conn.make] declares them;
//   - a table whose name is not reserved, which is a table of the database;
//   - an index on such a table, which is an index of the database or SQLite's index of its key;
//   - a table whose name starts with "sqlite_", which only SQLite makes, such as sqlite_stat1.
//
// It refuses everything else: a view, a trigger, a table under another name that starts with
// "s4ql_", and an index on a table with a reserved name. It also refuses a table of the database
// in a cache that is empty, at the position [format.EmptyLog], since the log has no commit object
// that made it; empty must be of the state of the cache whose schema it reads.
func (c *conn) checkObjects(empty bool) error {
	var tables []string
	own := map[string]string{"s4ql_cache": cacheTableSQL, "s4ql_foreign_keys": foreignKeyTableSQL}
	err := c.query("select type, name, tbl_name, sql from main.sqlite_schema", func(s *sqlite.Stmt) error {
		typ, name, owner := s.ColumnText(0), s.ColumnText(1), s.ColumnText(2)
		switch {
		case typ == "table" && own[name] != "":
			if s.ColumnText(3) != kept(own[name]) {
				return foreign("its table %q is not declared as s4ql declares it", name)
			}
			delete(own, name)
			return nil
		case typ == "table" && strings.HasPrefix(fold(name), "sqlite_"):
			return nil
		case typ == "table" && !reserved(name):
			tables = append(tables, name)
			return nil
		case typ == "index" && !reserved(owner):
			return nil
		}
		return foreign("it holds the %v %q on the table %q, which s4ql does not make", typ, name, owner)
	})
	if err == nil && own["s4ql_foreign_keys"] != "" {
		return foreign("it has no table s4ql_foreign_keys")
	}
	if err != nil || !empty || len(tables) == 0 {
		return err
	}
	return foreign("it records no commit object, and holds the table %q", tables[0])
}

// foreign is the error that wraps [ErrCacheVersion] for a cache that holds what this package does
// not make there, with the reason that format and args give.
func foreign(format string, args ...any) error {
	return fmt.Errorf("%w: %v; something other than s4ql has changed the cache", ErrCacheVersion, fmt.Sprintf(format, args...))
}

// kept is the text that SQLite keeps in sqlite_schema for sql, a statement of this package that
// creates a table or an index in the schema main: "CREATE TABLE ", "CREATE INDEX ", or "CREATE UNIQUE
// INDEX ", and then the statement from the name of the table or the index on, as it was written.
func kept(sql string) string {
	for _, prefix := range []string{"create table main.", "create index main.", "create unique index main."} {
		if rest, ok := strings.CutPrefix(sql, prefix); ok {
			return strings.ToUpper(strings.TrimSuffix(prefix, "main.")) + rest
		}
	}
	panic("core: no statement that creates a table or an index in main: " + sql)
}

// wal puts the cache into the journal mode wal, or finds it there.
//
// A new cache is in another journal mode, and the change to wal is a read that becomes a write.
// SQLite waits, with the busy timeout, for the readers of the cache, but not for another
// connection that holds the write lock, as one does that makes the same change at the same time:
// it reports "busy" at once (sqlite3BtreeBeginTrans calls the busy handler only from no
// transaction). So after "busy" it waits, with the busy timeout, for the write lock, and asks
// again; the cache is then in wal already, if the other connection made the same change. A try
// ends in "busy" again only if another connection took the write lock in between, so it gives up
// after five.
func (c *conn) wal() error {
	for try := 1; ; try++ {
		var mode string
		err := c.query("pragma journal_mode = wal", func(s *sqlite.Stmt) error {
			mode = s.ColumnText(0)
			return nil
		})
		if classify(err) == kindBusy && try < 5 {
			if err := c.c.Exec("begin immediate"); err != nil {
				return err
			}
			if err := c.c.Exec("rollback"); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if mode != "wal" {
			return fmt.Errorf("the journal mode of the cache is %q, not wal", mode)
		}
		return nil
	}
}

// made reports whether the cache has its table s4ql_cache.
func (c *conn) made() (bool, error) {
	n, err := c.count("select 1 from main.sqlite_schema where name = 's4ql_cache'")
	return n > 0, err
}

// cacheTableSQL is the statement that makes the table s4ql_cache.
const cacheTableSQL = `create table main.s4ql_cache (
			id integer primary key check (id = 1),
			version integer not null,
			head text not null,
			database text not null,
			commits integer not null,
			log_bytes integer not null
		) strict`

// make the table s4ql_cache with its one row, which records the identity, and the table s4ql_foreign_keys,
// if the cache has no table s4ql_cache, inside a transaction that holds the write lock. A cache that has
// tables and no table s4ql_cache is not one that this package made, and giving it a position would be a
// guess.
func (c *conn) make(identity string) error {
	made, err := c.made()
	if err != nil || made {
		return err
	}
	tables, err := c.count("select 1 from main.sqlite_schema")
	if err != nil {
		return err
	}
	if tables > 0 {
		return fmt.Errorf("%w: it records no position, and holds %v tables and indexes", ErrCacheVersion, tables)
	}
	for _, sql := range []string{cacheTableSQL, foreignKeyTableSQL} {
		if err := c.c.Exec(sql); err != nil {
			return err
		}
	}
	return c.exec("insert into main.s4ql_cache (id, version, head, database, commits, log_bytes) values (1, ?, ?, ?, 0, 0)", int64(cacheVersion), format.EmptyLog.String(), identity)
}

// position that the cache records: the name of the last commit object that it has applied, or
// [format.EmptyLog]. It refuses a cache of another version than this code makes with
// [ErrCacheVersion].
func (c *conn) position() (format.Name, error) {
	r, err := c.head()
	if err != nil {
		return format.Name{}, err
	}
	return r.current()
}

// current gives the position of the record of a cache of [cacheVersion], and refuses another version.
func (r record) current() (format.Name, error) {
	if r.version != cacheVersion {
		return format.Name{}, r.versionError()
	}
	return r.position()
}

// record of the cache, the one row of its table s4ql_cache.
type record struct {
	version  int64
	head     string
	database string
}

// record of the cache, with the identity of its database if it is of [cacheVersion]: a cache of
// another version is refused before its identity matters, and one of version 0 has no column for
// it. It reads the identity in a statement of its own, so outside a transaction the identity can
// be of a later state of the row than the version; no instance changes the identity of a cache.
func (c *conn) record() (record, error) {
	r, err := c.head()
	if err != nil {
		return record{}, err
	}
	if r.version != cacheVersion {
		return r, nil
	}
	err = c.query("select database from main.s4ql_cache", func(s *sqlite.Stmt) error {
		r.database = s.ColumnText(0)
		return nil
	})
	return r, err
}

// head is the record of the cache without the identity of its database: its version and its
// position. It refuses a cache that records no row, or more than one, and one without the table of the
// record, such as an empty file that has taken the place of the cache, with [ErrCacheVersion].
func (c *conn) head() (record, error) {
	var r record
	var rows int
	if err := c.query(headSQL, func(s *sqlite.Stmt) error {
		rows++
		r = record{version: s.ColumnInt64(0), head: s.ColumnText(1)}
		return nil
	}); err != nil {
		return record{}, c.headError(err)
	}
	return r, checkHeads(rows)
}

// headError is the error of [conn.head] where its statement failed with err.
func (c *conn) headError(err error) error {
	if classify(err) == kindOther {
		if made, madeErr := c.made(); madeErr == nil && !made {
			return fmt.Errorf("%w: it has no table s4ql_cache: %v", ErrCacheVersion, err)
		}
	}
	return err
}

// checkHeads refuses a cache that records so many positions, unless it is one.
func checkHeads(rows int) error {
	if rows != 1 {
		return fmt.Errorf("%w: it records %v positions", ErrCacheVersion, rows)
	}
	return nil
}

// headSQL reads what [conn.head] gives, and schemaSQL the version of the schema of the cache.
const (
	headSQL   = "select version, head from main.s4ql_cache"
	schemaSQL = "pragma main.schema_version"
)

// snapshot begins a transaction and fixes the state that it sees, and gives the position of the cache in that state, as
// [conn.position] does, and the version of its schema, which [conn.refreshTo] takes. It is for a connection that commits
// nothing itself. It reports whether the transaction has begun, also with an error, and must be rolled back.
//
// It reads the position and the version, and gives those that it read last while SQLite's data version stays the same.
// They are then those of the state that the transaction sees:
//
//   - The pragma is the first statement after the BEGIN. SQLite starts the transaction with the first access to the
//     database, and a transaction sees the one state of its start. So the pragma fixes the state, and its number is that
//     of the state. The documents do not say by name that this pragma is such an access, and that it starts the
//     transaction before it takes the number. SQLite's program for it does the two in this order, and a test of [sqlite]
//     holds the SQLite that is built in to it.
//   - SQLite documents that two numbers of one connection differ if another connection committed to the database in the
//     interim. Where they are equal, no other connection committed between the two states, and this one commits nothing,
//     so the two are one state, and what was read in the first holds in the second.
//
// The number may change without a commit, as after some checkpoints, and then the two are only read again. The reverse
// order would be wrong: before the transaction has its state, the number can be that of an older one. An error leaves
// nothing to give again.
func (c *conn) snapshot() (position format.Name, schema int64, begun bool, err error) {
	if c.opening == nil {
		if err := c.prepareOpening(); err != nil {
			return format.Name{}, 0, false, err
		}
	}
	o := c.opening
	o.runs[1].Ends, o.runs[1].Until = o.known, o.last
	ran, err := c.runOpening()
	if err != nil {
		// A statement that failed is not run again.
		c.forgetOpening()
		if c.bugs.errorKept && ran >= 2 && o.known {
			// The planted bug.
			c.keepOpening(o)
		}
		if ran == 2 {
			err = c.headError(err)
		}
		return format.Name{}, 0, ran > 0, err
	}
	if ran == 2 {
		return o.position, o.version, true, nil
	}
	known, number, version := o.known, o.number[0].Integer, o.schema[0].Integer
	// An error from here on leaves nothing to give again.
	o.known = false
	if err := checkHeads(o.runs[2].Rows); err != nil {
		return format.Name{}, 0, true, err
	}
	position, err = record{version: o.head[0].Integer, head: o.head[1].Text}.current()
	if err != nil {
		return format.Name{}, 0, true, err
	}
	if known {
		if c.bugs.positionTrusted {
			// The planted bug.
			position = o.position
		}
		if c.bugs.versionKept && version != o.version {
			// The planted bug.
			if err := c.keepStaleTables(); err != nil {
				return format.Name{}, 0, true, err
			}
			version = o.version
		}
	}
	o.known, o.last, o.position, o.version = true, number, position, version
	return position, version, true, nil
}

// runOpening runs the statements of [conn.snapshot], all of them or the first two, as [sqlite.Conn.RunAll] does.
func (c *conn) runOpening() (int, error) {
	if c.bugs.numberEarly {
		// The planted bug.
		return c.runOpeningEarly()
	}
	ran, err := c.c.RunAll(c.opening.runs[:])
	if err == nil && ran > 2 && c.busyPositions != 0 {
		if c.positions++; c.positions%c.busyPositions == 0 {
			return 2, &sqlite.Error{Code: 5, Message: "database is locked", Offset: -1}
		}
	}
	return ran, err
}

// opening are the statements of [conn.snapshot] in their order, with the memory of their rows.
type opening struct {
	runs   [4]sqlite.Run
	number [1]sqlite.Value
	head   [2]sqlite.Value
	schema [1]sqlite.Value
	// position of the cache and version of its schema in the state whose data version is last, if known is set.
	known    bool
	last     int64
	position format.Name
	version  int64
}

func (c *conn) prepareOpening() error {
	o := &opening{}
	o.runs[1].First, o.runs[2].First, o.runs[3].First = o.number[:], o.head[:], o.schema[:]
	c.opening = o
	for i, sql := range []string{"begin", "pragma main.data_version", headSQL, schemaSQL} {
		s, err := c.c.Prepare(sql)
		if err != nil {
			c.forgetOpening()
			if sql == headSQL {
				err = c.headError(err)
			}
			return err
		}
		c.prepared++
		o.runs[i].Stmt = s
	}
	return nil
}

// forgetOpening finalizes the statements of [conn.snapshot], which prepares them again, and forgets what it read last.
func (c *conn) forgetOpening() {
	if c.opening == nil {
		return
	}
	for _, run := range c.opening.runs {
		if run.Stmt != nil {
			_ = run.Stmt.Finalize()
		}
	}
	c.opening = nil
}

// check that the record is of a cache that this code opens for the database with the given
// identity: of [cacheVersion], with a position that is a name, and of that database. It refuses
// another version, and a position that is no name, with [ErrCacheVersion], and another database
// with [ErrCacheDatabase].
func (r record) check(identity string) error {
	if r.version != cacheVersion {
		return r.versionError()
	}
	if _, err := r.position(); err != nil {
		return err
	}
	if r.database != identity {
		return fmt.Errorf("%w: it records the database %q, and this instance opens the database %q", ErrCacheDatabase, r.database, identity)
	}
	return nil
}

// versionError of a cache whose version this code does not read.
func (r record) versionError() error {
	return fmt.Errorf("%w: it has version %v, and this version of s4ql reads version %v", ErrCacheVersion, r.version, cacheVersion)
}

// position that the record holds, which is [ErrCacheVersion] if it is not a name.
func (r record) position() (format.Name, error) {
	name, err := format.ParseName(r.head)
	if err != nil {
		return format.Name{}, fmt.Errorf("%w: its position: %v", ErrCacheVersion, err)
	}
	return name, nil
}

// setPosition that the cache records, inside the transaction that applies the commit object of that name
// and size, and count the commit object: the cache holds how many commit objects the log has up to its
// position, and the bytes of all of them. Both are facts of the log, so they are the same in every cache
// at one position.
func (c *conn) setPosition(name format.Name, size int64) error {
	return c.movePosition("head = ?1, commits = commits + 1, log_bytes = log_bytes + ?2", name.String(), size)
}

// movePosition of the cache with the assignments of set.
func (c *conn) movePosition(set string, args ...any) error {
	n, err := c.countText(c.text().add("update main.s4ql_cache set ", set, " where id = 1 returning 1"), args...)
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: it records %v positions", ErrCacheVersion, n)
	}
	return nil
}

// table of the database, as the cache holds it.
type table struct {
	// name as the table was created.
	name    string
	columns []column
	// key holds the positions in columns of the primary-key columns, in key order.
	key []int
	// scanned is the key of [table.scanKey] for no index, or nil before it is asked for.
	scanned []KeyColumn
	// inKey reports for each column whether it is a primary-key column.
	inKey []bool
	// unique holds the constraints of uniqueness beside the primary key, each as the positions in
	// columns of its columns, in the order in which SQLite makes their indexes, of which the first
	// uniqueBefore come before that of the primary key.
	unique       [][]int
	uniqueBefore int
	// foreignKeys of the table, in the order in which the cache declares them: those of one column, in the
	// order of their columns, and then the others.
	foreignKeys []foreignKey
	// references are the foreign keys that reference the table, once [conn.references] has read them, which
	// referenced reports.
	references []reference
	referenced bool
	// heldColumns are the columns of [conn.heldColumns], once it has found them, which heldKnown reports.
	heldColumns []int
	heldKnown   bool
	// keptSets are the sets of columns that [conn.update] has left out, of which there are [maxKeptSets] at most.
	keptSets [][]int
	// readSets are the sets of columns that [conn.readColumns] has given as they are in the transaction, whose
	// [conn.settled] is readAt.
	readSets [][]int
	readAt   int
	// indexed is whether [conn.loadIndexes] has read indexes and primary from the cache, and found
	// no index there that this package does not make. Until then both are empty and say nothing of
	// the table, and [table.checkIndexed] guards what reads them.
	indexed bool
	// indexes of the table, in the order in which they were created: first those of the constraints of
	// unique, in their order, and then those of the statements that create one.
	indexes []*index
	// primary is the name that SQLite gives the index of the primary key.
	primary string
	// message and indexMessages describe the table and its indexes, once [conn.message] and
	// [conn.indexMessages] have made them.
	message       *s4qlpb.CreateTable
	indexMessages []*s4qlpb.CreateIndex
}

// checkIndexed is nil for a table whose indexes [conn.loadIndexes] has read, as [conn.lookUp] gives
// it. Its error wraps [ErrCacheVersion] for any other table, which only [conn.lookUpWithoutIndexes]
// and [newTable] give: a fault of this package, since everything that reads the indexes of a table,
// scans it, or writes a row to it takes the table from lookUp.
func (t *table) checkIndexed() error {
	if t.indexed {
		return nil
	}
	return fmt.Errorf("%w: the indexes of its table %q are used before they are read", ErrCacheVersion, t.name)
}

type column struct {
	name string
	typ  s4qlpb.Type
	// nullable is whether the column takes NULL. A primary-key column never does.
	nullable bool
	// dflt is the default of the column, as a create table of a commit object holds it, or nil if it
	// has none: a literal alone, NULL or a value of its type, or an operation or a call. The
	// cache stores nothing by it: every row that it is handed has a value for each column.
	dflt *s4qlpb.Expression
}

// data of the column, as a commit object holds it: without a field that is set to its zero value,
// and with a copy of the default.
func (c column) data() *s4qlpb.Column {
	column := s4qlpb.Column_builder{Name: new(c.name), Type: new(c.typ)}
	if c.nullable {
		column.Nullable = new(true)
	}
	// The clone of no default is none.
	column.Default = proto.CloneOf(c.dflt)
	return column.Build()
}

// createTable that describes t.
func (t *table) createTable() *s4qlpb.CreateTable {
	ct := s4qlpb.CreateTable_builder{Table: new(t.name)}
	for _, c := range t.columns {
		ct.Columns = append(ct.Columns, c.data())
	}
	for _, position := range t.key {
		ct.PrimaryKey = append(ct.PrimaryKey, uint32(position))
	}
	for _, columns := range t.unique {
		var u s4qlpb.UniqueConstraint_builder
		for _, position := range columns {
			u.Columns = append(u.Columns, uint32(position))
		}
		ct.Unique = append(ct.Unique, u.Build())
	}
	if t.uniqueBefore > 0 {
		ct.UniqueBeforePrimaryKey = new(uint32(t.uniqueBefore))
	}
	for _, k := range t.foreignKeys {
		ct.ForeignKeys = append(ct.ForeignKeys, k.data(false))
	}
	return ct.Build()
}

// message that describes the table t: that of [definitions], which nothing changes.
func (c *conn) message(t *table) *s4qlpb.CreateTable {
	if t.message == nil {
		t.message = c.definitions.table(t.createTable())
	}
	return t.message
}

// newColumn from the data of a column of a table, with a copy of its default.
func newColumn(c *s4qlpb.Column) column {
	// The clone of no default is none.
	return column{name: c.GetName(), typ: c.GetType(), nullable: c.GetNullable(), dflt: proto.CloneOf(c.GetDefault())}
}

// newTable from the data of a create table, which [checkCreateTable] or [format.CommitReader] has
// accepted. It copies the defaults, so that a later change of ct does not change the table.
func newTable(ct *s4qlpb.CreateTable) *table {
	t := &table{name: ct.GetTable(), inKey: make([]bool, len(ct.GetColumns()))}
	for _, c := range ct.GetColumns() {
		t.columns = append(t.columns, newColumn(c))
	}
	for _, position := range ct.GetPrimaryKey() {
		t.key = append(t.key, int(position))
		t.inKey[position] = true
	}
	for _, u := range ct.GetUnique() {
		columns := make([]int, len(u.GetColumns()))
		for i, position := range u.GetColumns() {
			columns[i] = int(position)
		}
		t.unique = append(t.unique, columns)
	}
	t.uniqueBefore = int(ct.GetUniqueBeforePrimaryKey())
	t.foreignKeys = newForeignKeys(ct.GetForeignKeys())
	return t
}

// quote the name of a table or a column as an SQL identifier. The name is valid UTF-8 without the
// character NUL, and may hold anything else, so every character but the double quote stands for
// itself, and a double quote is doubled.
func quote(name string) string {
	return string(appendQuoted(nil, name))
}

// fold the ASCII letters of a name to lowercase, and nothing else, as SQLite does when it compares
// the names of tables and columns.
func fold(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

// reserved reports whether the name of a table is one that the database may not use: SQLite keeps
// the names that start with "sqlite_" for itself, and the cache's own tables have names that start
// with "s4ql_", in any case of the letters.
func reserved(name string) bool {
	folded := fold(name)
	return strings.HasPrefix(folded, "s4ql_") || strings.HasPrefix(folded, "sqlite_")
}

// typeSQL is the declared type of a column in the cache.
func typeSQL(typ s4qlpb.Type) (string, error) {
	if name, ok := typeNames[typ]; ok {
		return name, nil
	}
	return "", invalidf("a column of type %v", typ)
}

// typeNames are the declared types of the columns of the cache, by their type in a commit object:
// the types of a strict table of SQLite but ANY, with both spellings of SQLite's integer type.
var typeNames = map[s4qlpb.Type]string{
	s4qlpb.Type_TYPE_INT:     "int",
	s4qlpb.Type_TYPE_INTEGER: "integer",
	s4qlpb.Type_TYPE_REAL:    "real",
	s4qlpb.Type_TYPE_TEXT:    "text",
	s4qlpb.Type_TYPE_BLOB:    "blob",
}

// typeOf a column whose declared type SQLite reports as declared, which it compares without regard
// to the case of the letters, or false if it is none of [typeNames].
func typeOf(declared string) (s4qlpb.Type, bool) {
	for typ, name := range typeNames {
		if fold(declared) == name {
			return typ, true
		}
	}
	return s4qlpb.Type_TYPE_UNSPECIFIED, false
}

// createSQL is the statement that creates the table t in the cache: a strict table without a
// rowid, with the names and the columns of the database's table. Every column outside the primary
// key that does not take NULL is declared "not null", so that SQLite refuses a NULL there too, and
// [conn.load] tells a column that takes NULL by its lack; a primary-key column of a table without a
// rowid never takes NULL. A column with a default declares it with DEFAULT and the text of
// [declaredDefault], a literal, also DEFAULT NULL, or, for an operation or a call, the bytes of its
// tree behind a call that SQLite cannot compute, and a column without one declares none, which is
// how [conn.load] tells the two apart. SQLite never stores a default itself, since every row that
// the cache writes names every column, with no NULL where the column takes none. A primary key of
// one column is declared with the column, so that its name is not in the text twice, and the text
// fits in the length limit as often as it can: see [conn.create].
//
// Each constraint of uniqueness comes after the columns, on its side of the primary key, which then
// comes after the columns too if a constraint comes before it. SQLite makes the indexes of the
// constraints and of the key in the order of the text, and that of a key of one INTEGER column last,
// and checks a row against the last made first, so the cache gives the error of the constraint
// that a table with them in that order gives.
//
// A foreign key that was written with a column is declared with it, last, so that a column that is added with
// its keys has the same text, and every other one after the constraints, as
// [foreignKey.referencesSQL] says, which gets acts.
func (t *table) createSQL(acts bool) (string, error) {
	var b strings.Builder
	b.WriteString("create table main.")
	b.WriteString(quote(t.name))
	b.WriteString(" (")
	for i, c := range t.columns {
		if i > 0 {
			b.WriteString(", ")
		}
		if err := c.declare(&b, t.inKey[i], len(t.key) == 1 && t.uniqueBefore == 0, t.keysOf(i), acts); err != nil {
			return "", err
		}
	}
	for i := range len(t.unique) + 1 {
		if i == t.uniqueBefore && (len(t.key) > 1 || i > 0) {
			b.WriteString(", primary key (")
			b.WriteString(t.columnList(t.key))
			b.WriteString(")")
		}
		if i < len(t.unique) {
			b.WriteString(", unique (")
			b.WriteString(t.columnList(t.unique[i]))
			b.WriteString(")")
		}
	}
	for _, k := range t.foreignKeys {
		if k.tableConstraint {
			b.WriteString(", foreign key (")
			b.WriteString(t.columnList(k.columns))
			b.WriteString(")")
			b.WriteString(k.referencesSQL(acts))
		}
	}
	b.WriteString(") strict, without rowid")
	return b.String(), nil
}

// declare the column in b, as [table.createSQL] says: inKey is whether it is in the primary key of its
// table, alone whether that key has one column, keys are the foreign keys that were written with it,
// and acts is for [foreignKey.referencesSQL].
func (c column) declare(b *strings.Builder, inKey, alone bool, keys []foreignKey, acts bool) error {
	typ, err := typeSQL(c.typ)
	if err != nil {
		return err
	}
	b.WriteString(quote(c.name))
	b.WriteString(" ")
	b.WriteString(typ)
	switch {
	case inKey && alone:
		b.WriteString(" primary key")
	case !c.nullable && !inKey:
		b.WriteString(" not null")
	}
	if c.dflt != nil {
		dflt, err := declaredDefault(c.dflt)
		if err != nil {
			return err
		}
		b.WriteString(" default ")
		b.WriteString(dflt)
	}
	for _, k := range keys {
		b.WriteString(k.referencesSQL(acts))
	}
	return nil
}

// columnList of the columns at positions, quoted and separated by commas.
func (t *table) columnList(positions []int) string {
	names := make([]string, len(positions))
	for i, position := range positions {
		names[i] = quote(t.columns[position].name)
	}
	return strings.Join(names, ", ")
}

// keyRange is [sqlText.keyIs] with a range of one value for each column of [table.ranged], for an
// update of a row that may be too big: see [conn.mayBeTooBig].
func (t *table) keyRange(alias string) string {
	ranged := t.ranged()
	terms := make([]string, len(t.key))
	for i, position := range t.key {
		terms[i] = fmt.Sprint(alias, ".", quote(t.columns[position].name), " = ?", i+1)
		if slices.Contains(ranged, position) {
			terms[i] = fmt.Sprint(alias, ".", quote(t.columns[position].name), " between ?", i+1, " and ?", i+1)
		}
	}
	return strings.Join(terms, " and ")
}

// ranged are the positions of the columns of the key that a range has to compare for SQLite to take a
// condition on the key for one of several rows: the last, so that SQLite still searches by the others, or
// every column if the others hold all columns of a unique index, whose values find one row at most.
func (t *table) ranged() []int {
	last := len(t.key) - 1
	if !t.indexed || slices.ContainsFunc(t.indexes, func(ix *index) bool {
		return ix.unique && !slices.ContainsFunc(ix.columns, func(c KeyColumn) bool { return !slices.Contains(t.key[:last], c.Position) })
	}) {
		return t.key
	}
	return t.key[last:]
}

// all positions of the columns of the table.
func (t *table) all() []int {
	positions := make([]int, len(t.columns))
	for i := range positions {
		positions[i] = i
	}
	return positions
}

// placeholders for n parameters, from the first on.
func placeholders(n int) string {
	marks := make([]string, n)
	for i := range marks {
		marks[i] = fmt.Sprint("?", i+1)
	}
	return strings.Join(marks, ", ")
}

// mayBeTooBig reports whether SQLite may refuse a record of the values as longer than the length
// limit of the connection. It never misses one: a value takes its bytes in a record, or at most 8 for
// a number, and at most 9 in the header, whose own length takes at most 9.
//
// SQLite undoes a write that it refuses as too big by the journal of the statement, and where the
// statement has none, it rolls back the whole transaction, its savepoints included. A statement has a
// journal only if SQLite takes it for one that may write several rows. So a write of one row that may
// be too big takes such a form: the SELECT of [sqlText.source] for an insert, and for an update a range of one
// value for the columns of [table.ranged].
func (c *conn) mayBeTooBig(vs []*s4qlpb.Value) bool {
	size := 9
	for _, v := range vs {
		size += 9 + max(8, len(v.GetText()), len(v.GetBlob()))
	}
	return size > c.limit
}

// checkValue v for the column at position of the table: its storage class is the one of the
// column's type, or it is NULL in a column that takes NULL, which no primary-key column does; a
// real is neither NaN nor infinite, and text is valid UTF-8 without the character NUL, which s4ql
// never stores; and a text or a blob is not longer than limit, SQLite's limit for the length of
// one, for which the error wraps [ErrTooBig]. A strict table of SQLite does not refuse every value
// of another storage class: it converts the text '1' and the real 1.0 to an integer, and the
// integer 1 to a real.
func (t *table) checkValue(position int, v *s4qlpb.Value, limit int) error {
	c := t.columns[position]
	var n int
	switch kind := v.WhichKind(); {
	case kind == s4qlpb.Value_Integer_case && (c.typ == s4qlpb.Type_TYPE_INT || c.typ == s4qlpb.Type_TYPE_INTEGER):
		return nil
	case kind == s4qlpb.Value_Real_case && c.typ == s4qlpb.Type_TYPE_REAL:
		if r := v.GetReal(); math.IsNaN(r) || math.IsInf(r, 0) {
			return invalidf("the real %v in the column %q of the table %q", r, c.name, t.name)
		}
		return nil
	case kind == s4qlpb.Value_Text_case && c.typ == s4qlpb.Type_TYPE_TEXT:
		text := v.GetText()
		if !utf8.ValidString(text) {
			return invalidf("text that is not valid UTF-8 in the column %q of the table %q", c.name, t.name)
		}
		if strings.IndexByte(text, 0) >= 0 {
			return invalidf("text that holds the character NUL in the column %q of the table %q", c.name, t.name)
		}
		n = len(text)
	case kind == s4qlpb.Value_Blob_case && c.typ == s4qlpb.Type_TYPE_BLOB:
		n = len(v.GetBlob())
	case kind == s4qlpb.Value_Null_case:
		switch {
		case t.inKey[position]:
			return invalidf("NULL in the primary-key column %q of the table %q", c.name, t.name)
		case !c.nullable:
			return invalidf("NULL in the column %q of the table %q, which does not take NULL", c.name, t.name)
		}
		return nil
	default:
		return invalidf("a value of kind %v in the column %q of the table %q, whose type is %v", kind, c.name, t.name, c.typ)
	}
	if n > limit {
		return fmt.Errorf("%w: a value of %v bytes in the column %q of the table %q, where the limit is %v", ErrTooBig, n, c.name, t.name, limit)
	}
	return nil
}

// checkRow has a valid value for each column of the table, as [table.checkValue] checks it.
func (t *table) checkRow(row []*s4qlpb.Value, limit int) error {
	if len(row) != len(t.columns) {
		return invalidf("a row of %v values for the table %q, which has %v columns", len(row), t.name, len(t.columns))
	}
	for position, v := range row {
		if err := t.checkValue(position, v, limit); err != nil {
			return err
		}
	}
	return nil
}

// checkKey has a valid value for each primary-key column of the table, in key order, as
// [table.checkValue] checks it.
func (t *table) checkKey(key []*s4qlpb.Value, limit int) error {
	if len(key) != len(t.key) {
		return invalidf("a key of %v values for the table %q, whose primary key has %v columns", len(key), t.name, len(t.key))
	}
	for i, v := range key {
		if err := t.checkValue(t.key[i], v, limit); err != nil {
			return err
		}
	}
	return nil
}

// keyOf the row: the values of its primary-key columns, in key order.
func (t *table) keyOf(row []*s4qlpb.Value) []*s4qlpb.Value {
	key := make([]*s4qlpb.Value, len(t.key))
	for i, position := range t.key {
		key[i] = row[position]
	}
	return key
}

// values as the arguments of [conn.bound].
func values(vs []*s4qlpb.Value) []any {
	args := make([]any, len(vs))
	for i, v := range vs {
		args[i] = v
	}
	return args
}

// readValues from first on, in the order of the statement.
func readValues(s *sqlite.Stmt, first, n int) ([]*s4qlpb.Value, error) {
	return readRow(s, first, n)
}

// readRow from first on into a row of width columns, all of them.
func readRow(s *sqlite.Stmt, first, width int) ([]*s4qlpb.Value, error) {
	var few fewValues
	read := few.take(width)
	s.Row(first, read)
	return rowOf(read, width, nil, nil)
}

// fewValues is the memory of the values of a row as SQLite gives them, for most rows.
type fewValues [16]sqlite.Value

// take the memory of n values.
func (f *fewValues) take(n int) []sqlite.Value {
	if n > len(f) {
		return make([]sqlite.Value, n)
	}
	return f[:n]
}

// widthOf a row of width columns of which a statement gives those at positions, or every one for nil.
func widthOf(width int, positions []int) int {
	if positions == nil {
		return width
	}
	return len(positions)
}

// rowOf the values read makes a row of width columns. They are of the columns at positions,
// or of every column for nil. With reuse, overwrite the previous row of the same scan, leaving out any columns
// that [askedOnly] cleared. Otherwise the row owns its values.
//
// In an owned row up to eight numbers and NULLs share one allocation. Texts and blobs stand
// alone so that nothing else holds their bytes after the row is gone.
func rowOf(read []sqlite.Value, width int, positions []int, reuse []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	row := reuse
	if row == nil {
		row = make([]*s4qlpb.Value, width)
	}
	var small []s4qlpb.Value
	for i, v := range read {
		position := i
		if positions != nil {
			position = positions[i]
		}
		var value *s4qlpb.Value
		if reuse != nil {
			value = row[position]
			if value == nil {
				continue
			}
		} else if v.Type == sqlite.TypeText || v.Type == sqlite.TypeBlob {
			value = &s4qlpb.Value{}
		} else {
			if len(small) == 0 {
				count := 0
				for _, cell := range read[i:] {
					if cell.Type != sqlite.TypeText && cell.Type != sqlite.TypeBlob {
						count++
						if count == 8 {
							break
						}
					}
				}
				small = make([]s4qlpb.Value, count)
			}
			value, small = &small[0], small[1:]
		}
		switch v.Type {
		case sqlite.TypeInteger:
			value.OverwriteInteger(v.Integer)
		case sqlite.TypeFloat:
			value.OverwriteReal(v.Real)
		case sqlite.TypeText:
			value.OverwriteText(v.Text)
		case sqlite.TypeBlob:
			value.SetBlob(v.Blob)
		case sqlite.TypeNull:
			value.OverwriteNull()
		default:
			return nil, fmt.Errorf("%w: the cache holds a value of type %v", ErrCacheVersion, v.Type)
		}
		row[position] = value
	}
	return row, nil
}

// lookUp the table of the database with the given name, compared as SQLite compares names, with its
// indexes, or nil if there is none. The indexes are read when a table is first looked up with them,
// and stay with the table until the connection forgets it: see [conn.loadIndexes], which refuses a
// table with an index that this package does not make. Everything that writes a row of a table,
// scans it, or reads its indexes looks the table up here, so that it runs after that check.
func (c *conn) lookUp(name string) (*table, error) {
	t, err := c.lookUpWithoutIndexes(name)
	if err != nil || t == nil {
		return nil, err
	}
	if err := c.loadIndexes(t); err != nil {
		return nil, err
	}
	return t, nil
}

// lookUpWithoutIndexes is [conn.lookUp] of the table alone: its columns and its primary key, which
// is all that reading the definition of a table or one row by its key takes, so that such a call
// reads nothing of the indexes from the schema. The table that it gives has its indexes only if a
// lookUp read them before, and the check of [conn.loadIndexes] may not have run on it, so it is
// for nothing that writes a row, scans, or reads an index: [table.checkIndexed] refuses those.
func (c *conn) lookUpWithoutIndexes(name string) (*table, error) {
	folded := fold(name)
	if t, ok := c.tables[folded]; ok {
		return t, nil
	}
	t, err := c.load(name)
	if err != nil {
		return nil, err
	}
	// The name can be a part of a long text of SQL.
	c.tables[strings.Clone(folded)] = t
	return t, nil
}

// load the table with the given name from the schema of the cache, without its indexes, or nil if
// there is none. The cache's own tables are not tables of the database.
//
// It refuses with [ErrCacheVersion] a table with a trigger, and a table that is not exactly what
// [table.createSQL] writes for the table that it reads. It reads the columns from
// pragma_table_info, which hides much of what a statement can declare: a generated column, a
// collation, a check, a foreign key, a constraint of uniqueness, the conflict clause of a key, and
// whether the table has a rowid or is strict. It reads the constraints of uniqueness from their indexes,
// and the foreign keys as [conn.loadForeignKeys] and [conn.loadActions] say, where the table has more than its columns and its
// key. So it compares the text that SQLite keeps for
// the table in sqlite_schema with the text that createSQL writes for what it read. SQLite keeps the
// statement from the name of the table on, as it was written, and puts a column that is added to
// the table into it as [conn.addColumn] writes the column, so a table that this package made always
// has that text, and anything else that a statement declares changes it.
func (c *conn) load(name string) (*table, error) {
	if reserved(name) {
		return nil, nil
	}
	var t *table
	var sql string
	var triggers []string
	if err := c.readSchema("select type, name, sql from main.sqlite_schema where tbl_name = ? collate nocase and type in ('table', 'trigger')", func(s *sqlite.Stmt) error {
		if s.ColumnText(0) == "table" {
			t, sql = &table{name: s.ColumnText(1)}, s.ColumnText(2)
		} else {
			triggers = append(triggers, s.ColumnText(1))
		}
		return nil
	}, name); err != nil {
		return nil, err
	}
	// A trigger refuses the name also when no table has it, as one on a view would: the core makes
	// no trigger, and [conn.checkObjects] refuses a view at the open.
	if len(triggers) > 0 {
		return nil, foreign("the table %q has the trigger %q", name, triggers[0])
	}
	if t == nil {
		return nil, nil
	}
	// A virtual table is refused before pragma_table_info, which fails for one whose module is not
	// there.
	if !strings.HasPrefix(sql, "CREATE TABLE ") {
		return nil, foreign("its table %q is not declared as s4ql declares a table", t.name)
	}

	// The position of a column in the primary key, from 1, with its position in the table.
	keyed := map[int64]int{}
	// A column outside the primary key takes NULL if it is not declared "not null". SQLite reports
	// the text of a default as it was declared, and no default as NULL, and a default is read only in
	// the form that createSQL writes it.
	if err := c.readSchema(`select name, type, pk, "notnull", dflt_value from pragma_table_info(?, 'main') order by cid`, func(s *sqlite.Stmt) error {
		name := s.ColumnText(0)
		typ, ok := typeOf(s.ColumnText(1))
		if !ok {
			return foreign("the column %q of its table %q has the type %q", name, t.name, s.ColumnText(1))
		}
		pk := s.ColumnInt64(2)
		notNull := s.ColumnInt64(3) != 0
		if pk > 0 && !notNull {
			// SQLite reports the key of a table with a rowid as a column that takes NULL.
			return foreign("the primary-key column %q of its table %q takes NULL", name, t.name)
		}
		var dflt *s4qlpb.Expression
		if s.ColumnType(4) != sqlite.TypeNull {
			if dflt, ok = parseDefault(s.ColumnText(4), typ); !ok {
				return foreign("the column %q of its table %q has the default %q, which s4ql does not write for a column of type %v", name, t.name, s.ColumnText(4), typeNames[typ])
			}
		}
		if pk > 0 {
			keyed[pk] = len(t.columns)
		}
		// A primary-key column that takes NULL is refused above.
		t.columns = append(t.columns, column{name: name, typ: typ, nullable: !notNull, dflt: dflt})
		return nil
	}, t.name); err != nil {
		return nil, err
	}
	t.inKey = make([]bool, len(t.columns))
	for i := range len(keyed) {
		position, ok := keyed[int64(i+1)]
		if !ok {
			return nil, foreign("its table %q has no column %v of its primary key", t.name, i+1)
		}
		t.key = append(t.key, position)
		t.inKey[position] = true
	}
	if len(t.columns) == 0 || len(t.key) == 0 {
		return nil, foreign("its table %q has %v columns and a primary key of %v", t.name, len(t.columns), len(t.key))
	}
	want, err := t.createSQL(c.bugs.cacheActs)
	if err != nil {
		return nil, err
	}
	if sql != kept(want) {
		// The columns do not show a constraint of uniqueness, so its index does, and no foreign key: they
		// are read only for a table that is more than its columns and its key.
		if err := c.loadUnique(t); err != nil {
			return nil, err
		}
		if err := c.loadForeignKeys(t); err != nil {
			return nil, err
		}
		if len(t.foreignKeys) > 0 {
			// The statement declares a key where it was written, which s4ql_foreign_keys says beside the actions.
			if err := c.loadActions(t); err != nil {
				return nil, err
			}
		}
		if want, err = t.createSQL(c.bugs.cacheActs); err != nil {
			return nil, err
		}
	}
	// Under the planted bug cacheActs, a table with foreign keys is declared with their actions.
	if sql != kept(want) && (!c.bugs.cacheActs || len(t.foreignKeys) == 0) {
		return nil, foreign("its table %q is not declared as s4ql declares a table of its columns", t.name)
	}
	return t, nil
}

// loadUnique reads the constraints of uniqueness of the table t, whose columns and key are read, from
// the indexes that SQLite made for them. pragma_index_list gives the index made last first.
func (c *conn) loadUnique(t *table) error {
	var names []string
	if err := c.readSchema(`select name, origin from pragma_index_list(?, 'main') where origin in ('pk', 'u') order by seq desc`, func(s *sqlite.Stmt) error {
		if s.ColumnText(1) == "pk" {
			t.uniqueBefore = len(names)
			return nil
		}
		names = append(names, s.ColumnText(0))
		return nil
	}, t.name); err != nil {
		return err
	}
	for _, name := range names {
		var columns []int
		if err := c.readSchema(`select cid from pragma_index_xinfo(?, 'main') where key order by seqno`, func(s *sqlite.Stmt) error {
			position := s.ColumnInt64(0)
			if position < 0 || position >= int64(len(t.columns)) {
				return foreign("the constraint %q of its table %q is on no column", name, t.name)
			}
			columns = append(columns, int(position))
			return nil
		}, name); err != nil {
			return err
		}
		t.unique = append(t.unique, columns)
	}
	return nil
}

// list the tables of the database, in the order of their names as bytes, each without its indexes,
// as [conn.lookUpWithoutIndexes] gives it.
func (c *conn) list() ([]*table, error) { return c.listBy("name collate binary") }

// listCreated lists the tables as [conn.list] does, in the order in which they were created: see [conn.references].
func (c *conn) listCreated() ([]*table, error) { return c.listBy("rowid") }

func (c *conn) listBy(order string) ([]*table, error) {
	var names []string
	if err := c.query("select name from main.sqlite_schema where type = 'table' order by "+order, func(s *sqlite.Stmt) error {
		if name := s.ColumnText(0); !reserved(name) {
			names = append(names, name)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	tables := make([]*table, 0, len(names))
	for _, name := range names {
		t, err := c.lookUpWithoutIndexes(name)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, fmt.Errorf("%w: its table %q is listed and cannot be found", ErrCacheVersion, name)
		}
		tables = append(tables, t)
	}
	return tables, nil
}

// get the row of the table with the given primary key, which [table.checkKey] has accepted, or
// nil if there is none.
func (c *conn) get(t *table, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	return c.getColumns(t, key, nil)
}

// getColumns is [conn.get] with the projection of [IndexScan.Columns].
func (c *conn) getColumns(t *table, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	read := c.readColumns(t, nil, columns, false)
	q := c.text().add("select ")
	t.sortColumns(q, IndexScan{Columns: read}, nil)
	q.add(" from main.").name(t.name).add(" as t where ").keyIs(t)
	s, err := c.prepareText(q)
	if err != nil {
		return nil, err
	}
	var few fewValues
	first := few.take(widthOf(len(t.columns), read))
	args, err := c.boundValues(key)
	n, err := c.run(s, args, err, first)
	if err != nil || n == 0 {
		return nil, err
	}
	row, err := rowOf(first, len(t.columns), read, nil)
	return askedOnly(row, read, columns), err
}

// readColumns gives the columns that the statement of a read asks for, by the index ix or by the primary key for nil, where
// the read asks for columns, as [IndexScan.Columns] says. They are the same for the first sets of columns of the table in a transaction.
// A read with a set after those reads every column of the key of the index, if columns are among them, so that the index
// alone still answers it, or else the whole row, and [askedOnly] leaves out the others. A scan that sorts always asks for
// its columns alone, since its sorter holds each of them against the limit of a statement.
func (c *conn) readColumns(t *table, ix *index, columns []int, sorts bool) []int {
	if sorts || columns == nil || len(columns) == len(t.columns) {
		return columns
	}
	if t.readAt != c.settled {
		t.readSets, t.readAt = t.readSets[:0], c.settled
	}
	if slices.ContainsFunc(t.readSets, func(set []int) bool { return slices.Equal(set, columns) }) {
		return columns
	}
	if len(t.readSets) < c.readSets {
		t.readSets = append(t.readSets, slices.Clone(columns))
		return columns
	}
	if ix == nil {
		return nil
	}
	key := t.scanKey(ix, bugs{})
	var of []int
	for position := range t.columns {
		if slices.ContainsFunc(key, func(k KeyColumn) bool { return k.Position == position }) {
			of = append(of, position)
		}
	}
	if slices.ContainsFunc(columns, func(position int) bool { return !slices.Contains(of, position) }) {
		return nil
	}
	return of
}

// askedOnly takes the values that a read did not ask for from the row, whose statement gave the columns read.
func askedOnly(row []*s4qlpb.Value, read, columns []int) []*s4qlpb.Value {
	if columns == nil || read != nil && len(read) == len(columns) {
		return row
	}
	for position := range row {
		if _, ok := slices.BinarySearch(columns, position); !ok {
			row[position] = nil
		}
	}
	return row
}

// exists reports whether the table has a row with the given primary key, which [table.checkKey]
// has accepted.
func (c *conn) exists(t *table, key []*s4qlpb.Value) (bool, error) {
	n, err := c.countText(c.text().add("select 1 from main.").name(t.name).add(" as t where ").keyIs(t), values(key)...)
	return n > 0, err
}

// Bound of a scan on one column of a key, as SQLite compares the values of the column: Value is the
// smallest value that a lower bound lets through and the largest that an upper bound does, and the
// rows whose value is Value are left out if Open. A Bound without a Value bounds nothing.
type Bound struct {
	Value *s4qlpb.Value
	Open  bool
}

// checkBounds of a scan of the table: a bound with a value is only for a table whose primary key is
// one column, and its value is a valid key of the table, as [table.checkKey] checks it.
func (t *table) checkBounds(limit int, bounds ...Bound) error {
	for _, b := range bounds {
		if b.Value == nil {
			continue
		}
		if err := t.checkKey([]*s4qlpb.Value{b.Value}, limit); err != nil {
			return err
		}
	}
	return nil
}

// scan every row of the table in the order of its primary key, as [conn.scanIndex] reads them.
func (c *conn) scan(ctx context.Context, t *table) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		rows := c.scanIndex(ctx, t, nil, IndexScan{}, nil)
		defer rows.close()
		for {
			row, err := rows.next()
			if err != nil {
				yield(nil, err)
				return
			}
			if row == nil || !yield(row, nil) {
				return
			}
		}
	}
}

// upsert the row into the table: insert it, or replace the row with the same primary key. The
// table has no triggers, so replacing a row runs nothing else. In a table with a
// constraint of uniqueness or a unique index, "insert or replace" would replace the rows that hold the
// unique values of the row too, so there the row with the key is updated in place, and SQLite refuses
// a value that another row holds, with the error of [conn.uniqueError]. A row of a table with a foreign key,
// or that is the parent of one, is updated in place too: SQLite would look for the parents of the row that
// it replaces and of the new one, and for all its children twice. A row of a table with any other index is
// updated in place for its indexes: SQLite would write the entries of the row that it replaces again. existed
// and kept are what [conn.compare] gives for the row, which only a table asks that [conn.updates] reports.
func (c *conn) upsert(t *table, row []*s4qlpb.Value, existed bool, kept []int) error {
	if err := t.checkIndexed(); err != nil {
		return err
	}
	updates, err := c.updates(t)
	if err != nil {
		return err
	}
	if updates && existed {
		return c.update(t, row, kept)
	}
	constrained, err := c.constrained(t)
	if err != nil {
		return err
	}
	if t.hasUnique() || constrained {
		_, err := c.insert(t, row, Conflict{})
		return err
	}
	q := c.text().add("insert or replace into main.").name(t.name).add(" (").allColumns(t).add(") ").source(len(row), c.mayBeTooBig(row))
	return c.execText(q, values(row)...)
}

// updates reports whether [conn.upsert] updates a row that is there in place: in a table with a
// constraint of uniqueness, with an index, or with a foreign key, and in the parent of one.
func (c *conn) updates(t *table) (bool, error) {
	if len(t.indexes) > 0 {
		return true, nil
	}
	return c.constrained(t)
}

// maxKeptSets is the most sets of columns that the updates of a table leave out, each of which makes a statement
// of its own: the columns whose values stay can be any of those of [conn.heldColumns].
const maxKeptSets = 16

// update the row of the table that has the primary key of row, which is there, to row. SQLite checks
// the constraints of uniqueness that hold a column that is not in the primary key, and never the row
// against itself. The columns of the key keep their values, so none of them is set but one that holds a
// zero: 0.0 and -0.0 are one key, and the row can have either sign before. The columns kept, of
// [conn.compare], are not set either: for an update that sets a column, also to the value that it has, SQLite
// deletes the entry of the row in each index that holds the column and inserts it again, and reads the
// parent and the children of the row for each foreign key that does. After [maxKeptSets] sets of them, an update that
// has another sets them all.
func (c *conn) update(t *table, row []*s4qlpb.Value, kept []int) error {
	if len(kept) > 0 && len(kept)+len(t.key) == len(t.columns) {
		// Nothing changes, but only a write has SQLite refuse a row that is larger than it takes, which an added
		// column can have made it, and which a replay could not write.
		kept = nil
	}
	if len(kept) > 0 && !slices.ContainsFunc(t.keptSets, func(set []int) bool { return slices.Equal(set, kept) }) {
		if len(t.keptSets) < maxKeptSets {
			t.keptSets = append(t.keptSets, kept)
		} else {
			kept = nil
		}
	}
	var ranged []int
	if c.mayBeTooBig(row) {
		ranged = t.ranged()
	}
	q := c.text().add("update main.").name(t.name)
	// The parameters are the values of row, without those of kept.
	var args []any
	next := " set "
	for position, column := range t.columns {
		if slices.Contains(kept, position) {
			continue
		}
		args = append(args, row[position])
		if v := row[position]; !t.inKey[position] || v.HasReal() && v.GetReal() == 0 {
			q.add(next).name(column.name).add(" = ?").number(len(args))
			next = ", "
		}
	}
	if next == " set " {
		return nil
	}
	next = " where "
	n := 0
	for position, column := range t.columns {
		if slices.Contains(kept, position) {
			continue
		}
		n++
		if !t.inKey[position] {
			continue
		}
		q.add(next).name(column.name)
		next = " and "
		if slices.Contains(ranged, position) {
			q.add(" between ?").number(n).add(" and ?").number(n)
		} else {
			q.add(" = ?").number(n)
		}
	}
	return c.uniqueError(t, c.execText(q, args...))
}

// compare the row with the one of the table that has its primary key: existed is whether there is one, and kept
// are the columns of [conn.heldColumns] that have in both the same value, with the same sign of a zero.
func (c *conn) compare(t *table, row []*s4qlpb.Value) (existed bool, kept []int, err error) {
	held, err := c.heldColumns(t)
	if err != nil {
		return false, nil, err
	}
	key := t.keyOf(row)
	if len(held) == 0 {
		existed, err := c.exists(t, key)
		return existed, nil, err
	}
	q := c.text().add("select ").columns(t, held).add(" from main.").name(t.name).add(" as t where ").keyIs(t)
	err = c.queryText(q, func(s *sqlite.Stmt) error {
		existed = true
		old, err := readValues(s, 0, len(held))
		if err != nil {
			return err
		}
		for i, position := range held {
			a, b := old[i], row[position]
			// (With columnKept, the planted bug.)
			if proto.Equal(a, b) && math.Signbit(a.GetReal()) == math.Signbit(b.GetReal()) || c.bugs.columnKept && i == 0 {
				kept = append(kept, position)
			}
		}
		return nil
	}, values(key)...)
	return existed, kept, err
}

// heldColumns are the columns of the table t outside its primary key that an index of it holds, or a foreign key
// of it or to it. It finds them once for t, which the connection forgets when the schema changes.
func (c *conn) heldColumns(t *table) ([]int, error) {
	if t.heldKnown {
		return t.heldColumns, nil
	}
	if err := t.checkIndexed(); err != nil {
		return nil, err
	}
	references, err := c.references(t)
	if err != nil {
		return nil, err
	}
	var positions []int
	for _, ix := range t.indexes {
		for _, column := range ix.columns {
			positions = append(positions, column.Position)
		}
	}
	for _, k := range t.foreignKeys {
		positions = append(positions, k.columns...)
	}
	for _, r := range references {
		positions = append(positions, r.columns...)
	}
	slices.Sort(positions)
	positions = slices.DeleteFunc(slices.Compact(positions), func(position int) bool { return t.inKey[position] })
	t.heldColumns, t.heldKnown = positions, true
	return positions, nil
}

// insert the row into the table, and report whether it did, which it does not where on has it do
// nothing. It fails as [conn.uniqueError] says for a row that has the unique values of another where
// on does not cover them. SQLite checks the constraints of the table in its own order, the target of
// on before all others, and gives "string or blob too big" for a row that it cannot hold where it
// comes to the primary key in that order, since it builds the record of the row there. It fails as
// [table.checkIndexed] does.
func (c *conn) insert(t *table, row []*s4qlpb.Value, on Conflict) (bool, error) {
	if err := t.checkIndexed(); err != nil {
		return false, err
	}
	big := c.mayBeTooBig(row)
	q := c.text().add("insert into main.").name(t.name).add(" (").allColumns(t).add(") ").source(len(row), big)
	// "on conflict do nothing" skips the row only for a constraint of uniqueness, and a NULL in a column
	// that is declared "not null" still fails, where "insert or ignore" would skip that row too.
	switch {
	case on.Any:
		q.add(" on conflict do nothing")
	case len(on.Target) > 0:
		q.add(" on conflict (").columns(t, on.Target).add(") do nothing")
	}
	if !big {
		n, err := c.countText(q.add(" returning 1"), values(row)...)
		return n > 0, c.uniqueError(t, err)
	}
	// With RETURNING, SQLite keeps the row of a SELECT in a record of its own first, which is longer than
	// that of the table where a real holds an integer, and so refuses some rows that the table takes.
	if err := c.execText(q, values(row)...); err != nil {
		return false, c.uniqueError(t, err)
	}
	n, err := c.count("select 1 where changes() > 0")
	return n > 0, err
}

// uniqueError is err of a write to the table t as a [*UniqueError] if SQLite refused the write for a
// constraint of uniqueness, and as it is otherwise. SQLite undoes the statement alone, so the
// transaction goes on after it.
func (c *conn) uniqueError(t *table, err error) error {
	// SQLITE_CONSTRAINT_PRIMARYKEY for the columns of the primary key, and SQLITE_CONSTRAINT_UNIQUE for
	// those of another constraint of uniqueness or of a unique index.
	const codePrimaryKey, codeUnique sqlite.ResultCode = 1555, 2067
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != codeUnique && sqliteErr.Code != codePrimaryKey {
		return err
	}
	return &UniqueError{PrimaryKey: sqliteErr.Code == codePrimaryKey, Message: sqliteErr.Message}
}

// hasUnique reports whether the table has a constraint of uniqueness beside its primary key, or a
// unique index. It takes a table whose indexes are read.
func (t *table) hasUnique() bool {
	return slices.ContainsFunc(t.indexes, func(ix *index) bool { return ix.unique })
}

// delete the row of the table with the given primary key, and report whether there was one. It
// fails as [table.checkIndexed] does.
func (c *conn) delete(t *table, key []*s4qlpb.Value) (bool, error) {
	if err := t.checkIndexed(); err != nil {
		return false, err
	}
	n, err := c.countText(c.text().add("delete from main.").name(t.name).add(" as t where ").keyIs(t).add(" returning 1"), values(key)...)
	return n > 0, err
}

// create the table in the cache.
//
// It fails with an error that wraps [ErrInvalid] and [ErrTooLongForCache] for a table whose
// statement is longer than the length limit as SQLite keeps it in its schema, without "main.", since
// a connection under the limit cannot read a schema that holds a longer text.
func (c *conn) create(t *table) error {
	sql, err := t.createSQL(c.bugs.cacheActs)
	if err != nil {
		return err
	}
	if kept := len(sql) - len("main."); kept > c.limit {
		return fmt.Errorf("%w: %w: a table whose statement in the cache is %v bytes, where the limit is %v", ErrInvalid, ErrTooLongForCache, kept, c.limit)
	}
	if err := c.changeSchema(sql); err != nil || len(t.foreignKeys) == 0 {
		return err
	}
	return c.recordForeignKeys(t)
}

// drop the table from the cache, with its rows and the record of its foreign keys.
func (c *conn) drop(t *table) error {
	if len(t.foreignKeys) > 0 {
		if err := c.recordForeignKeys(&table{name: t.name}); err != nil {
			return err
		}
	}
	return c.changeSchema(fmt.Sprint("drop table main.", quote(t.name)))
}

// changeSchema with the statement sql, under SQLite's largest length limit. SQLite formats the
// statements with which it changes its schema under the limit, and they hold the name of the table
// and, for a create, the statement, so it refuses as too big a table whose statement is a little
// shorter than the limit. A statement that changes the schema is not kept, and those at rest are
// prepared again.
func (c *conn) changeSchema(sql string) error {
	c.forget()
	if err := c.c.SetLengthLimit(maxLength); err != nil {
		return err
	}
	err := c.c.Exec(sql)
	if err := errors.Join(err, c.c.SetLengthLimit(c.limit)); err != nil {
		return err
	}
	c.forget()
	return nil
}

// isSQLite reports whether err is an error from SQLite.
func isSQLite(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr)
}
