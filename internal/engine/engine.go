// Package engine is the SQL engine of s4ql: it runs a statement on a database of the storage core,
// with SQLite's results and SQLite's errors.
//
// A statement goes through three stages, each of which a test can call on its own:
//
//  1. [stmt.Check] reads the text into a typed statement, or gives SQLite's syntax error, "not
//     supported", or no statement.
//  2. [NewPlan] turns the statement into a [Plan]: plain data, which [Format] prints.
//  3. The engine runs the plan in a transaction of the core: it builds a tree of operators from the
//     plan, which look the names up in the transaction and give SQLite's errors about them, and
//     runs the tree. Each operator hands its rows to the one above it through a push-style
//     iterator.
//
// A statement is its own transaction, unless a transaction that spans statements is open on its
// connection. A statement of its own that changes the database runs in a write transaction, which is
// annotated with the statement's text and committed, and rolled back on any failure; a query runs in
// a read transaction, which ends when its rows are read to the end or closed.
//
// A transaction that spans statements begins with [Conn.Begin], which takes the place of the
// single writer as SQLite's `begin immediate` does, or with [Conn.BeginReadOnly], a read transaction
// that waits for nothing, and ends with [Conn.Commit] or [Conn.Rollback]; see tx.go. A statement
// that fails in it has no effect, and the transaction stays open, as in SQLite.
//
// A statement runs on a [Conn], a connection of the engine: it runs one statement at a time, and
// it owns one reader of the storage core, on which its read transactions run. So the connections
// that are open are the queries that can run at once, and nothing in the engine or in the core
// limits their number.
//
// An error of a statement is one of these:
//
//   - SQLite's error, as a [*sqlerr.Error], with SQLite's result code, extended result code, and
//     message: a syntax error, an error about the tables, the columns, or a primary key, or a text
//     or a blob that is too long.
//   - "Not supported", as a [*stmt.NotSupportedError] that matches [stmt.ErrNotSupported], or, for
//     an argument that no column holds and for a value of another type than its column, also one
//     that a condition compares with a column, an error that matches stmt.ErrNotSupported.
//   - [ErrNoStatement], for a text that holds no statement.
//   - An error that matches [ErrArguments], for arguments that are not one for each parameter of the
//     statement, by position or by name.
//   - [ErrRowsOpen], [ErrTxOpen], [ErrNoTx], or [ErrTxDone], for what the state of the transaction
//     of the connection does not allow, and an error that matches [ErrTooLarge] for a commit that
//     the store cannot take.
//   - An error of the storage core, which matches its sentinel in package core with [errors.Is], or
//     an error of the context.
//   - An internal error, which matches [ErrInternal]: a fault of s4ql.
//
// The engine logs one event for each statement through log/slog; see eventStatement in
// telemetry.go.
package engine

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Options of an [Engine]. The zero value of each option means its default.
type Options struct {
	// Logger of the events of the engine: one for each statement. The default discards them.
	Logger *slog.Logger
	// Tracer of the spans of the engine: one for each statement, and one for each transaction that
	// spans statements. The default traces nothing, and so does the no-op tracer of package noop.
	Tracer trace.Tracer

	// bugs planted by the tests of this package.
	bugs bugs
	// path makes every statement read the rows of its table by one access, where the rules would
	// choose one. The tests of this package set it, to show that every access gives the same rows.
	path path
	// started is called as each moment of a statement is made, before the statement can read its
	// time, or nil: for each statement, and also for a text of several and for a refused statement,
	// which read no time. It is a pointer, so that options stay comparable.
	started *func()
	// Directions, if not nil, is the seed of the directions in which the queries of the engine read
	// their rows, forward or backward: see [Engine.reading]. With it the engine draws nothing from its
	// host for a query, and two engines with one seed read their n-th queries in the same direction,
	// so a run that must be had again from a seed, such as a simulation or a test, sets it. The
	// default draws each direction from the host.
	Directions *uint64
}

// Engine runs statements on one database, each on a [Conn] of the engine. It is safe for concurrent
// use, and a Conn is not: each statement is its own transaction of the database, and the database
// runs one write transaction at a time, and the read transactions of the connections in parallel.
type Engine struct {
	newSpool func(context.Context, []bool, *core.SpoolUsage) (*core.ReadSpool, error)
	// newBufferedSpool is newSpool with the rows in Go up to a limit of bytes.
	newBufferedSpool func(ctx context.Context, descending []bool, usage *core.SpoolUsage, limit int64, compare func(a, b *s4qlpb.Value) (int, error)) (*core.ReadSpool, error)
	// newValueSet makes the set of the values that a count(distinct x) has counted, or of those of a
	// subquery of IN, with up to limit bytes of them in Go.
	newValueSet func(usage *core.SpoolUsage, limit int64) (*core.ValueSet, error)
	// newRowTable makes the table of the rows of a body that a join finds, in Go up to a limit of bytes.
	newRowTable func(usage *core.SpoolUsage, limit int64) (*core.RowTable, error)
	// sortBuffer is the limit of newBufferedSpool for a sort by the alias of an expression or of groups, and of
	// newValueSet and newRowTable.
	sortBuffer int64
	// newReturning makes the spool of the rows of a RETURNING, or of the values or the rows of a select that
	// an insert computes before it writes its first row. The spool holds up to returningMemory bytes of them in memory, as
	// the limit of the statement counts them. A database for a single row nearly doubles the time of
	// its statement in a transaction.
	newReturning    func(*core.SpoolUsage, int64) (*core.ReadSpool, error)
	returningMemory int64
	db              database
	host            host.Host
	log             *slog.Logger
	// tracer of the spans of the engine, or nil for an engine that makes none.
	tracer trace.Tracer
	bugs   bugs
	// path that the tests force, as [Options.path] says.
	path path
	// seeded makes the engine draw the directions of its scans from draws, a sequence that its seed
	// fixes, and not from the host.
	seeded bool
	draws  atomic.Uint64
	// observe is the hook of the tests that is given the values of the scalar subqueries of each
	// statement, as [reading] says, or nil.
	observe func(context.Context, []*s4qlpb.Value) []*s4qlpb.Value
	// started is the hook of the tests of [Options.started], or nil.
	started *func()
	// kept stores subquery values by plan and defaults, table definitions,
	// indexes, and column descriptions by table for the planted bugs.
	kept sync.Map
	// texts of the statements that ran last, with their plans.
	texts plannedTexts
	// keepsTexts is [bugs.keepsTexts] of bugs.
	keepsTexts bool
}

// New engine for the database d, whose instance runs on the host h, which the engine reads the
// time from.
func New(d *core.DB, h host.Host, options Options) *Engine {
	e := newEngine(coreDB{d: d}, h, options)
	e.newSpool, e.newBufferedSpool = d.NewReadSpool, d.NewBufferedReadSpool
	e.newValueSet, e.newRowTable = d.NewValueSet, d.NewRowTable
	e.newReturning, e.returningMemory = d.NewReturningSpool, defaultReturningMemory
	return e
}

func newEngine(d database, h host.Host, options Options) *Engine {
	log := options.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	tracer := options.Tracer
	if _, off := tracer.(noop.Tracer); off {
		tracer = nil
	}
	e := &Engine{db: d, host: h, log: log, tracer: tracer, bugs: options.bugs, path: options.path, started: options.started, sortBuffer: defaultSortBuffer, keepsTexts: options.bugs.keepsTexts()}
	if options.Directions != nil {
		e.seeded = true
		e.draws.Store(*options.Directions)
	}
	return e
}

