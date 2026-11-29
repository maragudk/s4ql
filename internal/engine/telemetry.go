package engine

import (
	"context"
	"errors"
	"log/slog"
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
	// insert, update, delete, or select.
	attrKind = "statement.kind"
	// attrTable is the name of the table that the statement names, as its value. A drop index names
	// none, and has the empty name.
	attrTable = "statement.table"
	// attrAccess is how a select, an update, or a delete read the rows of its table, as the rules of
	// [chooseAccess] chose it: none, for no row at all, primary_key, for a get or a scan by the primary
	// key, index, for a scan by an index, or full_scan. A statement that failed before the choice has
	// none of the three attributes of its reading.
	attrAccess = "statement.access"
	// attrIndex is the name of the index of an access by an index, as the index was created, and the
	// name of the index that a create index or a drop index names, as its value.
	attrIndex = "statement.index"
	// attrDirection is the direction that the engine drew for a query, forward or backward, as
	// [Engine.reading] draws it, so that a run whose rows depend on it can be told from its event: the
	// direction of the scan of a query without ORDER BY, of the rows that tie of a query whose rows are
	// sorted, and of the rows of an update or a delete with RETURNING through [Conn.Query], as
	// [Engine.order] draws it. Through [Conn.Exec], which gives no rows, the draw is made and the
	// statement has none. A statement that draws none, an update or a delete without RETURNING, or a
	// statement whose path the tests force, has none, and so has a statement without the attribute
	// [attrAccess], such as an insert with RETURNING, and a query whose access delivers the order of
	// its ORDER BY, for which the draw decides nothing.
	attrDirection = "statement.direction"
	// attrOrder is how the rows of a query with ORDER BY came in its order, as [ordering] says:
	// delivered, by the key of its access, with no sort, or sorted, by the storage, which then read
	// every row of the access before the first. A statement without ORDER BY has none, and so has a
	// query without the attribute [attrAccess].
	attrOrder = "statement.order"
	// attrRowsRead is the number of rows that the statement read from the cache, whether or not its
	// conditions held for them: by its scan or its get, by its scalar subqueries, and, for an update, also the row that it reads
	// to check a NULL for a column that does not take it, and each row again that it changes, and, for
	// a delete with RETURNING through [Conn.Query], each row again that it deletes, whose values it
	// gives; through [Conn.Exec], which drops them, it reads none again.
	attrRowsRead = "statement.rows_read"
	// attrSubqueries is the number of scalar subqueries of a select, an update, or a delete, which a
	// statement without one does not have.
	attrSubqueries = "statement.subqueries"
	// attrSubqueriesFound is the number of the scalar subqueries of the statement that found a row, of
	// those that it computed: 0 for a subquery whose value is NULL because it found no row. A
	// statement that failed before the choice of its access, as [attrAccess] says, has none of the
	// attributes of the reading of its subqueries, and so has one that computed none, because it can
	// give or change no row whatever they give, as [build.compute] says.
	attrSubqueriesFound = "statement.subqueries.found"
	// attrSubqueriesRowsRead is the number of rows that the scalar subqueries of the statement read
	// from the cache, together, which [attrRowsRead] counts too.
	attrSubqueriesRowsRead = "statement.subqueries.rows_read"
	// attrSubqueriesAccess is how each scalar subquery of the statement read the rows of its table, in
	// the words of [attrAccess], in the order of the text, joined by commas: none also for a subquery
	// of LIMIT 0, which reads nothing.
	attrSubqueriesAccess = "statement.subqueries.access"
	// attrSubqueriesIndex is the name of the index that each scalar subquery of the statement read by,
	// in the order of the text, joined by commas, empty for one that read by no index. A statement
	// whose subqueries read by none has none.
	attrSubqueriesIndex = "statement.subqueries.index"
	// attrSubqueriesOrder is how the rows of each scalar subquery of the statement came in the order of
	// its ORDER BY, in the words of [attrOrder], in the order of the text, joined by commas, empty for
	// one without ORDER BY and for one of LIMIT 0, which reads nothing. A statement whose subqueries
	// have no order has none.
	attrSubqueriesOrder = "statement.subqueries.order"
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
		// An arithmetic expression whose value s4ql does not give, an answer to the application.
		return "evaluation_error", slog.LevelDebug
	case errors.Is(err, ErrTxOpen), errors.Is(err, ErrNoTx), errors.Is(err, ErrTxDone):
		// The caller ran something that the transaction of the connection does not allow.
		return "tx_state", slog.LevelDebug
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
	e     *Engine
	start time.Duration
	sql   string
	kind  string
	table string
	// position is set once the statement has a transaction, and write once it is a write.
	position *format.Name
	write    bool
	// tx is the kind of the transaction that spans statements in which the statement runs, or empty.
	tx   string
	rows int64
	// index is the name of the index that a create index or a drop index names, or of the access.
	index string
	// access is how the statement reads the rows of its table, once that is chosen, and reader is the
	// transaction that it reads them in, which had read before rows when it was chosen.
	access string
	reader reader
	before int64
	// direction is the direction that the engine drew for a query, forward or backward, or empty for a
	// statement that drew none.
	direction string
	// order is how the rows of a query with ORDER BY came in its order, delivered or sorted, or empty
	// for a statement without ORDER BY.
	order string
	// subqueries is the number of scalar subqueries of the statement, and read what each read, once
	// they are computed.
	subqueries int
	read       []subqueryRead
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
	return &report{e: e, start: start, sql: sql}
}

