package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// The engine logs one event for each statement that it runs, when the statement ends: for a query,
// when its rows are read to the end or closed. The attributes are flat, and those that the storage
// core's events have too have the core's names, so that the event of a write statement and the event
// of the commit that it caused can be joined: by commit.parent, which is the same for both, and by
// the context, which both are logged with.
//
// The level follows the conventions of the core, so that a healthy instance logs nothing at the
// default level, Info:
//
//   - Debug: a statement that succeeded; one that failed with SQLite's error, which is an answer to
//     the application and nothing that went wrong; one that is not supported, which includes one
//     that reads on a connection whose rows of an earlier query are open; one whose arithmetic
//     failed with an evaluation error, such as an integer overflow; a text without a
//     statement; one with another number of arguments than it has parameters; one that the state of
//     the transaction of its connection does not allow; a commit that is too large; one that the
//     core refused for lack of a valid lease or because the instance has stopped, which the core
//     logs itself; and one whose context ended.
//   - Warn: one that failed with another error of the core, such as a commit of unknown outcome.
//   - Error: one that failed with an internal error, a fault of s4ql.
//
// The SQL text is in the event only at Debug, since it can hold the application's data. No value of
// a row or of an argument is in any event.
const eventStatement = "statement"

// The names of the attributes, in the conventions of the core: lowercase, with dots for namespaces
// and underscores inside words.
const (
	// attrKind is the kind of the statement: create_table, drop_table, create_index, drop_index,
	// add_column, rename_column, rename_table, insert, update, delete, or select.
	attrKind = "statement.kind"
	// attrTable is the name of the table that the statement names, as its value. A drop index and a
	// select without FROM name none, and have the empty name.
	attrTable = "statement.table"
	// attrAccess is how a select, an update, or a delete read the rows of its table, as the rules of
	// [chooseAccess] chose it: none, for no row at all, primary_key, for a get or a scan by the primary
	// key, index, for a scan by an index, or full_scan. A statement that failed before the choice has
	// none of the three attributes of its reading, and nor has a select without FROM, which reads no
	// table.
	attrAccess = "statement.access"
	// attrIndex is the name of the index of an access by an index, as the index was created, and the
	// name of the index that a create index or a drop index names, as its value.
	attrIndex = "statement.index"
	// attrIndexUnique is whether the index of a create index is unique. One that failed for the rows of its table
	// has the extended code of a broken constraint, [attrExtendedCode] 2067.
	attrIndexUnique = "statement.index.unique"
	// attrInLookups is the number of values that an IN of a list gave the access of [attrAccess] to look
	// up in its key, one after the other: those of the list that are not NULL, each once. Beside
	// [attrRowsRead] it tells a long list from values with many rows. A statement whose access uses no IN
	// has none, which tells one whose IN is left to test every row that the access reads, and so has one
	// with [attrArms].
	attrInLookups = "statement.in.lookups"
	// attrRenamedTo is the new name that a rename of a table or of a column gives, as its value. The later
	// statements on a renamed table have it as their [attrTable].
	attrRenamedTo = "statement.renamed_to"
	// attrDirection is the direction that the engine drew for a query, forward or backward, as
	// [Engine.reading] draws it, so that a run whose rows depend on it can be told from its event: the
	// direction of the scan of a query without ORDER BY, of the rows that tie of a query whose rows are
	// sorted, and of the rows of an update, a delete, or an insert of several rows with RETURNING
	// through [Conn.Query], as [Engine.order] draws it. Through [Conn.Exec], which gives no rows, the draw is made and the
	// statement has none. A statement that draws none, an update or a delete without RETURNING, or a
	// statement whose path the tests force, has none, and so has any other statement without the
	// attribute [attrAccess], such as an insert of one row with RETURNING. A query whose access
	// delivers its order omits the draw except with GROUP BY, where even
	// a delivered key can turn the unspecified grouping terms.
	attrDirection = "statement.direction"
	// attrOrder reports whether the key delivered the requested order
	// of rows or groups, or the storage sorted the whole access first.
	// A delivered order of groups can still sort within each group.
	attrOrder = "statement.order"
	// attrOrderUnique holds the names of the unique indexes without any one of which the statement is refused,
	// sorted and joined by commas: an order of it that has to be total, of a LIMIT or of the window of a
	// row_number, holds the columns of the index, and nothing else that tells the rows apart. It need not be
	// what the statement reads by, so the attribute tells who needs an index before it is dropped. A statement
	// that needs none, or that is refused for something else, does not have it.
	attrOrderUnique = "statement.order.unique"
	// attrJoinKind is the kind of a join, inner or left. A statement with several joins has the word of
	// each in this attribute and in the other texts beside it here, in the order of the text, joined by
	// commas. The counts are those of all its joins together.
	attrJoinKind = "statement.join.kind"
	// attrJoinTable is the name of the inner table of a join, as it was created, or the alias or name of a body, which is
	// empty for a subquery without an alias. Only a join has it
	// and the attributes beside it here.
	attrJoinTable = "statement.join.table"
	// attrJoinAccess is the kind of the access of each lookup in the inner table, as [attrAccess], or
	// materialized for one in the rows of a body, whose name is that of the table then.
	attrJoinAccess = "statement.join.access"
	// attrJoinIndex is the name of the index of the lookups, as [attrIndex], for one by an index.
	attrJoinIndex = "statement.join.index"
	// attrJoinLookups is the number of lookups in the inner table that the join ran. An outer row
	// that fails its own conditions, or gives NULL to the lookup, runs none.
	attrJoinLookups = "statement.join.lookups"
	// attrJoinTableLookups is the number of lookups of each join of several, in the order of the text,
	// joined by commas. It tells which join gives the rows that the next one looks up.
	attrJoinTableLookups = "statement.join.table_lookups"
	// attrJoinUnmatched is the number of outer rows of a left join that no inner row matched, whether or
	// not WHERE left out the row of NULLs. An inner join has none.
	attrJoinUnmatched = "statement.join.unmatched"
	// attrJoinDirection is the direction that the engine drew for the lookups, forward or backward.
	// A join whose loops fix the inner direction, or whose rows are aggregated, has none.
	attrJoinDirection = "statement.join.direction"
	// attrDistinctRows is the number of rows that the DISTINCT of a select compared, those that passed
	// the conditions, of which [attrRows] are left. Only a select with DISTINCT over a table has it.
	// Its [attrOrder] says how equal rows came together: delivered by a key, or sorted in a spool.
	attrDistinctRows = "statement.distinct.rows"
	// attrWindows is the number of window functions of a select, also those of its bodies. Only a select
	// with one has it.
	attrWindows = "statement.windows"
	// attrWindowRows is the number of rows that the window functions of a select see, all of which the
	// statement reads before it gives the first: those that passed the conditions, or the groups, before
	// the LIMIT, of which [attrRows] are left. It counts those that each body of the select and each arm of a
	// compound sees too. Only a select with a window function has it.
	attrWindowRows = "statement.windows.rows"
	// attrWindowCarried is the number of computed columns of bodies that a select with a window function
	// computes for every row or group that it sees, also where an operator around one or the LIMIT leaves its
	// value out. It tells why such a value fails a statement that does not give it. Only a select with one has it.
	attrWindowCarried = "statement.windows.carried"
	// attrBodies is how each common table expression and each subquery in FROM of a select ran, merged
	// into the select around it, streamed, or materialized: computed once and held, for a join or for several places
	// that read it. The innermost comes first, and those of a join in the order of the text, joined by commas, each once. Only a select with
	// one has it. [attrTable], [attrAccess], [attrIndex], and the attributes of a join are then those of
	// the innermost select, which is the one that reads a table, and the others those of the select
	// that gives the rows. The access is none also where no row of a body was asked for.
	attrBodies = "statement.bodies"
	// attrBodiesRows is the number of rows that the streamed bodies gave, together. The difference
	// from [attrRows] tells how much the selects around them left out.
	attrBodiesRows = "statement.bodies.rows"
	// attrBodiesHeld is the number of rows of the materialized bodies, together, and attrBodiesSpilled whether those of one
	// went to a temporary file. Only a statement that computed one has them. Their rows and bytes are among those of the spools
	// of the statement too.
	attrBodiesHeld    = "statement.bodies.held_rows"
	attrBodiesSpilled = "statement.bodies.spilled"
	// attrBodiesDirection is the direction that the engine drew for each streamed body, as
	// [attrDirection], the innermost first, joined by commas, and empty for one whose order no draw
	// decides. A statement without a draw for one has none, and so has one with [attrArms].
	attrBodiesDirection = "statement.bodies.direction"
	// attrArms is the number of the arms of a compound select, UNION or UNION ALL, whether it is the
	// statement or a body of it, where an arm that reads another compound counts as the arms of that.
	// Only a select with one has it and the attributes beside it here, and not where a condition
	// without a column is false. It has no [attrIndex] and no attribute of a join, [attrTable] is the
	// table of the first arm, and [attrAccess] is the widest of the arms: full_scan if one of them reads
	// its whole table, then index, primary_key, and none. A UNION has [attrDistinctRows] too, the number
	// of rows that its arms gave, where it is the outermost select.
	attrArms = "statement.arms"
	// attrArmsTable, attrArmsAccess, and attrArmsRows have a word for each arm, in the order of the
	// text, joined by commas: the name of its table, or of the first of a join, how it read that, in the
	// words of [attrAccess], none for an arm that no row was asked of, and the number of rows that it
	// gave. The first two are empty for an arm without FROM.
	attrArmsTable  = "statement.arms.table"
	attrArmsAccess = "statement.arms.access"
	attrArmsRows   = "statement.arms.rows"
	// attrRowsRead is the number of rows that the statement read from the cache, whether or not its
	// conditions held for them: by its scan or its get, by its subqueries, and, for an update, also
	// the row that it reads to check a NULL for a column that does not take it, and each row again that
	// it changes; for an insert of the rows of a select, also each row that its DO UPDATE meets; and,
	// for a delete with RETURNING through [Conn.Query], each row again that it deletes, whose values it
	// gives; through [Conn.Exec], which drops them, it reads none again.
	attrRowsRead = "statement.rows_read"
	// attrOrs is the number of ORs in the conditions of a select, an update, or a delete, those of its
	// subqueries too, which a statement without one does not have: `a or b or c` is one, and one inside
	// another counts too. An OR serves no access, so beside [attrAccess] and [attrRowsRead] it tells a
	// statement that reads its whole table for want of a condition outside its ORs.
	attrOrs = "statement.ors"
	// attrLikes is the number of LIKEs and NOT LIKEs in the conditions of a select, an update, or a
	// delete, those of its subqueries too, which a statement without one does not have. A LIKE serves no
	// access, so beside [attrAccess] and [attrRowsRead] it tells a statement that reads more rows than it
	// needs because it looks for a text by its pattern alone.
	attrLikes = "statement.likes"
	// attrJSONReads is the number of -> and ->> in the conditions of a select, an update, or a delete, those of
	// its subqueries too, which a statement without one does not have. A field of a document serves no access, so
	// beside [attrAccess] and [attrRowsRead] it tells a statement that parses the document of each row that it
	// reads, for which a column of its own with an index would do.
	attrJSONReads = "statement.json_reads"
	// attrSubqueries is the number of subqueries of a select, an update, or a delete, scalar, of
	// EXISTS, or of IN, which a statement without one does not have.
	attrSubqueries = "statement.subqueries"
	// attrSubqueriesFound is the number of the subqueries of the statement that found a row, of
	// those that it computed: 0 for a subquery whose value is NULL, or of EXISTS 0, because it found
	// no row. A statement that failed before the choice of its access, as [attrAccess] says, has none
	// of the attributes of the reading of its subqueries, and so has a select without FROM, which has
	// no access. One that computed none, a select of LIMIT 0 or a write in a read-only transaction, as
	// [build.compute] says, has none of them either.
	attrSubqueriesFound = "statement.subqueries.found"
	// attrSubqueriesRowsRead is the number of rows that the subqueries of the statement read
	// from the cache, together, which [attrRowsRead] counts too.
	attrSubqueriesRowsRead = "statement.subqueries.rows_read"
	// attrSubqueriesAccess is how each subquery of the statement read the rows of its table, in
	// the words of [attrAccess], in the order of the text, joined by commas: none also for a subquery
	// of LIMIT 0, which reads nothing, and skipped for one in an OR that no row reached, which the
	// statement did not compute. One in an OR that fails the statement has its access too, or none if it
	// failed before it read. The subquery of IN can join tables, whose accesses a + joins,
	// in the order of the text. One in a common table expression that several arms of a compound read has a
	// word for each place that reads it, and [attrSubqueries] counts it once.
	attrSubqueriesAccess = "statement.subqueries.access"
	// attrSubqueriesIndex is the name of the index that each subquery of the statement read by,
	// in the order of the text, joined by commas, empty for one that read by no index. A statement
	// whose subqueries read by none has none. A + joins the indexes of the tables of a join, each empty for
	// a table that is read by no index.
	attrSubqueriesIndex = "statement.subqueries.index"
	// attrSubqueriesOrder is how the rows of each subquery of the statement came in the order of
	// its ORDER BY, in the words of [attrOrder], in the order of the text, joined by commas, empty for
	// one without ORDER BY, for one of EXISTS, whose ORDER BY is not built, and for one of LIMIT 0,
	// which reads nothing. A statement whose subqueries have no order has none.
	attrSubqueriesOrder = "statement.subqueries.order"
	// attrSubqueriesRuns is how often the correlated subqueries of the statement ran, together: once for each
	// row that reached one. The attributes above then have the access, the index, and the order of the last
	// run that read something, and the rows of all. A statement without a correlated subquery has none.
	attrSubqueriesRuns = "statement.subqueries.runs"
	// attrInValues is the number of distinct values that the subqueries of IN and NOT IN of the statement
	// gave, together, without NULL, which it keeps until it ends. Those of a correlated subquery are gone
	// after its run and count for nothing. A statement that computed none has neither it nor attrInNull.
	attrInValues = "statement.in.values"
	// attrInNull is whether one of those subqueries gave a NULL: a NOT IN of it is true for no row.
	attrInNull = "statement.in.null"
	// attrNothing is whether a statement of IF NOT EXISTS or IF EXISTS did nothing because its object
	// was there, or not there, as SQLite does nothing then: true, or false for one that went on to do
	// what the plain statement does, also if it then failed, as in a read-only transaction. A
	// statement without the clause has none, and so has one that failed with an error of its names,
	// of its columns, or of the length limit, or before it read the database.
	attrNothing = "statement.nothing"
	// attrSQL is the SQL text, at Debug only.
	attrSQL = "statement.sql"
	// attrRows is the number of rows that the statement returned or changed: for an insert, an update,
	// or a delete with RETURNING, both, which are the same number.
	attrRows = "statement.rows"
	// attrInsertRows is the number of rows that the VALUES of an insert has, or that its select gave before the insert
	// wrote the first, which is all of them unless the select failed.
	attrInsertRows = "statement.insert.rows"
	// attrInsertSelect is the name of the first table that the select of an insert names, or empty for a select without
	// FROM. Only an insert of the rows of a select has it. It then has the attributes of a select too, which say how
	// that read its rows, but for [attrDirection], which is that of its RETURNING as for any insert.
	attrInsertSelect = "statement.insert.select"
	// attrInsertDirection is what [attrDirection] is for the select of an insert, which decides the order in which the
	// rows are inserted where the select has no ORDER BY.
	attrInsertDirection = "statement.insert.direction"
	// attrInsertUpdated is the number of times that the DO UPDATE of an insert changed a row. Of an
	// insert that succeeded, the rest of [attrRows] are rows that it inserted, and the rest of
	// [attrInsertRows] rows that met a row of their key and changed nothing. It is 0 for an insert that failed, as [attrRows] is. Only an
	// insert with ON CONFLICT has it.
	attrInsertUpdated = "statement.insert.updated"
	// attrInsertConflict is the conflict target of an insert with ON CONFLICT: the names of its columns, as their
	// values, joined by commas, or empty for a DO NOTHING without one, which takes any key or constraint. It tells an
	// upsert that takes a conflict on a unique column from one on the key.
	attrInsertConflict = "statement.insert.conflict"
	// attrInsertFailedRow is the number, from 1, of the row of VALUES, or of the select, that an insert was checking,
	// writing, or computing the RETURNING of when it failed, which no error of a constraint names. An insert that failed before its
	// first row, as for a name, for the type of a value, or for what it computes or measures before
	// it writes, has none.
	attrInsertFailedRow = "statement.insert.failed_row"
	// attrDeleteCascaded and attrDeleteNulled are the numbers of rows that the actions ON DELETE of foreign
	// keys deleted and set to NULL for a delete, which [attrRows] does not count: a delete of one row can
	// write a large commit. They are 0 for a delete that failed, as [attrRows] is. Only a delete from a table
	// that a key with an action references has them.
	attrDeleteCascaded = "statement.delete.cascaded"
	attrDeleteNulled   = "statement.delete.nulled"
	// attrUpdateCascaded is the number of rows that ON UPDATE CASCADE of foreign keys changed for an update, also
	// one of DO UPDATE, which [attrRows] does not count, a row as often as it changed. It is 0 for one that
	// failed, as [attrRows] is. Only a statement that sets a column that a key with the action references has it.
	attrUpdateCascaded = "statement.update.cascaded"
	// attrPosition is the last commit object of the state that the statement saw: the position of its
	// read transaction, or the parent of its write transaction.
	attrPosition = "statement.position"
	// attrParent is the core's name for the parent of a commit, which a write statement has.
	attrParent = "commit.parent"
	// attrOutcome is how the statement ended, in a word: see [outcomeOf].
	attrOutcome = "outcome"
	// attrError is the error of a statement that failed.
	attrError = "error"
	// attrCode and attrExtendedCode are the result codes of SQLite's error.
	attrCode         = "sqlite.code"
	attrExtendedCode = "sqlite.extended_code"
	// attrDuration is the duration of the statement on the monotonic clock of the host, from the call
	// to its end.
	attrDuration = "duration.total"

	// attrTxKind is the kind of the transaction that spans statements: write or read_only. A statement
	// in such a transaction has it too.
	attrTxKind = "transaction.kind"
	// attrTxEnd is how the transaction ended: commit or rollback.
	attrTxEnd = "transaction.end"
	// attrTxStatements is the number of statements that the connection was given while the
	// transaction was open, also those that failed.
	attrTxStatements = "transaction.statements"
	// attrTxWrites is the number of statements that changed the database in the transaction and
	// succeeded, each of which it annotated. A commit object holds their annotations only if the
	// transaction is committed and changed something in the end.
	attrTxWrites = "transaction.writes"
	// attrTxPosition is the last commit object of the state that the transaction began from.
	attrTxPosition = "transaction.position"
)