// reading of the next statement of the engine: by the path that the tests force, if any, and, for a
// query, forward or backward as the engine draws it, one draw for each query. The draw comes from the
// host, or, for an engine with a seed of its own, [Options.Directions], from the sequence of that
// seed, which is splitmix64, so that the n-th query of two engines with one seed reads in the same
// direction. A path with a direction draws nothing.
func (e *Engine) reading(query bool) reading {
	how := reading{path: e.path, bugs: e.bugs, e: e, observe: e.observe}
	switch {
	case how.path.direction != directionDrawn:
		how.backward = how.path.direction == directionBackward
	case !query:
	case e.seeded:
		how.drawn = true
		z := e.draws.Add(0x9e3779b97f4a7c15)
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		how.backward = (z^(z>>31))&1 == 1
	default:
		how.drawn = true
		how.backward = e.host.Uint64()&1 == 1
	}
	return how
}

// queryReading draws for an aggregate only if ORDER BY omits grouping
// terms. Only distinct grouping terms count, including their aliases.
// An ungrouped aggregate also reads forward without a draw. A query that streams a body takes its
// rows as they come, and draws only for the order of the groups or of the distinct rows that it
// leaves open; the body draws after it, as the same select does as a statement, and each arm of a compound
// after the one before it.
//
// A draw decides the order of rows and nothing else. Where the order of what a query reads decides more
// than the order of what it gives, as [Query.settles] says, the draws of what it reads are made and
// not used, so that the sequence of draws is that of the text alone.
//
// The places of the text that share the rows of a common table expression read them by one reading, that of the first
// place that asks for them. So where one of them settles it, it runs forward for all.
func (e *Engine) queryReading(q *Query) reading {
	how := e.bodyReading(q)
	for how.share(how.settledBodies(map[*stmt.Body]bool{})) {
	}
	return how
}

// settledBodies adds the shared bodies that the query reads by a settled reading, at any depth, to of.
func (r *reading) settledBodies(of map[*stmt.Body]bool) map[*stmt.Body]bool {
	r.each(func(in *reading) {
		if in.settled && in.of != nil {
			of[in.of] = true
		}
		in.settledBodies(of)
	})
	return of
}

// share settles every reading of the bodies of that the query has, and reports whether one was not.
func (r *reading) share(of map[*stmt.Body]bool) bool {
	changed := false
	r.each(func(in *reading) {
		if !in.settled && of[in.of] {
			in.settle()
			changed = true
		}
		changed = in.share(of) || changed
	})
	return changed
}

// each calls f with the reading of each body that the query reads.
func (r *reading) each(f func(in *reading)) {
	if r.body != nil {
		f(r.body)
	}
	for i := range r.arms {
		f(&r.arms[i])
	}
	for i := range r.items {
		f(&r.items[i])
	}
}

// bodyReading is [Engine.queryReading] with a reading of its own for each place that reads a body.
func (e *Engine) bodyReading(q *Query) reading {
	base := q
	for base.Body != nil && base.Body.Merged {
		base = base.Body.Query
	}
	how := e.levelReading(q, base.Joins, base.Body != nil)
	settles, numbers, limited := q.settles(e.bugs)
	if limited {
		how.settle()
	}
	for _, b := range base.Items {
		if b != nil && !b.Merged {
			in := e.bodyReading(b.Query)
			in.of = b.shared()
			how.items = append(how.items, in)
		}
	}
	if base.Body == nil {
		if settles || numbers || limited {
			how.settleBodies()
		}
		return how
	}
	how.body = new(e.bodyReading(base.Body.Query))
	how.body.of = base.Body.shared()
	if in := how.body; mixed(base.Body.Query.Select) && !in.settled {
		// The sort of [level.sortsArms] turns with the UNION in it.
		in.backward, in.drawn = in.body.backward, in.body.drawn
	}
	for _, a := range base.Body.Arms {
		in := e.bodyReading(a.Query)
		in.of = base.Body.shared()
		how.arms = append(how.arms, in)
	}
	numbers = numbers && q.repeats()
	if numbers {
		// The rows that tie in the ORDER BY of the query, or all of them without one, turn in place of what the
		// query reads.
		if how.backward, how.drawn = how.below(); !how.backward && !how.drawn {
			turn := e.reading(true)
			how.backward, how.drawn = turn.backward, turn.drawn
		}
	}
	if (settles || numbers || limited) && (!e.bugs.unionArmDrawn || how.arms == nil) {
		how.settleBodies()
	}
	return how
}

// below gives the first direction by which something that the query reads turns, at any depth, or no draw.
func (r *reading) below() (backward, drawn bool) {
	bodies := slices.Concat(r.arms, r.items)
	if r.body != nil {
		bodies = slices.Insert(bodies, 0, *r.body)
	}
	for _, in := range bodies {
		if in.backward || in.drawn {
			return in.backward, in.drawn
		}
		if backward, drawn = in.below(); backward || drawn {
			return backward, drawn
		}
	}
	return false, false
}

// repeats reports whether the query reads rows that can be equal in every column, and so tie in the window of
// a row_number(): those of a UNION ALL in a body at any depth, also in one that a join reads.
func (q *Query) repeats() bool {
	return slices.ContainsFunc(append(slices.Clone(q.Items), q.Body), func(b *Body) bool {
		if b == nil || b.Arms != nil {
			return b != nil
		}
		p, ok := b.Query.Root.(*Project)
		return (!ok || !p.Distinct) && b.Query.repeats()
	})
}

// settles reports what of the query makes the order of the rows that it reads decide more than the order of
// those that it gives:
//
//   - settles: an aggregate, whose sum can overflow or not, and differ in its last bits, by the order of the
//     rows; and a DISTINCT, which a UNION is too, which gives one of the rows that are equal by their
//     order, 0.0 or -0.0, as GROUP BY does;
//   - numbers: a row_number(), which rows that are equal in every column get in the order in which they come;
//   - limited: a LIMIT, which leaves out rows before their values are computed, or before they are read, and
//     with them their errors. Its ORDER BY can tie rows that show the same and do not all fail.
func (q *Query) settles(bugs bugs) (settles, numbers, limited bool) {
	p, ok := q.Root.(*Project)
	if !ok {
		return false, false, false
	}
	a, _ := q.aggregate()
	aggregates := a != nil && !bugs.forwardAggregate && (!bugs.forwardGroup || a.GroupBy == nil)
	_, limited = p.Source.(*Limit)
	limited = limited && !bugs.forwardLimit
	numbers = !bugs.forwardNumber && slices.ContainsFunc(p.Results, func(c ResultColumn) bool {
		v, ok := c.Value.(*Arithmetic)
		return ok && v.Expression.Kind == stmt.ExprWindow && v.Expression.Window.Function == stmt.WindowRowNumber
	})
	return aggregates || p.Distinct && !bugs.forwardDistinct, numbers, limited
}

// settle makes the query and all that it reads run forward, whatever was drawn.
func (r *reading) settle() {
	inner := r.innerBackward
	r.settled = true
	r.backward, r.drawn, r.innerBackward = r.bugs.forwardBackward, false, nil
	if r.bugs.forwardInner {
		r.innerBackward = inner
	}
	if !r.bugs.forwardOneLevel {
		r.settleBodies()
	}
}

