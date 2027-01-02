// Package s4ql is a SQL database whose data is in S3, or in an object store that is compatible with
// it, used through [database/sql]. The name is short for "simple storage service + structured query
// language".
//
// [Open] gives a [database/sql.DB] for one database, which is a key prefix in a bucket:
//
//	db, err := s4ql.Open(ctx, s4ql.Options{Bucket: "bucket", Prefix: "app", CacheDir: "/var/lib/app/cache"})
//	if err != nil {
//		return err
//	}
//	defer db.Close()
//	if err := db.PingContext(ctx); err != nil {
//		return err
//	}
//	_, err = db.ExecContext(ctx, "create table t1 (v1 int primary key) strict, without rowid")
//
// The package has no API of its own next to database/sql: it holds the [Options], the errors, [Open],
// and [Register].
//
// # Instances and the lease
//
// Each [database/sql.DB] from this package is one instance of the database, with a local cache of
// its own. An instance reads and writes only while it holds the lease of the database, which one
// instance at a time holds. [Open] does not wait for the lease, and fails only on local problems.
// [database/sql.DB.PingContext] waits until the instance serves, or until its context ends;
// [database/sql.DB.Ping] has no context, and waits without an end. Until the instance serves, and
// whenever it has lost the lease, a statement fails at once with an error that matches
// [ErrNotServing], and the instance keeps trying to get the lease. An instance that starts while
// another one holds the lease is a spare, which is a normal state: it serves when the other one has
// closed, or when the lease of the other one has run out.
//
// [database/sql.DB.Close] closes the instance and releases the lease, within
// [Options.CloseTimeout], so that the next instance serves without waiting. If the process ends
// without it, or the release fails, the lease runs out by itself, as after a crash, and the next
// instance waits for that. That is correct, only slower. An instance that is not closed keeps the
// lease for as long as its process runs.
//
// An instance stops for good when its cache or a temporary file of it fails, when the log in the
// object store does not hold what its cache has, or when it meets a manifest or a log there that it
// cannot read. Every statement that reaches the instance, every ping, and the commit and the
// roll back of every transaction, also of one that was open at the stop, then fail with an error
// that matches [ErrStopped] and carries the cause. So do rows whose read ends after the stop, also
// when every row was read, and the close of rows and of a statement: [database/sql.Rows.Err],
// [database/sql.Row.Scan], [database/sql.Rows.Close] after a loop that stopped early, and
// [database/sql.Stmt.Close] of a statement prepared on a [database/sql.Conn], or on a
// [database/sql.Tx] before its end, give it; database/sql drops the error of the close of other
// statements, such as those of the [database/sql.DB]. So do preparing a statement and opening a
// connection, which database/sql does for [database/sql.DB.Conn] and for a statement of the
// [database/sql.DB] when it has no idle connection. The close of a connection and of the
// [database/sql.DB] do not fail for the stop, nor for the roll back that the close of a connection
// makes. A statement that committed before the stop is still reported as committed: its
// [database/sql.DB.Exec] or [database/sql.Tx.Commit] returns nil, and the rows of a statement with
// RETURNING outside a transaction remain readable through an unrelated stop. A failure in reading
// a temporary file that holds these rows ends them with an error and leaves the commit intact. What
// the text of a statement and its arguments alone decide, a syntax error, "not supported", or the
// wrong number of arguments, is answered as before. Nothing brings the instance back: the application closes the
// [database/sql.DB] and opens the database again.
//
// # Statements
//
// The SQL is a strict subset of SQLite's, and what a statement returns is what SQLite returns for
// it. Each statement is a transaction of its own, which is committed when the statement returns
// without an error, unless it runs in a transaction that spans statements: see Transactions below. A
// statement is bounded by the context that it is given, and so is its commit.
// [database/sql.DB.PrepareContext] checks the text of the statement, and neither the tables that it
// names nor whether the instance serves.
//
// A text of several statements, separated by semicolons, runs through [database/sql.DB.ExecContext]
// as the statements would one after another, as mattn/go-sqlite3 runs it: each takes as many of the
// arguments as it has parameters, in order, or of arguments by name those of its parameters, and is a
// transaction of its own, or a statement of the transaction that the text runs in. Nothing is wrapped around them: a statement that fails ends
// the call with its error, those before it stay, and none after it runs. The result is SQLite's
// count of changes after the last statement that ran, also where mattn/go-sqlite3 gives another
// count: after a text that ends in an empty statement, such as a comment after the last semicolon,
// and after a last statement with RETURNING. More arguments than the statements have parameters are
// refused before any statement runs, if every statement is one that s4ql supports, and fewer at the
// statement that lacks them. An argument of a Go type that s4ql does not support runs no statement,
// and its error names it by its name or, without one, by its number in the call; an argument whose value a
// statement refuses fails that statement, and its error names it by the name of its parameter or, without one,
// by its number among the arguments of the statement.
// Query, QueryRow, and Prepare take a text of one statement. A space after a semicolon or at the
// end of the text that Go's strings.TrimSpace removes and SQLite does not read as a space, such as
// a no-break space, is not supported, because mattn/go-sqlite3 and SQLite read such a text
// differently.
//
// A parameter is a plain ?, a number such as ?1, or a name such as :v1, @v1, or $v1, of ASCII letters,
// digits, and _. Every parameter of a statement is of one of these kinds; a mix, also of :v1 and @v2, is not
// supported. An argument is given by position, or for a named parameter with [database/sql.Named]:
//
//	_, err = db.ExecContext(ctx, "insert into t1 (v1) values (?)", 1)
//	_, err = db.ExecContext(ctx, "insert into t1 (v1, v2) values (?2, ?1)", "a", 1)
//	_, err = db.ExecContext(ctx, "update t1 set v2 = :v2 where v1 = :v1", sql.Named("v1", 1), sql.Named("v2", "b"))
//
// A number or a name can stand in several places, which all have the value of its one argument. By position,
// the arguments are those of SQLite's numbers: a ? and a name that is not in the statement before it are the
// next one in the order of the text, and ?3 is the third, so that ?1 and ?3 take three arguments. The arguments
// of a statement are all by position or all by name, and a name is that of the parameter without its first
// character, in the same case. database/sql takes no name of an argument that does not begin with a letter, so
// a statement with a parameter such as :_v1 or $1 takes its arguments by position.
//
// An argument is, after database/sql's conversion, which also takes the value of a
// [database/sql/driver.Valuer]: a Go integer that fits a signed 64-bit integer, a float64 or a
// float32 that is a finite number, a string of valid UTF-8 without the character NUL, a []byte that
// is not nil, which can be empty, or nil for NULL. database/sql gives nil for a nil pointer and for a
// [database/sql.NullString] or another value of [database/sql.Null] that is not valid. A []byte
// that is nil is not supported: it does not say whether it means NULL or the empty blob. A statement
// is given exactly one argument for each parameter. Another number fails with an error that
// says both numbers, and a name that no parameter has, that two arguments have, or that no argument has with
// one that says the name. Neither is SQLite's error: SQLite would take a missing argument for NULL.
// An argument of another type or value, such as a bool or a time.Time, is not supported. The text of
// a statement is judged before its arguments, and both before the instance, so a syntax error is
// SQLite's whatever the arguments are, and an error of the arguments does not depend on whether the
// instance serves. A statement with an error of its text or of its arguments does not run.
//
// A column is of the type INT, INTEGER, REAL, TEXT, or BLOB, and a value must have its type: an
// integer for INT and INTEGER, a real for REAL, text for TEXT, and a blob for BLOB. A value of another
// type is not supported, also where SQLite would convert it, such as the integer 1 for a REAL
// column; that is known only when the statement runs and finds its table. A column that is not of
// the primary key and is not declared NOT NULL takes NULL, in a column of any type, and gets NULL when
// an insert leaves it out and it has no default. NULL in any other column fails with SQLite's error. A
// query gives an int64, a float64, a string, or a []byte, which is the application's own, or nil for
// NULL, which scans into a value of [database/sql.Null], a pointer, or an any. A REAL column holds no
// -0.0: a write of it, which SQLite stores, fails with an error that matches [ErrNegativeZero]. A
// computed value can be -0.0, and is given with its sign, except where the order of the rows would
// decide between 0.0 and -0.0, which fails with an error that matches [ErrOpenZero].
//
// [database/sql.Result.RowsAffected] is SQLite's count of changes on the connection: an insert, an
// update, and a delete set it, an update and a delete to every row that they find, also one whose
// values an update does not change. A CREATE TABLE, an ALTER TABLE, a DROP TABLE, a CREATE INDEX, a
// DROP INDEX, and a query that is run with Exec set none, and give the count of the statement before
// them on the same connection. database/sql takes any connection of its pool for a statement, so the
// count of such a statement means something only on a [database/sql.Conn].
//
// [database/sql.Result.LastInsertId] is not supported, because no table has a rowid, and fails with
// an error that matches [ErrNotSupported]. That error says nothing about the statement, which has
// run. INSERT with RETURNING gives the key of the new row:
//
//	var id string
//	err := db.QueryRowContext(ctx, "insert into t (v) values (?) returning id", v).Scan(&id)
//
// One write runs at a time, and a second one waits for the first. Reads run in parallel, each on
// one consistent state of the database, and the pool of database/sql sets how many run at once:
// each connection of the pool runs one read at a time. [database/sql.DB.SetMaxOpenConns] therefore
// bounds the reads that run at once, and a further statement then waits for a connection, until one
// is free or its context ends: also one that writes, because the bound is on every statement.
// [Open] sets a bound from the limit of open files of the process, as it says, and the application
// can change it. The pool of a database of [Register] has no bound until the application sets one.
//
// A connection opens a connection to the cache of its own for its first read, with two open files,
// the cache and its write-ahead log, and closes it when database/sql closes the connection, so the
// other settings of the pool, such as [database/sql.DB.SetMaxIdleConns] and
// [database/sql.DB.SetConnMaxIdleTime], decide how long it is kept. The close gives back the file of
// the write-ahead log, but not the file of the cache: SQLite keeps that open while another
// connection to the cache holds a lock on it, which the instance's own connection for writes always
// does, and reuses it for the next connection that opens. So the open files of the cache stay at
// the most connections that have read at once, plus the one of the connection for writes, until the
// database is closed, which closes them all. A process that has no file descriptor left for it has
// a cache that cannot be opened, which stops the instance as any failure of the cache does. The
// bound that [Open] sets keeps the readers of one instance to half of the file descriptors of the
// process.
//
// The read of a query runs until its [database/sql.Rows] are read to the end or closed, so rows
// that are neither hold their connection and its read, until the context of their query ends or
// the database is closed. A connection runs one read at a time: on a [database/sql.Conn], a
// statement that reads while the rows of an earlier query of that connection are open is not
// supported, and fails at once with an error that matches [ErrNotSupported]. A statement that
// changes the database runs there all the same. database/sql closes the rows of a query whose
// context has ended by itself, some time after, so the next statement on that connection is sure
// to find them closed only after [database/sql.Rows.Close].
//
// # Transactions
//
// [database/sql.DB.BeginTx] begins a transaction that spans statements. [database/sql.Tx.Commit]
// commits all of its changes at once, and [database/sql.Tx.Rollback] keeps none of them:
//
//	tx, err := db.BeginTx(ctx, nil)
//	if err != nil {
//		return err
//	}
//	defer tx.Rollback()
//	if _, err := tx.ExecContext(ctx, "insert into t1 (v1) values (?)", 1); err != nil {
//		return err
//	}
//	if _, err := tx.ExecContext(ctx, "insert into t1 (v1) values (?)", 2); err != nil {
//		return err
//	}
//	return tx.Commit()
//
// A transaction is the one writer of the instance from BeginTx on, as with SQLite's BEGIN IMMEDIATE.
// BeginTx waits while another transaction writes, until that one ends or the context of BeginTx
// ends. While a transaction is open, every other write of the instance waits for it, also a
// statement of its own, and reads outside it go on and do not see its changes. So keep a transaction
// short, and give BeginTx a context that ends. A goroutine that has a transaction open and writes
// through the [database/sql.DB] instead of the [database/sql.Tx] waits for itself, until the context
// of that write ends.
//
// A statement in a transaction sees the newest state that is committed and the changes of the
// transaction. A statement that fails changes nothing, and the transaction stays open with the
// changes of the statements before it, as in SQLite. CREATE TABLE and DROP TABLE are part of the
// transaction. A transaction that changes nothing writes nothing to the object store. The context
// given to BeginTx bounds the commit, and database/sql rolls the transaction back when that context
// ends.
//
// A transaction with [database/sql.TxOptions.ReadOnly] set reads the state of its beginning,
// whatever commits meanwhile, and holds up no one, so it is the way to read one consistent state
// with several queries. A statement in it that would write fails with SQLite's error "attempt to
// write a readonly database". Both kinds accept the isolation levels [database/sql.LevelDefault] and
// [database/sql.LevelSerializable], which is what they give. Every other level is not supported.
//
// A transaction runs on one connection, which runs one statement at a time. While the rows of a
// query of the transaction are open, a further statement in it is not supported, and fails at once
// with an error that matches [ErrNotSupported]: close the rows first. For now, this rules out a write
// inside a loop over the rows of a query. On a [database/sql.Conn] with a transaction open, the
// statements of the Conn run in the transaction, and a second BeginTx fails. BEGIN, COMMIT,
// ROLLBACK, SAVEPOINT, and RELEASE as SQL text are not supported.
//
// A commit fails with an error that matches [ErrNotServing] or [ErrStopped] if the instance lost its
// lease or stopped while the transaction was open, with one that matches [ErrOutcomeUnknown] if its
// context ended before the instance knew whether the commit was applied, and with one that matches
// [ErrTooLarge] if the changes are more than the object store takes in one write. Every error of a
// commit but one that matches ErrOutcomeUnknown means that nothing is committed. A roll back returns
// nil also on an instance that has lost its lease, where nothing is committed. The commit of a
// read-only transaction returns nil, unless the instance has stopped.
//
// An instance that has lost its lease ends a write transaction that is open and not committing, so
// that it can take the lease back without waiting for the application: every later statement of
// that transaction that reaches the instance, and its commit, fail with an error that matches
// [ErrNotServing], and its roll back returns nil, as long as the instance has not stopped. The rows
// of a query of the transaction that are open then end at their next row.
//
// # Errors
//
// The error of the driver for a statement is one of these:
//
//   - SQLite's error, as an [*Error], with SQLite's result code, extended result code, and message.
//   - An error that matches [ErrNotSupported], for SQL that s4ql does not support and that is not a
//     syntax error in SQLite, also where SQLite would give an error of its own for it.
//     It carries no result code, and its message starts with "s4ql: not supported: ".
//   - An error that matches [ErrEvaluation], and at most one of [ErrOverflow], [ErrDivisionByZero],
//     [ErrNotFinite], [ErrSubqueryRows], [ErrNegativeZero], or [ErrOpenZero], for a value that SQLite
//     gives or stores and s4ql refuses: an integer overflow, a division by zero, a real result that is not
//     finite, a scalar subquery that finds more than one row, -0.0 in a REAL column, a zero whose sign the
//     order of the rows decides, a function of date and time, such as strftime, date,
//     or current_timestamp, at a time outside the range of SQLite's date and time functions,
//     randomblob of a length that is NULL or below 1, a cast to text or a char that gives no valid
//     text, or JSON that -> or ->> does not take (the last four match no kind). It carries no
//     result code either.
//   - An error that matches [ErrNotServing], [ErrOutcomeUnknown], or [ErrStopped], for the state of
//     the instance.
//   - An error that matches [ErrTooLarge], for a commit that is larger than the object store takes.
//   - Another error, whose message starts with "s4ql: ", such as one that wraps the error of a
//     context that ended: [context.Canceled] or [context.DeadlineExceeded], as the context's Err
//     gives them. It never wraps the cause that the context was ended with, such as the error of
//     another goroutine that errgroup.WithContext ends it with.
//
// Every one of them but one that matches [ErrOutcomeUnknown] means that the statement is not
// committed. The driver never returns [database/sql/driver.ErrBadConn], so database/sql never runs a
// statement a second time by itself.
//
// database/sql has errors of its own, which say nothing about a commit: the error of a context that
// has ended before the statement starts, as it is, that of a database that is closed, and
// [database/sql.ErrNoRows] from [database/sql.Row.Scan], also for a statement that is no query and
// is committed.
//
// An insert, an update, or a delete with RETURNING outside a transaction is committed before its
// first row is given: once [database/sql.DB.QueryContext] of it has returned without an error, the
// statement is committed. An error from its rows after that, from [database/sql.Rows.Err] or
// [database/sql.Row.Scan], says nothing about the commit. database/sql closes the rows of a context
// that has ended by itself, also after the commit, and its rows then give the error of the context.
package s4ql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/hostopen"
	"maragu.dev/s4ql/internal/store/s3store"
)