// The engine logs one event for each transaction that spans statements, when it ends, by a commit
// or a roll back, in the style of the event of a statement, with the level of [outcomeOf] for the
// error of its end. A commit that succeeded and every roll back that succeeded are at Debug. Its
// attributes are [attrTxKind], [attrTxEnd], [attrTxStatements], [attrTxWrites], [attrTxPosition],
// and for a write transaction [attrParent], which joins it to the core's event of its commit, and
// then [attrOutcome], [attrError], and [attrDuration], from the begin to the end. It has no SQL text
// and no value.
const eventTransaction = "transaction"

// outcomeOf a statement that ended with err, in a word, and the level of its event.
func outcomeOf(err error) (string, slog.Level) {
	var se *sqlerr.Error
	switch {
	case err == nil:
		return "ok", slog.LevelDebug
	case errors.As(err, &se):
		return "sqlite_error", slog.LevelDebug
	case errors.Is(err, stmt.ErrNotSupported), errors.Is(err, core.ErrReaderBusy), errors.Is(err, ErrRowsOpen):
		// A connection runs one read at a time, and a second one is what the caller asked for.
		return "not_supported", slog.LevelDebug
	case errors.Is(err, expr.ErrEvaluation):
		// An expression whose value s4ql does not give, of arithmetic or a scalar subquery of more than
		// one row, an answer to the application.
		return "evaluation_error", slog.LevelDebug
	case errors.Is(err, ErrTxOpen), errors.Is(err, ErrNoTx), errors.Is(err, ErrTxDone):
		// The caller ran something that the transaction of the connection does not allow.
		return "tx_state", slog.LevelDebug
	case errors.Is(err, core.ErrSpoolLimit):
		return "spool_limit", slog.LevelDebug
	case errors.Is(err, ErrTooLarge):
		// It is the application's transaction that is too large, and nothing that went wrong.
		return "too_large", slog.LevelDebug
	case errors.Is(err, ErrNoStatement):
		return "no_statement", slog.LevelDebug
	case errors.Is(err, ErrArguments):
		return "wrong_arguments", slog.LevelDebug
	case errors.Is(err, ErrInternal):
		return "internal_error", slog.LevelError
	case errors.Is(err, core.ErrOutcomeUnknown):
		// It is not a refusal, also if it wraps the error of the context that ended.
		return "core_error", slog.LevelWarn
	case errors.Is(err, core.ErrTxLeaseLost):
		// The instance ended the write transaction, so that it could take its lease back.
		return "lease_lost", slog.LevelDebug
	case errors.Is(err, core.ErrNoLease), errors.Is(err, core.ErrStopped):
		return "refused", slog.LevelDebug
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "canceled", slog.LevelDebug
	}
	return "core_error", slog.LevelWarn
}