// settleBodies is [reading.settle] for what the query reads and not for the query.
func (r *reading) settleBodies() {
	if r.body != nil {
		r.body.settle()
	}
	for i := range r.arms {
		if !r.bugs.forwardFirstArm {
			r.arms[i].settle()
		}
	}
	for i := range r.items {
		r.items[i].settle()
	}
}

// levelReading is that of the query q alone, whose FROM joins that many tables to the first, and is a
// streamed body if streams.
func (e *Engine) levelReading(q *Query, joins int, streams bool) reading {
	a, ordered := q.aggregate()
	if p, ok := q.Root.(*Project); streams && a == nil && ok && !p.Distinct {
		how := e.reading(false)
		how.backward = false
		return how
	}
	if a != nil && len(a.GroupBy) == ordered && !e.bugs.countBackward {
		how := e.reading(false)
		how.backward = false
		return how
	}
	how := e.reading(true)
	if p, ok := q.Root.(*Project); a == nil && (!ok || !p.Distinct && !p.windowed()) {
		for range joins {
			how.innerBackward = append(how.innerBackward, e.reading(true).backward)
		}
	}
	return how
}

// Result of a statement, for SQLite's count of changes, which sqlite3_changes gives after the
// statement.
type Result struct {
	// Changes is the count of changes that the statement sets, if SetsChanges.
	Changes int64

	// SetsChanges reports whether the statement sets SQLite's count of changes. An insert sets it:
	// to the number of rows that it inserted, and to 0 if it fails after it has started to write,
	// as with `UNIQUE constraint failed`, which SQLite gives when it steps the statement. CREATE
	// TABLE, DROP TABLE, SELECT, and a statement that fails before it starts to write, as SQLite
	// fails it when it prepares it, leave the count as the statement before left it.
	SetsChanges bool
}

// Conn is a connection of an [Engine]: it runs the statements that it is given, one at a time. It
// owns one reader of the database, which it opens for its first statement that reads, so a
// connection that only writes has none, and closes in [Conn.Close]. Every read transaction of the
// connection runs on that reader, one at a time: a statement that reads while the rows of an
// earlier query of the connection have not ended fails at once, with an error that matches
// [core.ErrReaderBusy], and does not wait for them. A statement that changes the database needs no
// reader, and runs. A statement of its own of IF NOT EXISTS or IF EXISTS reads first, on the reader
// of the connection, or, while rows hold it, on a reader of its own for the time of its look; see
// [Conn.nothingToWrite].
//
// A transaction that spans statements is open on the connection from [Conn.Begin] or
// [Conn.BeginReadOnly] to [Conn.Commit] or [Conn.Rollback], and every statement of the connection
// runs in it meanwhile. While the rows of a query of the connection have not ended, no transaction
// begins, and no statement runs in a transaction: each fails at once with [ErrRowsOpen].
//
// A reader that cannot be opened fails the statement that needed it, and the next statement that
// reads tries again. If the cache cannot be opened, that is a local failure, which stops the
// instance as any other.
//
// A Conn is not safe for concurrent use. It must be closed, and only after the rows of its queries
// have ended.
type Conn struct {
	e *Engine
	// rd is the reader of the connection, from its first read on.
	rd     readConn
	closed bool
	// tx is the transaction that spans statements and is open on the connection, or nil.
	tx *transaction
	// rows of the last query of the connection, which may not have ended.
	rows *Rows
}

// Conn gives a new connection of the engine, which holds nothing until it runs a statement.
func (e *Engine) Conn() *Conn {
	return &Conn{e: e}
}

// Close the connection, and its reader, if it has one, roll back its transaction, if one is open,
// and end any rows of its queries that no loop reads. It does not fail for the stop of the
// instance, which the roll back of the transaction or the close of the reader meets, or causes; the
// statements, the rows, and the transaction of the connection give it, as their docs say. It fails,
// with an error that matches [core.ErrReaderInUse], and closes nothing, while a loop over the rows
// of a query of the connection runs. Rows of the connection that no loop reads end with its close,
// and then give nothing. A statement on a connection that is closed fails with an internal error.
// Closing a closed connection does nothing.
func (c *Conn) Close(ctx context.Context) error {
	if c.rows != nil && c.rows.reading {
		return core.ErrReaderInUse
	}
	var err error
	if c.tx != nil {
		err = quiet(c.Rollback(ctx))
	}
	if c.rowsOpen() {
		_ = c.rows.end(nil)
	}
	if c.rd != nil {
		closeErr := c.rd.close(ctx)
		if errors.Is(closeErr, core.ErrReaderInUse) {
			return closeErr
		}
		err = errors.Join(err, quiet(closeErr))
	}
	c.closed, c.rd = true, nil
	return err
}

// read starts a read transaction on the reader of the connection, which it opens if the connection
// has none.
func (c *Conn) read(ctx context.Context) (readTx, error) {
	if c.closed {
		return nil, internalError("a statement on a connection that is closed")
	}
	if c.rd == nil {
		rd, err := c.e.db.reader(ctx)
		if err != nil {
			return nil, err
		}
		c.rd = rd
	}
	return c.rd.read(ctx)
}

// begin a write transaction of the database.
func (c *Conn) begin(ctx context.Context) (writeTx, error) {
	if c.closed {
		return nil, internalError("a statement on a connection that is closed")
	}
	return c.e.db.begin(ctx)
}