// of the statement s, whose kind and table it records.
func (r *report) of(s stmt.Statement) {
	switch s := s.(type) {
	case *stmt.CreateTable:
		r.kind, r.table, r.clause = "create_table", s.Table.Value, s.IfNotExists
	case *stmt.DropTable:
		r.kind, r.table, r.clause = "drop_table", s.Table.Value, s.IfExists
	case *stmt.CreateIndex:
		r.kind, r.table, r.index, r.clause = "create_index", s.Table.Value, s.Index.Value, s.IfNotExists
	case *stmt.DropIndex:
		r.kind, r.index, r.clause = "drop_index", s.Index.Value, s.IfExists
	case *stmt.Insert:
		r.kind, r.table = "insert", s.Table.Value
	case *stmt.Update:
		r.kind, r.table, r.subqueries = "update", s.Table.Value, len(s.Subqueries)
	case *stmt.Delete:
		r.kind, r.table, r.subqueries = "delete", s.Table.Value, len(s.Subqueries)
	case *stmt.Select:
		r.kind, r.table, r.subqueries = "select", s.Table.Value, len(s.Subqueries)
	}
}

// reads records how the statement reads the rows of its table in the transaction of rd: the access
// of the scan of built, the operators of the statement, a source or a sink, if it has one, and what
// its scalar subqueries read, whose rows count as rows that the statement read.
func (r *report) reads(rd reader, built any) {
	s := scanOf(built)
	if s == nil {
		return
	}
	switch a := s.access; {
	case a.none:
		r.access = "none"
	case a.full():
		r.access = "full_scan"
	case a.index != "":
		r.access, r.index = "index", a.index
	default:
		r.access = "primary_key"
	}
	switch s.access.order {
	case delivered:
		r.order = "delivered"
	case sorted:
		r.order = "sorted"
	}
	r.reader, r.before, r.read = rd, rd.rowsRead(), s.subqueries
	for _, sub := range s.subqueries {
		r.before -= sub.rows
	}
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
	switch {
	case !how.drawn:
	case how.backward:
		r.direction = "backward"
	default:
		r.direction = "forward"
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

// subqueryAttrs of what the scalar subqueries of the statement read: [attrSubqueriesFound],
// [attrSubqueriesRowsRead], [attrSubqueriesAccess], and [attrSubqueriesIndex] and
// [attrSubqueriesOrder] where a subquery has an index or an order.
func (r *report) subqueryAttrs() []slog.Attr {
	var found int
	var rows int64
	var access, index, order []string
	indexed, ordered := false, false
	for _, sub := range r.read {
		if sub.found {
			found++
		}
		rows += sub.rows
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

// trace the statement with a span, as a child of the span of ctx, which starts at the start of the
// statement, on an engine with a tracer, unless it has one, and give the context that carries it.
func (r *report) trace(ctx context.Context) context.Context {
	if !r.e.traced || r.span != nil {
		return ctx
	}
	ctx, r.span, r.wall = r.e.startSpan(ctx, spanStatement, trace.SpanKindClient, r.start)
	return ctx
}

// end the statement with err, and log its event, unless it has ended: a statement logs one event.
// The rows of a RETURNING end after their statement, whose event is logged when it ends.
//
// The span of the statement ends with it, and one that has none, such as one that was refused
// before it ran, starts and ends here, so that each event has its span. The event is logged with the
// context that carries the span. If the log panics, the span still ends, as a statement that
// panicked.
func (r *report) end(ctx context.Context, err error) {
	if r.ended {
		return
	}
	r.ended = true
	ctx = r.trace(ctx)
	if r.span == nil || !r.span.IsRecording() {
		if r.span != nil {
			defer r.span.End()
		}
		r.log(ctx, err)
		return
	}
	outcome, level := outcomeOf(err)
	now := r.e.host.Monotonic()
	attrs := r.attrs(level, outcome, err, now)
	logged := false
	defer func() {
		if !logged {
			// The log panicked, and the panic goes on.
			err = errPanicked
			outcome, level = outcomeOf(err)
			attrs = r.attrs(level, outcome, err, now)
		}
		r.endSpan(attrs, level, err, now)
	}()
	if r.e.log.Enabled(ctx, level) {
		r.e.log.LogAttrs(ctx, level, eventStatement, attrs...)
	}
	logged = true
}

// log the event of the statement, which ended with err, if the log takes its level.
func (r *report) log(ctx context.Context, err error) {
	outcome, level := outcomeOf(err)
	if !r.e.log.Enabled(ctx, level) {
		return
	}
	r.e.log.LogAttrs(ctx, level, eventStatement, r.attrs(level, outcome, err, r.e.host.Monotonic())...)
}

// attrs of the event of the statement, which ended with err at the time now, with the outcome, at the
// level.
func (r *report) attrs(level slog.Level, outcome string, err error, now time.Duration) []slog.Attr {
	var attrs []slog.Attr
	if r.kind != "" {
		attrs = append(attrs, slog.String(attrKind, r.kind), slog.String(attrTable, r.table))
	}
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
	if r.access != "" {
		attrs = append(attrs, slog.String(attrAccess, r.access))
	}
	if r.index != "" {
		attrs = append(attrs, slog.String(attrIndex, r.index))
	}
	if r.access != "" && r.direction != "" && r.order != "delivered" {
		attrs = append(attrs, slog.String(attrDirection, r.direction))
	}
	if r.access != "" && r.order != "" {
		attrs = append(attrs, slog.String(attrOrder, r.order))
	}
	if r.access != "" {
		attrs = append(attrs, slog.Int64(attrRowsRead, r.reader.rowsRead()-r.before))
	}
	if r.subqueries > 0 {
		attrs = append(attrs, slog.Int(attrSubqueries, r.subqueries))
	}
	if r.access != "" && r.read != nil {
		attrs = append(attrs, r.subqueryAttrs()...)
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

// endSpan ends the span of the statement, which records, at the time now, with the attributes of its
// event at the level, and of the semantic conventions of OpenTelemetry for a database: the kind of the
// statement as the name of its operation, its table as the name of its collection, and its text, as
// [queryText] gives it. A statement whose event is at Warn or Error failed with err.
func (r *report) endSpan(attrs []slog.Attr, level slog.Level, err error, now time.Duration) {
	var extra []attribute.KeyValue
	if r.kind != "" {
		extra = append(extra, semconv.DBOperationName(r.kind))
	}
	if r.table != "" {
		extra = append(extra, semconv.DBCollectionName(r.table))
	}
	if text, ok := queryText(r.sql); ok {
		extra = append(extra, semconv.DBQueryText(text))
	}
	endSpan(r.span, r.wall, now-r.start, attrs, extra, level >= slog.LevelWarn, err, "statement failed")
}