// report of one statement, which becomes its event when it ends.
type report struct {
	join *nestedLoop
	// distinct is the DISTINCT of a select, and drawn whether the drawn direction decides the order of
	// its rows.
	distinct *distinct
	drawn    bool
	// windows counts the rows that the window functions of the select that gives the rows see, or is nil.
	// functions is the number of those of the statement, in its bodies too, and seen the rows of its bodies.
	windows   *windowCounts
	functions int
	seen      int64
	// names of the parameters, for [ofNames].
	names []string
	// carried is the number of the values that the selects of the bodies carry, as [attrWindowCarried] says.
	carried int
	// bodies says how each body of a select ran, as [attrBodies] says, and source is the scan of the
	// select that gives the rows, once the access is chosen, which leads to those of the bodies.
	bodies []string
	source *scan
	// joinsBody is whether a select of the statement joins a body to others.
	joinsBody bool
	// ofBodies are the attributes that [report.readsBodies] gives once the statement has ended.
	ofBodies []slog.Attr

	spool core.SpoolUsage
	// sets of the subqueries of IN, and the rows of bodies, that the statement holds open.
	sets []closer
	// ordered are the unique indexes that make an order of the statement total, as [attrOrderUnique] says.
	ordered []string
	e       *Engine
	start   time.Duration
	// moment of the statement, which the report carries, since every path of a statement has the
	// report. It is no attribute of the span or of the event.
	moment moment
	sql    string
	kind   string
	table  string
	// position is set once the statement has a transaction, and write once it is a write.
	position *format.Name
	write    bool
	// tx is the kind of the transaction that spans statements in which the statement runs, or empty.
	tx   string
	rows int64
	// given is the number of rows of the VALUES or of the select of an insert, or 0 for another statement, upserts
	// whether it has ON CONFLICT, and insert what its sink counted, once that has ended.
	given   int
	upserts bool
	// selects is whether an insert inserts the rows of a select, whose first table is from.
	// scanned is the direction that the engine drew for that select, or empty.
	selects       bool
	from, scanned string
	insert        insertCounts
	// acts holds what the actions of foreign keys did for a delete, or is nil where none can act.
	acts *actions
	// cascades holds what ON UPDATE CASCADE did for an update or an upsert, or is nil where none can act.
	cascades *cascades
	// target holds the columns of the conflict target of an insert, as [attrInsertConflict] gives them, and
	// unique is whether a create index makes a unique one.
	target string
	unique bool
	// index is the name of the index that a create index or a drop index names, or of the access.
	index string
	// access is how the statement reads the rows of its table, once that is chosen, and reader is the
	// transaction that it reads them in, which had read before rows when it was chosen.
	access string
	// lookups is the number of values that an IN gives the access to look up, or nil for one without.
	lookups *int
	reader  reader
	before  int64
	// direction is the direction that the engine drew for a query, forward or backward, or empty for a
	// statement that drew none.
	direction string
	// order is how the rows or groups came in order, as [attrOrder] says.
	order   string
	grouped bool
	// subqueries is the number of subqueries, scalar or of EXISTS, of the statement, and read what each read, once
	// they are computed.
	subqueries int
	read       []subqueryRead
	// ors, likes, and jsonReads are the numbers of ORs, of LIKEs, and of -> and ->> in the conditions of the
	// statement, as [attrOrs], [attrLikes], and [attrJSONReads] say.
	ors, likes, jsonReads int
	// renamed is the new name of a rename.
	renamed string
	// clause is set for a statement of IF NOT EXISTS or IF EXISTS, looked once its sink is built, and
	// nothing if that sink does nothing.
	clause, looked, nothing bool
	// ended is set once the event is logged.
	ended bool
	// span of the statement, once [report.trace] has started it, and wall the time on the wall clock
	// that start is.
	span trace.Span
	wall time.Time
}