// Exec runs the statement of the text src, with args for its parameters, by position, and gives its
// result. A query is run to its end, in its read transaction, and its rows are dropped. The result
// is given with an error too: a failed insert sets the count of changes.
//
// The text is checked first, and then the arguments, before the statement needs the database: there
// must be one argument for each parameter, as [Check] checks it, and each must be a value that a
// column can hold: an integer, a real that is a finite number, valid UTF-8 text without the
// character NUL, a blob, or NULL.
//
// An insert then fails, in this order, with SQLite's errors of the names and of the number of its
// values, with SQLite's `string or blob too big` for a text or a blob that is longer than the limit
// of the database, which SQLite gives when it binds such an argument, with SQLite's error of a
// read-only transaction, with SQLite's `NOT NULL constraint failed` for the first column in the
// order of the table, the key among them, that does not take NULL and that it gives NULL or leaves
// out, with "not supported" for a value other than NULL of another type than its column, with
// `string or blob too big` for a row that is longer than the limit, also when its key exists, and
// with SQLite's error of a key that exists. A real that is -0.0 is stored with its
// sign, as SQLite stores it, and its key is the key of 0.0.
//
// A select fails, in this order, with SQLite's `no such table`, with `no such column` for a column of
// its select list, and then for one of its conditions, as SQLite looks them up, with `string or blob
// too big` for an argument or a literal alone of a condition that is longer than the limit, and then,
// condition by condition in the order of the text, with `string or blob too big` for a literal inside
// an expression and with "not supported" for a value that is not NULL and is of another type than its
// column. It gives the rows of the table for which every condition is true, with SQLite's
// comparisons; a comparison with NULL is never true. The rows come in the order of the key of the
// access that the engine chooses for the conditions, the primary key or an index, or in its reverse,
// as the engine draws it for each query: SQLite leaves the order unspecified.
//
// An update and a delete change the rows that a select with their WHERE would give, each once, in
// the order of the key, and count each, also a row whose values an update does not change. They
// fail, in this order, with SQLite's `no such table`, with `no such column` for a column of SET,
// the first in the order of the text, and then for one of WHERE, as for a select, with `string or
// blob too big` for an argument or a literal alone of SET and then of WHERE that is longer than the
// limit; in a write transaction, with `string or blob too big` for a literal inside an expression
// of SET, and with "not supported" for the first value of SET, in the order of the table, of
// another type than its column; then, condition by condition in the order of the text, with `string
// or blob too big` for a literal inside an expression of WHERE and, also in a read-only
// transaction, with "not supported" for a value of WHERE of another type than its column; all of
// these before anything is computed. Then they fail with SQLite's error of a read-only transaction,
// with SQLite's `NOT NULL constraint failed` for the first column of SET, in the order of the
// table, that does not take NULL and gets it, if the update finds a row, and then, row by row, with
// `string or blob too big` for a row that is longer than the limit and with SQLite's error of a key
// that exists, for an update that gives a row the key of another.
//
// A read-only transaction gives its error in place of the `string or blob too big` of a literal in an
// insert, an update, or a delete, since SQLite measures a literal when it runs the statement.
//
// A select, an update, or a delete with a scalar subquery in its WHERE gives the errors of its
// subquery where SQLite gives them: in a select, `no such table` for the table of a subquery after
// that of the statement, and `row value misused` for a subquery of `*` of more than one column at
// its comparison; in an update and a delete, `no such table` where the walk over the WHERE reaches
// the subquery, and `sub-select returns N columns - expected 1` after the names of the WHERE. The
// names of a subquery come where the subquery is in the text. A correlated subquery, one with a name
// that its table does not have and the table of the statement has, is "not supported", after
// SQLite's errors of the names, and so is a subquery whose column is of another type than the column
// that it is compared with. The lengths and the types of the values of a subquery are checked where
// it is in the text. The value of each subquery is computed once, after every check, in the
// transaction of the statement, before the statement reads or changes a row of its own: see
// subquery.go.
//
// A create table with IF NOT EXISTS whose name a table has, a create index with IF NOT EXISTS whose
// name an index has, a drop table with IF EXISTS whose name no table has, and a drop index with IF
// EXISTS whose name no index has, does nothing, as SQLite does: it writes nothing, is not annotated,
// and succeeds also in a read-only transaction. A create index gives SQLite's errors of its table
// and of a table of its name first, and a create table that of an index of its name; see
// [buildSink].
//
// In a transaction that spans statements, the statement then fails with the error of ctx if ctx has
// ended, with the refusal of a statement of its own if the instance does not serve now, and with
// [ErrRowsOpen] while the rows of an earlier query of the connection are open. A statement that
// fails in a write transaction has no effect, and what the statements before it did is kept; the
// transaction stays open, unless the core lets it only roll back, as after a failure of the cache.
// In a read-only transaction, a statement that would write fails with SQLite's error under `pragma
// query_only = 1`, after SQLite's errors of the names that it gives when it prepares the statement.
//
// SQLite's last insert rowid is not changed by any statement of s4ql, because every table is WITHOUT
// ROWID, and SQLite does not record an insert into such a table.
func (c *Conn) Exec(ctx context.Context, src string, args ...*s4qlpb.Value) (Result, error) {
	return c.ExecNamed(ctx, src, nil, args...)
}

// ExecNamed is [Conn.Exec] with args for the parameters of the names, each without the first character of its
// parameter, in any order, or by position for nil names. A name gives its argument to every place that the
// parameter stands in, and its case counts. It fails with an error that matches [ErrArguments] for an argument
// without a name beside one with a name, for a name that two arguments have or that no parameter has, for a
// parameter that no argument has the name of, and for names of a statement whose parameters have none.
func (c *Conn) ExecNamed(ctx context.Context, src string, names []string, args ...*s4qlpb.Value) (Result, error) {
	r := c.newReport(src)
	ctx = r.trace(ctx)
	// Every statement of Exec has logged its event when exec returns, so one without is a panic.
	defer r.panicked(ctx)
	return c.exec(ctx, r, src, names, args)
}

// exec is [Conn.ExecNamed] of src with args of the names for the report r.
func (c *Conn) exec(ctx context.Context, r *report, src string, names []string, args []*s4qlpb.Value) (Result, error) {
	p, text, args, err := prepare(r, src, names, args)
	if err != nil {
		r.end(ctx, err)
		return Result{}, err
	}
	return c.execPlan(ctx, r, p, text, args)
}

// execPlan runs the plan p of a statement whose text is text, with args, for the report r, as
// [Conn.Exec] runs it once its text and its arguments are checked, and ends the report.
func (c *Conn) execPlan(ctx context.Context, r *report, p Plan, text string, args []*s4qlpb.Value) (Result, error) {
	if q, ok := p.(*Query); ok {
		rows, err := c.query(ctx, r, q, args)
		if err != nil {
			return Result{}, err
		}
		for _, err := range rows.All() {
			if err != nil {
				return Result{}, err
			}
		}
		return Result{}, nil
	}
	// The rows of a RETURNING are dropped, and not held.
	res, _, err := c.write(ctx, r, p, text, args, false)
	err = ofNames(err, r.names)
	r.end(ctx, err)
	return res, err
}

// Query runs the statement of the text src, with args for its parameters, and gives its rows. The
// text and the arguments are checked as [Conn.Exec] checks them. A statement that is not a query is
// run as Exec runs it, and gives rows with no columns and no rows, and its result in [Rows.Result],
// also when it fails: Query then gives those rows with the error. An insert, an update, or a delete
// with RETURNING gives its rows, with its result in Rows.Result, once it has succeeded; see
// [Conn.write]. The rows of a write hold no cache transaction. Outside a transaction, they
// close without the error of a stop of the instance, as do those of a RETURNING, whose statement is
// committed; see [Rows.Close].
//
// The rows of a query are read in its read transaction, which is open until the rows end; see
// [Rows]. Until then, the reader of the connection is taken, and a statement of the connection that
// reads fails.
func (c *Conn) Query(ctx context.Context, src string, args ...*s4qlpb.Value) (*Rows, error) {
	return c.QueryNamed(ctx, src, nil, args...)
}

// QueryNamed is [Conn.Query] with args for the parameters of the names, as [Conn.ExecNamed] takes them.
func (c *Conn) QueryNamed(ctx context.Context, src string, names []string, args ...*s4qlpb.Value) (*Rows, error) {
	r := c.newReport(src)
	ctx = r.trace(ctx)
	returned := false
	defer func() {
		if !returned {
			r.panicked(ctx)
		}
	}()
	rows, err := c.queryText(ctx, r, src, names, args)
	returned = true
	return rows, err
}