// Options of a database, for [Open] and [Register]. The zero value of an option that is not
// required means its default.
type Options struct {
	// Bucket that holds the database. It is required.
	Bucket string

	// Prefix of the keys of the database in the bucket. Each prefix is a database of its own, so one
	// bucket can hold many. An empty prefix means that the keys have none.
	Prefix string

	// Endpoint of the object store, an http or https URL such as https://t3.storage.dev for Tigris.
	// If it is empty, it comes from the environment variable AWS_ENDPOINT_URL_S3 or the shared AWS
	// configuration, and is otherwise Amazon S3 in the region.
	//
	// The cache records the endpoint as this option gives it, with the bucket and the prefix, as the
	// database that it belongs to: see [Open]. Another text for the same store, such as an empty
	// option in place of the URL, or a URL with a slash at its end, is therefore another database to
	// the cache, and needs another cache directory. A change of the environment or of the shared AWS
	// configuration is not seen.
	Endpoint string

	// Region of the bucket, such as eu-north-1, or auto for Tigris. If it is empty, it comes from
	// the environment variable AWS_REGION or the shared AWS configuration, and one of them must
	// give it.
	Region string

	// AccessKeyID and SecretAccessKey are the credentials for the object store. If both are empty,
	// they come from the default chain of the AWS SDK: the environment variables AWS_ACCESS_KEY_ID
	// and AWS_SECRET_ACCESS_KEY, the shared AWS configuration, or the role of the machine.
	AccessKeyID     string
	SecretAccessKey string

	// PathStyle puts the bucket into the path of each request instead of into the host name, which
	// some object stores need.
	PathStyle bool

	// CacheDir is the directory of the local cache of the database, which is created if it does not
	// exist. It is required. A cache directory belongs to one database, and is for one instance at a
	// time: see [Open]. The cache is kept when the instance closes, and the next instance on the
	// directory catches it up from where it stands. A cache that is lost is built again from the
	// object store.
	CacheDir string

	// SpoolLimit bounds the combined bytes of a statement and its subqueries in SQLite
	// sorter files, transient tables and indexes, spools for reads and RETURNING, and the
	// different values that count(distinct x) holds for a group.
	// Spools count encoded rows, sort keys, and row numbers before SQLite page overhead.
	// The other files count their live sizes. Transaction key tables, recovery
	// journals, and replay are exempt.
	// Zero selects the default of 1 GiB.
	// Each encoded row must also fit in a SQLite record. Exceeding either
	// limit fails the statement with [ErrSpoolLimit].
	SpoolLimit int64

	// CatchUpSpoolLimit bounds the bytes of the log that an instance keeps in a file in CacheDir
	// while it brings its cache up to date, when it opens and when it takes the lease from another
	// instance. What does not fit is downloaded a second time. The file shares the disk with the
	// cache: an instance that stops because the disk is full while it catches up may get by with a
	// smaller limit, and a limit of 1 keeps nothing. Zero selects the default of 256 MiB.
	CatchUpSpoolLimit int64

	// SnapshotCommits is the least number of commits between two snapshots of the database. The instance that
	// holds the lease writes them to the object store in the background, beside the log, which stays whole.
	// A mebibyte of the log counts as one commit, and after a snapshot of more mebibytes than SnapshotCommits
	// the next one waits for as many. Zero, the default, and a negative number write none. Nothing deletes a
	// snapshot. An instance with an empty cache starts from the newest snapshot, whatever its own options say,
	// and applies only the commits after it. If it cannot use the snapshot, it logs the event
	// snapshot_unusable and applies the whole log. While it loads the snapshot, its cache takes about twice the
	// size of the database on disk.
	//
	// While a snapshot is written, the write-ahead log of the cache grows with each commit. An instance gives up a
	// snapshot when that file is larger than the database, and than 64 MiB, or when its uploads keep failing. It then logs the event snapshot with the outcome given_up at the level Warn, and tries again after
	// another tenth of SnapshotCommits. Commits and reads go on.
	SnapshotCommits int

	// CloseTimeout is how long [database/sql.DB.Close] waits for the instance to close and to
	// release the lease. The default is 10 seconds.
	CloseTimeout time.Duration

	// Logger of the events of the instance. The default discards them. A healthy instance logs
	// nothing above the level Debug while it serves, and its start and its close at Info. The SQL
	// text of a statement is logged at Debug only.
	Logger *slog.Logger

	// TracerProvider of the spans of the instance, under the instrumentation scope maragu.dev/s4ql.
	// Each request to the object store is a client span, a child of the span that the context of
	// the call that sends it carries, if any. The events of Logger are logged with a context that
	// carries the span of their unit of work, where it has one. No trace context goes to the object
	// store. The default is no tracing; the global provider of OpenTelemetry is never used.
	TracerProvider trace.TracerProvider
}