// newReportFrom of a statement of the text sql that started at start, on the monotonic clock of the
// host.
func (e *Engine) newReportFrom(sql string, start time.Duration) *report {
	return &report{e: e, start: start, sql: sql, moment: e.newMoment()}
}

// of the statement s, whose kind and table it records.
func (r *report) of(s stmt.Statement) {
	r.names = s.ParameterNames()
	switch s := s.(type) {
	case *stmt.CreateTable:
		r.kind, r.table, r.clause = "create_table", s.Table.Value, s.IfNotExists
	case *stmt.DropTable:
		r.kind, r.table, r.clause = "drop_table", s.Table.Value, s.IfExists
	case *stmt.CreateIndex:
		r.kind, r.table, r.index, r.clause = "create_index", s.Table.Value, s.Index.Value, s.IfNotExists
		r.unique = s.Unique
	case *stmt.DropIndex:
		r.kind, r.index, r.clause = "drop_index", s.Index.Value, s.IfExists
	case *stmt.AddColumn:
		r.kind, r.table = "add_column", s.Table.Value
	case *stmt.DropColumn:
		r.kind, r.table = "drop_column", s.Table.Value
	case *stmt.RenameColumn:
		r.kind, r.table, r.renamed = "rename_column", s.Table.Value, s.New.Value
	case *stmt.RenameTable:
		r.kind, r.table, r.renamed = "rename_table", s.Table.Value, s.New.Value
	case *stmt.Insert:
		r.kind, r.table, r.given, r.upserts = "insert", s.Table.Value, 1+len(s.More), s.Conflict.Present()
		for i, name := range s.Conflict.Target {
			r.target += []string{"", ","}[min(i, 1)] + name.Value
		}
		if s.Select != nil {
			r.selects, r.given, r.grouped = true, 0, len(s.Select.GroupBy) > 0
			r.from = r.ofSelect(s.Select, map[*stmt.Body]bool{})
		}
	case *stmt.Update:
		r.kind, r.table, r.subqueries = "update", s.Table.Value, len(s.Subqueries)
		r.count(s.Where, nil, s.Subqueries)
	case *stmt.Delete:
		r.kind, r.table, r.subqueries = "delete", s.Table.Value, len(s.Subqueries)
		r.count(s.Where, nil, s.Subqueries)
	case *stmt.Select:
		r.kind, r.grouped = "select", len(s.GroupBy) > 0
		r.table = r.ofSelect(s, map[*stmt.Body]bool{})
	}
}