// queryText is [Conn.QueryNamed] of src with args of the names for the report r.
func (c *Conn) queryText(ctx context.Context, r *report, src string, names []string, args []*s4qlpb.Value) (*Rows, error) {
	p, text, args, err := prepare(r, src, names, args)
	if err != nil {
		r.end(ctx, err)
		return nil, err
	}
	if q, ok := p.(*Query); ok {
		return c.query(ctx, r, q, args)
	}
	res, ret, err := c.write(ctx, r, p, text, args, true)
	err = ofNames(err, r.names)
	// A logger or span processor can panic before the rows reach their owner.
	if ret != nil {
		defer func() {
			if ret != nil {
				_ = ret.end(ctx)
			}
		}()
	}
	r.end(ctx, err)
	if err != nil {
		// A statement that fails gives no rows, whatever it holds: a row that a caller reads belongs to
		// a change that is committed, or that its transaction made.
		return &Rows{done: true, result: res}, err
	}
	if ret == nil {
		// The statement has ended and gave no rows. Outside a transaction it is committed, so its
		// close stays nil also after a stop; in a transaction it is not committed, so its close
		// gives the stop.
		return &Rows{done: true, result: res, report: r, free: c.tx == nil}, nil
	}
	// The rows own the spool. In a transaction they also hold the connection,
	// as those of a query do. A standalone write is already committed.
	rows := &Rows{ctx: ctx, tx: ret, src: ret, columns: ret.columns(), report: r, result: res, free: c.tx == nil}
	if c.tx != nil {
		ret.tx, ret.db, rows.write = c.tx.write, c.e.db, c.tx.write
		c.rows = rows
	}
	ret = nil
	return rows, nil
}

// newReport of a statement of the text src on the connection, which counts it in the transaction of
// the connection, if one is open.
func (c *Conn) newReport(src string) *report {
	return c.newReportFrom(src, c.e.host.Monotonic())
}

// newReportFrom is [Conn.newReport] of a statement that started at start, on the monotonic clock of
// the host.
func (c *Conn) newReportFrom(src string, start time.Duration) *report {
	r := c.e.newReportFrom(src, start)
	if c.tx != nil {
		c.tx.statements++
		r.tx = c.tx.kind()
	}
	return r
}

// Check the text src, as [Conn.Exec] and [Conn.Query] check it, for a run with n arguments, without
// the database and without an event: the text's error, as [check] gives it, [ErrNoStatement],
// or the error of [ErrArguments] for another number of arguments than the statement has parameters;
// otherwise nil. It does not check what the arguments are.
func Check(src string, n int) error {
	return CheckNamed(src, nil, n)
}

// CheckNamed is [Check] for n arguments of the names, or by position for nil names, as [Conn.ExecNamed] and
// [Conn.QueryNamed] check them.
func CheckNamed(src string, names []string, n int) error {
	s, err := check(src)
	if err != nil {
		return err
	}
	_, err = placed(s, names, make([]*s4qlpb.Value, n))
	return err
}

// check the text src, as [Conn.Exec], [Conn.Query], and [Check] check it: its statement, or its
// error, as [stmt.Check] gives it, or [ErrNoStatement].
func check(src string) (stmt.Statement, error) {
	s, err := stmt.Check(src)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrNoStatement
	}
	return s, nil
}

// setsChanges reports whether the plan p sets SQLite's count of changes: an insert, an update, and a
// delete do.
func setsChanges(p Plan) bool {
	switch p.(type) {
	case *Insert, *Update, *Delete:
		return true
	}
	return false
}

// prepare the text src with the arguments args of the names for the report r: check the text, and then the
// arguments, and give the plan of its statement, the text of the statement, and the arguments in the order of
// the parameters. A syntax error is
// the one that SQLite gives for src on an empty database, which [stmt.Check] alone decides, whatever
// the database holds.
func prepare(r *report, src string, names []string, args []*s4qlpb.Value) (Plan, string, []*s4qlpb.Value, error) {
	planned, err := r.e.checked(src)
	var s stmt.Statement
	if err == nil {
		s = planned.statement
	} else {
		if r.e.bugs.paramMixed || r.e.bugs.paramPrefixes {
			s, err = stmt.PlantMix(src, err, r.e.bugs.paramPrefixes)
		}
	}
	if err != nil {
		return nil, "", nil, err
	}
	r.of(s)
	r.e.bugs.timeFormsOf(s)
	if values, ok := r.e.bugs.place(src, s, names, args); ok {
		args = values
	} else {
		args, err = placed(s, names, args)
	}
	if err == nil {
		err = ofNames(checkValues(args), r.names)
	}
	if err != nil {
		return nil, "", nil, err
	}
	if planned != nil && planned.plan != nil {
		return planned.plan, planned.text, args, nil
	}
	p, text := planOf(s, src)
	return p, text, args, nil
}

// planOf the statement s of the text src: its plan, and its own text, which its spans give.
func planOf(s stmt.Statement, src string) (Plan, string) {
	span := s.Bounds()
	return NewPlan(s), src[span.Start:span.End]
}