// Open the database of the options, and give a [database/sql.DB] for it, which is one instance of
// the database.
//
// It fails only on local problems: options that make no sense, and a cache that cannot be opened.
// The context bounds only that local work. Open does not contact the object store and does not
// wait for the lease: [database/sql.DB.PingContext] waits until the instance serves.
//
// The pool of the [database/sql.DB] has a bound, which [database/sql.DB.SetMaxOpenConns] sets: a
// quarter of the soft limit of open files of the process, RLIMIT_NOFILE, as Open reads it, and at
// least 1. A later change of the limit does not change the bound. Each connection of the pool has a
// reader, a connection to the cache, which holds up to two file descriptors, for the cache and its
// write-ahead log, so the readers of the instance use at most half of the descriptors of the
// process, and the rest are for the application and the other files of the instance. The bound is
// for each instance: an application that opens several instances in one process lowers the bound
// of each, so that their readers together keep to half. Go raises the soft limit of a process when
// it starts, on most systems to the hard limit, so it is what the process can use unless the
// application lowers it. A process whose limit is unlimited or cannot be read, and one on a
// platform without the limit, such as Windows, gets no bound, as database/sql gives none by
// default. The application can change the bound with SetMaxOpenConns, as on any
// [database/sql.DB], and then makes sure itself that the process has the descriptors for it: a
// reader that cannot be opened stops the instance.
//
// A cache directory belongs to one database: the endpoint, the bucket, and the prefix of the
// options, as they are given, and with nothing else of the options. A new cache records them, and
// Open fails for a cache that records another database, also while an instance of that database
// runs on it. The error names both databases and starts with "s4ql: open the cache: the cache
// belongs to another database: ". Nothing rebuilds or takes over such a cache: give each database
// a cache directory of its own, or, if the database has moved, delete the files of the cache, which
// the next instance builds again from the object store. Of two instances of two databases that
// open one new cache directory at once, one opens and the other fails so.
//
// A cache directory is for one instance at a time. A second instance of the same database on the
// same cache directory is a spare, as any second instance is, and serves from the same cache when
// it gets the lease.
func Open(ctx context.Context, options Options) (*sql.DB, error) {
	return (&opener{connect: options.connector}).openDB(ctx)
}