// ofSelect counts the clauses of the select s, and those of its bodies, but for those in counted, which another
// arm reads too, and to which it adds them. It gives the name of the first table.
func (r *report) ofSelect(s *stmt.Select, counted map[*stmt.Body]bool) string {
	r.subqueries += len(s.Subqueries)
	r.count(s.On(), nil, nil)
	r.count(s.Where, s.Having, s.Subqueries)
	for _, c := range s.Results {
		if isWindow(c) {
			r.functions++
		}
	}
	table := s.Table.Value
	for i, body := range s.Bodies() {
		if body == nil || counted[body] {
			continue
		}
		counted[body] = true
		first := r.ofSelect(body.Select, counted)
		for _, a := range body.Arms {
			r.ofSelect(a.Select, counted)
		}
		if i == 0 {
			table = first
		}
	}
	return table
}

// count adds the ORs, the LIKEs, and the reads of JSON of the conditions, those inside another OR too, of the expressions of a
// HAVING, and of the subqueries.
func (r *report) count(conditions []stmt.Condition, having []stmt.Expression, subqueries []stmt.Select) {
	for _, c := range conditions {
		switch {
		case c.Sides != nil:
			r.ors++
		case isLike(c.Operator):
			r.likes++
		}
		r.jsonReads += readsOfJSON(c.Expression) + readsOfJSON(c.Tested.Expression) + readsOfJSON(c.Value.Expression)
		for _, t := range c.List {
			r.jsonReads += readsOfJSON(t.Expression)
		}
		for _, side := range c.Sides {
			r.count(side, nil, nil)
		}
	}
	for _, e := range having {
		switch e.Kind {
		case stmt.ExprOr:
			r.ors++
		case stmt.ExprLike:
			r.likes++
		case stmt.ExprCall:
			if e.Function.ReadsJSON() {
				r.jsonReads++
			}
		}
		r.count(nil, e.Operands, nil)
	}
	for _, s := range subqueries {
		r.count(s.On(), nil, nil)
		r.count(s.Where, s.Having, nil)
	}
}

// readsOfJSON is the number of -> and ->> in the expression e.
func readsOfJSON(e stmt.Expression) int {
	n := 0
	if e.Kind == stmt.ExprCall && e.Function.ReadsJSON() {
		n++
	}
	for _, o := range e.Operands {
		n += readsOfJSON(o)
	}
	return n
}

// reads records how the statement reads the rows of its table in the transaction of rd: the access
// of the scan of built, the operators of the statement, a source or a sink, if it has one, and what
// its subqueries read, whose rows count as rows that the statement read.
func (r *report) reads(rd reader, built any) {
	s := scanOf(built)
	if s == nil {
		return
	}
	if q, ok := built.(*named); ok {
		r.bodies, r.joinsBody = q.bodies, q.joins
	}
	r.source = s
	r.join, r.distinct, r.drawn = s.join, s.distinct, s.distinct.drawn(s.access)
	if r.windows = s.windows; r.windows != nil {
		r.drawn = r.windows.drawn
	}
	r.access, r.index, r.order = s.describe()
	r.lookups = s.access.lookups()
	r.reader, r.before, r.read = rd, rd.rowsRead(), s.subqueries
	for _, sub := range s.subqueries {
		r.before -= sub.rows
	}
}

// readsBodies records, at the end of a select that streams a body, what the bodies read: how the innermost
// reads its table, and what the subqueries of each read. It gives the attributes of the bodies.
func (r *report) readsBodies() []slog.Attr {
	var attrs []slog.Attr
	if r.bodies != nil {
		attrs = append(attrs, slog.String(attrBodies, strings.Join(r.bodies, ",")))
	}
	s := r.source
	if r.joinsBody {
		return append(attrs, r.readsJoined()...)
	}
	if s == nil || !s.streams {
		return attrs
	}
	if read := (&armsRead{}); read.of(s) {
		return append(attrs, r.readsArms(read)...)
	}
	var rows int64
	var directions []string
	drawn, streamed := false, 0
	for s != nil && s.streams {
		body := s.body
		rows += body.given
		s = body.scanned()
		direction := ""
		if s != nil && body.how.drawn && (s.windows == nil || s.windows.drawn) && (body.grouped || s.access.order != delivered || s.distinct.drawn(s.access)) && (s.distinct == nil || s.distinct.drawn(s.access)) {
			drawn, direction = true, "forward"
			if body.how.backward {
				direction = "backward"
			}
		}
		directions = append(directions, direction)
		if s != nil {
			if s.windows != nil {
				r.seen, r.carried = r.seen+s.windows.rows, r.carried+s.windows.values()
			}
			r.read = slices.Concat(s.subqueries, r.read)
		}
		r.access, r.index, r.lookups = "none", "", nil
		if s != nil && !s.streams {
			r.access, r.index, _ = s.access.describe()
			r.join, r.lookups = s.join, s.access.lookups()
		} else if body.src != nil && s == nil {
			// The innermost has no FROM.
			r.access = ""
		}
	}
	attrs = append(attrs, slog.Int64(attrBodiesRows, rows))
	if drawn {
		for _, how := range r.bodies {
			// A body around the innermost that is not run hides those in it.
			if how == "streamed" {
				streamed++
			}
		}
		for len(directions) < streamed {
			directions = append(directions, "")
		}
		slices.Reverse(directions)
		attrs = append(attrs, slog.String(attrBodiesDirection, strings.Join(directions, ",")))
	}
	return attrs
}

// armsRead is what the arms of a compound read, with an entry for each arm in the order of the text.
type armsRead struct {
	tables, accesses, rows []string
	subqueries             []subqueryRead
	// windowed is the number of rows that the window functions of the arms and of the bodies around them see.
	windowed int64
	// carried is the number of the values that these carry.
	carried int
}

// see adds the rows that the window functions of the scan s, or nil, see.
func (a *armsRead) see(s *scan) {
	if s != nil && s.windows != nil {
		a.windowed, a.carried = a.windowed+s.windows.rows, a.carried+s.windows.values()
	}
}