// write runs the plan p of a statement that changes the database, whose text is sql, with the
// arguments args, in a write transaction of its own, and gives its result. The transaction is
// annotated with the text, and committed if the statement succeeds and writes, and rolled back
// otherwise, also when an operator panics. A statement of IF NOT EXISTS or IF EXISTS
// that does nothing on the newest state succeeds in a read transaction, as [Conn.nothingToWrite]
// says, without the write transaction; one that does nothing in the write transaction succeeds there
// without an annotation, and the transaction is rolled back.
//
// An insert, an update, or a delete with RETURNING also gives the rows of its RETURNING, which the
// engine holds, once its commit has succeeded, and none if the statement or its commit fails: a row
// that it gives belongs to a change that is committed. The rows come in the order in which the
// statement changed them, or in its reverse, as the engine draws it for the statement, as it draws
// the direction of a query; see [returned]. If returns is false, the statement gives no rows and
// holds none, as [dropReturns] says, and fails and counts its changes as with them.
func (c *Conn) write(ctx context.Context, r *report, p Plan, sql string, args []*s4qlpb.Value, returns bool) (_ Result, _ *returned, err error) {
	if b := &c.e.bugs; b.tableKept || b.accessKept || b.indexesKept || b.columnsKept || b.schemaStale || b.schemaRolledBack {
		switch p.(type) {
		case *CreateTable, *DropTable, *CreateIndex, *DropIndex, *AddColumn, *DropColumn, *RenameColumn, *RenameTable:
			// The planted bugs miss DDL by a peer. A failed statement
			// or a no-op leaves the local schema unchanged.
			defer func() {
				if err == nil && !r.nothing {
					c.e.kept.Clear()
				}
			}()
		}
	}
	if c.tx != nil {
		return c.writeIn(ctx, r, p, sql, args, returns)
	}
	if c.pending() {
		return Result{}, nil, ErrRowsOpen
	}
	e := c.e
	if nothing, err := c.nothingToWrite(ctx, r, p, args); nothing {
		return Result{}, nil, err
	}
	if insert, ok := p.(*Insert); ok && insert.Conflict == nil && insert.Query == nil && e.bugs.checkOutside {
		// The planted bug: the checks of the insert, in a read transaction of their own.
		if err := c.checkOutside(ctx, r, p, args); err != nil {
			return Result{}, nil, err
		}
	}
	tx, err := c.begin(ctx)
	if err != nil {
		return Result{}, nil, err
	}
	r.at(tx.position(), true)
	ended := false
	defer func() {
		// The planted bug keepOpen leaves the transaction of a statement that failed open.
		if !ended && (err == nil || !e.bugs.keepOpen) {
			_ = tx.rollback(ctx)
		}
	}()
	b := e.bugs
	b.skipUnique = b.skipUnique || b.checkOutside
	order := e.order(p)
	if b.argsNext {
		// The planted bug: the statement runs with each integer argument plus one.
		args = nextArgs(args)
	}
	how := e.reading(false)
	how.usage, how.sets, how.ordered = &r.spool, &r.sets, &r.ordered
	ctx = r.spool.Context(ctx)
	s, err := buildSink(ctx, tx, p, args, b, e.db.lengthLimit(), r.moment.env(), how)
	if err != nil {
		return built(p, err), nil, err
	}
	r.reads(tx, s)
	defer func() { r.wrote(s) }()
	if returns {
		r.drew(order)
		if ret := returnsOf(s); ret != nil {
			ret.report = r
			ret.plant(b.orderedBugs, p)
			defer ret.discard(ctx)
		}
	} else {
		// The draw is made all the same, so that the draws do not depend on Exec, but no row shows it.
		dropReturns(s)
	}
	if r.doesNothing(s) {
		// The statement does nothing, which [Conn.nothingToWrite] could not tell, or which a commit
		// since its read transaction made so. The transaction is rolled back, and nothing of it is in
		// the log; the statement gives the error of that roll back, or else the stop of the instance,
		// as [Conn.nothingToWrite] does. It wrote nothing, so its event has no parent.
		r.write = false
		ended = true
		err = first(tx.rollback(ctx), e.failed())
		return Result{}, nil, err
	}
	// From here on, a failed insert, update, or delete sets the count of changes to 0, but for "not
	// supported".
	failed := Result{SetsChanges: setsChanges(p)}
	if err := s.check(ctx); err != nil {
		return checked(failed, err), nil, err
	}
	n, err := runSavepointed(ctx, r, tx, s)
	if err == nil {
		err = checkForeignKeys(ctx, tx, s, e.bugs.foreignKeyBugs)
	}
	if err != nil {
		// The planted bug commitFailed commits what the statement changed.
		ended = c.commitFailed(ctx, tx, sql)
		return ran(failed, err), nil, err
	}
	if err := returnsOf(s).seal(ctx, order.backward); err != nil {
		return failed, nil, err
	}
	// The planted bug annotateText annotates with the whole text.
	if err := tx.annotate(ctx, e.bugs.annotation(ctx, sql)); err != nil {
		return failed, nil, err
	}
	// The transaction ends with its commit, whatever the commit gives.
	ended = true
	if e.bugs.commitLater {
		if t := textOf(ctx); t != nil && t.follows {
			// The planted bug: the commit when the next statement starts.
			t.later = func(ctx context.Context) { _ = tx.commit(ctx) }
			r.rows = n
			return Result{Changes: n, SetsChanges: setsChanges(p)}, returnedOf(s, order), nil
		}
	}
	if err := commitError(tx.commit(ctx)); err != nil {
		if e.bugs.rowsOfFailed && returns && returnsOf(s) != nil {
			// The planted bug: the rows of a commit that failed, without its error.
			r.rows = n
			return Result{Changes: n, SetsChanges: setsChanges(p)}, returnedOf(s, order), nil
		}
		if e.bugs.ackUnknown && errors.Is(err, core.ErrOutcomeUnknown) {
			// The planted bug: a commit whose outcome is unknown counts as committed.
			r.rows = n
			return Result{Changes: n, SetsChanges: setsChanges(p)}, returnedOf(s, order), nil
		}
		return failed, nil, err
	}
	r.rows = n
	return Result{Changes: n, SetsChanges: setsChanges(p)}, returnedOf(s, order), nil
}

// runSavepointed runs the sink s of a statement of its own in the write transaction w, as [runSink]
// says. Where s may replay, it marks the state of w before the run with a savepoint, which it
// releases after the run, so that the transaction commits or rolls back as without it; otherwise it
// runs s alone, and a statement that fails is taken back with the transaction.
func runSavepointed(ctx context.Context, r *report, w writeTx, s sink) (int64, error) {
	if rp, ok := s.(replayer); !ok || !rp.mayReplay() {
		return s.run(ctx)
	}
	if err := w.savepoint(ctx); err != nil {
		return 0, err
	}
	n, err := runSink(ctx, r, w, s)
	if released := w.release(ctx); err == nil {
		err = released
	}
	return n, err
}

// runSink runs the sink s of a statement in the write transaction w, which has a savepoint open from
// before the statement where s may replay, as [replayer] says. Where the run fails with an error
// that s replays, runSink rolls w back to the savepoint, which it opens again, and gives what the
// replay gives: an error, SQLite's, and an internal error for a replay that succeeds, which is a
// fault of the engine. The event of the statement counts the rows that the run read, and not those
// that the replay read again, which the report r leaves out. The statement fails with the error of
// the replay, and counts its changes and is taken back as any statement that fails with it.
func runSink(ctx context.Context, r *report, w writeTx, s sink) (int64, error) {
	n, err := s.run(ctx)
	rp, ok := s.(replayer)
	if err == nil || !ok || !rp.replays(err) {
		return n, err
	}
	if err := w.rollbackTo(ctx); err != nil {
		return 0, err
	}
	if err := w.savepoint(ctx); err != nil {
		return 0, err
	}
	read := w.rowsRead()
	n, err = rp.replay(ctx)
	r.before += w.rowsRead() - read
	switch {
	case errors.Is(err, errStopped):
		// The planted bug evalStops: the replay stops at its first evaluation error, and succeeds.
		return n, nil
	case err == nil:
		return n, internalError("the replay of a statement that failed for a row changed its %v rows without an error", n)
	}
	return n, err
}

// order of the rows of the RETURNING of the plan p, as [Engine.reading] draws it for a query: the
// engine draws it for an insert, an update, and a delete with RETURNING, one draw for each, and for
// no other plan.
func (e *Engine) order(p Plan) reading {
	var r *Returning
	switch p := p.(type) {
	case *Insert:
		r = p.Returning
	case *Update:
		r = p.Returning
	case *Delete:
		r = p.Returning
	}
	if r == nil {
		return reading{}
	}
	return e.reading(true)
}

// returnedOf the sink s, which has run, with the order of its rows: the rows of its RETURNING, or nil
// for a statement without one.
func returnedOf(s sink, order reading) *returned {
	ret := returnsOf(s)
	if ret == nil || ret.dropped {
		return nil
	}
	return newReturned(ret, order)
}

// nothingToWrite reports whether the plan p of a statement of its own, with the arguments args, is
// one of IF NOT EXISTS or IF EXISTS that does nothing on the newest state, which it looks up in a
// read transaction of the connection, or, while the rows of an earlier query of the connection hold
// its reader, of a reader of its own, and gives the error of the end of that transaction then, or
// else the stop of the instance, as [Engine.failed] gives it. SQLite only reads the schema for such
// a statement, so it waits for no writer; here too it neither waits for the place of the writer nor
// takes it. It reports false, and the statement runs in a write transaction, which looks again and
// decides, for another plan, for one that does something or fails there, and where the read
// transaction cannot begin.
func (c *Conn) nothingToWrite(ctx context.Context, r *report, p Plan, args []*s4qlpb.Value) (bool, error) {
	switch p := p.(type) {
	case *CreateTable:
		if !p.IfNotExists {
			return false, nil
		}
	case *CreateIndex:
		if !p.IfNotExists {
			return false, nil
		}
	case *DropTable:
		if !p.IfExists {
			return false, nil
		}
	case *DropIndex:
		if !p.IfExists {
			return false, nil
		}
	default:
		return false, nil
	}
	rt, err := c.read(ctx)
	if errors.Is(err, core.ErrReaderBusy) {
		// The rows of an earlier query of the connection hold its reader, so the statement looks on a
		// reader of its own, which it closes when it has looked.
		rd, rdErr := c.e.db.reader(ctx)
		if rdErr != nil {
			return false, nil
		}
		defer func() { _ = rd.close(ctx) }()
		rt, err = rd.read(ctx)
	}
	if err != nil {
		return false, nil
	}
	ended := false
	defer func() {
		// Also when an operator panics.
		if !ended {
			_ = rt.end(ctx)
		}
	}()
	// The planted bug replaceExisting must reach the write transaction, where it replaces the table.
	s, err := buildSink(ctx, readOnly{rt}, p, args, bugs{replaceExisting: c.e.bugs.replaceExisting}, c.e.db.lengthLimit(), r.moment.env(), c.e.reading(false))
	if _, ok := s.(nothing); err != nil || !ok {
		return false, nil
	}
	r.at(rt.position(), false)
	r.doesNothing(s)
	ended = true
	return true, first(rt.end(ctx), c.e.failed())
}