// maxOpenConns is the bound of the pool of a process whose limit of open files is limit, if it has
// one: a quarter of the limit, at least 1, and at most the largest int. A process without a limit
// gets 0, which is no bound to [database/sql.DB.SetMaxOpenConns]. A reader holds up to two file
// descriptors, and the readers get half of the limit.
func maxOpenConns(limit uint64, limited bool) int {
	if !limited {
		return 0
	}
	return int(min(max(limit/4, 1), math.MaxInt))
}

// Register a driver for database/sql under the name, which opens the database of the options. It is
// for code that needs [database/sql.Open] with the name of a driver, such as a migration tool;
// other code uses [Open]. The package registers no driver by itself.
//
// Each call of [database/sql.Open] with the name opens one instance of the database, as [Open]
// does, and fails on the same local problems. Its data source name must be empty, because the
// options name the database.
//
// The pool of a [database/sql.DB] of [database/sql.Open] has no bound, because database/sql makes
// the DB, and the driver never sees it. The application sets one with
// [database/sql.DB.SetMaxOpenConns], such as the bound that [Open] sets: each connection of the pool
// holds up to two file descriptors, and without a bound a burst of queries can use up those of the
// process, which stops the instance.
//
// Register panics if a driver is registered under the name already, as [database/sql.Register]
// does.
func Register(name string, options Options) {
	sql.Register(name, &opener{connect: options.connector})
}