// of adds what the arms under the scan s, or nil, read, if there are any, and reports whether there are. The
// subqueries and the window functions of s itself are not among those that it adds.
func (a *armsRead) of(s *scan) bool {
	var around []subqueryRead
	for s != nil && s.streams && s.join == nil {
		if s.body.arms == nil {
			s = s.body.scanned()
			if a.see(s); s != nil {
				around = slices.Concat(s.subqueries, around)
			}
			continue
		}
		for _, arm := range s.body.arms {
			in := arm.scanned()
			a.see(in)
			if a.of(in) {
				a.subqueries = append(a.subqueries, in.subqueries...)
				continue
			}
			if arm.src == nil || len(arm.tables) > 1 {
				// It did not start, or a condition without a column is false in one that reads a compound.
				for _, table := range arm.tables {
					a.tables, a.accesses, a.rows = append(a.tables, table), append(a.accesses, "none"), append(a.rows, "0")
				}
				continue
			}
			// An arm without FROM reads nothing, and has no access.
			access := ""
			var within []subqueryRead
			for in != nil && in.streams && in.join == nil {
				within = slices.Concat(in.subqueries, within)
				if access = "none"; in.body.src != nil && in.body.scanned() == nil {
					access = ""
				}
				in = in.body.scanned()
			}
			if in != nil {
				access, _, _ = in.describe()
			}
			a.tables, a.accesses, a.rows = append(a.tables, arm.tables...), append(a.accesses, access), append(a.rows, fmt.Sprint(arm.given))
			if in != nil {
				within = slices.Concat(in.subqueries, within)
			}
			a.subqueries = append(a.subqueries, within...)
		}
		a.subqueries = append(a.subqueries, around...)
		return true
	}
	return false
}

// readsArms records what the arms of a compound read, and gives the attributes of it.
func (r *report) readsArms(read *armsRead) []slog.Attr {
	r.read, r.access, r.index, r.join, r.lookups = slices.Concat(read.subqueries, r.read), "none", "", nil, nil
	r.seen, r.carried = r.seen+read.windowed, r.carried+read.carried
	return read.attrs(r)
}

// attrs of the arms, whose widest access is that of the report r.
func (read *armsRead) attrs(r *report) []slog.Attr {
	for _, access := range []string{"primary_key", "index", "full_scan"} {
		if slices.Contains(read.accesses, access) {
			r.access = access
		}
	}
	return []slog.Attr{slog.Int(attrArms, len(read.rows)), slog.String(attrArmsTable, strings.Join(read.tables, ",")),
		slog.String(attrArmsAccess, strings.Join(read.accesses, ",")), slog.String(attrArmsRows, strings.Join(read.rows, ","))}
}

// joinedReads is what the bodies of a statement read that joins one.
type joinedReads struct {
	r *report
	// rows are those that the streamed bodies gave, and held those of the materialized ones.
	rows, held                        int64
	streamed, computed, spilled, drew bool
	directions                        []string
	seen                              map[*heldBody]bool
}

// readsJoined records what the bodies of a statement that joins one read, as [report.readsBodies] does, and gives their
// attributes.
func (r *report) readsJoined() []slog.Attr {
	b := &joinedReads{r: r, seen: map[*heldBody]bool{}}
	own := r.read
	r.read = nil
	b.within(r.source)
	r.read = append(r.read, own...)
	var attrs []slog.Attr
	if read := (&armsRead{}); read.of(r.source) {
		r.access, r.index, r.join = "none", "", nil
		attrs = read.attrs(r)
	} else {
		// The innermost select that reads more than one body, or a table.
		s := r.source
		for s != nil && s.streams && s.join == nil && s.held == nil {
			if s = s.body.scanned(); s != nil {
				r.access, r.index, _ = s.describe()
				r.join = s.join
			}
		}
	}
	if b.streamed {
		attrs = append(attrs, slog.Int64(attrBodiesRows, b.rows))
	}
	if b.computed {
		attrs = append(attrs, slog.Int64(attrBodiesHeld, b.held), slog.Bool(attrBodiesSpilled, b.spilled))
	}
	if b.drew {
		attrs = append(attrs, slog.String(attrBodiesDirection, strings.Join(b.directions, ",")))
	}
	return attrs
}

// within adds what the bodies under the scan s, or nil, read, but not what the select of s does itself.
func (b *joinedReads) within(s *scan) {
	switch {
	case s == nil:
	case s.join != nil:
		b.body(s.body, s.held)
		for _, l := range s.join.loops() {
			b.body(l.inner.body, l.inner.held)
		}
	case s.streams && s.body.arms != nil:
		// A held body is one select, never the arms of a compound.
		for _, arm := range s.body.arms {
			b.query(arm)
		}
	case s.streams:
		b.body(s.body, s.held)
	}
}

// query adds what the select l reads.
func (b *joinedReads) query(l *lazy) *scan {
	s := l.scanned()
	b.within(s)
	if s != nil {
		if s.windows != nil {
			b.r.seen += s.windows.rows
		}
		b.r.read = append(b.r.read, s.subqueries...)
	}
	return s
}

// body adds the body l, or the one that held holds, unless it is nil or counted.
func (b *joinedReads) body(l *lazy, held *heldBody) {
	if held != nil {
		if b.seen[held] {
			return
		}
		b.seen[held] = true
		if l = held.lazy; held.table != nil {
			b.computed, b.held, b.spilled = true, b.held+held.table.Count(), b.spilled || held.table.Spilled()
		}
	}
	switch {
	case l == nil:
		return
	case l.src == nil:
		// It did not run, and nor did those in it.
		b.directions = append(b.directions, make([]string, l.inside+1)...)
		return
	case held == nil:
		b.streamed, b.rows = true, b.rows+l.given
	}
	s := b.query(l)
	direction := ""
	if s != nil && l.how.drawn && (s.windows == nil || s.windows.drawn) && (l.grouped || s.access.order != delivered || s.distinct.drawn(s.access)) && (s.distinct == nil || s.distinct.drawn(s.access)) {
		b.drew, direction = true, "forward"
		if l.how.backward {
			direction = "backward"
		}
	}
	b.directions = append(b.directions, direction)
}

// describe the access of the scan as [access.describe] does, or by the word of [attrBodies] for one of a body that it joins to others.
func (s *scan) describe() (kind, index, order string) {
	kind, index, order = s.access.describe()
	switch {
	case s.join == nil || !s.streams || s.access.none:
	case s.held != nil:
		kind = "materialized"
	default:
		kind = "streamed"
	}
	return kind, index, order
}

// describe the access as the event of a statement names it: its kind as [attrAccess] says, the name
// of its index for an access by an index as [attrIndex] says, and how its rows come in the order of
// ORDER BY as [attrOrder] says.
func (a access) describe() (kind, index, order string) {
	switch {
	case a.none:
		kind = "none"
	case a.full():
		kind = "full_scan"
	case a.index != "":
		kind, index = "index", a.index
	default:
		kind = "primary_key"
	}
	switch a.order {
	case delivered:
		order = "delivered"
	case sorted:
		order = "sorted"
	}
	return kind, index, order
}

// lookups of the access that an IN gives, as [attrInLookups] says, or nil where none serves it.
func (a access) lookups() *int {
	if a.points == nil {
		return nil
	}
	return new(len(a.points))
}

// doesNothing reports whether the sink s of the statement is [nothing], and records it for a
// statement of IF NOT EXISTS or IF EXISTS.
func (r *report) doesNothing(s sink) bool {
	_, ok := s.(nothing)
	if r.clause {
		r.looked, r.nothing = true, ok
	}
	return ok
}