// checked is the result of a statement whose sink's check failed with err, where failed is the result
// of a statement that fails after it has started to write. SQLite gives its errors of the check,
// such as `NOT NULL constraint failed`, when it steps the statement, so they set the count of changes
// as failed does; "not supported" for a value of another type leaves the count, as every "not
// supported" does. A check that computes more values than the spool limit takes sets the count, as a
// run that passes the limit does.
func checked(failed Result, err error) Result {
	if _, ok := errors.AsType[*sqlerr.Error](err); ok || errors.Is(err, core.ErrSpoolLimit) {
		return failed
	}
	return Result{}
}

// ran is the result of a statement whose sink's run failed with err, where failed is the result of a
// statement that fails after it has started to write: failed, but for an evaluation error and "not
// supported", which are s4ql's own and not SQLite's, and leave the count of changes.
func ran(failed Result, err error) Result {
	if errors.Is(err, expr.ErrEvaluation) || errors.Is(err, stmt.ErrNotSupported) {
		return Result{}
	}
	return failed
}

// checkOutside is the planted bug that checks an insert in a read transaction before its write
// transaction: the table, the column, and the key, without a write.
func (c *Conn) checkOutside(ctx context.Context, r *report, p Plan, args []*s4qlpb.Value) error {
	rt, err := c.read(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = rt.end(ctx) }()
	r.at(rt.position(), true)
	s, err := buildSink(ctx, readOnly{rt}, p, args, bugs{}, c.e.db.lengthLimit(), r.moment.env(), c.e.reading(false))
	if err != nil {
		return err
	}
	if err := s.check(ctx); err != nil {
		return err
	}
	i, ok := s.(*insert)
	if !ok {
		return internalError("the checks outside of a sink of type %T", s)
	}
	name := i.table.GetTable()
	defer i.discardHeld(ctx)
	for n, row := range i.src.data {
		if row, err = i.complete(ctx, n, row); err != nil {
			return err
		}
		existing, err := rt.get(ctx, name, valuesAt(row, i.key))
		if err != nil {
			return err
		}
		if existing != nil {
			return uniqueFailed(&core.UniqueError{PrimaryKey: true, Message: uniqueSet{columns: i.key}.failure(i.table)})
		}
	}
	return nil
}

// readOnly is a [writer] of a read transaction that writes nothing, for the sinks that are built and
// not run: for the planted bug checkOutside, and for the lookups of a write in a read-only
// transaction, which then refuses the write.
type readOnly struct {
	readTx
}

func (readOnly) createTable(context.Context, *s4qlpb.CreateTable) error { return nil }
func (readOnly) dropTable(context.Context, string) error                { return nil }
func (readOnly) createIndex(context.Context, *s4qlpb.CreateIndex) error { return nil }
func (readOnly) dropIndex(context.Context, string) error                { return nil }
func (readOnly) addColumn(context.Context, string, *s4qlpb.Column, []*s4qlpb.ForeignKey, error) error {
	return nil
}
func (readOnly) dropColumn(context.Context, string, int) error           { return nil }
func (readOnly) renameColumn(context.Context, string, int, string) error { return nil }
func (readOnly) renameTable(context.Context, string, string) error       { return nil }
func (readOnly) upsert(context.Context, string, []*s4qlpb.Value) error   { return nil }
func (readOnly) insertNew(context.Context, string, []*s4qlpb.Value, core.Conflict) (bool, error) {
	return false, nil
}
func (readOnly) delete(context.Context, string, []*s4qlpb.Value) (bool, error)            { return false, nil }
func (readOnly) keys(context.Context, string, []core.KeyColumn, func(keySet) error) error { return nil }
func (readOnly) references(context.Context, string) ([]core.Reference, error)             { return nil, nil }
func (readOnly) children(context.Context, core.Reference, []*s4qlpb.Value) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(func([]*s4qlpb.Value, error) bool) {}
}
func (readOnly) childKeys(context.Context, core.Reference, []*s4qlpb.Value, func(keySet) error) error {
	return nil
}
func (readOnly) foreignKeysBroken(context.Context) (bool, error) { return false, nil }

// query runs the plan q, with args for its parameters, in a read transaction of its own, and gives
// its rows, which hold the transaction until they end. The transaction ends if the rows cannot be
// built, also when that panics; the event of a panic is then left to [Conn.Exec] and [Conn.Query].
func (c *Conn) query(ctx context.Context, r *report, q *Query, args []*s4qlpb.Value) (_ *Rows, err error) {
	if c.tx != nil {
		return c.queryIn(ctx, r, q, args)
	}
	if c.pending() {
		r.end(ctx, ErrRowsOpen)
		return nil, ErrRowsOpen
	}
	tx, err := c.read(ctx)
	if err != nil {
		r.end(ctx, err)
		return nil, err
	}
	r.at(tx.position(), false)
	built := false
	defer func() {
		if built {
			return
		}
		endErr := tx.end(ctx)
		// The rows are not built when buildQuery fails, with an error, or panics, with none.
		if err != nil {
			err = first(err, endErr)
			r.end(ctx, err)
		}
	}()
	q, err = q.resolved(ctx, tx, c.e.bugs.nameBugs)
	if err != nil {
		return nil, err
	}
	how := c.e.queryReading(q)
	how.usage, how.sets, how.ordered = &r.spool, &r.sets, &r.ordered
	ctx = r.spool.Context(ctx)
	src, err := buildQuery(ctx, c.e.bugs.schemaReader(c.e, c.e.bugs.reader(tx), false), q, args, c.e.db.lengthLimit(), r.moment.env(), how)
	if err != nil {
		return nil, ofNames(err, r.names)
	}
	r.reads(tx, src)
	r.drew(how)
	rows := &Rows{ctx: ctx, tx: tx, src: src, columns: src.columns(), report: r, unsigned: c.e.bugs.zeroSignLost}
	if c.e.bugs.columnsKept {
		if p, ok := q.Root.(*Project); ok && p.Star && src.scanned() != nil {
			// The planted bug returns the first SELECT * metadata.
			key := keptColumns(src.scanned().table.GetTable())
			columns, _ := c.e.kept.LoadOrStore(key, rows.columns)
			rows.columns = columns.([]Column)
		}
	}
	built = true
	c.rows = rows
	return rows, nil
}