// init sets the function of [hostopen.Open]: [Open] on a host that its caller gives, for tests.
func init() {
	hostopen.Set(func(ctx context.Context, h host.Host, options any) (*sql.DB, error) {
		o, ok := options.(Options)
		if !ok {
			return nil, fmt.Errorf("s4ql: open: options of type %T", options)
		}
		return (&opener{connect: func(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error) {
			return o.connectorOn(ctx, h, d, maxOpen)
		}}).openDB(ctx)
	})
}

// connector of a new instance of the database of the options, on the production host and on S3,
// for the driver d, whose pool has the bound maxOpen.
func (o Options) connector(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error) {
	return o.connectorOn(ctx, host.New(), d, maxOpen)
}

// connectorOn is [Options.connector] on the host h.
func (o Options) connectorOn(ctx context.Context, h host.Host, d driver.Driver, maxOpen int) (*connector, error) {
	if o.Bucket == "" {
		return nil, errors.New("s4ql: open: the options name no bucket")
	}
	s, err := s3store.New(ctx, s3store.Options{
		Bucket:          o.Bucket,
		Endpoint:        o.Endpoint,
		Region:          o.Region,
		AccessKeyID:     o.AccessKeyID,
		SecretAccessKey: o.SecretAccessKey,
		PathStyle:       o.PathStyle,
		Logger:          o.Logger,
		Tracer:          o.tracer(),
	})
	if err != nil {
		return nil, fmt.Errorf("s4ql: open: %w", err)
	}
	return ownedConnector(ctx, h, s, o, core.Options{}, d, maxOpen)
}