// drew records the direction of the reading how, if the engine drew it.
func (r *report) drew(how reading) {
	if d := drawnDirection(how); d != "" {
		r.direction = d
	}
}

// drawnDirection is the direction of the reading how, if the engine drew it, or "".
func drawnDirection(how reading) string {
	switch {
	case !how.drawn:
		return ""
	case how.backward:
		return "backward"
	}
	return "forward"
}

// wrote records what the sink s counted beside its rows, if it is that of an insert, an update, or a delete, and how the select of
// an insert read its rows, if it has one that began.
func (r *report) wrote(s sink) {
	var i *insert
	switch s := s.(type) {
	case *insert:
		i = s
	case *upsert:
		i = &s.insert
		if s.set != nil {
			r.cascades = s.set.cascades
		}
	case *update:
		r.cascades = s.cascades
		return
	case *remove:
		r.acts = s.acts
		return
	default:
		return
	}
	r.insert = i.insertCounts
	q := i.query
	if q == nil {
		return
	}
	r.given = q.given
	if q.source.src != nil {
		r.scanned = drawnDirection(q.source.how)
		r.reads(q.reader, q.source.src)
		r.before = q.before
	}
}

// scanOf the operators built, a source or a sink: the scan that reads the rows of the table of a
// select, an update, or a delete, or nil for a statement that reads no rows of a table.
func scanOf(built any) *scan {
	switch o := built.(type) {
	case source:
		return o.scanned()
	case *update:
		return o.src.scanned()
	case *remove:
		return o.src.scanned()
	}
	return nil
}

// attrs of the joins of a statement: the words of each in the order of the text, joined by commas, and
// their counts in sum. A word that a join does not have is empty, and an attribute that none has is left out.
func (j *nestedLoop) attrs() []slog.Attr {
	var kinds, tables, accesses, indexes, directions, each []string
	var lookups, unmatched int64
	left := false
	for _, l := range j.loops() {
		access, index, _ := l.inner.access.describe()
		if l.inner.streams {
			access = "materialized"
		}
		kind, direction := "inner", ""
		if l.leftJoin {
			kind, left = "left", true
		}
		switch {
		case !l.drawn:
		case l.inner.access.backward:
			direction = "backward"
		default:
			direction = "forward"
		}
		table := l.inner.table.GetTable()
		if strings.HasPrefix(table, unnamed) {
			table = ""
		}
		kinds, tables, accesses = append(kinds, kind), append(tables, table), append(accesses, access)
		indexes, directions, each = append(indexes, index), append(directions, direction), append(each, fmt.Sprint(l.lookups))
		lookups, unmatched = lookups+l.lookups, unmatched+l.unmatched
	}
	var attrs []slog.Attr
	if left {
		attrs = append(attrs, slog.Int64(attrJoinUnmatched, unmatched))
	}
	attrs = append(attrs, slog.String(attrJoinKind, strings.Join(kinds, ",")), slog.String(attrJoinTable, strings.Join(tables, ",")),
		slog.String(attrJoinAccess, strings.Join(accesses, ",")), slog.Int64(attrJoinLookups, lookups))
	if len(each) > 1 {
		attrs = append(attrs, slog.String(attrJoinTableLookups, strings.Join(each, ",")))
	}
	some := func(words []string) bool { return slices.ContainsFunc(words, func(w string) bool { return w != "" }) }
	if some(indexes) {
		attrs = append(attrs, slog.String(attrJoinIndex, strings.Join(indexes, ",")))
	}
	if some(directions) {
		attrs = append(attrs, slog.String(attrJoinDirection, strings.Join(directions, ",")))
	}
	return attrs
}

// subqueryAttrs of what the subqueries of the statement read: [attrSubqueriesFound],
// [attrSubqueriesRowsRead], [attrSubqueriesAccess], and [attrSubqueriesIndex] and
// [attrSubqueriesOrder] where a subquery has an index or an order, [attrSubqueriesRuns] where one is
// correlated, and [attrInValues] and [attrInNull] where another one is of IN.
func (r *report) subqueryAttrs() []slog.Attr {
	var found int
	var rows, values, runs int64
	var access, index, order []string
	indexed, ordered, set, null, correlated := false, false, false, false, false
	for _, sub := range r.read {
		if sub.found {
			found++
		}
		rows += sub.rows
		correlated, runs = correlated || sub.correlated, runs+sub.runs
		set, null, values = set || sub.set, null || sub.null, values+sub.values
		access, index, order = append(access, sub.access), append(index, sub.index), append(order, sub.order)
		indexed, ordered = indexed || sub.index != "", ordered || sub.order != ""
	}
	attrs := []slog.Attr{slog.Int(attrSubqueriesFound, found), slog.Int64(attrSubqueriesRowsRead, rows), slog.String(attrSubqueriesAccess, strings.Join(access, ","))}
	if indexed {
		attrs = append(attrs, slog.String(attrSubqueriesIndex, strings.Join(index, ",")))
	}
	if ordered {
		attrs = append(attrs, slog.String(attrSubqueriesOrder, strings.Join(order, ",")))
	}
	if correlated {
		attrs = append(attrs, slog.Int64(attrSubqueriesRuns, runs))
	}
	if set {
		attrs = append(attrs, slog.Int64(attrInValues, values), slog.Bool(attrInNull, null))
	}
	return attrs
}

// panicked ends the statement with [errPanicked], unless its event is logged already: then the
// statement panicked in the engine before its end. A panic of the application's code in a loop over [Rows.All] is not one: the loop
// ends there as it ends at a break.
func (r *report) panicked(ctx context.Context) {
	if !r.ended {
		r.end(ctx, errPanicked)
	}
}

// at the position of the transaction of the statement.
func (r *report) at(position format.Name, write bool) {
	r.position, r.write = &position, write
}

// trace the statement with a span that starts at its start, as a child of the span of ctx, if the
// engine has a tracer and the statement has no span yet, and give the context that carries the span
// of the statement, or ctx for a statement without one.
func (r *report) trace(ctx context.Context) context.Context {
	switch {
	case r.e.tracer == nil:
		return ctx
	case r.span != nil:
		return trace.ContextWithSpan(ctx, r.span)
	}
	ctx, r.span, r.wall = r.e.startSpan(ctx, spanStatement, trace.SpanKindClient, r.start)
	return ctx
}

// end the statement with err, and log its event, unless it has ended: a statement logs one event.
// The rows of a RETURNING end after their statement, whose event is logged when it ends.
//
// The span of the statement ends with it, as [Engine.emit] says, and one that has none, such as one
// that was refused before it ran, starts and ends here, so that each event has its span.
func (r *report) end(ctx context.Context, err error) {
	if r.ended {
		return
	}
	r.ended, r.ofBodies = true, r.readsBodies()
	for _, s := range r.sets {
		// The statement has its outcome, which a failure to remove its values does not change.
		_ = s.close(ctx)
	}
	r.sets = nil
	ctx = r.trace(ctx)
	if r.span == nil {
		// The engine has no tracer: the event alone, with nothing built for a span.
		outcome, level := outcomeOf(err)
		if r.e.log.Enabled(ctx, level) {
			r.e.log.LogAttrs(ctx, level, eventStatement, r.attrs(level, outcome, err, r.e.host.Monotonic())...)
		}
		return
	}
	r.e.emit(ctx, unit{event: eventStatement, attrs: r.attrs, span: r.span, start: r.start, wall: r.wall,
		extra: r.spanAttrs, panicked: errPanicked, failure: "statement failed"}, err)
}