// Rows of a query, which hold its read transaction until they end: when [Rows.All] has given the last
// row or an error, when the loop over it stops early or panics, or when [Rows.Close] is called
// outside a loop over All. Rows are not safe for concurrent use.
//
// A loop over All holds the transaction while it runs, also while it is suspended in the body of
// the loop, so Close during the loop cannot end it: it makes the loop end at its next row, and the
// transaction ends then. An iterator that is suspended must be resumed, or stopped, for the
// transaction to end.
type Rows struct {
	ctx context.Context
	// tx ends the read transaction or RETURNING spool, and any transaction
	// whose end was deferred while a loop over its rows ran.
	tx interface {
		end(ctx context.Context) error
	}
	src     source
	columns []Column
	report  *report
	// reading is set while a loop over All runs, closing when Close was called during it, and done
	// once the rows have ended.
	reading, closing, done bool
	// endErr is the error of the end of the read transaction after an early end of the loop, which
	// Close gives.
	endErr error
	// cut is the error that a loop over All ends with at its next row, because the transaction of the
	// rows has ended, or nil.
	cut error
	// result of a statement that is not a query.
	result Result
	// write is the write transaction that spans statements and in which the query reads, or in which the
	// statement of a RETURNING ran, or nil.
	write writeTx
	// free is set for the rows of a RETURNING or of a statement that is no query outside a
	// transaction, whose statement is committed.
	free bool
	// unsigned is set for the planted bug zeroSignLost.
	unsigned bool
}

// Holds reports whether the rows hold a read transaction or the connection
// of an explicit transaction. A standalone RETURNING holds only its spool.
func (r *Rows) Holds() bool {
	return !r.done && !r.free
}

// Result of the statement, if it is not a query, as [Conn.Exec] gives it. A query sets no count of
// changes.
func (r *Rows) Result() Result {
	return r.result
}

// Columns of each row: their names as SQLite gives them for the query, and their declared types.
func (r *Rows) Columns() []Column {
	return r.columns
}

// All rows, in order, each with a value for each of [Rows.Columns]. The sequence ends at the first
// error, and can be used once: on rows that have ended, it gives nothing. When it ends, by its last
// row, an error, a loop that stops early, or a panic in the loop, the read transaction of the query
// ends. A failure of that end after the last row is the last error. A loop whose read ends after the
// stop of the instance for a cause other than its close ends with the error of the stop, also when
// it gave every row, in a transaction that spans statements too; but for the rows of a RETURNING
// outside a transaction, which are the answer of a statement that is committed, and no read.
func (r *Rows) All() iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		if r.done || r.reading {
			return
		}
		r.reading = true
		var err error
		// returned is set when the loop below returns, and consuming while the body of the loop over
		// All runs. A panic at any other time is in the engine.
		returned, consuming := false, false
		// The read transaction ends here when the loop stops early, panics, or meets an error. A
		// failure of that end is the error of Close.
		defer func() {
			r.reading = false
			if !returned && !consuming {
				err = errPanicked
			}
			r.endErr = r.end(err)
		}()
		consume := func(row []*s4qlpb.Value, err error) bool {
			consuming = true
			more := yield(row, err)
			consuming = false
			return more
		}
		r.read(consume, &err)
		returned = true
	}
}

// read the rows of the query, and give each to yield, up to the first error, which read sets in
// failed before it gives it. After the last row, it ends the read transaction, and a failure of
// that end, or else the stop of the instance, as [Rows.stopped] gives it, is the last error.
func (r *Rows) read(yield func([]*s4qlpb.Value, error) bool, failed *error) {
	for row, err := range r.src.rows(r.ctx) {
		if err != nil {
			err = ofNames(err, r.report.names)
			*failed = err
			yield(nil, err)
			return
		}
		if err := r.aborted(); err != nil {
			*failed = err
			yield(nil, err)
			return
		}
		r.report.rows++
		if r.unsigned {
			row = unsigned(row)
		}
		if !yield(row, nil) {
			return
		}
		if r.cut != nil {
			*failed = r.cut
			yield(nil, r.cut)
			return
		}
		if r.closing {
			return
		}
		r.report.e.host.Yield(r.ctx, "engine: between two rows of a query")
	}
	stop := r.stopped()
	if err := r.aborted(); stop == nil && !errors.Is(err, core.ErrClosed) {
		stop = err
	}
	if err := first(r.end(stop), stop); err != nil {
		yield(nil, err)
	}
}

// aborted is the error with which the rows of a statement in a write transaction that spans statements end,
// once the instance has ended the transaction or has stopped, and nil otherwise. A scan of the cache looks
// at it itself, but not a source that has read all its rows before its first one and holds them in memory
// or in a spool, such as an ORDER BY or a DISTINCT.
func (r *Rows) aborted() error {
	if r.write == nil || r.report.e.bugs.heldRowsGoOn {
		// (With heldRowsGoOn, the planted bug.)
		return nil
	}
	return r.write.aborted()
}

// Close the rows, and end the read transaction of the query, unless it has ended; see [Rows]. It
// gives the error of the end of the transaction, also of an end after a loop that stopped early, and
// else, once the instance has stopped for a cause other than its close, the error of the stop: also
// during a loop, which ends at its next row, and for rows that ended before the stop. The rows of a
// RETURNING or of a statement that is no query outside a transaction are the exception, as
// [Rows.stopped] says.
func (r *Rows) Close() error {
	if r.reading {
		r.closing = true
		return r.stopped()
	}
	if err := r.endErr; err != nil {
		r.endErr = nil
		return err
	}
	if _, held := r.src.(*returned); !r.done && !held && r.report != nil && r.report.e.bugs.keepRead {
		// The planted bug: the rows are closed, and their read transaction is left open. The rows of
		// a RETURNING or of a statement without rows have none.
		return nil
	}
	stop := r.stopped()
	return first(r.end(stop), stop)
}

// stopped is the error of the stop of the instance, once it has stopped for a cause other than its
// close, and nil otherwise, and nil for the rows of a RETURNING or of a statement that is no query
// outside a transaction: they are the answer of a statement that is committed, and no read, so that
// a committed statement is not reported as failed.
func (r *Rows) stopped() error {
	if r.free || r.report == nil {
		return nil
	}
	return r.report.e.failed()
}

// failed is the error of the stop of the instance, once it has stopped for a cause other than the
// close of the database, which is no failure, and nil otherwise.
func (e *Engine) failed() error {
	err := e.db.stopped()
	if errors.Is(err, core.ErrClosed) {
		return nil
	}
	return err
}

// quiet is err of the close of a connection without the stop of the instance, also a stop that the
// close itself caused, by a local failure of the roll back of its transaction or of the end of the
// read transaction of its reader, which the next call then gives: see [Conn.Close].
func quiet(err error) error {
	if errors.Is(err, core.ErrStopped) {
		return nil
	}
	return err
}

// end the rows of a query that ended with err, and its read transaction, and log its event.
func (r *Rows) end(err error) error {
	if r.done {
		return nil
	}
	r.done = true
	// The event is logged below, unless the end of the transaction panics.
	defer r.report.panicked(r.ctx)
	endErr := r.tx.end(r.ctx)
	r.report.end(r.ctx, first(err, endErr))
	return endErr
}

// pending reports whether the rows of the last query of the connection hold the end of a
// transaction that has ended, which then waits for a loop over the rows to end: no statement runs on
// the connection until it has.
func (c *Conn) pending() bool {
	return c.rowsOpen() && c.rows.cut != nil
}

// first of the errors that is not nil, or nil.
func first(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