// tracer of the instance of the options: that of the scope of s4ql on the tracer provider of the
// options, or one that traces nothing without a provider.
func (o Options) tracer() trace.Tracer {
	provider := o.TracerProvider
	if provider == nil {
		provider = noop.NewTracerProvider()
	}
	return provider.Tracer("maragu.dev/s4ql")
}

// identity of the database of the options, which the cache records: an s3 URL of the bucket and the
// prefix, followed by " at " and the endpoint if the options give one. The bucket and each segment
// of the prefix are escaped as segments of a path, which escapes the slash, the space, and the
// question mark, so that two databases never give one identity.
func (o Options) identity() string {
	segments := strings.Split(o.Prefix, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	identity := "s3://" + url.PathEscape(o.Bucket) + "/" + strings.Join(segments, "/")
	if o.Endpoint != "" {
		identity += " at " + o.Endpoint
	}
	return identity
}

// opener is the [driver.Driver] of this package: it opens an instance with connect for each
// connector that it is asked for.
type opener struct {
	// connect gives the connector of a new instance, for the driver d, whose pool has the bound
	// maxOpen, 0 for none.
	connect func(ctx context.Context, d driver.Driver, maxOpen int) (*connector, error)
}

var _ driver.DriverContext = (*opener)(nil)

// openDB opens a new instance, as [Open] does, and gives the [sql.DB] of it, whose pool has the
// bound of [maxOpenConns] for the limit of open files of the process.
func (d *opener) openDB(ctx context.Context) (*sql.DB, error) {
	maxOpen := maxOpenConns(fileLimit())
	c, err := d.connect(ctx, d, maxOpen)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(maxOpen)
	return db, nil
}

// Open is not how database/sql opens a connection of this driver: it asks for a connector, because
// the driver is a [driver.DriverContext]. A connection alone would be an instance of its own.
func (d *opener) Open(string) (driver.Conn, error) {
	return nil, errors.New("s4ql: the driver opens a database through its connector, as sql.Open does, and not a single connection")
}

// OpenConnector of a new instance, whose pool has no bound: database/sql makes the [sql.DB] of
// it, which the driver never sees. The data source name must be empty.
func (d *opener) OpenConnector(name string) (driver.Connector, error) {
	if name != "" {
		return nil, errors.New("s4ql: open: the data source name must be empty, because the options given to Register name the database")
	}
	// database/sql gives no context here.
	c, err := d.connect(context.Background(), d, 0)
	if err != nil {
		return nil, err
	}
	return c, nil
}