// attrs of the event of the statement, which ended with err at the time now, with the outcome, at the
// level.
func (r *report) attrs(level slog.Level, outcome string, err error, now time.Duration) []slog.Attr {
	var attrs []slog.Attr
	if n := r.spool.SortBytes(); n > 0 || errors.Is(err, core.ErrSpoolLimit) {
		attrs = append(attrs, slog.Int64("statement.sort_bytes", n))
	}
	if r.spool.Used {
		attrs = append(attrs, slog.Int64("statement.spool_rows", r.spool.Rows), slog.Int64("statement.spool_bytes", r.spool.Bytes))
	}
	if r.kind != "" {
		attrs = append(attrs, slog.String(attrKind, r.kind), slog.String(attrTable, r.table))
	}
	attrs = append(attrs, r.ofBodies...)
	if level == slog.LevelDebug {
		attrs = append(attrs, slog.String(attrSQL, r.sql))
	}
	if r.tx != "" {
		attrs = append(attrs, slog.String(attrTxKind, r.tx))
	}
	if r.position != nil {
		attrs = append(attrs, slog.String(attrPosition, r.position.String()))
		if r.write {
			attrs = append(attrs, slog.String(attrParent, r.position.String()))
		}
	}
	if r.join != nil {
		attrs = append(attrs, r.join.attrs()...)
	}
	if r.access != "" {
		attrs = append(attrs, slog.String(attrAccess, r.access))
	}
	if r.index != "" {
		attrs = append(attrs, slog.String(attrIndex, r.index))
	}
	if r.lookups != nil {
		attrs = append(attrs, slog.Int(attrInLookups, *r.lookups))
	}
	if r.renamed != "" {
		attrs = append(attrs, slog.String(attrRenamedTo, r.renamed))
	}
	if r.kind == "create_index" {
		attrs = append(attrs, slog.Bool(attrIndexUnique, r.unique))
	}
	// ordered reports whether the draw of a select decides something about its rows.
	ordered := (r.grouped || r.order != "delivered" || r.drawn) && (r.distinct == nil && r.windows == nil || r.drawn)
	if (r.access != "" && !r.selects || r.given > 1) && r.direction != "" && (ordered || r.selects) {
		attrs = append(attrs, slog.String(attrDirection, r.direction))
	}
	if r.access != "" && r.order != "" {
		attrs = append(attrs, slog.String(attrOrder, r.order))
	}
	if len(r.ordered) > 0 && outcome != "not_supported" {
		attrs = append(attrs, slog.String(attrOrderUnique, strings.Join(slices.Sorted(slices.Values(r.ordered)), ",")))
	}
	if r.distinct != nil {
		attrs = append(attrs, slog.Int64(attrDistinctRows, r.distinct.rows))
	}
	if r.functions > 0 && r.source != nil {
		seen, carried := r.seen, r.carried
		if r.windows != nil {
			seen, carried = seen+r.windows.rows, carried+r.windows.values()
		}
		attrs = append(attrs, slog.Int(attrWindows, r.functions), slog.Int64(attrWindowRows, seen))
		if carried > 0 {
			attrs = append(attrs, slog.Int(attrWindowCarried, carried))
		}
	}
	if r.access != "" {
		attrs = append(attrs, slog.Int64(attrRowsRead, r.reader.rowsRead()-r.before))
	}
	if r.ors > 0 {
		attrs = append(attrs, slog.Int(attrOrs, r.ors))
	}
	if r.likes > 0 {
		attrs = append(attrs, slog.Int(attrLikes, r.likes))
	}
	if r.jsonReads > 0 {
		attrs = append(attrs, slog.Int(attrJSONReads, r.jsonReads))
	}
	if r.subqueries > 0 {
		attrs = append(attrs, slog.Int(attrSubqueries, r.subqueries))
	}
	if r.access != "" && r.read != nil {
		attrs = append(attrs, r.subqueryAttrs()...)
	}
	if r.given > 0 || r.selects {
		attrs = append(attrs, slog.Int(attrInsertRows, r.given))
	}
	if r.selects {
		attrs = append(attrs, slog.String(attrInsertSelect, r.from))
	}
	if r.access != "" && r.scanned != "" && ordered {
		attrs = append(attrs, slog.String(attrInsertDirection, r.scanned))
	}
	if r.upserts {
		updated := r.insert.updated
		if err != nil {
			// As [attrRows], which counts no row of an insert that failed.
			updated = 0
		}
		attrs = append(attrs, slog.Int64(attrInsertUpdated, updated), slog.String(attrInsertConflict, r.target))
	}
	if r.insert.failed > 0 {
		attrs = append(attrs, slog.Int(attrInsertFailedRow, r.insert.failed))
	}
	if r.acts != nil {
		cascaded, nulled := r.acts.deleted, r.acts.nulled
		if err != nil {
			cascaded, nulled = 0, 0
		}
		attrs = append(attrs, slog.Int64(attrDeleteCascaded, cascaded), slog.Int64(attrDeleteNulled, nulled))
	}
	if r.cascades != nil {
		changed := r.cascades.changed
		if err != nil {
			changed = 0
		}
		attrs = append(attrs, slog.Int64(attrUpdateCascaded, changed))
	}
	if r.looked {
		attrs = append(attrs, slog.Bool(attrNothing, r.nothing))
	}
	attrs = append(attrs, slog.Int64(attrRows, r.rows), slog.String(attrOutcome, outcome))
	var se *sqlerr.Error
	if errors.As(err, &se) {
		attrs = append(attrs, slog.Int(attrCode, se.Code), slog.Int(attrExtendedCode, se.ExtendedCode))
	}
	if err != nil {
		attrs = append(attrs, slog.String(attrError, err.Error()))
	}
	return append(attrs, slog.Duration(attrDuration, now-r.start))
}

// spanAttrs of the statement that its event does not have, from the semantic conventions of
// OpenTelemetry for a database: its kind as the name of its operation, its table as the name of its
// collection, and its text, as [spanQueryText] gives it.
func (r *report) spanAttrs() []attribute.KeyValue {
	var kvs []attribute.KeyValue
	if r.kind != "" {
		kvs = append(kvs, semconv.DBOperationName(r.kind))
	}
	if r.table != "" {
		kvs = append(kvs, semconv.DBCollectionName(r.table))
	}
	if text, ok := spanQueryText(r.sql); ok {
		kvs = append(kvs, semconv.DBQueryText(text))
	}
	return kvs
}
