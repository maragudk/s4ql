package drivercheck_test

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-sqlite3"
	"maragu.dev/is"

	"maragu.dev/s4ql"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/hostopen"
	sqloracle "maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sql/token"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
	"maragu.dev/s4ql/internal/sqlite/crosscheck/mattnclock"
	"maragu.dev/s4ql/internal/sqlite/crosscheck/mattnrandom"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
	"maragu.dev/s4ql/internal/store/s3test"
	"maragu.dev/s4ql/internal/testshard"
)

// call of database/sql that runs a text.
type call string

const (
	callExec         call = "exec"
	callQuery        call = "query"
	callPrepareExec  call = "prepare, exec"
	callPrepareQuery call = "prepare, query"
	callQueryRow     call = "query row"
	// callExecArgument is Exec with one argument, the integer 1, in the sequences written by hand and
	// in the fuzz target: a text gets SQLite's syntax error or the "not supported" of the text, as
	// without the argument, a statement that s4ql supports with no parameter gets s4ql's error of the
	// wrong number of arguments, and one with one parameter runs.
	callExecArgument call = "exec with an argument"
	// callBegin is BeginTx of a write transaction, which stays open: the calls after it run in it,
	// until [callCommit] or [callRollback]. Its text is the name of its isolation level, as
	// [sql.IsolationLevel.String] gives it, or "" for the default; see [pair.begin].
	callBegin call = "begin"
	// callQueryArgument is Query with one argument, the integer 1, as [callExecArgument] is Exec.
	callQueryArgument call = "query with an argument"
	// callPrepareExecRuns is Prepare, and then Exec of the statement once for each run of arguments:
	// in the sequences written by hand and in the fuzz target, the integers 1, 2, and 1, so that the
	// third run meets the key of the first.
	callPrepareExecRuns call = "prepare, exec several times"
	// callBeginReadOnly is [callBegin] of a read-only transaction.
	callBeginReadOnly call = "begin read-only"
	// callCommit and callRollback end the open transaction, and do nothing without one.
	callCommit   call = "commit"
	callRollback call = "rollback"
	// callStmtExec and callStmtQuery are Prepare where the transaction began, on the [sql.DB] or the
	// [sql.Conn], and Exec or Query of the statement in the transaction through [sql.Tx.StmtContext].
	// Without a transaction they are [callPrepareExec] and [callPrepareQuery].
	callStmtExec  call = "prepare outside, exec in the transaction"
	callStmtQuery call = "prepare outside, query in the transaction"
	// callQueryOpen is Query, and in a transaction, after the comparison, the query runs again on both
	// sides, reads its first row, and leaves its rows open for the next call; see [pair.openRows].
	callQueryOpen call = "query, rows left open"
	// callBeside is Query where the transaction began: on a pinned [sql.Conn], whose statements run
	// in its transaction, and through the pool on the [sql.DB], outside the transaction, so that it
	// must not see the transaction's changes. Through the pool it runs outside only a select, and any
	// other text in the transaction, because a write beside a write transaction waits for it.
	callBeside call = "query beside the transaction"
)

// calls in the order of the bytes of the fuzz target.
var calls = []call{
	callExec, callQuery, callPrepareExec, callPrepareQuery, callQueryRow, callExecArgument, callBegin, callQueryArgument, callPrepareExecRuns,
	callBeginReadOnly, callCommit, callRollback, callStmtExec, callStmtQuery, callQueryOpen, callBeside,
}

// levels that [callBegin] and [callBeginReadOnly] name by their texts in the fuzz target: the
// default, which is "", and every level that [sql.IsolationLevel] names, and one that it does not.
var levels = []sql.IsolationLevel{
	sql.LevelDefault, sql.LevelReadUncommitted, sql.LevelReadCommitted, sql.LevelWriteCommitted, sql.LevelRepeatableRead,
	sql.LevelSnapshot, sql.LevelSerializable, sql.LevelLinearizable, sql.IsolationLevel(99),
}

// levelName of l, as the text of a begin: "" for the default.
func levelName(l sql.IsolationLevel) string {
	if l == sql.LevelDefault {
		return ""
	}
	return l.String()
}

// fixedRuns are the arguments of each run of the call c in the sequences written by hand and in the
// fuzz target: one run with the integer 1 for a call with an argument, the runs of
// [callPrepareExecRuns], and one run without arguments for every other call.
func fixedRuns(c call) [][]any {
	switch c {
	case callExecArgument, callQueryArgument:
		return [][]any{{int64(1)}}
	case callPrepareExecRuns:
		return [][]any{{int64(1)}, {int64(2)}, {int64(1)}}
	}
	return [][]any{nil}
}

// outcome of a text through a call: what an application sees.
type outcome struct {
	call call
	// failed is the step of the call that failed: "prepare", "exec", "query", "rows", "scan",
	// "begin", "commit", or "rollback", or "" if none failed.
	failed string
	// err is the error of the failed step: "code/extended: message" for SQLite's, "no rows" for
	// [sql.ErrNoRows], and the message for s4ql's own errors.
	err string
	// affected and lastID are of the [sql.Result] of an exec, or "" where there is none or it is not
	// compared.
	affected, lastID string
	// columns of a query, by their names and by the names of their database types, and the rows, in
	// the order in which they came, each as [rowText] gives it.
	columns, types string
	rows           []string
	// scans of the rows of a query, one for each row and in the order of the rows, each the values of
	// a row as a scan into a sql.Null* value and into a pointer gives them, as [readRow] gives it,
	// which [outcome.full] has and its String does not.
	scans []string
	// null reports whether a value of the rows is NULL. It is not in the text of the outcome, which
	// holds each NULL.
	null bool
	// next are the outcomes of the runs after the first of [callPrepareExecRuns], without a call.
	next []outcome
	// before are the rows of a query that failed at Next, each with its scan, as [outcome.pairs]
	// gives them, that came before its error, which the text of the outcome does not hold.
	before []string
	// event holds the attributes of s4ql's event of the last run of a statement, as [eventContext]
	// says, or is nil.
	event map[string]string
}

// String of the outcome, with the rows of a query as a multiset. SQLite leaves the order of the rows
// of a select without ORDER BY unspecified, and s4ql varies it from one query to the next, so no
// comparison is by the order of the rows: the text holds the rows in the order of their texts, and
// the rows field keeps the order in which they came. The text of a row tells its values apart from
// those of every other row, as [rowText] says, and ends where its bracket closes, so the list of
// the texts in order is the same for two outcomes only if they have the same rows the same number of
// times: a row that is wrong changes an element of the list, and a row that is missing, or one too
// many, also one that is there twice, changes its length or another element.
func (o outcome) String() string {
	return o.text(false)
}

// full text of the outcome: its String, with each row beside its scan into sql.Null* values and
// pointers, as [outcome.pairs] gives them, in the order of their texts, which a comparison of two
// outcomes compares too. A row stays with its own scan, so a scan that belongs to another row
// changes two elements of the list.
func (o outcome) full() string {
	return o.text(true)
}

// text of the outcome: its [outcome.full] if scans, and its String otherwise.
func (o outcome) text(scans bool) string {
	var b strings.Builder
	b.WriteString(string(o.call))
	if o.failed != "" {
		fmt.Fprintf(&b, ": %v failed with %v", o.failed, o.err)
	} else if o.affected != "" || o.lastID != "" {
		fmt.Fprintf(&b, ": %v affected, last insert id %v", o.affected, o.lastID)
	}
	rows, what := o.rows, "rows"
	if scans && len(o.scans) > 0 {
		rows, what = o.pairs(), "rows, each with its scan into sql.Null* values and pointers,"
	}
	rows = slices.Sorted(slices.Values(rows))
	switch {
	case o.failed != "":
	case o.columns != "" || o.types != "":
		fmt.Fprintf(&b, ": columns %q of types %q, %v %v", o.columns, o.types, what, strings.Join(rows, " "))
	case len(rows) > 0:
		// A row of QueryRow, whose columns database/sql does not give.
		fmt.Fprintf(&b, ": row %v", strings.Join(rows, " "))
	}
	for _, n := range o.next {
		fmt.Fprintf(&b, "; then%v", n.text(scans))
	}
	return b.String()
}

// pairs of the outcome: each row of a query with its scan, as [pairText] gives them, in the order in
// which the rows came.
func (o outcome) pairs() []string {
	pairs := make([]string, len(o.rows))
	for i, row := range o.rows {
		pairs[i] = pairText(row, o.scans[i])
	}
	return pairs
}

// runs of the outcome: itself, and the outcomes of its later runs.
func (o outcome) runs() []outcome {
	return append([]outcome{o}, o.next...)
}

// notSupported reports whether the outcome is s4ql's "not supported", or its error of an argument with a name
// where the parameters have none, which [argumentRefusal] gives too.
func (o outcome) notSupported() bool {
	return strings.HasPrefix(o.err, "s4ql: not supported: ") || strings.HasPrefix(o.err, wrongNames)
}

// runner is what [sql.DB], [sql.Conn], and [sql.Tx] have in common: where a text runs.
type runner interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

// queryer is a [runner] that begins transactions: a [sql.DB] or a [sql.Conn].
type queryer interface {
	runner
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// inTx is a transaction, as a [runner], with the queryer that it began on, where [callStmtExec] and
// [callStmtQuery] prepare their statements.
type inTx struct {
	*sql.Tx
	outer queryer
}

// run src through the call c on r, with the arguments of each run, and with errText for the text of
// an error. Every call but [callPrepareExecRuns] makes one run, with the arguments of the first.
func run(tb testing.TB, r runner, c call, src string, runs [][]any, errText func(testing.TB, error) string) outcome {
	tb.Helper()
	o := outcome{call: c}
	ctx := eventContext(tb.Context(), src, &o.event)
	failed := func(step string, err error) outcome {
		o.failed, o.err = step, errText(tb, err)
		return o
	}
	var args []any
	if len(runs) > 0 {
		args = runs[0]
	}
	switch c {
	case callExec, callExecArgument:
		res, err := r.ExecContext(ctx, src, args...)
		if err != nil {
			return failed("exec", err)
		}
		return result(tb, o, res)
	case callQuery, callQueryArgument, callQueryOpen, callBeside:
		rows, err := r.QueryContext(ctx, src, args...)
		if err != nil {
			return failed("query", err)
		}
		return read(tb, o, rows, errText)
	case callPrepareExec, callPrepareQuery, callPrepareExecRuns, callStmtExec, callStmtQuery:
		// A statement prepared where its transaction began runs in the transaction through
		// [sql.Tx.StmtContext], which database/sql closes when the transaction ends.
		where := r
		t, outside := r.(inTx)
		outside = outside && (c == callStmtExec || c == callStmtQuery)
		if outside {
			where = t.outer
		}
		prepared, err := where.PrepareContext(ctx, src)
		if err != nil {
			return failed("prepare", err)
		}
		defer func() { is.NotError(tb, prepared.Close()) }()
		s := prepared
		if outside {
			// Its Close gives the error of a prepare in the transaction that failed, which its run gives
			// too, and the end of the transaction closes it.
			s = t.StmtContext(ctx, prepared)
		}
		switch c {
		case callPrepareExec, callStmtExec:
			res, err := s.ExecContext(ctx, args...)
			if err != nil {
				return failed("exec", err)
			}
			return result(tb, o, res)
		case callPrepareExecRuns:
			for i, args := range runs {
				var r outcome
				if res, err := s.ExecContext(eventContext(tb.Context(), src, &r.event), args...); err != nil {
					r.failed, r.err = "exec", errText(tb, err)
				} else {
					r = result(tb, r, res)
				}
				if i == 0 {
					r.call = c
					o = r
				} else {
					o.next = append(o.next, r)
				}
			}
			return o
		}
		rows, err := s.QueryContext(ctx, args...)
		if err != nil {
			return failed("query", err)
		}
		return read(tb, o, rows, errText)
	case callQueryRow:
		return queryRow(tb, r, src, args, 0, errText)
	}
	tb.Fatalf("no call %q", c)
	return o
}

// queryRow is [run] of src through [callQueryRow] on r, with the arguments args, into width
// destinations, or, for a width of 0, into as many as the row has. database/sql gives the error of
// the query at Scan, and gives no columns of a row: with a width of 0 the query runs with one
// destination, and again with as many as database/sql says that the row has, if it has more. A
// statement that writes, as one with RETURNING, must run once, so its width is given.
func queryRow(tb testing.TB, r runner, src string, args []any, width int, errText func(testing.TB, error) string) outcome {
	tb.Helper()
	ctx := tb.Context()
	o := outcome{call: callQueryRow}
	failed := func(step string, err error) outcome {
		o.failed, o.err = step, errText(tb, err)
		return o
	}
	{
		values := make([]any, max(width, 1))
		for {
			dest := make([]any, len(values))
			for i := range values {
				dest[i] = &values[i]
			}
			err := r.QueryRowContext(eventContext(ctx, src, &o.event), src, args...).Scan(dest...)
			var n int
			if _, scanned := fmt.Sscanf(fmt.Sprint(err), "sql: expected %d destination arguments in Scan, not 1", &n); width == 0 && err != nil && scanned == nil && len(values) == 1 {
				values = make([]any, n)
				continue
			}
			if err != nil {
				return failed("scan", err)
			}
			break
		}
		for _, v := range values {
			o.null = o.null || v == nil
		}
		o.rows = []string{rowText(values)}
		return o
	}
}

// runS4QL is [run] of src through the call c on s4ql's s, with the arguments of each run, where the
// call runs on SQLite's o. The QueryRow of an insert, an update, or a delete with RETURNING runs once,
// into as many destinations as the columns of its RETURNING, which it gives on the table as o has it,
// since a second run would change the database again.
func (p *pair) runS4QL(s, o runner, c call, src string, runs [][]any) outcome {
	tb := p.tb
	tb.Helper()
	typed := p.typed(src, runs)
	if st, _ := stmt.Check(src); c == callQueryRow && returns(st) {
		var args []any
		if len(typed.runs) > 0 {
			args = typed.runs[0]
		}
		return typed.plain(queryRow(tb, s, typed.src, args, p.returningWidth(st, o), s4qlText))
	}
	return typed.plain(run(tb, s, c, typed.src, typed.runs, s4qlText))
}

// returningWidth is the number of the columns of the RETURNING of s, an insert, an update, or a
// delete, on its table as o has it: those that it names, or every column of the table for *, and 1
// for * on a table that o does not have, whose statement fails.
func (p *pair) returningWidth(s stmt.Statement, o runner) int {
	var table stmt.Name
	var r stmt.Returning
	switch s := s.(type) {
	case *stmt.Insert:
		table, r = s.Table, s.Returning
	case *stmt.Update:
		table, r = s.Table, s.Returning
	case *stmt.Delete:
		table, r = s.Table, s.Returning
	}
	if r.Columns != nil {
		return len(r.Columns)
	}
	_, columns := p.columnsIn(o, table.Value)
	if r.Results != nil {
		width := 0
		for _, c := range r.Results {
			width += map[bool]int{false: 1, true: max(len(columns), 1)}[c.Star]
		}
		return width
	}
	return max(len(columns), 1)
}

// result of an exec into o. s4ql refuses the last insert ID of every statement, which is 0 in mattn's
// driver, since no table has a rowid: the refusal is written as that 0.
func result(tb testing.TB, o outcome, res sql.Result) outcome {
	tb.Helper()
	affected, err := res.RowsAffected()
	is.NotError(tb, err)
	id, err := res.LastInsertId()
	if !errors.Is(err, s4ql.ErrNotSupported) {
		is.NotError(tb, err)
	}
	o.affected, o.lastID = fmt.Sprint(affected), fmt.Sprint(id)
	return o
}

// columnsOf gives the names of the columns of rows and those of their database types.
func columnsOf(tb testing.TB, rows *sql.Rows) (columns, types string) {
	tb.Helper()
	names, err := rows.Columns()
	is.NotError(tb, err)
	columnTypes, err := rows.ColumnTypes()
	is.NotError(tb, err)
	var typeNames []string
	for _, ct := range columnTypes {
		typeNames = append(typeNames, ct.DatabaseTypeName())
	}
	return strings.Join(names, ","), strings.Join(typeNames, ",")
}

// read the rows of a query into o, and close them.
func read(tb testing.TB, o outcome, rows *sql.Rows, errText func(testing.TB, error) string) outcome {
	tb.Helper()
	defer func() { is.NotError(tb, rows.Close()) }()
	o.columns, o.types = columnsOf(tb, rows)
	for rows.Next() {
		row, scan, null := readRow(tb, rows, strings.Split(o.types, ","))
		o.rows, o.scans, o.null = append(o.rows, row), append(o.scans, scan), o.null || null
	}
	if err := rows.Err(); err != nil {
		o.failed, o.err, o.before = "rows", errText(tb, err), o.pairs()
		o.columns, o.types, o.rows, o.scans, o.null = "", "", nil, nil, false
	}
	return o
}

// readRow that the Next of rows found, whose columns have the database types of the names: its text,
// as [rowText] gives it, the text of its scan, and whether a value of it is NULL. The scan is the row
// read again into a sql.Null* value for each column, and into a pointer for each, so that the scan
// of NULL into each is compared too: the list of the texts of the destinations, as [typedText] gives
// them, or of the error of a scan that failed, each in quotes, so that two scans have one text only
// if they are the same.
func readRow(tb testing.TB, rows *sql.Rows, names []string) (row, scan string, null bool) {
	tb.Helper()
	values := make([]any, len(names))
	dest := make([]any, len(names))
	for i := range values {
		dest[i] = &values[i]
	}
	is.NotError(tb, rows.Scan(dest...))
	for _, v := range values {
		null = null || v == nil
	}
	var texts []string
	for _, pointer := range []bool{false, true} {
		typed := make([]any, len(names))
		for i, v := range values {
			typed[i] = typedDest(v, names[i], pointer)
		}
		if err := rows.Scan(typed...); err != nil {
			texts = append(texts, "scan: "+err.Error())
			continue
		}
		for _, d := range typed {
			texts = append(texts, typedText(d))
		}
	}
	return rowText(values), fmt.Sprintf("%q", texts), null
}

// rowText of the values of a row that database/sql scanned into an any each: the list of their
// texts, as [valueText] gives them, each in quotes, such as ["int64:1" "string:a"]. Two rows have
// one text only if they have the same values: a quote, a comma, a space, or a bracket inside text is
// inside the quotes of its value, where a quote is escaped, so no value runs into the next, and the
// text of each value tells it apart from every other value.
func rowText(values []any) string {
	texts := make([]string, len(values))
	for i, v := range values {
		texts[i] = valueText(v)
	}
	return fmt.Sprintf("%q", texts)
}

// pairText of a row and its scan, as [readRow] gives them. The text of the row ends where its
// bracket closes, so two pairs have one text only if both their rows and their scans do.
func pairText(row, scan string) string {
	return row + " as " + scan
}

// valueText of a value that database/sql scanned into an any: its Go type and its value. The type
// has no colon, and the value is all that follows the first colon, so two values have one text only
// if they are the same: NULL is <nil>:<nil> and the text "<nil>" is string:<nil>, -0.0 is float64:-0,
// and a []byte that is nil is []uint8:nil, where an empty one is []uint8:[].
func valueText(v any) string {
	if b, ok := v.([]byte); ok && b == nil {
		return "[]uint8:nil"
	}
	return fmt.Sprintf("%T:%v", v, v)
}

// typedDest is a destination of a scan for the value v that database/sql scanned into an any, of a
// column of the type of the database typ: a pointer to a pointer if pointer, and otherwise a pointer
// to a sql.Null* value, of the Go type of v, or for NULL of the Go type that a value of typ has.
func typedDest(v any, typ string, pointer bool) any {
	switch v.(type) {
	case nil:
		switch typ {
		case "INT", "INTEGER":
			v = int64(0)
		case "REAL":
			v = float64(0)
		case "BLOB":
			v = []byte{}
		default:
			v = ""
		}
		return typedDest(v, typ, pointer)
	case int64:
		if pointer {
			return new(*int64)
		}
		return new(sql.NullInt64)
	case float64:
		if pointer {
			return new(*float64)
		}
		return new(sql.NullFloat64)
	case []byte:
		if pointer {
			return new(*[]byte)
		}
		return new(sql.Null[[]byte])
	}
	if pointer {
		return new(*string)
	}
	return new(sql.NullString)
}

// typedText of a destination of [typedDest] after a scan: its Go type and its value as Go writes it,
// with text in quotes, or nil for a pointer that is nil, so that NULL in a *string is *string:nil and
// the text "nil" in one is *string:"nil".
func typedText(d any) string {
	v := reflect.ValueOf(d).Elem()
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return fmt.Sprintf("%v:nil", v.Type())
		}
		return fmt.Sprintf("%v:%#v", v.Type(), v.Elem().Interface())
	}
	return fmt.Sprintf("%#v", v.Interface())
}

// s4qlText of an error of s4ql's driver, or of database/sql around it. Any error that is not
// SQLite's, "not supported", or [sql.ErrNoRows] fails the test, and so does one that breaks what
// the package's documentation promises of these.
func s4qlText(tb testing.TB, err error) string {
	tb.Helper()
	if errors.Is(err, driver.ErrBadConn) {
		tb.Fatalf("s4ql gives an error that is driver.ErrBadConn: %v", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "no rows"
	}
	if e, ok := errors.AsType[*s4ql.Error](err); ok {
		if errors.Is(err, s4ql.ErrNotSupported) || errors.Is(err, s4ql.ErrEvaluation) || err.Error() != e.Message {
			tb.Fatalf("s4ql gives SQLite's error %+v as %q, which matches ErrNotSupported: %v, or ErrEvaluation: %v", e, err, errors.Is(err, s4ql.ErrNotSupported), errors.Is(err, s4ql.ErrEvaluation))
		}
		return fmt.Sprint(e.Code, "/", e.ExtendedCode, ": ", e.Message)
	}
	if errors.Is(err, s4ql.ErrNotSupported) {
		if !strings.HasPrefix(err.Error(), "s4ql: not supported: ") {
			tb.Fatalf("s4ql gives %q, which matches ErrNotSupported", err)
		}
		return err.Error()
	}
	if errors.Is(err, s4ql.ErrEvaluation) {
		// An evaluation error of arithmetic matches the kind that its message names, which is the kind
		// that [stmttest.Justify] judges, and no other kind and no other sentinel; its message names
		// the kind, the operator, and the offset of its node. The message of a kind starts with that
		// of its sentinel, as "s4ql: integer overflow in + (at offset 42)" with that of
		// [s4ql.ErrOverflow]. The error of a scalar subquery that found a second row matches
		// [s4ql.ErrSubqueryRows] and no kind of arithmetic, and its message is that of its sentinel and
		// the offset of the subquery's opening parenthesis, as [pair.subqueryRowsWrong] judges it. The
		// error of the default of a column names its kind and its operator, as that of arithmetic does,
		// and then the column in the place of an offset, as [stmttest.DefaultMessage] writes it and
		// [pair.checkDefault] judges it.
		e, ok := stmttest.EvaluationOf(err.Error())
		if stmttest.IsDefaultMessage(err.Error()) {
			e, ok = &expr.Error{}, true
		}
		if !ok || errors.Is(err, s4ql.ErrNotSupported) {
			tb.Fatalf("s4ql gives the evaluation error %q, whose message names no kind of evaluation error, or which matches ErrNotSupported", err)
		}
		for _, kind := range []error{s4ql.ErrOverflow, s4ql.ErrDivisionByZero, s4ql.ErrNotFinite} {
			if named := strings.HasPrefix(err.Error(), kind.Error()+" in "); errors.Is(err, kind) != named {
				tb.Fatalf("s4ql gives the evaluation error %q, which matches %v: %v, where its message names that kind: %v", err, kind, errors.Is(err, kind), named)
			}
		}
		if named := e.Kind == stmttest.ErrSubqueryRows; errors.Is(err, s4ql.ErrSubqueryRows) != named {
			tb.Fatalf("s4ql gives the evaluation error %q, which matches ErrSubqueryRows: %v, where its message names that kind: %v", err, errors.Is(err, s4ql.ErrSubqueryRows), named)
		}
		return err.Error()
	}
	if strings.HasPrefix(err.Error(), wrongArguments) || strings.HasPrefix(err.Error(), wrongNames) {
		// Another number of arguments than the statement has parameters, or other names, which is an error of
		// s4ql's own and matches none of its sentinels.
		noSentinel(tb, err)
		return err.Error()
	}
	tb.Fatalf("s4ql gives %v", err)
	return ""
}

// noSentinel fails the test if err, an error of s4ql's own, matches one of s4ql's sentinels.
func noSentinel(tb testing.TB, err error) {
	tb.Helper()
	for _, sentinel := range []error{s4ql.ErrNotSupported, s4ql.ErrNotServing, s4ql.ErrOutcomeUnknown, s4ql.ErrStopped, s4ql.ErrTooLarge, s4ql.ErrEvaluation} {
		if errors.Is(err, sentinel) {
			tb.Fatalf("s4ql gives %q, which matches %v", err, sentinel)
		}
	}
}

// mattnText of an error of mattn's driver, or of database/sql around it: SQLite's error, or
// [sql.ErrNoRows]. Any other error fails the test.
func mattnText(tb testing.TB, err error) string {
	tb.Helper()
	if errors.Is(err, sql.ErrNoRows) {
		return "no rows"
	}
	if e, ok := errors.AsType[sqlite3.Error](err); ok {
		return fmt.Sprint(int(e.Code), "/", int(e.ExtendedCode), ": ", e.Error())
	}
	tb.Fatalf("mattn/go-sqlite3 gives %v", err)
	return ""
}

// firstStatement of src: the text up to the end of its first semicolon, or all of it. It is what
// the oracle runs of a text that s4ql runs or answers with SQLite's error, which holds one statement
// and maybe semicolons, spaces, and comments after it: Query and Prepare refuse a second statement,
// and a text of several statements in an Exec is [pair.several]'s. mattn runs every statement of a
// text, and one that is only a comment too, and then gives
// the result of the last: 0 rows affected after `insert into t1 (v1) values (1); -- c`, and no rows
// for `select * from t1; -- c`. SQLite's sqlite3_prepare_v2 prepares the first statement, and so
// does the engine's oracle.
//
// Semicolons before the statement are kept: mattn's Prepare gives a statement that crashes the
// process in Exec for a text that holds no statement.
func firstStatement(src string) string {
	started := false
	for _, t := range token.Tokens(src) {
		switch {
		case t.Kind == token.Space || t.Kind == token.Comment:
		case t.Kind == token.Semi && started:
			return src[:t.Offset+t.Len]
		case t.Kind != token.Semi:
			started = true
		}
	}
	return src
}

// world of the instances of s4ql of a test: a fake S3 that holds a database for each prefix.
type world struct {
	s3 *s3test.Server
	// prefixes counts the databases made.
	prefixes atomic.Int64
}

func newWorld(tb testing.TB) *world {
	tb.Helper()
	s3test.Isolate(tb)
	return &world{s3: s3test.NewServer(tb)}
}

// options of an instance of the database at prefix, with its cache in the directory cache.
func (w *world) options(prefix, cache string) s4ql.Options {
	return s4ql.Options{
		Bucket: "bucket", Prefix: prefix, Endpoint: w.s3.URL, Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test",
		PathStyle: true, CacheDir: cache, CloseTimeout: time.Minute, Logger: slog.New(eventLog{}),
	}
}

// open an instance of s4ql with the options, as [s4ql.Open] does but on the host h, and wait until it
// serves. Its queries read in the directions of the seed directions, or, if that is nil, in those that
// each draws from the host. The test closes it, or the cleanup does when the test fails first.
func open(tb testing.TB, h host.Host, directions *uint64, o s4ql.Options) *sql.DB {
	tb.Helper()
	db, err := hostopen.Open(tb.Context(), h, directions, o)
	is.NotError(tb, err)
	tb.Cleanup(func() { _ = db.Close() })
	is.NotError(tb, db.PingContext(tb.Context()))
	return db
}

// tally of the outcomes of the texts of a test, which counts nothing if it is nil.
type tally map[string]int

// comparedWithSQLite is the kind under which a tally counts the calls that ran in SQLite, whose
// outcomes [pair.compare] compared with s4ql's. Each profile has a floor of its own, as the kind is a required one of testdata/reached.
const comparedWithSQLite = "compared with SQLite"

// compared counts a call that runs in SQLite, under [comparedWithSQLite].
func (y tally) compared() {
	if y != nil {
		y[comparedWithSQLite]++
	}
}

// reached counts the kind, under "reached: ".
func (y tally) reached(kind string) {
	if y != nil {
		y["reached: "+kind]++
	}
}

// add the outcome got of s4ql for src through its call with the arguments of each run: the call, with
// arguments if a run has any, and the outcome of each run, by the kind of the statement, with a
// parameter if it has one. Each is counted once by itself, and once more after scope and a colon if
// scope is not "", such as "write transaction" for a call in one.
func (y tally) add(scope, src string, got outcome, runs [][]any) {
	if y == nil {
		return
	}
	count := func(name string) {
		y[name]++
		if scope != "" {
			y[scope+": "+name]++
		}
	}
	count("call " + string(got.call))
	if slices.ContainsFunc(runs, func(args []any) bool { return len(args) > 0 }) {
		count("call " + string(got.call) + " with arguments")
	}
	kind := statementKind(src)
	for _, o := range got.runs() {
		switch {
		case o.failed == "":
			count(kind + " ok")
			if len(o.rows) > 0 && o.columns != "" {
				count(kind + " ok with rows")
			}
		case strings.HasPrefix(o.err, wrongNames):
			count(kind + " named argument")
		case strings.HasPrefix(o.err, "s4ql: not supported: argument "):
			count(kind + " argument of a type not supported")
		case o.err == rowsOpen:
			count(kind + " while rows are open")
		case o.notSupported():
			count(kind + " not supported")
		default:
			count(kind + " " + messageKind(o.err))
		}
	}
}

// statementKind of src: the kind of the statement of slices 1 and 2 that it is, in lower case and
// with a parameter if it has one, "several statements" for a text that [stmt.Split] reads as more
// than one, or "other".
func statementKind(src string) string {
	s, _ := stmt.Check(src)
	if parts, _ := stmt.Split(src); len(parts) > 1 {
		return "several statements"
	}
	if s == nil {
		return "other"
	}
	kind := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	if s.Parameters() > 0 {
		kind += " with a parameter"
	}
	return kind
}

// reach counts in the tally what the text src with the arguments of each run, whose outcome of s4ql
// is got, reaches, under "reached: ", on the tables that SQLite has on o, where the call runs,
// before it runs there. For a text of several statements through a call that refuses it: the call
// and its outcome; [pair.reachSeveral] counts what one through Exec reaches. For an insert: each argument by its kind, as [argumentKind] names it, each
// literal by its kind, as [stmttest.LiteralKind] names it, and, for an insert into a table that
// SQLite has, the outcome of each run by the type of the key column; of each run that reaches the
// instance, by what it reaches of NULL, as [stmttest.NullCases] gives it, and of defaults, as
// [stmttest.DefaultCases] gives them; and for a table of several
// columns by the form of the insert, without a list or with one, and by its faults, as
// [stmttest.Faults] gives them, one or two. For a select of a table that SQLite has, the outcome of
// each run by its form: * by the number of columns, names, and a name that the table does not have;
// and of * and of names with NULL among the values of its rows, or, for a QueryRow, of the row that
// SQLite gives. For every statement, each run that s4ql refuses for a LIMIT, of the statement or of a
// subquery, as [stmttest.OrderRefusal] tells, by which of the two refusals it is. A join, a SELECT DISTINCT,
// a select over a body, or a select with an OR or a LIKE is left to [pair.joinOutcome], and an update or a delete with one to
// [pair.filterOutcome].
func (p *pair) reach(src string, runs [][]any, got outcome, o runner) {
	tb := p.tb
	tb.Helper()
	if forms := stmttest.FormsOf(p.refusalPrefix); forms != nil {
		// The models of what a statement reaches do not know a CASE or these functions.
		if s, _ := stmt.Check(src); p.y != nil && s != nil && got.failed == "" {
			forms(s, -1, func(kind string) { p.y.reached(p.refusalPrefix + kind) })
			if p.join.Follows != "" {
				p.y.reached(p.refusalPrefix + "follows a refusal: " + p.join.Follows)
			}
		}
		return
	}
	if p.nested && src == p.join.Src && (p.join.Nested != "" || p.join.Refusal != "") {
		// [pair.nestedOutcome] counts it.
		return
	}
	if s, _ := stmt.Check(src); p.y != nil && p.uniques && s != nil {
		p.reachUnique(s, got, o)
	}
	if p.y != nil && p.insertErrors && p.join.Src == src && !got.notSupported() {
		stmttest.InsertErrorKinds(p.join, got.err, func(kind string) { p.y.reached("insert errors: " + kind) })
	}
	if s, _ := stmt.Check(src); p.y != nil && p.foreigns && s != nil {
		p.reachForeign(s, got, o)
	}
	if s, _ := stmt.Check(src); p.y != nil && p.renames && s != nil {
		p.reachRename(src, s, got)
	}
	if s, _ := stmt.Check(src); p.y == nil || p.modelled(s) || p.valued(s) || filterChange(s) || p.lateral(s, o) {
		return
	}
	count := func(what string) { p.y["reached: "+what]++ }
	kind := func(o outcome) string {
		switch {
		case strings.HasPrefix(o.err, "s4ql: not supported: ") && (strings.Contains(o.err, " for the column ") || strings.Contains(o.err, " compared with the column ")):
			return "a value of another type"
		case o.notSupported():
			return "not supported"
		case o.failed != "":
			return messageKind(o.err)
		}
		return "ok"
	}
	if s, err := stmt.Check(src); err == nil {
		// What a statement reaches of a default that is an expression and of randomblob is counted
		// apart from the other kinds, also for one with EXISTS.
		p.reachComputed(src, s, runs, got, o, kind, count)
	}
	if s, err := stmt.Check(src); err == nil && hasExists(s) {
		// The models of what a statement reaches do not know EXISTS; see [pair.checkListed].
		p.y["reached: statement with EXISTS"]++
		return
	}
	for _, r := range got.runs() {
		if !stmttest.OrderRefusal(r.err) {
			continue
		}
		if strings.Contains(r.err, " LIMIT without ORDER BY (") {
			count("LIMIT without ORDER BY not supported")
		} else {
			count("LIMIT under an ORDER BY that can tie not supported")
		}
	}
	if p.crossed(src) {
		// [pair.textOutcome] counts it by its form.
		return
	}
	if statementKind(src) == "several statements" {
		// Through every call but Exec, which [pair.reachSeveral] counts.
		count(fmt.Sprintf("several statements through %v %v", got.call, kind(got)))
	}
	s, _ := stmt.Check(src)
	if got.notSupported() {
		stmttest.GroupRefusal(src, count)
	}
	if s == nil {
		if got.notSupported() {
			if strings.Contains(got.err, ": second aggregate in WHERE") {
				count("count(*): refused for second aggregate in WHERE")
			} else if stmttest.IsAggregateRefused(src) {
				count("text with aggregate that s4ql does not support")
			}
		}
	} else if !listedStatement(s) && stmttest.HasAggregateIn(s) && strings.Contains(got.err, "misuse of aggregate function") {
		count("aggregate misuse in non-aggregate statement: misuse of aggregate function")
	}
	// A value on the left, of slice 12, on a table that a create table if not exists, of slice 10,
	// found: a meeting of two areas that only the mixed profile has on.
	if table, where := tableWhere(s); p.found[table.Fold()] && slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.ValueFirst }) {
		count("value on the left on a table that a create table if not exists found")
	}
	p.reachReturning(s, runs, got, o, kind, count)
	p.reachSubquery(src, s, runs, got, o, kind, count)
	switch s.(type) {
	case *stmt.Update, *stmt.Delete:
		p.reachChange(s, runs, got, o, kind, count)
		return
	}
	found := false
	p.reachExists(src, s, runs, got, o, kind, func(what string) {
		count(what)
		found = found || what == "create table if not exists did nothing: a table of the name exists"
	})
	switch s := s.(type) {
	case *stmt.CreateTable:
		if found {
			p.found[s.Table.Fold()] = true
		}
	case *stmt.DropTable:
		if outs := got.runs(); len(outs) > 0 && outs[0].failed == "" {
			delete(p.found, s.Table.Fold())
		}
	}
	if sel, ok := s.(*stmt.Select); ok {
		_, columns := p.columnsIn(o, sel.Table.Value)
		if columns == nil {
			return
		}
		p.reachWhere(sel, runs, got, o, kind, columns, count)
		p.reachOrder(sel, runs, got, o, kind, columns, count)
		for i, out := range got.runs() {
			// The rows of a QueryRow, and of a select with LIMIT, are those that s4ql's scan meets
			// first, among those that tie under an ORDER BY, which vary with the direction of the scan
			// that it draws, so NULL is counted by the rows that SQLite gives for the run, which do not.
			// The rows of every other select are SQLite's, as the comparison requires. A run that failed
			// or gave no row has none.
			null := out.failed == "" && out.null
			if out.failed == "" && len(out.rows) > 0 && (got.call == callQueryRow || sel.Limited()) && i < len(runs) {
				c := callQuery
				if got.call == callQueryRow {
					c = callQueryRow
				}
				null = run(tb, o, c, firstStatement(src), runs[i:i+1], mattnText).null
			}
			if null {
				count(map[bool]string{true: "select * with NULL ", false: "select of names with NULL "}[sel.Columns == nil] + kind(out))
			}
			switch {
			case sel.Columns == nil:
				count(fmt.Sprint("select * of ", len(columns), " columns ", kind(out)))
			case slices.ContainsFunc(sel.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) < 0 }):
				count("select of a name that the table does not have " + kind(out))
			default:
				count("select of names " + kind(out))
			}
		}
		return
	}
	insert, ok := s.(*stmt.Insert)
	if !ok || stmttest.HasValueExpressions(s) || insertsSelect(s) {
		// What an insert with expressions in VALUES, or of the rows of a select, reaches is counted by
		// [pair.valuesOutcome] and [pair.selectedOutcome].
		return
	}
	if insert.More != nil {
		p.reachRows(src, insert, runs, got, o, count)
		return
	}
	if insert.Conflict.Present() {
		p.reachUpsert(src, insert, runs, got, o, count)
	}
	if insert.Parameters() > 0 {
		for _, args := range runs {
			for _, a := range args {
				count("argument " + argumentKind(a))
			}
		}
	}
	for _, v := range insert.Values {
		if v.Parameter == 0 {
			count("literal " + stmttest.LiteralKind(v.Value))
		}
	}
	table, columns := p.columnsIn(o, insert.Table.Value)
	var typ string
	for _, c := range columns {
		if c.PrimaryKey {
			typ = c.Type
		}
	}
	if typ == "" {
		return
	}
	indexes := p.indexesIn(o, table)
	for i, o := range got.runs() {
		count("insert into " + typ + " " + kind(o))
		if i >= len(runs) || !reaches(src, runs[i]) {
			continue
		}
		bound := boundArgs(runs[i])
		for _, what := range stmttest.NullCases(columns, insert, bound) {
			count(what + " " + kind(o))
		}
		for _, what := range stmttest.DefaultCases(columns, insert, bound) {
			count(what + " " + kind(o))
		}
		// A default, of slice 11, that an index, of slice 9, holds: a meeting of two areas that only
		// the mixed profile has on.
		if len(bound) == insert.Parameters() && stmttest.LeavesOutIndexed(columns, indexes, insert) {
			count("insert that leaves out a column with a default that an index holds " + kind(o))
		}
		if len(columns) < 2 {
			continue
		}
		form := "insert without a list"
		if insert.Columns != nil {
			form = "insert with a list"
		}
		count(form + " " + kind(o))
		switch faults := stmttest.Faults(columns, insert, bound); len(faults) {
		case 0:
		case 1:
			count("insert with " + faults[0] + ": " + kind(o))
		default:
			count("insert with two faults: " + kind(o))
		}
	}
}

// reachUpsert counts what the upsert s of the text src, with the arguments of each run, whose outcome
// of s4ql is got, reaches on the tables that SQLite has on o before the call, as [pair.reach] says.
// For its first run: its outcome, if s4ql refuses its arguments or SQLite does not prepare it;
// otherwise its outcome by whether its row meets a row of the table, as [stmttest.UpsertConflictQuery]
// asks SQLite in a probe whose count of changes [keepChanges] sets back, SQLite refuses the row, or
// the call runs in a read-only transaction, and by that and its action and whether its DO UPDATE has
// a WHERE; a DO UPDATE on a conflict in a write transaction; a DO UPDATE on a conflict that changes no
// row, whose WHERE is false; and the outcome of one with RETURNING, and whether its query gives a
// row. For a prepared statement run several times: the outcome of each run after the first, whose
// table the runs before changed. A refusal is told apart by whether it is of an argument, of the
// proposed row, as [stmttest.UpsertRowRule] gives it, or of DO UPDATE, and an evaluation error by
// its kind.
func (p *pair) reachUpsert(src string, s *stmt.Insert, runs [][]any, got outcome, o runner, count func(string)) {
	tb := p.tb
	tb.Helper()
	outs := got.runs()
	if len(outs) == 0 || len(runs) == 0 {
		return
	}
	table, columns := p.columnsIn(o, s.Table.Value)
	outcomeOf := func(r outcome, args []any) string {
		switch {
		case r.failed == "":
			return "ok"
		case evaluated(r):
			return "evaluation error: " + strings.TrimPrefix(messageKind(r.err), "s4ql: ")
		case r.notSupported() && argumentRefusal(args) != "":
			return "refused for an argument"
		case r.notSupported() && columns != nil && r.err == stmttest.UpsertRowRule(table, columns, s, boundArgs(args)):
			return "refused for the proposed row"
		case r.notSupported():
			return "refused for DO UPDATE"
		}
		return messageKind(r.err)
	}
	if got.call == callPrepareExecRuns {
		for i := 1; i < len(outs) && i < len(runs); i++ {
			count("upsert prepared and run again " + outcomeOf(outs[i], runs[i]))
		}
	}
	first, args := outs[0], runs[0]
	outcome := outcomeOf(first, args)
	if !reaches(src, args) {
		count("upsert whose arguments s4ql refuses " + outcome)
		return
	}
	if columns == nil {
		count("upsert that SQLite does not prepare " + outcome)
		return
	}
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		count("upsert that SQLite does not prepare " + outcome)
		return
	}
	is.NotError(tb, ps.Close())
	form := "do nothing"
	if s.Conflict.Action == stmt.DoUpdate {
		form = "do update"
		if len(s.Conflict.Where) > 0 {
			form = "do update with WHERE"
		}
	}
	situation := "in a read-only transaction"
	conflict := false
	if p.tx == nil || !p.tx.readOnly {
		restore := keepChanges(tb, o)
		q, qArgs := stmttest.UpsertConflictQuery(s, src, stmttest.KeyNames(columns), boundArgs(args))
		_, inserted, failed := upsertProbe(tb, o, q, qArgs)
		restore()
		switch {
		case failed != "":
			situation = "whose row SQLite refuses"
		case inserted == 0:
			situation, conflict = "on a conflict", true
		default:
			situation = "without a conflict"
		}
	}
	count("upsert " + form + " " + situation + " " + outcome)
	count("upsert " + situation + " " + outcome)
	doUpdate := conflict && s.Conflict.Action == stmt.DoUpdate
	if doUpdate && p.tx != nil {
		// The row of the key as the write transaction has it.
		count("upsert do update on a conflict in a write transaction " + outcome)
	}
	// A query of RETURNING that ran gives its rows, or, through QueryRow, "no rows" for none.
	read := first.failed == "" && first.columns != ""
	none := s.Returning.Present() && (read && len(first.rows) == 0 || first.call == callQueryRow && first.err == "no rows")
	if doUpdate && (first.failed == "" && first.affected == "0" || none) {
		count("upsert do update on a conflict whose WHERE is false")
	}
	if s.Returning.Present() {
		count("upsert with RETURNING " + situation + " " + outcome)
		switch {
		case none:
			count("upsert with RETURNING that gives no row")
		case read:
			count("upsert with RETURNING that gives a row")
		}
	}
}

// reachReturning counts what the insert, the update, or the delete s with RETURNING, of slice 14,
// with the arguments of each run, whose outcome of s4ql is got, reaches on its table on o, as
// [pair.reach] says, with the kind of each outcome as kind gives it: for each run, the statement by
// its call and its outcome, and the form of its RETURNING, *, names, a name twice, or a name that
// the table does not have; for a query that reads its rows to their end and succeeds, whether it
// gives no row, one, or several; and goqite's two statements as far as s4ql takes them: its send, an
// insert that leaves out a key with a default and gives the key by RETURNING, and its receive by
// id, an update of the row of a key by an argument, of columns outside the key, that gives the row
// by RETURNING.
func (p *pair) reachReturning(s stmt.Statement, runs [][]any, got outcome, o runner, kind func(outcome) string, count func(string)) {
	r := returningOf(s)
	if !r.Present() || r.Results != nil {
		// [stmttest.ReturningWrite.Kinds] counts one with more than columns.
		return
	}
	statement := map[bool]string{true: "insert", false: "update"}[isInsert(s)]
	if _, ok := s.(*stmt.Delete); ok {
		statement = "delete"
	}
	statement += " with RETURNING"
	table, _ := tableWhere(s)
	if insert, ok := s.(*stmt.Insert); ok {
		table = insert.Table
	}
	_, columns := p.columnsIn(o, table.Value)
	form := "of names"
	var positions []int
	for _, n := range r.Columns {
		position := stmttest.ColumnOf(columns, n)
		if position < 0 {
			form = "of a name that the table does not have"
			break
		}
		if slices.Contains(positions, position) {
			form = "of a name twice"
		}
		positions = append(positions, position)
	}
	if r.Columns == nil {
		form = "*"
		for i := range columns {
			positions = append(positions, i)
		}
	}
	query := slices.Contains([]call{callQuery, callPrepareQuery, callStmtQuery, callQueryArgument, callBeside}, got.call)
	for i, out := range got.runs() {
		count(statement + " through " + string(got.call) + " " + kind(out))
		if columns == nil {
			continue
		}
		count(statement + " " + form + " " + kind(out))
		if !query || out.failed != "" {
			continue
		}
		count(statement + " that gives " + map[bool]string{true: "no row", false: map[bool]string{true: "one row", false: "several rows"}[len(out.rows) == 1]}[len(out.rows) == 0])
		if len(out.rows) != 1 || i >= len(runs) {
			continue
		}
		key := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.PrimaryKey })
		if key < 0 || !slices.Contains(positions, key) {
			continue
		}
		switch s := s.(type) {
		case *stmt.Insert:
			if s.Columns != nil && columns[key].Default != "" && !slices.ContainsFunc(s.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) == key }) {
				count("goqite's send: an insert that leaves out a key with a default and gives the key by RETURNING")
			}
		case *stmt.Update:
			if len(s.Where) == 1 && s.Where[0].Operator == stmt.OpEqual && s.Where[0].Value.Parameter > 0 && stmttest.ColumnOf(columns, s.Where[0].Column) == key &&
				!slices.ContainsFunc(s.Set, func(a stmt.Assignment) bool { return stmttest.ColumnOf(columns, a.Column) == key }) && len(positions) > 1 {
				count("goqite's receive by id: an update of the row of a key by an argument that gives the row by RETURNING")
			}
		}
	}
}

// reachSubquery counts what the select, the update, or the delete s of the text src with scalar subqueries, of slice
// 15, with the arguments of each run, whose outcome of s4ql is got, reaches on the tables of o, as
// [pair.reach] says, with the kind of each outcome as kind gives it: for each run, the statement by
// its call and by its outcome, with two subqueries, and each subquery by its operator, on its side and
// on either, and by its table, that of the statement or another; for the first run, which o has the tables of,
// each subquery of a statement that s4ql's rules take, by its rows on o without its LIMIT: none, LIMIT 0, a first row
// whose value is NULL or is not, several rows, which fail a subquery without LIMIT 1, and for one of
// LIMIT 1, several whose first two tie under its ORDER BY but for the key, which s4ql's rule for a
// LIMIT requires in it; and goqite's receive, by its call, as [goqiteReceive] says.
// [pair.checkEvaluation] counts the subqueries that gave [s4ql.ErrSubqueryRows].
func (p *pair) reachSubquery(src string, s stmt.Statement, runs [][]any, got outcome, o runner, kind func(outcome) string, count func(string)) {
	tb := p.tb
	tb.Helper()
	subs := subqueriesIn(s)
	if subs == nil {
		return
	}
	statement := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	if returns(s) {
		statement += " with RETURNING"
	}
	statement += " with a subquery"
	table, where := tableWhere(s)
	_, columns := p.columnsIn(o, table.Value)
	for _, out := range got.runs() {
		outcome := kind(out)
		count(statement + " through " + string(got.call) + " " + outcome)
		if len(subs) > 1 {
			count(statement + " with two subqueries " + outcome)
		}
		for _, c := range where {
			if c.Value.Subquery == 0 {
				continue
			}
			sub := subs[c.Value.Subquery-1]
			count(fmt.Sprint("subquery compared by ", c.Operator, map[bool]string{true: " with its value on the left ", false: " "}[c.ValueFirst], outcome))
			count(fmt.Sprint("subquery compared by ", c.Operator, " on either side ", outcome))
			count("subquery of " + map[bool]string{true: "the table of its statement ", false: "another table "}[sub.Table.Fold() == table.Fold()] + outcome)
		}
		if columns != nil && goqiteReceive(s, columns, runs, out) {
			count("goqite's receive: an update with RETURNING of the row whose key a subquery of its own table gives, by an ORDER BY of two columns or more and LIMIT 1, beside a pin, that changes the row, through " + string(got.call))
			count("goqite's receive: an update with RETURNING of the row whose key a subquery of its own table gives, by an ORDER BY of two columns or more and LIMIT 1, beside a pin, that changes the row")
		}
	}
	if columns == nil || len(runs) == 0 || len(runs[0]) != s.Parameters() || argumentRefusal(runs[0]) != "" {
		return
	}
	bound := boundArgs(runs[0])
	if p.subqueryRefusal(src, s, bound, o) != "" {
		return
	}
	for _, sub := range subs {
		_, inner := p.columnsIn(o, sub.Table.Value)
		names := slices.Clone(sub.Columns)
		for _, c := range sub.Where {
			names = append(names, conditionNames(c)...)
		}
		for _, c := range sub.OrderBy {
			names = append(names, c.Name)
		}
		// A subquery with arithmetic, whose rows decide its errors, is not counted.
		if inner == nil || sub.HasAggregate() || len(sub.GroupBy) > 0 || sub.Columns == nil && len(inner) != 1 || slices.ContainsFunc(names, func(n stmt.Name) bool { return stmttest.ColumnOf(inner, n) < 0 }) ||
			stmttest.HasExpression(&stmt.Select{Where: sub.Where}) || limitArgument(sub.Limit.Parameter, bound) != "" || stmttest.WhereRule("t", inner, sub.Where, bound) != "" {
			continue
		}
		limit := int64(-1)
		switch {
		case sub.Limit.Parameter > 0:
			limit = bound[sub.Limit.Parameter-1].(int64)
		case sub.Limited():
			limit = int64(sub.Limit.Value.(stmt.Integer))
		}
		// The rows of the subquery without its LIMIT.
		all := sub
		all.Limit = stmt.Term{}
		rows, ok := p.subqueryRows(all, bound, o)
		if !ok {
			tb.Fatalf("%q: SQLite does not give the rows of the subquery %q", src, src[sub.Span.Start:sub.Span.End])
		}
		var what string
		switch {
		case limit == 0:
			what = "subquery of LIMIT 0"
		case len(rows) == 0:
			what = "subquery that finds no row"
		case rows[0] == `["<nil>:<nil>"]`:
			what = "subquery whose first row has NULL"
		default:
			what = "subquery whose first row has a value"
		}
		count(what)
		count(statement + ": " + what)
		if limit == 0 || len(rows) < 2 {
			continue
		}
		count(statement + ": subquery of several rows")
		if limit != 1 || len(sub.OrderBy) < 2 {
			// Without LIMIT 1, a subquery of several rows fails, whatever their order.
			continue
		}
		// The columns of the ORDER BY but the key, which s4ql's rule for a LIMIT requires in it, of the
		// first two rows. Where the key is not last, rows that tie under them need not tie for the first.
		var leading []stmt.Name
		for _, c := range sub.OrderBy {
			if !inner[stmttest.ColumnOf(inner, c.Name)].PrimaryKey {
				leading = append(leading, c.Name)
			}
		}
		if leading == nil {
			continue
		}
		text, args := stmttest.SelectText(&stmt.Select{Table: sub.Table, Columns: leading, Where: sub.Where}, bound, orderByClause(sub.OrderBy)+" limit 2")
		if first := run(tb, o, callQuery, text, [][]any{args}, mattnText); first.failed == "" && len(first.rows) == 2 && first.rows[0] == first.rows[1] {
			count("subquery of LIMIT 1 whose first two rows tie under its ORDER BY but for the key")
			count(statement + ": subquery of LIMIT 1 whose first two rows tie under its ORDER BY but for the key")
		}
	}
}

// goqiteReceive reports whether the update s of the table of the columns, of the run out with the
// arguments of the runs, is goqite's receive as slice 15 has it: an update with RETURNING whose WHERE
// has a column outside the key equal to a value, and the key equal to a scalar subquery of the table
// of the update, of the key, with a WHERE, an ORDER BY of two columns or more, and LIMIT 1, and that
// changes one row.
func goqiteReceive(s stmt.Statement, columns []stmttest.TableColumn, runs [][]any, out outcome) bool {
	u, ok := s.(*stmt.Update)
	if !ok || !u.Returning.Present() || out.failed != "" {
		return false
	}
	changed := out.affected == "1" || out.columns != "" && len(out.rows) == 1 || out.call == callQueryRow
	if !changed {
		return false
	}
	key := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.PrimaryKey })
	pin, next := false, false
	for _, c := range u.Where {
		position := stmttest.ColumnOf(columns, c.Column)
		switch {
		case position < 0:
			return false
		case c.Value.Subquery > 0 && position == key && c.Operator == stmt.OpEqual:
			sub := u.Subqueries[c.Value.Subquery-1]
			limit := sub.Limit.Value == stmt.Value(stmt.Integer(1))
			if sub.Limit.Parameter > 0 && len(runs) > 0 && sub.Limit.Parameter <= len(runs[0]) {
				n, ok := stmttest.Integers([]any{runs[0][sub.Limit.Parameter-1]})
				limit = ok && n[0] == 1
			}
			next = next || sub.Table.Fold() == u.Table.Fold() && len(sub.Columns) == 1 && stmttest.ColumnOf(columns, sub.Columns[0]) == key &&
				sub.Where != nil && len(sub.OrderBy) >= 2 && limit
		case c.Value.Subquery == 0 && position != key && c.Operator == stmt.OpEqual:
			pin = true
		}
	}
	return pin && next
}

// crossed reports whether src is a statement that [pair.textOutcome] judges.
func (p *pair) crossed(src string) bool {
	s, _ := stmt.Check(src)
	return p.crosses != nil && p.crosses.TextForm(s) != ""
}

// isInsert reports whether s is an insert.
func isInsert(s stmt.Statement) bool {
	_, ok := s.(*stmt.Insert)
	return ok
}

// reachWhere counts what the select sel with the arguments of each run, whose outcome of s4ql is got,
// reaches of WHERE, on its table with the columns on o, as [pair.reach] says, with the kind of each
// outcome as kind gives it: for each run that s4ql takes to the instance, each case of
// [stmttest.WhereCases], and for a query that reads its rows to their end and succeeds on a table
// with rows, whether it gives none, some, or all of them; and for any other run, one with an argument
// that s4ql does not support or with another number of arguments than parameters.
func (p *pair) reachWhere(sel *stmt.Select, runs [][]any, got outcome, o runner, kind func(outcome) string, columns []stmttest.TableColumn, count func(string)) {
	tb := p.tb
	tb.Helper()
	if sel.Where == nil {
		return
	}
	for i, out := range got.runs() {
		if i >= len(runs) {
			break
		}
		query := got.call == callQuery || got.call == callPrepareQuery || got.call == callStmtQuery
		if !reachesSelect(sel, runs[i]) {
			count("WHERE with arguments that s4ql refuses " + kind(out))
			reachValueFirst(sel, nil, kind(out), -1, count)
			continue
		}
		bound := boundArgs(runs[i])
		for _, what := range stmttest.WhereCases(columns, sel, bound) {
			count(what + " " + kind(out))
		}
		reachValueFirst(sel, bound, kind(out), map[bool]int{true: len(out.rows), false: -1}[query], count)
		if out.failed != "" || !query {
			continue
		}
		table, _ := p.columnsIn(o, sel.Table.Value)
		var n int
		is.NotError(tb, o.QueryRowContext(tb.Context(), "select count(*) from "+stmttest.Quote(table)).Scan(&n))
		switch {
		case n == 0:
		case len(out.rows) == 0:
			count("WHERE that gives no row of a table with rows")
		case len(out.rows) == n:
			count("WHERE that gives every row of a table with rows")
		default:
			count("WHERE that gives some rows of a table")
		}
	}
}

// reachOrder counts what the select sel with ORDER BY or LIMIT, of slice 13, with the arguments of
// each run, whose outcome of s4ql is got, reaches on its table with the columns on o, as [pair.reach]
// says, with the kind of each outcome as kind gives it: for each run that s4ql takes to the instance,
// a LIMIT by an argument, and an argument of LIMIT that s4ql refuses, by what it is, as
// [limitRefusal] names it; and for a query that reads its rows to their end and succeeds, an ORDER
// BY that gives two rows or more, whose order the comparison with SQLite checks, and a LIMIT that
// keeps some of the rows of the select without it and not all.
func (p *pair) reachOrder(sel *stmt.Select, runs [][]any, got outcome, o runner, kind func(outcome) string, columns []stmttest.TableColumn, count func(string)) {
	tb := p.tb
	tb.Helper()
	if sel.OrderBy == nil && !sel.Limited() {
		return
	}
	for i, out := range got.runs() {
		if i >= len(runs) {
			break
		}
		if !reachesSelect(sel, runs[i]) {
			continue
		}
		bound := boundArgs(runs[i])
		if sel.Limit.Parameter > 0 {
			if refusal := limitRefusal(columns, sel, bound); refusal != "" {
				which, _, _ := strings.Cut(refusal[strings.Index(refusal, "which is ")+len("which is "):], ", for LIMIT")
				count("LIMIT with an argument that is " + which + " " + kind(out))
				continue
			}
			count("LIMIT by an argument " + kind(out))
		}
		query := got.call == callQuery || got.call == callPrepareQuery || got.call == callStmtQuery
		if out.failed != "" || !query {
			continue
		}
		if sel.OrderBy != nil && len(out.rows) >= 2 {
			count("ORDER BY that gives two rows or more")
		}
		if !sel.Limited() {
			continue
		}
		var limit int64
		if sel.Limit.Parameter > 0 {
			limit, _ = bound[sel.Limit.Parameter-1].(int64)
		} else {
			limit = int64(sel.Limit.Value.(stmt.Integer))
		}
		whole, args := stmttest.SelectText(&stmt.Select{Table: sel.Table, Where: sel.Where, Subqueries: sel.Subqueries}, bound, "")
		var n int64
		is.NotError(tb, o.QueryRowContext(tb.Context(), "select count(*) from ("+whole+")", args...).Scan(&n))
		if limit > 0 && limit < n {
			count("LIMIT that cuts")
		}
	}
}

// reachChange counts what the update or the delete s with the arguments of each run, whose outcome of
// s4ql is got, reaches on its table on o, as [pair.reach] says, with the kind of each outcome as kind
// gives it, where "ok" of an exec is "ok, rows changed" or "ok, no row found" by the rows that it
// affected: for each run, the kind of the statement, with or without WHERE, and its outcome; one with
// arguments that s4ql refuses; and otherwise, for an update, each case of [stmttest.SetCases], and
// for a WHERE each case of the WHERE as a whole of [stmttest.WhereCases], of the select of its
// conditions as [stmttest.SelectOf] gives it, after the kind of the statement.
func (p *pair) reachChange(s stmt.Statement, runs [][]any, got outcome, o runner, kind func(outcome) string, count func(string)) {
	statement, name, where := "update", stmt.Name{}, []stmt.Condition(nil)
	switch s := s.(type) {
	case *stmt.Update:
		name, where = s.Table, s.Where
	case *stmt.Delete:
		statement, name, where = "delete", s.Table, s.Where
	}
	_, columns := p.columnsIn(o, name.Value)
	if columns == nil {
		return
	}
	for i, out := range got.runs() {
		if i >= len(runs) {
			break
		}
		outcome := kind(out)
		affected := out.affected
		switch {
		case !returns(s) || affected != "" || out.failed != "":
		case out.columns != "":
			// The rows of RETURNING of a query, one for each row that the statement changed.
			affected = fmt.Sprint(len(out.rows))
		case got.call == callQueryRow:
			// The first of them, of one row changed or more.
			affected = "1"
		}
		switch {
		case outcome != "ok" || affected == "":
		case affected == "0":
			outcome = "ok, no row found"
		default:
			outcome = "ok, rows changed"
		}
		count(statement + map[bool]string{true: " with WHERE ", false: " without WHERE "}[where != nil] + outcome)
		if len(runs[i]) != s.Parameters() || argumentRefusal(runs[i]) != "" {
			count(statement + " with arguments that s4ql refuses " + outcome)
			reachValueFirst(&stmt.Select{Where: where, Subqueries: subqueriesIn(s)}, nil, kind(out), -1, count)
			continue
		}
		bound := boundArgs(runs[i])
		sel, selArgs := stmttest.SelectOf(s, bound)
		rows := -1
		if affected != "" {
			rows = map[bool]int{true: 0, false: 1}[affected == "0"]
		}
		// Also for a SET of a column that the table does not have, as the engine's checks count it.
		reachValueFirst(sel, selArgs, kind(out), rows, count)
		missing := false
		if u, ok := s.(*stmt.Update); ok {
			for _, what := range stmttest.SetCases(columns, u, bound) {
				count(what + " " + outcome)
				missing = missing || strings.HasPrefix(what, "SET of a column that the table does not have")
			}
		}
		if where == nil || missing {
			continue
		}
		for _, what := range stmttest.WhereCases(columns, sel, selArgs) {
			if strings.HasPrefix(what, "WHERE ") {
				count(statement + " " + what + " " + outcome)
			}
		}
	}
}

// reachValueFirst counts with count each case of [stmttest.ValueFirstCases] of the select sel, whose
// arguments are args, or nil where they are not known, after the outcome of its run: the comparisons
// with the value on the left of slice 12, by their operator as the text writes it, and those with
// NULL. An outcome "ok" is "finds rows" or "finds no row" by the number of rows, the rows of a query
// or those that an update or a delete changed, and "ok" where it is -1, for a run whose rows the
// check does not count.
func reachValueFirst(sel *stmt.Select, args []any, outcome string, rows int, count func(string)) {
	if outcome == "ok" && rows >= 0 {
		outcome = map[bool]string{true: "finds no row", false: "finds rows"}[rows == 0]
	}
	for _, what := range stmttest.ValueFirstCases(sel, args) {
		count(what + " " + outcome)
	}
}

// reachesSelect reports whether s4ql takes the select sel with args to the instance: with one
// argument for each parameter, each one that s4ql supports.
func reachesSelect(sel *stmt.Select, args []any) bool {
	return len(args) == sel.Parameters() && argumentRefusal(args) == ""
}

// argumentKind of the argument a, for a count of what a test reaches, as [stmttest.ArgumentKind]
// names it, and for a kind of nil that database/sql hands the driver as nil, or as a nil []byte,
// "NULL as" or "nil []byte as" and its Go type.
func argumentKind(a any) string {
	if a == nil {
		return stmttest.ArgumentKind(a)
	}
	c := converted(a)
	if c == nil {
		return fmt.Sprintf("NULL as %T", a)
	}
	if b, ok := c.([]byte); ok && b == nil {
		if _, ok := a.([]byte); !ok {
			return fmt.Sprintf("nil []byte as %T", a)
		}
	}
	return stmttest.ArgumentKind(a)
}

// excused counts a text of the kind that the comparison excuses, which is that of a difference of
// [stmttest.Differences].
func (y tally) excused(kind string) {
	if _, err := stmttest.DifferencesOf(kind); err != nil {
		panic(err)
	}
	if y != nil {
		y["excused: "+kind]++
	}
}

// wrongArguments starts the message of s4ql's error of another number of arguments than the
// statement has parameters.
const wrongArguments = "s4ql: wrong number of arguments: "

// wrongNames starts the message of s4ql's error of the names of arguments.
const wrongNames = "s4ql: wrong arguments: "

// messageKind of an error's text: its message without the names, and for an evaluation error of
// arithmetic its kind, without the operator and the offset.
func messageKind(err string) string {
	for _, kind := range []string{
		"already exists", "no such table", "has no column named", "no such column", "values were supplied", " values for ", "duplicate column name",
		"too many columns on", "UNIQUE constraint failed", "NOT NULL constraint failed", "syntax error", "incomplete input", "unrecognized token", "no rows",
		"wrong number of arguments", "attempt to write a readonly database", "there is already a table named", "there is already an index named", "there is already another table or index with this name",
		"no such index", "constraint cannot be dropped", "row value misused", "sub-select returns", "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", "no tables specified",
		"too many columns in result set", "misuse of aggregate function", "misuse of aggregate:", "misuse of aliased aggregate",
		"all VALUES must have the same number of terms", "BY term out of range", "aggregate functions are not allowed in the GROUP BY clause", "default value of column", "Cannot add a PRIMARY KEY column", "cannot drop PRIMARY KEY column",
		"s4ql: integer overflow", "s4ql: division by zero", "s4ql: real result that is not finite", "s4ql: subquery used as a value gave more than one row",
	} {
		if strings.Contains(err, kind) {
			return kind
		}
	}
	return err
}

// prepareKinds are the kinds of [messageKind] of SQLite's errors that depend on the database, or that
// s4ql's Prepare leaves to the run as it does those of a select list, and that SQLite gives when it
// prepares a statement, where s4ql gives them when the statement runs.
var prepareKinds = []string{
	"no such table", "already exists", "has no column named", "no such column", "values were supplied", " values for ", "duplicate column name", "too many columns on",
	"there is already a table named", "there is already an index named", "there is already another table or index with this name", "no such index", "constraint cannot be dropped", "row value misused", "sub-select returns",
	"ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", "no tables specified", "too many columns in result set", "misuse of aggregate function",
	"all VALUES must have the same number of terms", "BY term out of range", "aggregate functions are not allowed in the GROUP BY clause", "default value of column", "Cannot add a PRIMARY KEY column", "cannot drop PRIMARY KEY column",
}

// The kinds of the texts that the comparison excuses, under which [tally.excused] counts them.
const (
	// excusedPrepare is a text whose error SQLite gives when it prepares the text, and s4ql when the
	// statement runs, because s4ql's Prepare checks only the text: the errors of [prepareKinds]
	// through Prepare.
	excusedPrepare = "SQLite's error at prepare, s4ql's at the run of the statement"
	// excusedStartedTable is the one difference from SQLite that the engine's tests accept too; see
	// [stmttest.ExistsAfterStart].
	excusedStartedTable = "already exists after the start of a table, accepted"
	// knownGapSuffix ends the kind of a text of a [stmttest.KnownGap], after the gap.
	knownGapSuffix = ", a known gap"
	// excusedArguments is a call with another number of arguments than its statement has
	// parameters, which s4ql refuses by its rule, where SQLite binds NULL to a parameter without an
	// argument and database/sql refuses an argument too many for mattn: it is checked against the
	// rule and SQLite's count of parameters by [pair.checkArguments], and not run in SQLite.
	excusedArguments = "the wrong number of arguments, checked against s4ql's rule"
	// excusedArgument is a call with an argument that s4ql does not support, a named one or one of
	// a type or a value that no column holds, which SQLite binds: it is checked against s4ql's rule
	// by [pair.checkRefused], and not run in SQLite.
	excusedArgument = "an argument that s4ql does not support, checked against s4ql's rule"
	// excusedType is an insert or a select with a value, a literal or an argument, of another type
	// than its column, which SQLite converts, compares as it is, or refuses with an error of its own:
	// it is checked against s4ql's rule by [pair.checkRefused], and not run in SQLite.
	excusedType = "a value of another type than its column, checked against s4ql's rule"
	// excusedUpsert is an upsert that s4ql refuses by the rule of exact types, of its proposed row or of
	// DO UPDATE, also of its arithmetic and its text, where SQLite converts by affinity or orders by
	// type: it is checked against s4ql's rules by [pair.checkRefused], as [stmttest.UpsertRefusals]
	// gives them, and not run in SQLite.
	excusedUpsert = "an upsert refused by the rules of its types, checked against s4ql's rules"
	// excusedAdd is a column that is added to a table whose rows the transaction deleted, and that has no
	// value for them, which SQLite takes: it is checked against [stmttest.RuleOfAdd] by
	// [pair.checkRefused], and not run in SQLite.
	excusedAdd = "a column for a table that the transaction emptied, checked against s4ql's rule"
	// excusedDrop is the drop of a column that a constraint or an index of its table holds, where SQLite gives an
	// error of its own.
	excusedDrop = "a column that a constraint or an index holds, checked against s4ql's rule"
	// excusedLevel is a begin with another isolation level than the default and serializable, which
	// s4ql refuses by its rule, where mattn ignores the level: it is checked against the rule by
	// [pair.begin], and nothing is begun in SQLite.
	excusedLevel = "an isolation level that s4ql does not support, checked against s4ql's rule"
	// excusedRowsOpen is a call in a transaction while the rows of a query of the transaction are
	// open, of a statement that s4ql would run, which s4ql refuses by its rule, where SQLite runs it:
	// it is checked against the rule by [pair.whileRowsOpen], and not run in SQLite.
	excusedRowsOpen = "a statement while the rows of the transaction are open, checked against s4ql's rule"
	// excusedTxOpen is a begin on a pinned connection whose transaction is open, which s4ql refuses
	// with an error of its own, and SQLite with `cannot start a transaction within a transaction`:
	// [pair.beginAgain] requires both.
	excusedTxOpen = "a begin on a connection whose transaction is open, refused by both with their own errors"
	// excusedOutside is [callStmtExec] or [callStmtQuery] through the pool, whose text mattn's Prepare
	// on the [sql.DB] refuses with an error of the names of the state outside the transaction, where
	// s4ql's Prepare checks only the text: the statement is compared with mattn's prepared in the
	// transaction, which database/sql prepares it in, by [pair.compare].
	excusedOutside = "a statement prepared outside the transaction, whose names only the transaction has, compared as prepared in it"
	// excusedQuoted is a select, an update, a delete, an upsert, or an insert with RETURNING with a name
	// in double quotes that the table does not have, or a create index whose first column in the order
	// of the text that the table does not have is in double quotes, which mattn's SQLite reads as a
	// string, and which [pair.checkQuoted] checks against the pinned build's error instead.
	excusedQuoted = "a select, an update, a delete, a create index, an upsert, or an insert with RETURNING with a name in double quotes that is no column, which mattn's SQLite reads as a string, checked against the pinned build's error"
	// excusedQuotedSubquery is a select, an update, or a delete with a scalar subquery, of slice 15,
	// and a name in double quotes that is no column of the tables that SQLite looks it up in, which
	// mattn's SQLite reads as a string, where the pinned build refuses the statement when it prepares
	// it: [pair.checkQuotedSubquery] requires an error of the names of s4ql, when the statement runs,
	// and does not run it in SQLite.
	excusedQuotedSubquery = "a statement with a subquery with a name in double quotes that is no column, which mattn's SQLite reads as a string, checked to fail on its names"
	// excusedCorrelated is a statement with a scalar subquery that names a column of the statement in its
	// ORDER BY, which s4ql refuses after SQLite's errors of the names, and SQLite runs: it is checked against
	// s4ql's rule by [pair.checkRefused], as [pair.subqueryRefusal] gives it, and not run in SQLite.
	excusedCorrelated = "a correlated subquery, checked against s4ql's rule"
	// excusedSubqueryType is a statement with a scalar subquery whose column is of another declared
	// type than the column that it is compared with, INT and INTEGER being one, which SQLite compares by
	// affinity: it is checked against s4ql's rule as [pair.subqueryRefusal] gives it.
	excusedSubqueryType = "a subquery of a column of another type than the column that it is compared with, checked against s4ql's rule"
	// excusedSubqueryLimit is a statement with a scalar subquery whose argument of LIMIT is no integer
	// from 0, which SQLite reads as LIMIT (X <> 0): it is checked against s4ql's rule as
	// [pair.subqueryRefusal] gives it.
	excusedSubqueryLimit = "an argument of the LIMIT of a subquery that is no integer from 0, checked against s4ql's rule"
	// excusedOrder is a statement with a LIMIT, of the select or of a scalar subquery, whose ORDER BY
	// does not hold the primary key of its table, which SQLite runs: it is checked against s4ql's rule
	// as [stmttest.OrderRule] gives it.
	excusedOrder = "a LIMIT whose ORDER BY can tie, checked against s4ql's rule"
	// excusedWideSubqueries is an update or a delete with two scalar subqueries of * of more than one
	// column, for which SQLite gives `sub-select returns N columns - expected 1` for the one that its
	// plan codes first, and s4ql refuses at the second: it is checked against s4ql's rule as
	// [pair.subqueryRefusal] gives it.
	excusedWideSubqueries = "two subqueries of * of more than one column, checked against s4ql's rule"
	// excusedArithmetic is a statement with arithmetic, or a column compared with or set from a column,
	// that s4ql refuses by the rule of exact types, where SQLite converts by affinity or reads text and
	// blobs as numbers: it is checked against s4ql's rules by [pair.checkRefused], as
	// [stmttest.ArithmeticRefusals] gives them, and not run in SQLite.
	excusedArithmetic = "arithmetic refused by the rules of its types, checked against s4ql's rules"
	// excusedEvaluation is a statement with arithmetic that fails with s4ql's evaluation error, an
	// integer overflow, a division by zero, or a real result that is not finite, where SQLite gives a
	// real, NULL, or an infinity: it is checked by [pair.checkEvaluation] against SQLite's own result
	// of the operator that failed, as [stmttest.Justify] says, and not run in SQLite.
	excusedEvaluation = "an evaluation error of arithmetic, which SQLite's result of its operator justifies"
	// excusedLike is an error of a LIKE that a statement of two features has in s4ql, and SQLite, which computes the
	// LIKE for no row, does not: it is checked by [pair.textFails].
	excusedLike = "an error of a value, judged by the model of the statement or by its operators, where SQLite gives another answer"
	// excusedRows are the rows, or the write, of a statement of two features that SQLite fails, in an order of its
	// own: they are checked against SQLite with NULL for what fails.
	excusedRows = "rows, judged by the model of the statement or by SQLite without the limit and in the order of the text, where SQLite fails"
	// excusedJSON is a join, or a select with a subquery or a body, of the profile of JSON that fails for a text that is no JSON, in a row that the plan of
	// SQLite leaves out, by [pair.timeJoinOutcome].
	excusedJSON = "a select that fails for a text that is no JSON, in a row that SQLite's plan leaves out"
	// excusedMalformed is a write of the profile of JSON that fails for an argument that is no JSON, which s4ql reads
	// before any row, where SQLite finds no row, by [pair.malformedArgument].
	excusedMalformed = "a write that fails for an argument that is no JSON, where SQLite finds no row"
	// excusedSubqueryRows is a statement whose scalar subquery finds a second row, which fails with
	// [s4ql.ErrSubqueryRows] where SQLite gives the value of the first row: it is checked by
	// [pair.subqueryRowsWrong] against the rows that SQLite finds for each subquery alone, and not run
	// in SQLite. A call of which a run fails with an error of arithmetic too is [excusedEvaluation].
	excusedSubqueryRows = "a subquery that found a second row, which s4ql fails, checked against SQLite's rows of the subquery"
	// excusedSpaces is a text of several statements with a space that Go's TrimSpace removes and
	// SQLite reads as part of a token, at the start of the text after a statement or at the end of the
	// text, which mattn trims and runs, and s4ql refuses as a whole: it is checked against the error of
	// [stmt.Split], and not run in SQLite.
	excusedSpaces = "spaces that mattn trims and SQLite does not take for spaces"
	// excusedSeveralArguments is a text of several statements with more arguments than its statements
	// have parameters, which mattn drops, or with fewer than a statement needs after those before it,
	// for which mattn gives an error of its own: s4ql refuses the first before any statement runs and
	// the second when the statement runs, by its rule, which [pair.several] checks, and SQLite runs the
	// statements before.
	excusedSeveralArguments = "the wrong number of arguments of a text of several statements, checked against s4ql's rule"
	// excusedSeveralReturning is a text of several statements whose last statement has RETURNING, for
	// which mattn's result is SQLite's count of changes before that statement, as
	// [severalBeforeLast] measures it, since it steps the statement once, where s4ql gives SQLite's
	// count of changes after the text, which [pair.several] requires of it.
	excusedSeveralReturning = "mattn's result of the statement before a last statement with RETURNING, where s4ql gives SQLite's count"
)

// rowsOpen is the error of s4ql for a statement in a transaction while the rows of a query of the
// transaction are open.
const rowsOpen = "s4ql: not supported: a statement while the rows of a query of a transaction on its connection are open"

// txOpen is the error of s4ql for a begin on a connection whose transaction is open.
const txOpen = "s4ql: a transaction is open on the connection"

// pair of a database of s4ql and one of SQLite through mattn, which run the same texts, on a
// connection of each that is pinned, or through the pool of each.
type pair struct {
	tb testing.TB
	w  *world
	// prefix and cache of the instance of s4ql.
	prefix, cache string
	s4ql          *sql.DB
	sqlite        *sql.DB
	// s and o are where the texts run: s4ql's and SQLite's, a [sql.Conn] of each if pinned, and the
	// [sql.DB] of each otherwise.
	s, o   queryer
	pinned bool
	// empty is SQLite on an empty database, on which a text that s4ql does not support is prepared.
	empty *sql.DB
	// supports is, for the text of several statements of a generated call that runs through Exec,
	// whether each of its statements, as SQLite reads them, is one that s4ql supports, as
	// [stmttest.Call.Supports] says, which [pair.severalWalk] judges each statement by; nil otherwise.
	supports []bool
	// join is the generated call that runs, whose refusal [pair.judgeRefusal] checks.
	join stmttest.Call
	// refusalPrefix is the start of the kinds of that refusal, as [stmttest.Profile.RefusalKind] gives it.
	refusalPrefix string
	// distinct is whether that call is one of the profile of DISTINCT.
	distinct bool
	// countDistinct is whether the pair runs a sequence of the profile of count(distinct x).
	countDistinct bool
	// body is whether it is one of the profile of common table expressions or of UNION.
	body bool
	// union is whether it is one of the profile of UNION, whose selects have a body too.
	union bool
	// timed is set for a sequence of [stmttest.Time].
	timed bool
	// json is set for a sequence of [stmttest.JSON], and answers for one of [stmttest.BodyAnswers].
	json, answers bool
	// unsound is set once a write has run with other arguments than the drawn ones, which can be any text, so that no
	// later call is [stmttest.Call.Sound].
	unsound bool
	// exprs is set for a sequence of [stmttest.ValuesExprs].
	exprs bool
	// windows is set for a sequence of [stmttest.Windows].
	windows bool
	// filters is the word before the kinds of the profile of OR, of that of LIKE, or of that of IN of a
	// subquery, if it generates the calls, or "", and sets reports whether the last does.
	filters string
	sets    bool
	// keys is set for a sequence of [stmttest.Keys], [stmttest.Unique], or [stmttest.InLookups], uniques for one
	// of the second, and lookups for one of the third.
	keys, uniques, lookups bool
	// uniqueOrders is set for a sequence of [stmttest.UniqueOrder] or [stmttest.LimitText], for which keys and windows are set too.
	uniqueOrders bool
	// correlated is set for a sequence of [stmttest.CorrelatedSubqueries], and inserting for one of [stmttest.InsertSelect].
	correlated, inserting bool
	// insertErrors is set for a sequence of [stmttest.InsertErrors].
	insertErrors bool
	// nested is set for a sequence of [stmttest.Nested], whose statements [pair.nestedOutcome] judges.
	nested bool
	// crosses is the profile of a sequence whose statements [pair.textOutcome] judges, or nil.
	crosses *stmttest.Profile
	// foreigns is set for a sequence of [stmttest.Profile.HasForeignKeys], and renames for one of
	// [stmttest.AlterRename].
	foreigns, renames bool
	// keyPrefix is the start of the kinds of what the foreign keys reach, and refusedPrefix of what their rules
	// refuse.
	keyPrefix, refusedPrefix string
	// schemas is set for a sequence of [stmttest.Schema].
	schemas bool
	// drops is set for a sequence of [stmttest.DropColumns].
	drops bool
	// forward is set for a sequence of [stmttest.Forward].
	forward bool
	// returnings reports whether the profile of the expressions in RETURNING generates the calls.
	returnings bool
	// retypes is set for a generated sequence, whose texts s4ql's side runs with numbers and names, as
	// [pair.typed] says.
	retypes bool
	// asDrawn reports whether the last text ran with the parameters that the generated call says.
	asDrawn bool
	// created are the names of the tables that a text created, as their values, so that the
	// comparison of the tables also asks for those that SQLite no longer has.
	created map[string]bool
	// found holds the tables, folded, that a create table if not exists of the sequence found, and
	// that no drop table dropped since, for [pair.reach].
	found map[string]bool
	y     tally
	// tx is the transaction that is open on both sides, or nil.
	tx *transaction
	// clock is the one clock of both sides, and ticks counts the calls of [pair.tick] that set it.
	// While still is set, [pair.tick] leaves the clock where the test set it.
	clock *clock
	ticks uint64
	still bool
	// directions is the seed of the directions in which the queries of the next instance of s4ql
	// read, or nil for a pair whose queries each draw one from the host.
	directions *uint64
}

// transaction that is open on both sides of a pair, which the calls run in.
type transaction struct {
	// s and o are s4ql's and SQLite's.
	s, o     *sql.Tx
	readOnly bool
	// sRows and oRows are the rows that [callQueryOpen] left open, or nil, opened is the text of their
	// query, and sFirst and oFirst are the first row of each, which is read, as [firstRow] gives it.
	// sFirstRow and sFirstScan are s4ql's first row and its scan, as [typedRow] gives them, where
	// [pair.openRows] read it. For an aggregate select or scalar aggregate subquery,
	// oRows stays nil and the ordered comparison supplies the expected rows.
	sRows, oRows           *sql.Rows
	opened, sFirst, oFirst string
	sFirstRow, sFirstScan  string
	// openedArgs are the arguments of the query of the rows that are left open.
	openedArgs  []any
	openedEvent map[string]string
	// oAll are SQLite's rows, each with its scan, of an insert, an update, or a delete with RETURNING
	// whose rows s4ql left open, as [pair.openWrite] says, which ran once on each side; oRows is nil
	// then.
	oAll []string
	// wrote is set once an insert succeeded in the transaction, written once an insert, update, or
	// delete changed rows in it, failed once a call failed in it, created and dropped once a create
	// table or a drop table succeeded in it, and returned once an insert, an update, or a delete
	// with RETURNING, of slice 14, succeeded in it.
	wrote, written, failed, created, dropped, returned bool
	// filled are the tables, folded, that held a row when the transaction began, but for those that it has
	// dropped since.
	filled map[string]bool
}

// kind of the transaction, as the tally names it.
func (t *transaction) kind() string {
	if t.readOnly {
		return "read-only transaction"
	}
	return "write transaction"
}

// newPair on a new database of the world w, on a pinned connection of each side if pinned, with the
// outcomes counted in y.
func newPair(tb testing.TB, w *world, pinned bool, y tally) *pair {
	tb.Helper()
	return newDirectedPair(tb, w, pinned, nil, y)
}

// newDirectedPair is [newPair], whose queries of s4ql read in the directions of the seed directions,
// if it is not nil, so that the pair runs the same calls in the same directions again.
func newDirectedPair(tb testing.TB, w *world, pinned bool, directions *uint64, y tally) *pair {
	tb.Helper()
	p := &pair{tb: tb, w: w, prefix: fmt.Sprint("db", w.prefixes.Add(1)), cache: filepath.Join(tb.TempDir(), "cache"), pinned: pinned, created: map[string]bool{}, found: map[string]bool{}, y: y, directions: directions}
	p.clock = newClock(tb)
	p.s4ql = p.open()
	var err error
	// A file, so that every connection of the pool reaches the same database. Its transactions begin
	// with `begin immediate`, so that they take the place of the writer when they begin, as those of
	// s4ql do; mattn's BeginTx ignores ReadOnly, and [pair.begin] sets `pragma query_only` instead.
	// The name is no URI, whose path would end at a '#' of the name of the test. Both databases are
	// opened through the VFS of the clock.
	vfs := "vfs=" + p.clock.vfs.Name()
	p.sqlite, err = sql.Open(anyOrderDriver, filepath.Join(tb.TempDir(), "oracle.db")+"?_txlock=immediate&_foreign_keys=1&"+vfs)
	is.NotError(tb, err)
	tb.Cleanup(func() { is.NotError(tb, p.sqlite.Close()) })
	p.empty, err = sql.Open(anyOrderDriver, ":memory:?"+vfs)
	is.NotError(tb, err)
	tb.Cleanup(func() { is.NotError(tb, p.empty.Close()) })
	p.s, p.o = p.s4ql, p.sqlite
	if pinned {
		p.pin()
	}
	return p
}

// open the next instance of s4ql of the pair. Each instance of a pair with a seed of the directions has
// a seed of its own, so that one after a restart does not repeat the directions of the one before.
func (p *pair) open() *sql.DB {
	p.tb.Helper()
	db := open(p.tb, p.clock, p.directions, p.w.options(p.prefix, p.cache))
	if p.directions != nil {
		p.directions = new(*p.directions + 1)
	}
	return db
}

// pin a connection of each side, which the texts run on, until the test ends or the instance of
// s4ql closes.
func (p *pair) pin() {
	tb := p.tb
	tb.Helper()
	s, err := p.s4ql.Conn(tb.Context())
	is.NotError(tb, err)
	tb.Cleanup(func() { _ = s.Close() })
	o, err := p.sqlite.Conn(tb.Context())
	is.NotError(tb, err)
	tb.Cleanup(func() { _ = o.Close() })
	p.s, p.o = s, o
}

// step runs src through the call c on both sides, with the arguments of c in [fixedRuns], and compares
// what each gives, as [pair.stepRuns] does.
func (p *pair) step(src string, c call, supported bool) (outcome, string) {
	p.tb.Helper()
	return p.stepRuns(src, c, supported, fixedRuns(c))
}

// stepRuns runs src through the call c on both sides, with the arguments of each run, and compares
// what each gives. A text that s4ql does not support is not run in SQLite: it must not be a statement
// of slices 1 and 2, which supported says it is, and SQLite must prepare it on an empty database
// without a syntax error. A call that s4ql refuses for its arguments by its rule is not run in SQLite
// either, and must be refused as the rule says. stepRuns gives s4ql's outcome, and what differs, or
// "".
//
// A begin, a commit, and a roll back are those of [pair.begin] and [pair.end]. In a transaction, the
// calls run in it on both sides, but [callBeside], and while rows of the transaction are open, as
// [pair.whileRowsOpen] says.
//
// Both sides read one time for strftime: the clock of the pair, which [pair.tick] sets before the
// call, and which stands until the next call.
func (p *pair) stepRuns(src string, c call, supported bool, runs [][]any) (outcome, string) {
	tb := p.tb
	tb.Helper()
	p.tick(src)
	switch c {
	case callBegin, callBeginReadOnly:
		return p.begin(src, c)
	case callCommit, callRollback:
		return p.end(c)
	}
	if c == callExec || c == callExecArgument {
		if got, failure, ok := p.several(src, c, supported, runs); ok {
			return got, failure
		}
	}
	s, o, scope := p.where(c, src)
	if p.tx != nil && p.tx.sRows != nil {
		return p.whileRowsOpen(src, c, supported, runs, s, o, scope)
	}
	if st, _ := stmt.Check(src); c == callQueryOpen && p.tx != nil && scope == p.tx.kind() && returns(st) &&
		!slices.ContainsFunc(runs, func(args []any) bool { return !reaches(src, args) }) {
		return p.openWrite(src, supported, runs, s, o, scope)
	}
	got := p.runS4QL(s, o, c, src, runs)
	p.y.add(scope, src, got, runs)
	p.reach(src, runs, got, o)
	p.reachTime(src, got)
	if failure := p.judgeRefusal(got); failure != "" {
		return got, failure
	}
	failure := p.compare(src, c, supported, runs, got, o)
	if failure == "" {
		failure = p.compareChanged(src, got, s, o)
	}
	if failure == "" && p.tx != nil && scope == p.tx.kind() {
		p.note(src, got, o)
		if c == callQueryOpen && got.failed == "" && got.columns != "" {
			failure = p.openRows(src, runs[0], got)
		}
	}
	return got, failure
}

// clock of a pair, which both sides read for strftime: the wall clock of the host of the pair's
// instances of s4ql, which is the production host in all else, and the clock of the VFS that the
// pair's SQLite opens its databases through. Its random bytes are those of [fixedrandom.Fill], which
// mattn's randomblob gives too, as [mattnrandom.Register] makes it.
type clock struct {
	host.Host
	at  atomic.Pointer[time.Time]
	vfs *clockvfs.VFS
}

// Random as [host.Host] describes, with the bytes of [fixedrandom.Fill].
func (c *clock) Random(p []byte) {
	fixedrandom.Fill(p)
}

// newClock at a fixed time, whose VFS is closed when the test ends, after the cleanups that were
// registered later, such as those of the databases opened through it. It registers the randomblob of
// [mattnrandom] for every connection of mattn.
//
// The clock goes back only, from that time: an instance of s4ql must see no time pass on its wall
// clock, nor more than on its monotonic clock, which is the production host's. The time is long
// before the real time of any machine that runs the test, since the deadlines of contexts, such as
// that of a close, are on the real clock.
func newClock(tb testing.TB) *clock {
	tb.Helper()
	start := time.Date(2001, 2, 3, 4, 5, 6, 789_123_456, time.UTC)
	vfs, err := mattnclock.New(start)
	is.NotError(tb, err)
	is.NotError(tb, mattnrandom.Register())
	tb.Cleanup(func() { is.NotError(tb, vfs.Close()) })
	c := &clock{Host: host.New(), vfs: vfs}
	c.set(start)
	return c
}

// Wall as [host.Host] describes: the time that the clock stands at.
func (c *clock) Wall() time.Time {
	return *c.at.Load()
}

// set the clock of both sides to at.
func (c *clock) set(at time.Time) {
	c.at.Store(&at)
	c.vfs.Set(at)
}

// tick sets the clock of the pair back before the call of src, by a span that src and the number of
// calls before it choose, so that a sequence replays with the same times: by nothing, or by up to a
// second, a week, or two years, to the nanosecond, and not before the year 1, well inside the range
// of the date and time functions, where both sides give a time. While rows of the transaction are
// open, the clock stands, since SQLite reads it again at each step of their statement, and so it
// does while the pair is still.
func (p *pair) tick(src string) {
	if p.still || p.tx != nil && p.tx.sRows != nil {
		return
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(src))
	r := rand.New(rand.NewPCG(p.ticks, h.Sum64()))
	p.ticks++
	spans := []time.Duration{0, time.Second, 7 * 24 * time.Hour, 2 * 366 * 24 * time.Hour}
	var back time.Duration
	if span := spans[r.IntN(len(spans))]; span > 0 {
		back = time.Duration(r.Int64N(int64(span)))
	}
	at := p.clock.Wall().Add(-back)
	if floor := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC); at.Before(floor) {
		at = floor
	}
	p.clock.set(at)
}

// where the call c of src runs: s4ql's and SQLite's, and the scope that the tally counts it in. It is
// in the open transaction, if there is one, but for [callBeside].
func (p *pair) where(c call, src string) (runner, runner, string) {
	t := p.tx
	switch {
	case t == nil:
		return p.s, p.o, ""
	case c != callBeside:
		return inTx{Tx: t.s, outer: p.s}, inTx{Tx: t.o, outer: p.o}, t.kind()
	case p.pinned:
		// The statements of a sql.Conn run in its transaction.
		return p.s, p.o, t.kind()
	}
	if s, _ := stmt.Check(src); s != nil {
		if _, ok := s.(*stmt.Select); ok {
			return p.s, p.o, "beside a " + t.kind()
		}
	}
	return inTx{Tx: t.s, outer: p.s}, inTx{Tx: t.o, outer: p.o}, t.kind()
}

// note what the outcome got of src in the open transaction did, for the tally: a write, a failure,
// a create table, a drop table, and a query that reads rows after a write of the transaction. o,
// if non-nil, is the SQLite runner of the transaction, used to check whether a DML statement run
// through Query without RETURNING changed any row.
func (p *pair) note(src string, got outcome, o runner) {
	t := p.tx
	kind := statementKind(src)
	st, _ := stmt.Check(src)
	for _, runOut := range got.runs() {
		t.returned = t.returned || runOut.failed == "" && returns(st)
		dmlNoRows := runOut.call == callQueryRow && runOut.failed == "scan" && runOut.err == "no rows" && !returns(st)
		switch {
		case runOut.failed != "":
			t.failed = true
			if dmlNoRows && (strings.HasPrefix(kind, "insert") || strings.HasPrefix(kind, "update") || strings.HasPrefix(kind, "delete")) && p.changedRows(st, runOut, o) {
				t.written = true
			}
			if dmlNoRows && kind == "droptable" {
				delete(t.filled, st.(*stmt.DropTable).Table.Fold())
			}
		case strings.HasPrefix(kind, "insert"):
			t.wrote = true
			if p.changedRows(st, runOut, o) {
				t.written = true
			}
		case strings.HasPrefix(kind, "update") || strings.HasPrefix(kind, "delete"):
			if p.changedRows(st, runOut, o) {
				t.written = true
			}
		case kind == "createtable":
			t.created = true
		case kind == "droptable":
			t.dropped = true
			delete(t.filled, st.(*stmt.DropTable).Table.Fold())
		case kind == "select" && t.wrote && len(runOut.rows) > 0 && p.y != nil:
			p.y[t.kind()+": select ok with rows after a write of the transaction"]++
		}
	}
}

// changedRows reports whether a succeeding insert, update, or delete st with outcome runOut changed
// at least one row.
func (p *pair) changedRows(st stmt.Statement, runOut outcome, o runner) bool {
	if runOut.affected != "" {
		return runOut.affected != "0"
	}
	if len(runOut.rows) > 0 {
		return true
	}
	if returns(st) {
		return false
	}
	if ins, ok := st.(*stmt.Insert); ok && !ins.Conflict.Present() {
		return true
	}
	if o != nil {
		var changes int64
		is.NotError(p.tb, o.QueryRowContext(p.tb.Context(), "select changes()").Scan(&changes))
		return changes > 0
	}
	return false
}

// openRows runs the query src with args again in the open transaction, reads the
// first row, and leaves the rows open for the next call. For an aggregate, an
// aggregate subquery, a DISTINCT, or a join it reuses the ordered comparison instead of reopening SQLite. compared is s4ql's outcome of the
// query, which was compared with SQLite's before, so its rows are the rows that SQLite gives. The
// two first rows need not be the same row, since each side reads in an order of its own: both sides
// must have a first row or neither, and s4ql's, with its scan, must be one of the rows of compared.
// [pair.closeRows] reads the rest. If s4ql's query fails, before its first row or with it, no rows are
// left open, and that is a failure, as [pair.reopened] says.
func (p *pair) openRows(src string, args []any, compared outcome) string {
	tb := p.tb
	tb.Helper()
	t := p.tx
	st, _ := stmt.Check(src)
	var err error
	t.sRows, err = t.s.QueryContext(eventContext(tb.Context(), src, &t.openedEvent), src, args...)
	if err != nil {
		t.sRows = nil
		return p.reopened(src, args, err, "before their first row")
	}
	var got, row, scan string
	found := t.sRows.Next()
	err = t.sRows.Err()
	if found {
		row, scan = typedRow(tb, t.sRows)
		got = pairText(row, scan)
	}
	if err != nil {
		// database/sql closes rows whose Next found no row.
		is.NotError(tb, t.sRows.Close())
		t.sRows = nil
		return p.reopened(src, args, err, "with their first row")
	}
	var want string
	var wanted bool
	if sel, ok := st.(*stmt.Select); ok && !p.nested && (sel.HasAggregate() || len(sel.GroupBy) > 0 || hasAggregateSubquery(sel) || modelled(sel) || p.lateral(sel, inTx{Tx: t.o, outer: p.o})) {
		// The ordered comparison already established whether there is a row.
		// Stepping SQLite's original text can change or overflow a sum.
		// [pair.closeRows] checks the reopened result with [pair.listedRun].
		if pairs := compared.pairs(); len(pairs) > 0 {
			want, wanted = pairs[0], true
		}
	} else {
		t.oRows, err = t.o.QueryContext(tb.Context(), firstStatement(src), args...)
		is.NotError(tb, err)
		want, wanted = firstRow(tb, t.oRows)
	}
	t.opened, t.sFirst, t.oFirst, t.sFirstRow, t.sFirstScan = src, got, want, row, scan
	if !found || !wanted {
		// database/sql closes rows whose Next found no row.
		is.NotError(tb, t.sRows.Close())
		if t.oRows != nil {
			is.NotError(tb, t.oRows.Close())
		}
		t.sRows, t.oRows = nil, nil
		if found != wanted {
			return fmt.Sprintf("%q: s4ql's rows that are left open have a first row: %v, %v, and SQLite's: %v, %v", src, found, got, wanted, want)
		}
		return ""
	}
	t.openedArgs = args
	if sel := orderedSelect(src); sel == nil && !slices.Contains(compared.pairs(), got) {
		// The first row of a select with ORDER BY or LIMIT is checked with the rest, in its place, as
		// [pair.closeRows] does.
		return fmt.Sprintf("%q: the first row of s4ql's rows that are left open is\n%v\nwhich is none of the rows that the query gave:\n%v", src, got, compared.full())
	}
	if p.y != nil {
		p.y[t.kind()+": rows left open"]++
	}
	return ""
}

// openWrite is [pair.stepRuns] of src, an insert, an update, or a delete with RETURNING, through
// [callQueryOpen] in the open transaction, with the arguments of its run, on s and o: it runs once on
// each side, since a second run would change the database again, where [pair.openRows] runs a
// select again. s4ql's rows of RETURNING are left open after their first row, as the rows of a
// select are, and SQLite's are read to their end: s4ql's first row, with its scan, must be one of
// SQLite's rows, with the same columns and types, and [pair.closeRows] compares the rest and the
// table after the statement. A statement that fails or gives no row on s4ql's side is compared as
// through [callQuery].
func (p *pair) openWrite(src string, supported bool, runs [][]any, s, o runner, scope string) (outcome, string) {
	tb := p.tb
	tb.Helper()
	t := p.tx
	got := outcome{call: callQueryOpen}
	rows, err := s.QueryContext(eventContext(tb.Context(), src, &t.openedEvent), src, runs[0]...)
	var first string
	if err != nil {
		got.failed, got.err = "query", s4qlText(tb, err)
	} else {
		columns, err := rows.Columns()
		is.NotError(tb, err)
		types, err := rows.ColumnTypes()
		is.NotError(tb, err)
		var names []string
		for _, ct := range types {
			names = append(names, ct.DatabaseTypeName())
		}
		got.columns, got.types = strings.Join(columns, ","), strings.Join(names, ",")
		if rows.Next() {
			row, scan, null := readRow(tb, rows, names)
			got.rows, got.scans, got.null, first = []string{row}, []string{scan}, null, pairText(row, scan)
		} else {
			// database/sql closes rows whose Next found no row.
			if err := rows.Err(); err != nil {
				got.failed, got.err = "rows", s4qlText(tb, err)
				got.columns, got.types = "", ""
			}
			is.NotError(tb, rows.Close())
			rows = nil
		}
	}
	got.event = t.openedEvent
	p.y.add(scope, src, got, runs)
	p.reach(src, runs, got, o)
	if rows == nil {
		failure := p.compare(src, callQueryOpen, supported, runs, got, o)
		if failure == "" {
			failure = p.compareChanged(src, got, s, o)
		}
		if failure == "" {
			p.note(src, got, o)
		}
		return got, failure
	}
	firstSQL, replay := firstStatement(src), runs
	if st, _ := stmt.Check(src); st != nil {
		var failure string
		if insertsSelect(st) {
			var raw []any
			firstSQL, raw, failure = p.selectedOpen(src, st.(*stmt.Insert), runs[0], t.openedEvent, o)
			replay = [][]any{raw}
		} else if p.nested && p.join.Nested != "" {
			p.y.reached("nested: " + p.join.NestedKind("", true))
		} else if p.beyondRules(st) {
			// SQLite's rows alone judge it.
		} else if returnsMore(st) {
			failure = p.returningOpenWrite(src, st, runs[0], got, o)
		} else if filterChange(st) || p.lateral(st, o) {
			var raw []any
			firstSQL, raw, failure = p.filterOpenWrite(src, st, runs[0], got, o)
			replay = [][]any{raw}
		} else if stmttest.HasValueExpressions(st) {
			failure = p.valuesOpen(src, st.(*stmt.Insert), runs[0], o)
		} else if listedStatement(st) || p.valued(st) {
			var terms []stmt.Term
			terms, failure = p.listedOpenWrite(src, st, runs[0], got, o)
			if failure == "" && hasAggregateSubquery(st) {
				var raw []any
				firstSQL, raw = listedWriteSQL(src, st, boundArgs(runs[0]), runs[0], terms)
				replay = [][]any{raw}
			}
		} else if failure = p.dueRefusal(src, st, runs[0], got, o); failure == "" {
			failure = p.dueSubqueryRows(src, st, runs[0], got, o)
		}
		if failure != "" {
			is.NotError(tb, rows.Close())
			return got, failure
		}
	}
	p.y.compared()
	want := run(tb, o, callQueryOpen, firstSQL, replay, mattnText)
	all := want.pairs()
	t.sRows, t.oRows, t.opened, t.openedArgs, t.sFirst, t.oFirst = rows, nil, src, runs[0], first, first
	p.note(src, got, o)
	t.oAll = all
	if want.failed != "" || want.columns != got.columns || want.types != got.types || !slices.Contains(all, first) {
		return got, fmt.Sprintf("%q with the arguments %#v: the first row of s4ql's rows of RETURNING that are left open is\n%v\nof the columns %q of the types %q, which is none of the rows that SQLite gives:\n%v", src, runs, first, got.columns, got.types, want.full())
	}
	if p.y != nil {
		p.y[t.kind()+": rows of RETURNING left open"]++
	}
	return got, ""
}

// firstRow of rows, with its scan into sql.Null* values and into pointers, as [pairText] gives them
// and as [outcome.pairs] has them, and whether the rows have one.
func firstRow(tb testing.TB, rows *sql.Rows) (string, bool) {
	tb.Helper()
	row, found, err := nextRow(tb, rows)
	is.NotError(tb, err)
	return row, found
}

// nextRow of rows, as [firstRow] gives it, or the error of their Next.
func nextRow(tb testing.TB, rows *sql.Rows) (string, bool, error) {
	tb.Helper()
	if !rows.Next() {
		return "", false, rows.Err()
	}
	return pairText(typedRow(tb, rows)), true, nil
}

// reopened is the failure of the error err of s4ql's query src with the arguments args, which
// [pair.openRows] ran again in the open transaction, before or with its first row, or of the rest of
// its rows, which [pair.closeRows] read, as where says. The run that was compared with SQLite gave
// rows, and nothing changed the state of the transaction since. A run again reads the same rows: a
// select with LIMIT reads them in the one order that its ORDER BY allows, as [stmttest.OrderRule]
// says, and a scalar subquery gives the same value or error in every run on the same state, as s4ql
// promises. So any error is wrong.
func (p *pair) reopened(src string, args []any, err error, where string) string {
	tb := p.tb
	tb.Helper()
	return fmt.Sprintf("%q with the arguments %#v: s4ql's query run again in the transaction, whose rows are left open, fails %v with %q", src, args, where, s4qlText(tb, err))
}

// typedRow that the Next of rows found: its text and the text of its scan, as [readRow] gives them.
func typedRow(tb testing.TB, rows *sql.Rows) (row, scan string) {
	tb.Helper()
	types, err := rows.ColumnTypes()
	is.NotError(tb, err)
	names := make([]string, len(types))
	for i, ct := range types {
		names[i] = ct.DatabaseTypeName()
	}
	row, scan, _ = readRow(tb, rows, names)
	return row, scan
}

// closeRows that [callQueryOpen] left open in the open transaction, on both sides, after reading the
// rest of each. The first row of each side and its rest, each row with its scan, must be the same
// rows the same number of times, in any order, or, for a select with ORDER BY or LIMIT, as
// [pair.orderedDiffers] says: the calls between the first row and the rest changed nothing, since
// s4ql refuses a statement of the transaction while its rows are open. If the rest of s4ql's rows of
// a select fails, that is a failure, as [pair.reopened] says. It gives what differs, or "", also
// where no rows are open.
func (p *pair) closeRows() string {
	tb := p.tb
	tb.Helper()
	t := p.tx
	if t == nil || t.sRows == nil {
		return ""
	}
	got, want := []string{t.sFirst}, []string{t.oFirst}
	// listed are s4ql's rows of a statement that [pair.checkListed] judges, as a query gives them.
	listed := outcome{call: callQuery, event: t.openedEvent, rows: []string{t.sFirstRow}, scans: []string{t.sFirstScan}}
	if names, err := t.sRows.Columns(); err == nil {
		types, err := t.sRows.ColumnTypes()
		is.NotError(tb, err)
		var typeNames []string
		for _, ct := range types {
			typeNames = append(typeNames, ct.DatabaseTypeName())
		}
		listed.columns, listed.types = strings.Join(names, ","), strings.Join(typeNames, ",")
	}
	for t.sRows.Next() {
		row, scan := typedRow(tb, t.sRows)
		got = append(got, pairText(row, scan))
		listed.rows, listed.scans = append(listed.rows, row), append(listed.scans, scan)
	}
	sErr := t.sRows.Err()
	write := t.oAll != nil
	if write {
		want = t.oAll
	} else if t.oRows != nil {
		for t.oRows.Next() {
			want = append(want, pairText(typedRow(tb, t.oRows)))
		}
		is.NotError(tb, t.oRows.Err())
		is.NotError(tb, t.oRows.Close())
	}
	is.NotError(tb, t.sRows.Close())
	t.sRows, t.oRows, t.oAll = nil, nil, nil
	if s, err := stmt.Check(t.opened); err == nil && (listedStatement(s) || p.valued(s) || p.lateral(s, inTx{Tx: t.o, outer: p.o})) && !write && !p.nested {
		// The rows of a select that s4ql's rules judge, read again on the state of the call that left
		// them open, in a direction that s4ql draws again.
		if sErr != nil {
			listed.failed, listed.err, listed.before = "rows", s4qlText(tb, sErr), listed.pairs()
			listed.columns, listed.types, listed.rows, listed.scans = "", "", nil, nil
		}
		if why := p.listedRun(t.opened, callQuery, s, t.openedArgs, listed, inTx{Tx: t.o, outer: p.o}); why != "" {
			return fmt.Sprintf("%q with the arguments %#v: s4ql's rows that were left open, the first and then the rest, are %v, and %v", t.opened, t.openedArgs, listed.full(), why)
		}
		return ""
	}
	if sErr != nil && !write {
		return p.reopened(t.opened, t.openedArgs, sErr, "in their rest")
	}
	if sErr != nil {
		return fmt.Sprintf("%q: the rest of s4ql's rows that were left open fails with %v", t.opened, sErr)
	}
	if write {
		// The rows of a statement with RETURNING, which is no select, and then its table, which s4ql
		// refused to read while the rows were open.
		if failure := rowsReturnedAs(t.openedEvent, got, want); len(got) == len(want) && failure != "" {
			return fmt.Sprintf("%q: of the rows that were left open, %v", t.opened, failure)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Sprintf("%q: s4ql's rows of RETURNING that were left open, the first and then the rest, are\n%v\nand SQLite's\n%v", t.opened, strings.Join(got, " "), strings.Join(want, " "))
		}
		return p.compareChanged(t.opened, outcome{}, inTx{Tx: t.s, outer: p.s}, inTx{Tx: t.o, outer: p.o})
	}
	if sel := orderedSelect(t.opened); sel != nil && p.nested {
		// The terms of the ORDER BY leave no order of the rows open.
		if !slices.Equal(got, want) {
			return fmt.Sprintf("%q: s4ql's rows that were left open, the first and then the rest, are\n%v\nand SQLite's\n%v", t.opened, strings.Join(got, " "), strings.Join(want, " "))
		}
		return ""
	} else if sel != nil {
		if failure := p.orderedDiffers(sel, t.openedArgs, got, want, true, inTx{Tx: t.o, outer: p.o}); failure != "" {
			return fmt.Sprintf("%q: s4ql's rows that were left open, the first and then the rest: %v", t.opened, failure)
		}
		return ""
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Sprintf("%q: s4ql's rows that were left open, the first and then the rest, are\n%v\nand SQLite's\n%v", t.opened, strings.Join(got, " "), strings.Join(want, " "))
	}
	return ""
}

// whileRowsOpen is [pair.stepRuns] of src through the call c, with the arguments of each run, on s
// and o, while rows of the open transaction are open, which it reads to their end, compares, and
// closes after the call, as [pair.closeRows] does. Where s4ql would run the statement in every run,
// it must refuse each with [rowsOpen] when the statement runs, and the call is not run in SQLite,
// which would run it. The open rows come after the checks of the text and of the arguments, so every
// other call is compared as without them; so is a query beside the transaction through the pool,
// which runs on another connection.
func (p *pair) whileRowsOpen(src string, c call, supported bool, runs [][]any, s, o runner, scope string) (got outcome, failure string) {
	tb := p.tb
	tb.Helper()
	defer func() {
		if rest := p.closeRows(); failure == "" {
			failure = rest
		}
	}()
	got = p.runS4QL(s, o, c, src, runs)
	p.y.add(scope, src, got, runs)
	runsAll := !slices.ContainsFunc(runs, func(args []any) bool { return !reaches(src, args) })
	if !runsAll || scope != p.tx.kind() {
		return got, p.compare(src, c, supported, runs, got, o)
	}
	if len(got.runs()) != len(runs) {
		return got, fmt.Sprintf("%q with %v runs while rows are open: s4ql gives %v", src, len(runs), got)
	}
	for _, r := range got.runs() {
		if r.failed == "" || r.failed == "prepare" || r.err != rowsOpen {
			return got, fmt.Sprintf("%q with the arguments %#v while rows of the transaction are open: s4ql gives %v, where the rule gives %q", src, runs, got, rowsOpen)
		}
	}
	p.y.excused(excusedRowsOpen)
	return got, ""
}

// begin a transaction on both sides, by the call c, with the isolation level that src names, as
// [levelName] gives it. A level that s4ql does not support must be refused as its rule says, and
// nothing is begun on either side. A read-only transaction of SQLite runs under `pragma query_only`,
// which [pair.end] resets. On a pinned connection whose transaction is open, the begin is
// [pair.beginAgain]; through the pool, the open transaction commits first, because s4ql's second
// write transaction would wait for the first.
func (p *pair) begin(src string, c call) (outcome, string) {
	tb := p.tb
	tb.Helper()
	ctx := tb.Context()
	i := slices.IndexFunc(levels, func(l sql.IsolationLevel) bool { return levelName(l) == src })
	if i < 0 {
		tb.Fatalf("no isolation level is named %q", src)
	}
	level := levels[i]
	opts := &sql.TxOptions{Isolation: level, ReadOnly: c == callBeginReadOnly}
	got := outcome{call: c}
	if p.tx != nil && p.pinned {
		return p.beginAgain(c, opts)
	}
	if p.tx != nil {
		if _, failure := p.end(callCommit); failure != "" {
			return got, failure
		}
	}
	if p.y != nil {
		p.y["call "+string(c)]++
	}

	sTx, err := p.s.BeginTx(ctx, opts)
	if level != sql.LevelDefault && level != sql.LevelSerializable {
		// mattn ignores the level, and is not asked.
		if want := "s4ql: not supported: the isolation level " + level.String(); err == nil || err.Error() != want || !errors.Is(err, s4ql.ErrNotSupported) {
			if err == nil {
				_ = sTx.Rollback()
			}
			return got, fmt.Sprintf("BeginTx with %+v: s4ql gives %v, where the rule gives %q", opts, err, want)
		}
		got.failed, got.err = "begin", err.Error()
		p.y.excused(excusedLevel)
		return got, ""
	}
	if err != nil {
		return got, fmt.Sprintf("BeginTx with %+v: s4ql gives %v, and SQLite begins", opts, err)
	}
	oTx, err := p.o.BeginTx(ctx, opts)
	is.NotError(tb, err)
	if opts.ReadOnly {
		_, err := oTx.ExecContext(ctx, "pragma query_only = 1")
		is.NotError(tb, err)
	}
	p.tx = &transaction{s: sTx, o: oTx, readOnly: opts.ReadOnly, filled: p.filledTables(oTx)}
	if p.y != nil {
		p.y[p.tx.kind()+" begin ok"]++
		p.y["begin ok"]++
	}
	return got, ""
}

// beginAgain is [pair.begin] on a pinned connection whose transaction is open, with opts: s4ql must
// refuse an isolation level that it does not support as without the transaction, and otherwise give
// [txOpen], which matches none of its sentinels, and SQLite must refuse it as a transaction within a
// transaction. The open transaction stays open on both sides, and rows that it left open are read to
// their end, compared, and closed first, as [pair.closeRows] does.
func (p *pair) beginAgain(c call, opts *sql.TxOptions) (outcome, string) {
	tb := p.tb
	tb.Helper()
	ctx := tb.Context()
	got := outcome{call: c}
	if failure := p.closeRows(); failure != "" {
		return got, failure
	}
	if p.y != nil {
		p.y["call "+string(c)+" in a transaction"]++
	}
	_, err := p.s.BeginTx(ctx, opts)
	if err == nil {
		return got, fmt.Sprintf("BeginTx with %+v in a transaction: s4ql begins", opts)
	}
	got.failed, got.err = "begin", err.Error()
	if opts.Isolation != sql.LevelDefault && opts.Isolation != sql.LevelSerializable {
		if want := "s4ql: not supported: the isolation level " + opts.Isolation.String(); err.Error() != want || !errors.Is(err, s4ql.ErrNotSupported) {
			return got, fmt.Sprintf("BeginTx with %+v in a transaction: s4ql gives %v, where the rule gives %q", opts, err, want)
		}
		p.y.excused(excusedLevel)
		return got, ""
	}
	if err.Error() != txOpen {
		return got, fmt.Sprintf("BeginTx with %+v in a transaction: s4ql gives %v, where the rule gives %q", opts, err, txOpen)
	}
	noSentinel(tb, err)
	if _, ok := errors.AsType[*s4ql.Error](err); ok {
		return got, fmt.Sprintf("BeginTx with %+v in a transaction: s4ql gives SQLite's error %v", opts, got.err)
	}
	// Under `pragma query_only`, which a read-only transaction of SQLite runs under, `begin immediate`
	// is refused as a write first.
	want := "cannot start a transaction within a transaction"
	if p.tx.readOnly {
		want = "attempt to write a readonly database"
	}
	if _, err := p.o.BeginTx(ctx, opts); err == nil || err.Error() != want {
		return got, fmt.Sprintf("BeginTx with %+v in a transaction: SQLite gives %v, and the test expects %q", opts, err, want)
	}
	p.y.excused(excusedTxOpen)
	return got, ""
}

// end the open transaction on both sides, by the call c, a commit or a roll back, and compare what
// each gives, and then every table. Rows that the transaction left open stay open on s4ql's side,
// which database/sql closes before the end, so their rest is not read: their first row was checked
// when they were opened, as [pair.openRows] says. Without a transaction it does nothing.
func (p *pair) end(c call) (outcome, string) {
	tb := p.tb
	tb.Helper()
	got, want := outcome{call: c}, outcome{call: c}
	t := p.tx
	if t == nil {
		return got, ""
	}
	if t.sRows != nil && t.oAll != nil {
		// The rows of RETURNING of a write, of which only the first was compared: the rest, and the
		// table after the statement, before the end of the transaction.
		if failure := p.closeRows(); failure != "" {
			return got, failure
		}
	}
	p.tx = nil
	open := t.sRows != nil
	if open && t.oRows != nil {
		is.NotError(tb, t.oRows.Close())
	}
	if t.readOnly {
		_, err := t.o.ExecContext(tb.Context(), "pragma query_only = 0")
		is.NotError(tb, err)
	}
	step, sEnd, oEnd := "commit", t.s.Commit, t.o.Commit
	if c == callRollback {
		step, sEnd, oEnd = "rollback", t.s.Rollback, t.o.Rollback
	}
	if err := sEnd(); err != nil {
		got.failed, got.err = step, s4qlText(tb, err)
	}
	if err := oEnd(); err != nil {
		want.failed, want.err = step, mattnText(tb, err)
	}
	if open {
		is.NotError(tb, t.sRows.Close())
	}
	if got.String() != want.String() {
		return got, fmt.Sprintf("the %v of the %v: s4ql gives\n%v\nand SQLite\n%v", step, t.kind(), got, want)
	}
	if y := p.y; y != nil {
		y["call "+string(c)]++
		name := t.kind() + " " + step
		if got.failed == "" {
			name += " ok"
		} else {
			name += " " + messageKind(got.err)
		}
		y[name]++
		where := " through the pool"
		if p.pinned {
			where = " on a pinned connection"
		}
		y[name+where]++
		for _, with := range []struct {
			ok   bool
			what string
		}{{t.failed, "after a failed call"}, {t.wrote, "after an insert"}, {t.created, "after a create table"}, {t.dropped, "after a drop table"}, {open, "while rows are open"}, {t.returned, "after a statement with RETURNING"}} {
			if with.ok {
				y[name+" "+with.what]++
			}
		}
	}
	return got, p.compareTables()
}

// finish the open transaction by a commit, if there is one, and compare.
func (p *pair) finish() string {
	p.tb.Helper()
	_, failure := p.end(callCommit)
	return failure
}

// orderedReached counts what the runs of got, a call of the statement src of [stmttest.Ordered], gave.
func (p *pair) orderedReached(src string, got outcome) {
	s, _ := stmt.Check(src)
	form := stmttest.OrderedForm(s)
	if form == "" {
		return
	}
	for _, r := range got.runs() {
		what := "several rows"
		switch {
		case r.notSupported():
			what = "refused"
		case r.err != "":
			what = messageKind(r.err)
			if len(r.before) > 0 {
				what += " after a row"
			}
		case r.columns == "":
			what = "ran without its rows"
		case len(r.rows) < 2:
			what = []string{"no row", "one row"}[len(r.rows)]
		}
		p.y.reached("ordered: " + form + ": " + what)
	}
}

// compare s4ql's outcome got of src through the call c, with the arguments of each run, with
// SQLite's on o, as [pair.stepRuns] describes.
func (p *pair) compare(src string, c call, supported bool, runs [][]any, got outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if failure, decided := p.sumsRefused(src, c, runs, got, o); decided {
		return failure
	}
	if s, err := stmt.Check(src); err == nil && s != nil {
		if failure, decided := p.keyRefused(src, c, s, runs, got, o); decided {
			return failure
		}
	}
	if p.nested && src == p.join.Src && (p.join.Nested != "" || p.join.Refusal != "") {
		if s, err := stmt.Check(src); err == nil && s != nil {
			return p.nestedOutcome(src, c, s, runs, got, o)
		}
	}
	if s, err := stmt.Check(src); err == nil && p.beyondRules(s) {
		return p.compareBeyond(src, c, s, runs, got, o)
	}
	// A select list, a select without FROM, EXISTS, and a select of the profile of the schema are judged by
	// the rules, also for another number of arguments than parameters.
	if s, err := stmt.Check(src); err == nil && s != nil && (listedStatement(s) || p.valued(s) || p.lateral(s, o) || p.schemas && p.modelled(s) || p.crossed(src)) {
		return p.checkListed(src, c, s, runs, got, o)
	}
	// Another number of arguments than parameters goes to [pair.checkArguments], since SQLite does
	// not run the statement with them.
	if slices.ContainsFunc(got.runs(), func(r outcome) bool { return strings.HasPrefix(r.err, wrongArguments) }) {
		return p.checkArguments(src, runs, got, o)
	}
	// An insert that computes a default has an order of its own, before every rule of an insert.
	if s, err := stmt.Check(src); err == nil {
		if insert, ok := s.(*stmt.Insert); ok {
			if failure, decided := p.checkDefault(src, insert, runs, got, o); decided {
				return failure
			}
		}
	}
	if s, err := stmt.Check(src); err == nil && s != nil && (stmttest.HasExpression(s) || upsertOf(s) != nil || subqueriesIn(s) != nil) && slices.ContainsFunc(got.runs(), evaluated) {
		// Also where another run is refused.
		return p.checkEvaluation(src, c, s, runs, got, o)
	}
	if s, err := stmt.Check(src); err == nil && s != nil && subqueriesIn(s) != nil {
		// A run that came past its subqueries, as SQLite has the tables before the call.
		for i, r := range got.runs() {
			if i < len(runs) {
				if failure := p.dueSubqueryRowsOf(src, s, runs, i, r, o); failure != "" {
					return failure
				}
			}
		}
	}
	if got.notSupported() {
		return p.checkNotSupported(src, c, supported, runs, got, o)
	}
	// Every other outcome is compared with SQLite's. It is the syntax error of a text, which SQLite
	// gives before it binds the arguments, so that it runs there without them, or the outcome of a
	// statement that s4ql ran, which must have had an argument that s4ql supports for each
	// parameter in each run, and which runs there with them.
	s, err := stmt.Check(src)
	byText := err != nil || s == nil
	mattnRuns := runs
	if byText {
		mattnRuns = make([][]any, len(runs))
	} else {
		for _, args := range runs {
			if !reaches(src, args) {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and must refuse the arguments", src, args, got)
			}
		}
	}
	if !byText {
		if subqueriesIn(s) != nil {
			if failure, ok := p.checkQuotedSubquery(src, s, got, o); ok {
				return failure
			}
		} else if failure, ok := p.checkQuoted(src, s, got, o); ok {
			return failure
		}
		for i, r := range got.runs() {
			if i < len(runs) {
				if failure := p.dueRefusal(src, s, runs[i], r, o); failure != "" {
					return failure
				}
			}
		}
		// The runs after the first meet the tables that the runs before changed, which SQLite does not
		// have before the call, so only the first is judged so.
		if len(runs) > 0 {
			if failure := p.dueEvaluation(src, s, runs[0], got, o); failure != "" {
				return failure
			}
		}
	}

	first := firstStatement(src)
	p.y.compared()
	want := p.runSQLite(o, c, s, first, mattnRuns)
	got, want = p.poolAffected(s, got), p.poolAffected(s, want)
	if !byText {
		if failure := p.checkOrderAccepted(src, s, runs, got, want, o); failure != "" {
			return failure
		}
	}
	if sel, ok := s.(*stmt.Select); ok && (sel.OrderBy != nil || sel.Limited()) && got.failed == "" && want.failed == "" &&
		got.columns == want.columns && got.types == want.types && len(got.rows) == len(want.rows) && len(got.rows) > 0 {
		// The rows of a select with ORDER BY or LIMIT are in an order, so they are compared as
		// [pair.orderedDiffers] says, and the
		// rest of the outcome as for every other text. A QueryRow gives the first row of the select.
		gotRows, wantRows := got.rows, want.rows
		if len(got.scans) > 0 {
			gotRows, wantRows = got.pairs(), want.pairs()
		}
		if failure := p.orderedDiffers(sel, mattnRuns[0], gotRows, wantRows, len(got.scans) > 0, o); failure != "" {
			return fmt.Sprintf("%q with the arguments %#v: %v", src, runs, failure)
		}
		want.rows, want.scans = got.rows, got.scans
	}
	if failure := p.matchQueryRow(src, c, s, first, runs, mattnRuns, got, &want, o); failure != "" {
		return failure
	}
	if got.failed == "rows" && want.failed == "query" && len(got.before) == 0 && got.err == want.err && want.err == "1/1: integer overflow" {
		// An error of the first row comes from Query of mattn's driver, and from the first Next of s4ql's.
		want.failed = "rows"
	}
	if got.full() == want.full() {
		if failure := p.returnedAs(s, got, want, o); failure != "" {
			return fmt.Sprintf("%q with the arguments %#v: %v", src, runs, failure)
		}
		if ct, ok := s.(*stmt.CreateTable); ok && got.failed == "" {
			p.created[ct.Table.Value] = true
		}
		return ""
	}

	switch {
	case atPrepare(c, got, want):
		p.y.excused(excusedPrepare)
		return ""
	case p.malformedArgument(src, runs, got, want, o):
		p.y.excused(excusedMalformed)
		return ""
	case p.startedTable(src, c, mattnRuns, got, want):
		p.y.excused(excusedStartedTable)
		return ""
	}
	if gap := knownGap(src, got, want); gap != "" {
		p.y.excused(gap + knownGapSuffix)
		return ""
	}
	return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite\n%v", src, runs, got.full(), want.full())
}

// runSQLite runs first, the first statement of a text whose parsed statement is s (or nil), on
// mattn's runner o through the call c with runs, applying the inTx [callStmtExec] workaround for
// selects, [execByQuery] for statements with RETURNING, and the unpinned pool prepare fallback. It
// runs first for s4ql's order, as [stmttest.Unserved] writes it, so that a comparison that calls
// randomblob serves SQLite's access no more than s4ql's; mattn's errors have no offset.
func (p *pair) runSQLite(o runner, c call, s stmt.Statement, first string, runs [][]any) outcome {
	tb := p.tb
	tb.Helper()
	first, _ = stmttest.Unserved(p.inOrder(s, first, runs, o))
	var want outcome
	_, isSelect := s.(*stmt.Select)
	if _, ok := o.(inTx); ok && c == callStmtExec && isSelect {
		// mattn's Exec of a query steps it once and does not reset it, and the statement that
		// [sql.Tx.StmtContext] gives for one prepared outside the transaction stays open until the
		// transaction ends, so that a later drop table of the query's table in the transaction would
		// fail with SQLite's `database table is locked`. On SQLite's side the query is prepared in the
		// transaction instead, and closed after its run. Its names are those of the transaction either
		// way, as below.
		want = run(tb, o, callPrepareExec, first, runs, mattnText)
		want.call = c
	} else if returns(s) {
		want = execByQuery(tb, o, c, first, runs)
	} else {
		want = run(tb, o, c, first, runs, mattnText)
	}
	if t, ok := o.(inTx); ok && !p.pinned && (c == callStmtExec && !isSelect || c == callStmtQuery) && want.failed == "prepare" &&
		slices.Contains(prepareKinds, messageKind(want.err)) {
		// Through the pool, mattn's Prepare on the sql.DB ran outside the transaction, on another
		// connection, and failed on the names of the state there, before database/sql prepared the
		// statement again in the transaction. s4ql's Prepare checks only the text. A statement with
		// RETURNING runs through Query, as above.
		if returns(s) {
			want = execByQuery(tb, t.Tx, c, first, runs)
		} else {
			want = run(tb, t.Tx, c, first, runs, mattnText)
		}
		p.y.excused(excusedOutside)
	}
	return want
}

// matchQueryRow checks a succeeding [callQueryRow] outcome got against SQLite's want for src,
// whose first statement is first and parsed statement is s, on o. When the two rows differ because
// each side reads in an order of its own, got's single row must be one of all rows SQLite gives;
// when it is, want.rows is set to got.rows so the rest of the outcome compares directly.
func (p *pair) matchQueryRow(src string, c call, s stmt.Statement, first string, runs, mattnRuns [][]any, got outcome, want *outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if c != callQueryRow || got.failed != "" || want.failed != "" || slices.Equal(got.rows, want.rows) {
		return ""
	}
	// A QueryRow gives the row that comes first, and each side reads in an order of its own, so
	// the two rows need not be the same row: s4ql's must be one of the rows that SQLite gives for
	// the query when all of them are read, and the first or the last of a write with RETURNING.
	all := *want
	if !returns(s) {
		all = run(tb, o, callQuery, first, mattnRuns, mattnText)
	}
	if all.failed != "" || !p.gaveFirst(s, got, all.rows, o) {
		return fmt.Sprintf("%q with the arguments %#v: s4ql's QueryRow gives\n%v\nwhose row is not the first of the rows that SQLite gives, or none of them:\n%v", src, runs, got, all)
	}
	want.rows = got.rows
	return ""
}

// atPrepare reports whether s4ql's outcome got of the call c differs from SQLite's, want, only in
// that SQLite gives its error of [prepareKinds] when it prepares the text, and s4ql the same error
// in each run of the statement, as [excusedPrepare].
func atPrepare(c call, got, want outcome) bool {
	ran := (c == callPrepareExec || c == callPrepareExecRuns || c == callStmtExec) && got.failed == "exec" || (c == callPrepareQuery || c == callStmtQuery) && got.failed == "query"
	return ran && want.failed == "prepare" && slices.Contains(prepareKinds, messageKind(got.err)) &&
		!slices.ContainsFunc(got.runs(), func(o outcome) bool { return o.failed != got.failed || o.err != want.err })
}

// hasExists reports whether s is a select, an update, or a delete with EXISTS, in its select list or
// its WHERE.
func hasExists(s stmt.Statement) bool {
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Select:
		if slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Value.Expression.Kind == stmt.ExprExists }) {
			return true
		}
		where = s.Where
	case *stmt.Update:
		where = s.Where
	case *stmt.Delete:
		where = s.Where
	}
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.Operator == stmt.OpExists })
}

// poolAffected of the outcome o of the statement s: o, but through the pool, for a statement that
// sets no count of changes, without the rows affected of each run. Through the pool, the count of
// changes is that of the connection that database/sql takes, so it is compared only for a statement
// that sets it: an insert, an update, and a delete.
func (p *pair) poolAffected(s stmt.Statement, o outcome) outcome {
	switch s.(type) {
	case *stmt.Insert, *stmt.Update, *stmt.Delete:
		return o
	}
	if p.pinned && !p.foreigns && !p.drops {
		// SQLite counts the rows of a table that references itself when it drops it, and s4ql does not.
		return o
	}
	o.affected = ""
	o.next = slices.Clone(o.next)
	for i := range o.next {
		o.next[i].affected = ""
	}
	return o
}

// decidesOrder is [stmttest.DecidesOrder] with the tables of o.
func (p *pair) decidesOrder(s *stmt.Insert, o runner) bool {
	return stmttest.DecidesOrder(s, func(n stmt.Name) stmttest.JoinTable { return p.sideOf(n, o) })
}

// returnedAs gives what differs in the order of the rows that s4ql gives for each run of the write s with
// RETURNING from that of SQLite, or "": SQLite gives them in the order of the keys, or of the text of an insert,
// and s4ql in that or its reverse, by the direction in its event. Nothing decides that of the rows that a select without ORDER BY gives
// to an insert.
func (p *pair) returnedAs(s stmt.Statement, got, want outcome, o runner) string {
	if insert, ok := s.(*stmt.Insert); s == nil || !returningOf(s).Present() || ok && !p.decidesOrder(insert, o) {
		return ""
	}
	wants := want.runs()
	for i, r := range got.runs() {
		if i < len(wants) {
			if failure := rowsReturnedAs(r.event, r.rows, wants[i].rows); r.failed == "" && failure != "" {
				return failure
			}
		}
	}
	return ""
}

// gaveFirst reports whether the one row of the QueryRow got of the statement s can come first of the rows that
// SQLite gives for it: the first or the last of a write with RETURNING, by the direction of the event, and any
// row of a select, also of one without ORDER BY that an insert reads.
func (p *pair) gaveFirst(s stmt.Statement, got outcome, rows []string, o runner) bool {
	if len(got.rows) != 1 || !slices.Contains(rows, got.rows[0]) {
		return false
	}
	if insert, ok := s.(*stmt.Insert); s == nil || !returningOf(s).Present() || len(rows) == 1 || ok && !p.decidesOrder(insert, o) {
		return true
	}
	switch got.event["statement.direction"] {
	case "forward":
		return got.rows[0] == rows[0]
	case "backward":
		return got.rows[0] == rows[len(rows)-1]
	}
	return false
}

// rowsReturnedAs is [returnedAs] for the rows got and want of one run with the event.
func rowsReturnedAs(event map[string]string, got, want []string) string {
	if event == nil || len(got) < 2 {
		return ""
	}
	direction := event["statement.direction"]
	switch want = slices.Clone(want); direction {
	case "forward":
	case "backward":
		slices.Reverse(want)
	default:
		return fmt.Sprintf("the event has the direction %q for the rows of RETURNING", direction)
	}
	if !slices.Equal(got, want) {
		return fmt.Sprintf("s4ql gives the rows of RETURNING\n%v\nin the direction %v, and SQLite, in the order of its writes, turned to that direction\n%v", strings.Join(got, " "), direction, strings.Join(want, " "))
	}
	return ""
}

// returningOf the insert, the update, or the delete s: its RETURNING, or the zero Returning for
// another statement.
func returningOf(s stmt.Statement) stmt.Returning {
	switch s := s.(type) {
	case *stmt.Insert:
		return s.Returning
	case *stmt.Update:
		return s.Returning
	case *stmt.Delete:
		return s.Returning
	}
	return stmt.Returning{}
}

// returns reports whether s is an insert, an update, or a delete with RETURNING.
func returns(s stmt.Statement) bool {
	switch s := s.(type) {
	case *stmt.Insert:
		return s.Returning.Present()
	case *stmt.Update:
		return s.Returning.Present()
	case *stmt.Delete:
		return s.Returning.Present()
	}
	return false
}

// execByQuery is [run] on mattn's side of src, a statement with RETURNING, through the call c, with
// the arguments of each run. A QueryRow runs it once, with the arguments of the first run, through
// Query, and its outcome holds each row that the QueryRow may give. mattn's Exec steps such a
// statement once and gives the count of changes
// that SQLite has then, which is that of the statement before: SQLite runs every change of the
// statement in its first step, and counts them once the statement has run to its end. So a call of
// Exec runs the statement through Query, as the query call of c, and reads its rows, and its count of
// changes is the number of its rows, one for each row that the statement changed, which is the count
// that SQLite gives after it. Every other call is [run].
func execByQuery(tb testing.TB, o runner, c call, src string, runs [][]any) outcome {
	tb.Helper()
	if c == callQueryRow {
		// The rows of the statement, which runs once, as the outcome of a QueryRow, which gives every
		// error at Scan, and no rows as [sql.ErrNoRows], with each row that SQLite gives: the row of
		// s4ql's QueryRow must be one of them.
		r := run(tb, o, callQuery, src, runs[:min(len(runs), 1)], mattnText)
		r.call, r.columns, r.types, r.scans = c, "", "", nil
		switch {
		case r.failed != "":
			r.failed = "scan"
		case len(r.rows) == 0:
			r.failed, r.err = "scan", "no rows"
		}
		if r.failed != "" {
			r.rows, r.null = nil, false
		}
		return r
	}
	query := map[call]call{callExec: callQuery, callExecArgument: callQueryArgument, callPrepareExec: callPrepareQuery, callStmtExec: callStmtQuery, callPrepareExecRuns: callPrepareQuery}[c]
	if query == "" {
		return run(tb, o, c, src, runs, mattnText)
	}
	each := runs
	if c != callPrepareExecRuns && len(runs) > 1 {
		each = runs[:1]
	}
	var first outcome
	for i, args := range each {
		r := run(tb, o, query, src, [][]any{args}, mattnText)
		r.call = ""
		if r.failed == "prepare" {
			// A prepare that fails fails the call once, as in [run].
			r.call = c
			return r
		}
		if r.failed == "query" {
			r.failed = "exec"
		}
		if r.failed == "" {
			r.affected, r.lastID = fmt.Sprint(len(r.rows)), "0"
		}
		r.columns, r.types, r.rows, r.scans, r.null = "", "", nil, nil, false
		if i == 0 {
			r.call = c
			first = r
		} else {
			first.next = append(first.next, r)
		}
	}
	return first
}

// orderedSelect is the select of the text src if it is one with ORDER BY or LIMIT, and nil otherwise.
func orderedSelect(src string) *stmt.Select {
	s, _ := stmt.Check(src)
	if sel, ok := s.(*stmt.Select); ok && (sel.OrderBy != nil || sel.Limited()) {
		return sel
	}
	return nil
}

// orderedDiffers says how the rows got that s4ql gives for the select sel with ORDER BY or LIMIT,
// with the arguments args, in the order in which they came, differ from the rows want that SQLite
// gives for it on o, or "" if they do not. Each row is as [rowText] gives it, or, if scans, with its
// scan as [outcome.pairs] has it.
//
//   - The number of rows is SQLite's.
//   - With LIMIT, the rows are SQLite's, in SQLite's order: s4ql takes a LIMIT only under an ORDER BY
//     that ties no two rows, as [stmttest.OrderRule] says, so that order is the only one.
//   - With ORDER BY and without LIMIT, rows that tie come in an order that is not specified, so the
//     rows are compared with those of the select, which SQLite gives in its order, each with its dense
//     rank under the ORDER BY, from a second query, whose ranks at each place do not depend on the
//     order in which SQLite gives rows that tie. The row of s4ql at each place must be a row of the
//     rank that SQLite has at that place: where no rows tie, that is the same row at the same place,
//     and the rows of a rank are compared as a multiset, of which the first row of a QueryRow may be
//     any.
func (p *pair) orderedDiffers(sel *stmt.Select, args []any, got, want []string, scans bool, o runner) string {
	tb := p.tb
	tb.Helper()
	if len(got) != len(want) {
		return fmt.Sprintf("s4ql gives %v rows, %q, and SQLite %v, %q", len(got), got, len(want), want)
	}
	if sel.Limited() {
		if !slices.Equal(got, want) {
			return fmt.Sprintf("s4ql gives the rows %q, and SQLite %q", got, want)
		}
		return ""
	}
	orderBy := orderByClause(sel.OrderBy)
	src, bound := stmttest.SelectText(sel, args, orderBy)
	all := run(tb, o, callQuery, src, [][]any{bound}, mattnText)
	if all.failed != "" {
		tb.Fatalf("%q: SQLite gives %v", src, all)
	}
	rows := all.rows
	if scans {
		rows = all.pairs()
	}
	text, _ := stmttest.SelectText(&stmt.Select{Table: sel.Table, Where: sel.Where, Subqueries: sel.Subqueries}, args, orderBy)
	rest, ok := strings.CutPrefix(text, "select *")
	if !ok {
		tb.Fatalf("%q does not start with select *", text)
	}
	rankSrc := "select dense_rank() over (" + strings.TrimPrefix(orderBy, " ") + ")" + rest
	ranked := run(tb, o, callQuery, rankSrc, [][]any{bound}, mattnText)
	if ranked.failed != "" || len(ranked.rows) != len(rows) {
		tb.Fatalf("%q: SQLite gives %v, for %v rows", rankSrc, ranked, len(rows))
	}
	ranks := ranked.rows
	if len(got) > len(rows) {
		return fmt.Sprintf("s4ql gives %v rows, and the select has %v in SQLite", len(got), len(rows))
	}
	for start := 0; start < len(got); {
		end := start
		left := map[string]int{}
		for end < len(rows) && ranks[end] == ranks[start] {
			left[rows[end]]++
			end++
		}
		for n := start; n < min(end, len(got)); n++ {
			if left[got[n]]--; left[got[n]] < 0 {
				return fmt.Sprintf("s4ql gives the row %v at the place %v, where SQLite has the rows %q; s4ql's rows are %q", got[n], n, rows[start:end], got)
			}
		}
		start = end
	}
	return ""
}

// orderByClause for cols, prefixed with a space, or "" when cols is empty.
func orderByClause(cols []stmt.OrderColumn) string {
	if len(cols) == 0 {
		return ""
	}
	by := make([]string, 0, len(cols))
	for _, c := range cols {
		term := stmttest.Quote(c.Name.Value)
		if c.Descending {
			term += " desc"
		}
		by = append(by, term)
	}
	return " order by " + strings.Join(by, ", ")
}

// checkQuoted s4ql's outcome got of src, which holds the statement s, run where SQLite runs on o,
// when s is a select whose name that SQLite's `no such column` names, as [stmttest.MissingColumn]
// gives it, is in double quotes, in the select list or in a condition, or, after those, in the
// RETURNING of an insert, an update, or a delete, of slice 14. mattn's SQLite reads such a
// name as a string, where the pinned build of SQLite, which the engine's tests compare with, gives
// `no such column`, because it takes double quotes for names only (DQS=0). So such a select is not
// run in mattn's SQLite: each run must fail when the statement runs, since Prepare checks only the
// text, with the pinned build's error, `no such column: "x" - should this be a string literal in
// single-quotes?`. The same holds for a name of a condition of an update, whose names of SET the
// table has, of a delete, and of an insert or upsert, as [insertQuotedMissing] gives it. It reports
// whether s is such a statement, and gives what differs, or "".
func (p *pair) checkQuoted(src string, s stmt.Statement, got outcome, o runner) (string, bool) {
	p.tb.Helper()
	var sel *stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		sel = s
	case *stmt.Update:
		// A name of SET that the table does not have gets SQLite's error first, without the question, in
		// both builds, but for a name of the value of an assignment, which SQLite looks up before the
		// column of the assignment, in double quotes.
		_, columns := p.columnsIn(o, s.Table.Value)
		if columns == nil {
			return "", false
		}
		for _, a := range s.Set {
			// SQLite walks the names of the value as stmttest.MissingName does, also inside a call.
			name, status := stmttest.MissingName(columns, a.Value.Expression)
			switch status {
			case stmttest.NameMissing:
				return p.quoted(src, got, name)
			case stmttest.NameMisuse:
				// SQLite gives `misuse of aggregate function` before later SET items, WHERE, or RETURNING.
				return "", false
			}
			if stmttest.ColumnOf(columns, a.Column) < 0 {
				return "", false
			}
		}
		sel = &stmt.Select{Table: s.Table, Where: s.Where}
	case *stmt.Delete:
		sel = &stmt.Select{Table: s.Table, Where: s.Where}
	case *stmt.CreateIndex:
		sel = &stmt.Select{Table: s.Table}
	case *stmt.Insert:
		// The names of the list of an insert and the number of its values get SQLite's errors first, in
		// both builds, then those of the clause of an upsert, and then the names of its RETURNING.
		_, columns := p.columnsIn(o, s.Table.Value)
		if name, ok := p.insertQuotedMissing(columns, s, o); ok {
			return p.quoted(src, got, name)
		}
		return "", false
	default:
		return "", false
	}
	_, columns := p.columnsIn(o, sel.Table.Value)
	if columns == nil {
		return "", false
	}
	name, status := stmttest.MissingColumn(columns, sel)
	if status == stmttest.NameMisuse {
		return "", false
	}
	missing := status == stmttest.NameMissing
	if r := returningOf(s); status == stmttest.NameOK {
		// The names of RETURNING, of slice 14, come after every other name of the statement, in the
		// order of the text, as the names of a select list do.
		if at := slices.IndexFunc(r.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) < 0 }); at >= 0 {
			name, missing = r.Columns[at], true
		}
	}
	if ci, ok := s.(*stmt.CreateIndex); ok {
		// The first column of the index in the order of the text that the table does not have: the
		// build of SQLite with DQS on makes an index on a string literal of it, if it is in double
		// quotes, where the pinned build gives its error.
		at := slices.IndexFunc(ci.Columns, func(c stmt.IndexColumn) bool { return stmttest.ColumnOf(columns, c.Name) < 0 })
		if missing = at >= 0; missing {
			name = ci.Columns[at].Name
		}
	}
	if !missing {
		return "", false
	}
	want := fmt.Sprintf(`1/1: no such column: "%v" - should this be a string literal in single-quotes?`, name.Value)
	if _, ok := s.(*stmt.CreateIndex); ok && !slices.ContainsFunc(got.runs(), func(r outcome) bool { return r.err == want }) {
		// An error of the name of the index or of the table comes first in both builds, and the
		// comparison with mattn's SQLite checks it.
		return "", false
	}
	return p.quoted(src, got, name)
}

// upsertMissingName of the upsert s into a table of the columns and the unique sets, whose list of columns and number of
// values the table takes: the first name of its clause, in SQLite's order, that SQLite's `no such
// column` names with [stmttest.NameMissing] and whether that error asks about double quotes where
// the name is in them, [stmttest.NameMisuse] when a misused aggregate in SET or DO UPDATE WHERE
// stops resolution before any later name or RETURNING, or [stmttest.NameOK] when every name in the
// clause resolves without aggregate misuse. A target of columns that the table has but that are those
// of none of the sets gets SQLite's `ON CONFLICT
// clause does not match any PRIMARY KEY or UNIQUE constraint` before SET, the WHERE, and RETURNING
// are looked at: its first column, [stmttest.NameMissing], and false. An excluded.c is a column of
// the columns of [stmttest.UpsertColumns], under a name that starts with a NUL byte, which
// [stmttest.UpsertClause] gives as its raw text too, so its error never asks.
func upsertMissingName(columns []stmttest.TableColumn, sets []stmttest.UniqueSet, s *stmt.Insert) (name stmt.Name, status stmttest.NameStatus, quotable bool) {
	for _, n := range s.Conflict.Target {
		if stmttest.ColumnOf(columns, n) < 0 {
			return n, stmttest.NameMissing, true
		}
	}
	if s.Conflict.Target != nil && !slices.ContainsFunc(sets, func(set stmttest.UniqueSet) bool {
		return stmttest.SameColumns(columns, s.Conflict.Target, set.Columns)
	}) {
		return s.Conflict.Target[0], stmttest.NameMissing, false
	}
	both := stmttest.UpsertColumns(columns)
	set, where := stmttest.UpsertClause(s.Conflict)
	for _, a := range set {
		n, st := stmttest.MissingName(both, a.Value.Expression)
		switch st {
		case stmttest.NameMissing:
			return n, stmttest.NameMissing, true
		case stmttest.NameMisuse:
			return stmt.Name{}, stmttest.NameMisuse, false
		}
		if stmttest.ColumnOf(columns, a.Column) < 0 {
			return a.Column, stmttest.NameMissing, false
		}
	}
	if n, st := stmttest.MissingColumn(both, &stmt.Select{Where: where}); st != stmttest.NameOK {
		return n, st, st == stmttest.NameMissing
	}
	return stmt.Name{}, stmttest.NameOK, false
}

// insertQuotedMissing of the insert or upsert s into a table of the columns on o: the first name of s
// that SQLite's `no such column` names where it is in double quotes, which the pinned build refuses
// and mattn's SQLite reads as a string literal, and true, or the zero [stmt.Name] and false if the
// table does not exist, the column list or value count fails first as [stmttest.Positions] checks,
// an earlier unquoted, unquotable, or aggregate-misuse error comes first as [upsertMissingName]
// reports, or every name is a column of the table.
func (p *pair) insertQuotedMissing(columns []stmttest.TableColumn, s *stmt.Insert, o runner) (stmt.Name, bool) {
	if columns == nil {
		return stmt.Name{}, false
	}
	if _, ok := stmttest.Positions(columns, s); !ok {
		return stmt.Name{}, false
	}
	if s.Conflict.Present() {
		if name, status, quotable := upsertMissingName(columns, p.uniqueSets(s.Table.Value, columns, o), s); status != stmttest.NameOK {
			if status != stmttest.NameMissing || !quotable || !strings.HasPrefix(name.Raw, `"`) {
				return stmt.Name{}, false
			}
			return name, true
		}
	}
	if s.Returning.Present() {
		if at := slices.IndexFunc(s.Returning.Columns, func(n stmt.Name) bool { return stmttest.ColumnOf(columns, n) < 0 }); at >= 0 {
			name := s.Returning.Columns[at]
			if strings.HasPrefix(name.Raw, `"`) {
				return name, true
			}
		}
	}
	return stmt.Name{}, false
}

// quoted is [pair.checkQuoted] of the text src, whose outcome of s4ql is got, and whose first name
// that its table does not have is name: excused, if name is in double quotes and s4ql gives the
// pinned build's error of it in each run, failed if it is in double quotes and s4ql gives another,
// and left to the comparison with mattn's SQLite otherwise.
func (p *pair) quoted(src string, got outcome, name stmt.Name) (string, bool) {
	if name.Raw[0] != '"' {
		return "", false
	}
	want := fmt.Sprintf(`1/1: no such column: "%v" - should this be a string literal in single-quotes?`, name.Value)
	for _, r := range got.runs() {
		if r.failed == "" || r.failed == "prepare" || r.err != want {
			return fmt.Sprintf("%q: s4ql gives %v, and the pinned build of SQLite %q when the statement runs", src, got, want), true
		}
	}
	p.y.excused(excusedQuoted)
	return "", true
}

// checkNotSupported is [pair.stepRuns] of a text that s4ql answers with "not supported", in got, of
// the call c that runs on o in SQLite.
func (p *pair) checkNotSupported(src string, c call, supported bool, runs [][]any, got outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	s, err := stmt.Check(src)
	if err == nil && s != nil {
		return p.checkRefused(src, s, runs, got, o)
	}
	// The text alone decides "not supported", before the arguments, with the "not supported" of its
	// check, and Prepare checks the text.
	want := "s4ql: not supported: a text that holds no statement"
	if err != nil {
		want = err.Error()
	}
	if got.err != want {
		return fmt.Sprintf("%q: s4ql gives %v, where its check of the text gives %v", src, got, want)
	}
	if (c == callPrepareExec || c == callPrepareQuery || c == callPrepareExecRuns || c == callStmtExec || c == callStmtQuery) && got.failed != "prepare" {
		return fmt.Sprintf("%q: s4ql gives %v, after the statement was prepared", src, got)
	}
	if supported {
		return fmt.Sprintf("%q: s4ql does not support a statement of slice 1: %v", src, got)
	}
	// A text with a NUL byte or a byte that is not UTF-8 is not supported, whatever else it holds.
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		return ""
	}
	ps, err := p.empty.PrepareContext(tb.Context(), src)
	if err != nil {
		if m := mattnText(tb, err); sqloracle.IsSyntaxMessage(m[strings.Index(m, ": ")+2:]) {
			return fmt.Sprintf("%q: s4ql gives %v, and SQLite %v", src, got, m)
		}
		return ""
	}
	is.NotError(tb, ps.Close())
	return ""
}

// checkRefused is [pair.checkNotSupported] of the text src, which holds the statement s that s4ql
// supports, so that its "not supported" is of an argument or of the type of a value. Each run must
// have one argument for each parameter, and fail when the statement runs, since Prepare checks only
// the text, with the "not supported" of its first argument that s4ql does not support, as
// [argumentRefusal] gives it: an error of s4ql's own, where SQLite binds every type and value, and
// mattn takes a name. If it has none, it must fail with the "not supported" of a value of another
// type than its column, as [pair.typeRefusal] gives it, where SQLite converts the value or refuses it
// with an error of its own, on the tables that SQLite has on o, where the call runs; or, for a
// statement with arithmetic or a column alone, as [stmttest.HasExpression] reports it, with one of
// the refusals of [pair.arithmeticRefusals].
func (p *pair) checkRefused(src string, s stmt.Statement, runs [][]any, got outcome, o runner) string {
	if len(got.runs()) != len(runs) {
		return fmt.Sprintf("%q with %v runs: s4ql gives %v", src, len(runs), got)
	}
	kind := excusedType
	for i, r := range got.runs() {
		args := runs[i]
		want := argumentRefusal(args)
		switch {
		case want != "":
			kind = excusedArgument
		case addOf(s) != nil:
			want, kind = p.addRefusal(addOf(s), o), excusedAdd
		case dropOf(s) != nil:
			want, kind = p.dropRefusal(dropOf(s), o), excusedDrop
		case len(args) == s.Parameters() && upsertOf(s) != nil:
			// The engine gives the refusals of an upsert in an order of its own too.
			refusals := p.upsertRefusals(src, upsertOf(s), boundArgs(args), o)
			want = fmt.Sprintf("one of %q", refusals)
			if slices.Contains(refusals, r.err) {
				want = r.err
			}
			if kind == excusedType {
				kind = excusedUpsert
			}
		case len(args) == s.Parameters() && stmttest.HasExpression(s):
			// The engine gives the refusals of arithmetic in an order of its own, so the rule is that the
			// refusal is one of them.
			refusals := p.arithmeticRefusals(src, s, boundArgs(args), o)
			want = fmt.Sprintf("one of %q", refusals)
			if slices.Contains(refusals, r.err) {
				want = r.err
			}
			if kind == excusedType {
				kind = excusedArithmetic
			}
		case len(args) == s.Parameters():
			want = p.typeRefusal(src, s, args, o)
			if kind == excusedType {
				// A refusal of an argument of an earlier run keeps its excuse.
				kind = refusalKind(s, want)
			}
		}
		if len(args) != s.Parameters() || want == "" || r.failed == "prepare" || r.failed == "" || r.err != want {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, where the rule gives %q", src, args, got, want)
		}
	}
	p.y.excused(kind)
	return ""
}

// addOf the statement s, if it is an ALTER TABLE ADD COLUMN, or nil.
func addOf(s stmt.Statement) *stmt.AddColumn {
	add, _ := s.(*stmt.AddColumn)
	return add
}

// dropOf the statement s, if it is an ALTER TABLE DROP COLUMN, or nil.
func dropOf(s stmt.Statement) *stmt.DropColumn {
	drop, _ := s.(*stmt.DropColumn)
	return drop
}

// dropRefusal is the refusal of s by [stmttest.RuleOfDrop], on the table that SQLite has on o, or
// "".
func (p *pair) dropRefusal(s *stmt.DropColumn, o runner) string {
	tb := p.tb
	tb.Helper()
	st := stmttest.DropState{ReadOnly: p.tx != nil && p.tx.readOnly}
	rows, err := o.QueryContext(tb.Context(), `select sql, tbl_name <> ?1 collate nocase or type = 'table' and exists (select 1 from pragma_foreign_key_list(m.name) where "table" = ?1 collate nocase) from sqlite_schema m
		where tbl_name = ?1 collate nocase and sql is not null or type = 'table' and exists (select 1 from pragma_foreign_key_list(m.name) where "table" = ?1 collate nocase) order by type = 'index', rowid`, s.Table.Value)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	for rows.Next() {
		var text string
		var child bool
		is.NotError(tb, rows.Scan(&text, &child))
		held, err := stmt.Check(text)
		is.NotError(tb, err, text)
		switch held := held.(type) {
		case *stmt.CreateTable:
			if held.Table.Fold() == s.Table.Fold() {
				st.Create = held
			}
			if child {
				st.Children = append(st.Children, held)
			}
		case *stmt.CreateIndex:
			st.Indexes = append(st.Indexes, held)
		}
	}
	is.NotError(tb, rows.Err())
	refusal := stmttest.RuleOfDrop(s, st).Refusal
	if refusal == "" {
		return ""
	}
	return fmt.Sprintf("s4ql: not supported: %v (at offset %v)", refusal, s.Column.Offset)
}

// addRefusal is the refusal of s by [stmttest.RuleOfAdd], on the table that SQLite has on o, or "".
func (p *pair) addRefusal(s *stmt.AddColumn, o runner) string {
	p.tb.Helper()
	name, columns := p.columnsIn(o, s.Table.Value)
	st := stmttest.AddState{Table: name}
	for _, c := range columns {
		st.Columns = append(st.Columns, c.Name)
	}
	if p.tx != nil && name != "" {
		st.Rows, st.ReadOnly = p.hasRows(o, name), p.tx.readOnly
		st.Emptied = p.tx.filled[s.Table.Fold()] && !st.Rows
	}
	return stmttest.RuleOfAdd(s, st).Refusal
}

// filledTables are the tables that hold a row on o, by their names folded.
func (p *pair) filledTables(o runner) map[string]bool {
	tb := p.tb
	tb.Helper()
	rows, err := o.QueryContext(tb.Context(), "select name from sqlite_schema where type = 'table'")
	is.NotError(tb, err)
	var names []string
	for rows.Next() {
		var name string
		is.NotError(tb, rows.Scan(&name))
		names = append(names, name)
	}
	is.NotError(tb, rows.Err())
	is.NotError(tb, rows.Close())
	filled := map[string]bool{}
	for _, name := range names {
		filled[stmt.Name{Value: name}.Fold()] = p.hasRows(o, name)
	}
	return filled
}

// hasRows reports whether the table of the name holds a row on o.
func (p *pair) hasRows(o runner, name string) bool {
	p.tb.Helper()
	rows, err := o.QueryContext(p.tb.Context(), "select 1 from "+stmttest.Quote(name)+" limit 1")
	is.NotError(p.tb, err)
	found := rows.Next()
	is.NotError(p.tb, rows.Err())
	is.NotError(p.tb, rows.Close())
	return found
}

// named is the index of the first argument with a name, or -1.
func named(args []any) int {
	return slices.IndexFunc(args, func(a any) bool {
		_, ok := a.(sql.NamedArg)
		return ok
	})
}

// argumentRefusal is the error of the arguments args of a statement whose parameters are all a plain ?: that
// of one with a name, [wrongNames], or the "not supported" of the first that s4ql does not support, in order:
// an unsigned integer above the largest int64, a real that is not a number or is infinite, text that is not
// valid UTF-8 or holds the character NUL, a []byte that is nil, and one of a type that no column holds, by its
// type as database/sql converts it. It is "" if s4ql supports every argument, nil for NULL among them.
func argumentRefusal(args []any) string {
	if at := named(args); at >= 0 {
		name := args[at].(sql.NamedArg).Name
		if first := slices.IndexFunc(args, func(a any) bool { return named([]any{a}) < 0 }); first >= 0 {
			return fmt.Sprintf("%vargument %v has no name, and argument %v is named %q", wrongNames, first+1, at+1, name)
		}
		return fmt.Sprintf("%vthe argument named %q for parameters without names", wrongNames, name)
	}
	for i, a := range args {
		if _, ok := stmttest.Integers([]any{a}); ok {
			continue
		}
		var which string
		switch v := converted(a).(type) {
		case uint64:
			return fmt.Sprintf("s4ql: not supported: argument %v of type uint64, whose value does not fit a signed 64-bit integer", i+1)
		case nil:
			// NULL, which a column that takes NULL holds, and SQLite's NOT NULL refuses for any other.
		case float64:
			switch {
			case math.IsNaN(v):
				which = "is a real that is not a number"
			case math.IsInf(v, 0):
				which = "is an infinite real"
			}
		case string:
			switch {
			case !utf8.ValidString(v):
				which = "is text that is not valid UTF-8"
			case strings.ContainsRune(v, 0):
				which = "is text that holds the character NUL"
			}
		case []byte:
			if v == nil {
				return fmt.Sprintf("s4ql: not supported: argument %v of type []byte, which is nil", i+1)
			}
		default:
			return fmt.Sprintf("s4ql: not supported: argument %v of type %T", i+1, v)
		}
		if which != "" {
			return fmt.Sprintf("s4ql: not supported: argument %v, which %v", i+1, which)
		}
	}
	return ""
}

// converted argument a, as database/sql converts a float32 to a float64 for the driver, a nil
// pointer to nil, also one to a [driver.Valuer], a [driver.Valuer] to its value, and another pointer
// to what it points to. Every other argument of the tests is as database/sql hands it, or is refused
// by its type.
func converted(a any) any {
	if f, ok := a.(float32); ok {
		return float64(f)
	}
	rv := reflect.ValueOf(a)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil
	}
	if v, ok := a.(driver.Valuer); ok {
		if value, err := v.Value(); err == nil {
			return converted(value)
		}
		return a
	}
	if rv.Kind() == reflect.Pointer {
		return converted(rv.Elem().Interface())
	}
	return a
}

// reaches reports whether s4ql takes src with args to the instance: the text holds a statement that
// s4ql supports, with one argument for each parameter, each one that s4ql supports.
func reaches(src string, args []any) bool {
	s, err := stmt.Check(src)
	return err == nil && s != nil && len(args) == s.Parameters() && argumentRefusal(args) == ""
}

// typeRefusal is the "not supported" of the statement s of the text src, with the arguments args,
// which s4ql supports, when it is an insert or a select with WHERE that SQLite prepares on o, where
// the call runs, and its value of a column, a literal or an argument, is of another type than the
// column of the table on o. For an insert, outside a read-only transaction, with a value for each
// column, it is for the first such column in the order of the table, as [stmttest.TypeRule] gives
// it; for a select, in any transaction, for the first such condition in the order of the text, as
// [stmttest.ConditionRule] gives it. It is "" otherwise, also for an insert that leaves a column
// without a value, which gets SQLite's `NOT NULL constraint failed` first.
func (p *pair) typeRefusal(src string, s stmt.Statement, args []any, o runner) string {
	tb := p.tb
	tb.Helper()
	var table stmt.Name
	switch s := s.(type) {
	case *stmt.Insert:
		if p.tx != nil && p.tx.readOnly {
			return ""
		}
		table = s.Table
	case *stmt.Select:
		if s.Where == nil && !s.Limited() {
			return ""
		}
		table = s.Table
	case *stmt.Update:
		table = s.Table
	case *stmt.Delete:
		table = s.Table
	default:
		return ""
	}
	bound := boundArgs(args)
	if subqueriesIn(s) != nil {
		return p.subqueryRefusal(src, s, bound, o)
	}
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return ""
	}
	is.NotError(tb, ps.Close())
	name, columns := p.columnsIn(o, table.Value)
	switch s := s.(type) {
	case *stmt.Select:
		if rule := stmttest.ConditionRule(name, columns, s, bound); rule != "" {
			return rule
		}
		if rule := limitRefusal(columns, s, bound); rule != "" {
			return rule
		}
		return p.orderRefusal(s, o)
	case *stmt.Delete:
		return stmttest.DeleteRule(name, columns, s, bound)
	case *stmt.Update:
		if p.tx != nil && p.tx.readOnly {
			// A read-only transaction refuses the update before it looks at a value of SET.
			return stmttest.WhereRule(name, columns, s.Where, bound)
		}
		return stmttest.UpdateRule(name, columns, s, bound)
	}
	return stmttest.TypeRule(name, columns, s.(*stmt.Insert), bound)
}

// conditionNames of the condition c: the column that it tests, or the columns of the expression that
// it tests, and those of its value, or of each element of its list for IN and NOT IN.
func conditionNames(c stmt.Condition) []stmt.Name {
	var names []stmt.Name
	if !c.Expression.Present() {
		names = append(names, c.Column)
	}
	names = append(append(names, expressionNames(c.Expression)...), expressionNames(c.Value.Expression)...)
	for _, e := range c.List {
		names = append(names, expressionNames(e.Expression)...)
	}
	return names
}

// expressionNames of the columns of the expression e, in the order of the text.
func expressionNames(e stmt.Expression) []stmt.Name {
	if e.Kind == stmt.ExprColumn {
		return []stmt.Name{e.Column}
	}
	var names []stmt.Name
	for _, o := range e.Operands {
		names = append(names, expressionNames(o)...)
	}
	return names
}

// boundArgs are the arguments args as SQLite binds them: an integer of any Go type as an int64, and
// each other as [converted] gives it.
func boundArgs(args []any) []any {
	var bound []any
	for _, a := range args {
		if v, ok := stmttest.Integers([]any{a}); ok {
			a = v[0]
		}
		bound = append(bound, converted(a))
	}
	return bound
}

// arithmeticRefusals of the statement s with arithmetic or a column alone, as [stmttest.HasExpression]
// reports it, of the text src, with the arguments args as SQLite binds them, on o, where the call
// runs: where SQLite prepares the text, every "not supported" that s4ql's rules give for it, as
// [stmttest.ArithmeticRefusals] gives them, but those of SET in a read-only transaction, which
// refuses the write first; and where it does not, the refusal of two subqueries of * of more than
// one column, as [pair.subqueryRefusal] gives it, or none, for SQLite's own error.
func (p *pair) arithmeticRefusals(src string, s stmt.Statement, args []any, o runner) []string {
	tb := p.tb
	tb.Helper()
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		if subqueriesIn(s) != nil {
			if rule := p.subqueryRefusal(src, s, args, o); rule != "" {
				return []string{rule}
			}
		}
		return nil
	}
	is.NotError(tb, ps.Close())
	table, _ := tableWhere(s)
	name, columns := p.columnsIn(o, table.Value)
	return stmttest.ArithmeticRefusals(name, columns, s, args, p.tx != nil && p.tx.readOnly, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }, p.uniqueOn(o))
}

// excusedDefault is an insert that leaves out a column whose default is an expression, which fails
// by s4ql's rule of such an insert where SQLite would run it or fail with another error: with the
// "not supported" of a value of another type than its column, which comes before the default is
// computed and so before SQLite's `NOT NULL constraint failed`, or with the evaluation error of the
// default, where SQLite stores a real, NULL, or an infinity, or fails with an error of their type. It
// is checked against the rule by [pair.checkDefault], and not run in SQLite.
const excusedDefault = "an insert that computes a default, checked against s4ql's rule"

// checkDefault judges the outcome got of the insert s of the text src, run with the arguments of
// runs, by s4ql's rule of an insert that computes a default, on the tables that SQLite has on o,
// where the call runs: an insert that leaves out a column whose default is an expression, as
// [stmttest.DefaultFailure] reports it.
//
//   - Its refusals come before anything is computed: the "not supported" of a value of another type
//     than its column, as [stmttest.ComputedTypeRule] gives it, also where the row gives NULL to a
//     column that does not take it.
//   - Then each such default is computed, in the order of the table, and the first that fails gives
//     its evaluation error, as [stmttest.DefaultMessage] writes it, whatever the row and the parts of
//     DO UPDATE are, and for every run alike, since a default reads no row. SQLite's own value of the
//     text of that default must justify it, as [stmttest.JustifyDefault] says: SQLite reads the text
//     as the pass does, and computes it to a value that s4ql refuses.
//
// It reports whether the rule decides the call, which it does where every run fails by it, and then
// what differs from the rule, or "". It decides nothing, and every other rule judges the call, for
// an insert that computes no default, in a read-only transaction, which computes nothing, where
// SQLite does not prepare the text, or the pinned build refuses a name of it in double quotes first,
// as [insertQuotedMissing] reports, where SQLite refuses a query of the walk of a default, where a
// run has another number of arguments than parameters or an argument that s4ql does not support,
// which s4ql refuses first, and for an upsert with DO UPDATE that has a refusal, as
// [pair.upsertRefusals] gives them, whose order [pair.checkRefused] judges. Where it decides
// nothing, no run may give the evaluation error of a default, unless one fails.
func (p *pair) checkDefault(src string, s *stmt.Insert, runs [][]any, got outcome, o runner) (failure string, decided bool) {
	tb := p.tb
	tb.Helper()
	none := func() (string, bool) {
		for _, r := range got.runs() {
			if stmttest.IsDefaultMessage(r.err) {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules compute no default that fails", src, runs, got), true
			}
		}
		return "", false
	}
	if p.tx != nil && p.tx.readOnly || len(got.runs()) != len(runs) {
		return none()
	}
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return none()
	}
	is.NotError(tb, ps.Close())
	name, columns := p.columnsIn(o, s.Table.Value)
	if _, ok := p.insertQuotedMissing(columns, s, o); ok {
		return none()
	}
	computes, column, due, err := stmttest.DefaultFailure(columns, s, 0, p.walkQuery(o))
	if !computes {
		return none()
	}
	if err != nil {
		// SQLite refuses a query of the walk, so the rule does not say whether a default fails.
		return "", false
	}
	wants := make([]string, len(runs))
	for i, args := range runs {
		if !reaches(src, args) {
			return none()
		}
		bound := boundArgs(args)
		if s.Conflict.Action == stmt.DoUpdate && len(p.upsertRefusals(src, s, bound, o)) > 0 {
			return none()
		}
		wants[i] = stmttest.ComputedTypeRule(name, columns, s, bound)
		if wants[i] == "" && due != nil {
			wants[i] = stmttest.DefaultMessage(name, column, *due)
		}
	}
	if slices.Contains(wants, "") {
		// Without a default that fails, a run that the rule does not refuse is judged by the other rules,
		// and with it the call.
		return none()
	}
	if due != nil && slices.Contains(wants, stmttest.DefaultMessage(name, column, *due)) {
		// The failure is SQLite's: it reads the text of the default as the pass does, and computes it to
		// a value that s4ql refuses.
		at := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.Name == column })
		e, _ := stmttest.DefaultExpression(columns[at].Type, columns[at].Default)
		why, err := stmttest.JustifyDefault(columns[at], e, *due, p.walkQuery(o))
		switch {
		case err != nil:
			return "", false
		case why != "":
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and %v", src, runs, got, why), true
		}
	}
	for i, r := range got.runs() {
		if r.failed == "prepare" || r.failed == "" || r.err != wants[i] {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, where the rule of an insert that computes a default gives %q", src, runs[i], got, wants[i]), true
		}
	}
	p.y.excused(excusedDefault)
	return "", true
}

// upsertOf the statement s: s, if it is an insert with ON CONFLICT, or nil.
func upsertOf(s stmt.Statement) *stmt.Insert {
	if i, ok := s.(*stmt.Insert); ok && i.Conflict.Present() {
		return i
	}
	return nil
}

// dueRefusal of the run r of the statement s of the text src, with the arguments args, on o, where
// the call runs: where r is not a refusal of s4ql's own and args reach the statement, what is wrong
// if one of s4ql's refusals was due first, as [pair.upsertRefusals], [pair.arithmeticRefusals], or
// [pair.typeRefusal] gives them, or "". A refusal comes before anything is computed or written, so
// neither a success (where SQLite converts a value that s4ql refuses), nor a constraint error of a
// row, nor an evaluation error may come where a refusal is due.
func (p *pair) dueRefusal(src string, s stmt.Statement, args []any, r outcome, o runner) string {
	p.tb.Helper()
	if r.notSupported() || !reaches(src, args) {
		return ""
	}
	switch {
	case addOf(s) != nil:
		if rule := p.addRefusal(addOf(s), o); rule != "" {
			return fmt.Sprintf("%q: s4ql gives %v, and s4ql's rule refuses it with %q", src, r, rule)
		}
	case dropOf(s) != nil:
		if rule := p.dropRefusal(dropOf(s), o); rule != "" {
			return fmt.Sprintf("%q: s4ql gives %v, and s4ql's rule refuses it with %q", src, r, rule)
		}
	case upsertOf(s) != nil:
		if refusals := p.upsertRefusals(src, upsertOf(s), boundArgs(args), o); len(refusals) > 0 {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it first with one of %q", src, args, r, refusals)
		}
	case stmttest.HasExpression(s):
		if refusals := p.arithmeticRefusals(src, s, boundArgs(args), o); len(refusals) > 0 {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and the rules refuse it first with one of %q", src, args, r, refusals)
		}
	default:
		if rule := p.typeRefusal(src, s, args, o); rule != "" {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and s4ql's rule refuses it first with %q", src, args, r, rule)
		}
	}
	return ""
}

// dueEvaluation of the statement s of the text src, with the arguments args, whose run r of s4ql ran
// the statement, on o, where the call runs, as SQLite has the tables before the run: for an upsert
// that SQLite prepares and that has no double-quoted missing column as [insertQuotedMissing] reports,
// what is wrong if SQLite shows the quirk of an operator of DO UPDATE where the documented rule
// evaluates it, as [pair.upsertQuirk] asks, so that s4ql's evaluation error was due, or "". SQLite's
// result may be the same as s4ql's, such as NULL of a division by zero, a row constraint (`NOT NULL
// constraint failed`) that masks a DO UPDATE evaluation error or follows a failing constant part, or
// the row of an insert where a part without a column fails without a conflict, so the comparison with
// it cannot show it. A run ran the statement if it succeeded, gave no row to a QueryRow, or failed
// with a row constraint as [isRowConstraint] reports it.
func (p *pair) dueEvaluation(src string, s stmt.Statement, args []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	u := upsertOf(s)
	ran := r.failed == "" || r.call == callQueryRow && r.err == "no rows" || isRowConstraint(r.err)
	if u == nil || !ran || !reaches(src, args) || p.tx != nil && p.tx.readOnly {
		return ""
	}
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return ""
	}
	is.NotError(tb, ps.Close())
	_, columns := p.columnsIn(o, u.Table.Value)
	if _, ok := p.insertQuotedMissing(columns, u, o); ok {
		return ""
	}
	if quirk, _ := p.upsertQuirk(src, u, columns, args, nil, o); quirk {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and SQLite shows the quirk of an operator of DO UPDATE where the rule evaluates it", src, args, r)
	}
	return ""
}

// upsertRefusals of the upsert s of the text src, with the arguments args as SQLite binds them, on
// o, where the call runs: where SQLite prepares the text and s has no double-quoted missing column
// that gets pinned SQLite's name error first, as [insertQuotedMissing] reports, every "not supported"
// that s4ql's rules give for it, as [stmttest.UpsertRefusals] gives them, but those of its types in a
// read-only transaction, which refuses the write first; and otherwise none, for SQLite's own error.
func (p *pair) upsertRefusals(src string, s *stmt.Insert, args []any, o runner) []string {
	tb := p.tb
	tb.Helper()
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return nil
	}
	is.NotError(tb, ps.Close())
	name, columns := p.columnsIn(o, s.Table.Value)
	if _, ok := p.insertQuotedMissing(columns, s, o); ok {
		return nil
	}
	return stmttest.UpsertRefusals(name, columns, s, args, p.tx != nil && p.tx.readOnly)
}

// evaluated reports whether the run r failed with s4ql's evaluation error, of arithmetic, of a
// scalar subquery that found a second row, or of the default of a column.
func evaluated(r outcome) bool {
	_, ok := stmttest.EvaluationOf(r.err)
	return r.failed != "" && (ok || stmttest.IsDefaultMessage(r.err))
}

// checkEvaluation of the call c of the text src, which holds the statement s with arithmetic or with
// a scalar subquery, with the arguments of each run, whose outcome of s4ql is got, a run of which
// failed with an evaluation error, on o, where the call runs, as SQLite has the tables before the
// call. A run that failed so changed nothing, and is not run in SQLite; it must not be of an update
// or a delete in a read-only transaction, which computes nothing, and no refusal of s4ql's rules may
// be due first, as [pair.orderRefusal] and [pair.dueRefusal] check them. The error of a subquery
// comes before any row. An error of arithmetic must be justified by SQLite's own result of the
// operator that failed, as [stmttest.Justify] says, on the state of o; the error of a subquery that
// found a second row is judged as [pair.subqueryRowsWrong] says. Every other run, of a prepared
// statement run several times, is refused as [pair.checkRefused] says, since the engine gives its
// refusals and its evaluation errors in an order of its own and a run with other arguments may meet
// a refusal first, and is not run in SQLite either; or runs in SQLite, in its order, and must give
// what s4ql gave, after [pair.dueRefusal], [pair.dueSubqueryRows], and [pair.dueEvaluation] judged
// it. It gives what differs, or "".
func (p *pair) checkEvaluation(src string, c call, s stmt.Statement, runs [][]any, got outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if len(got.runs()) != len(runs) {
		return fmt.Sprintf("%q with %v runs: s4ql gives %v", src, len(runs), got)
	}
	_, isSelect := s.(*stmt.Select)
	var outs []outcome
	arithmetic := false
	for i, r := range got.runs() {
		r.call, r.next = "", nil
		if !evaluated(r) {
			if c != callPrepareExecRuns {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v", src, runs, got)
			}
			if r.notSupported() {
				if failure := p.checkRefused(src, s, runs[i:i+1], r, o); failure != "" {
					return failure
				}
				outs = append(outs, r)
				continue
			}
			if !reaches(src, runs[i]) {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and must refuse the arguments", src, runs[i], got)
			}
			if failure := p.dueRefusal(src, s, runs[i], r, o); failure != "" {
				return failure
			}
			if failure := p.dueSubqueryRows(src, s, runs[i], r, o); failure != "" {
				return failure
			}
			// SQLite has run the runs before that s4ql ran, so it has the tables of this run.
			if failure := p.dueEvaluation(src, s, runs[i], r, o); failure != "" {
				return failure
			}
			var w outcome
			if returns(s) {
				// mattn's Exec of a statement with RETURNING gives the count of changes of the statement
				// before it, so its changes are counted by its rows, as [execByQuery] does.
				w = execByQuery(tb, o, callPrepareExec, firstStatement(src), runs[i:i+1])
				w.call, w.next = "", nil
			} else if res, err := o.ExecContext(tb.Context(), firstStatement(src), runs[i]...); err != nil {
				w.failed, w.err = "exec", mattnText(tb, err)
			} else {
				w = result(tb, w, res)
			}
			outs = append(outs, w)
			continue
		}
		if !reaches(src, runs[i]) {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and must refuse the arguments", src, runs[i], got)
		}
		if p.tx != nil && p.tx.readOnly && !isSelect {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v in a read-only transaction, which computes nothing for a write", src, runs[i], r)
		}
		// s4ql refuses a LIMIT for its order before it computes a value, so a run that computed one
		// took every LIMIT of the statement.
		if rule := p.orderRefusal(s, o); rule != "" {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %q, and s4ql's rule refuses it first with %q", src, runs[i], r.err, rule)
		}
		if subqueryRowsFailed(r) {
			if len(r.rows) > 0 {
				// The subqueries are computed before any row.
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, rows before the error of a subquery", src, runs[i], r)
			}
			if why := p.subqueryRowsWrong(src, s, runs[i], r.err, o); why != "" {
				return fmt.Sprintf("%q with the arguments %#v: s4ql gives %q, which %v", src, runs[i], r.err, why)
			}
			p.y.reached("subquery that gave ErrSubqueryRows")
			p.y.reached(strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt.")) + " whose subquery gave ErrSubqueryRows")
			outs = append(outs, r)
			continue
		}
		if failure := p.dueRefusal(src, s, runs[i], r, o); failure != "" {
			return failure
		}
		arithmetic = true
		if why := p.justify(src, s, runs[i], r.err, o); why != "" {
			return fmt.Sprintf("%q with the arguments %#v: s4ql gives %q, which %v", src, runs[i], r.err, why)
		}
		p.y.reached("evaluation error justified by SQLite's result of its operator: " + messageKind(r.err))
		outs = append(outs, r)
	}
	want := outs[0]
	want.call, want.next = c, outs[1:]
	if want, got := p.poolAffected(s, want), p.poolAffected(s, got); want.full() != got.full() && !p.malformedArgument(src, runs, got, want, o) {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives\n%v\nand SQLite, but for the runs that failed with an evaluation error,\n%v", src, runs, got.full(), want.full())
	}
	if arithmetic {
		p.y.excused(excusedEvaluation)
	} else {
		p.y.excused(excusedSubqueryRows)
	}
	return ""
}

// subqueryRowsFailed reports whether the run r failed with s4ql's evaluation error of a scalar
// subquery that found a second row.
func subqueryRowsFailed(r outcome) bool {
	e, ok := stmttest.EvaluationOf(r.err)
	return r.failed != "" && ok && e.Kind == stmttest.ErrSubqueryRows
}

// subqueryRowsWrong judges s4ql's error text of a run of the select, the update, or the delete s of
// the text src with scalar subqueries, with the arguments args, the error of a subquery that found a
// second row, on o, where the run ran, as SQLite has the tables that the run saw. s4ql computes the
// subqueries of a statement once every rule of the statement holds, before any row, in the order of
// the conditions, and fails at the first that finds a second row after its LIMIT. So SQLite must
// prepare the statement, and s4ql's rules, as [pair.subqueryRefusal] gives them, must refuse
// nothing; the statement must be one that s4ql computes subqueries for, as [pair.computesNone] says;
// for a select, SQLite must run it without an error; and the error must be at the first subquery
// that finds two rows or more on o, as
// [pair.subqueryRows] gives them, which is SQLite's run of the subquery alone, with the ones before it
// known. An update or a delete is not run in SQLite: SQLite computes its subquery too, and may then
// fail on a row it writes, such as with `UNIQUE constraint failed`, which s4ql reaches only after its
// subqueries. Which error comes where a row of a subquery before its second fails with an evaluation
// error of arithmetic, or where an expression without a column fails first, is not judged here. It
// gives what is wrong, or "".
func (p *pair) subqueryRowsWrong(src string, s stmt.Statement, args []any, text string, o runner) string {
	tb := p.tb
	tb.Helper()
	e, ok := stmttest.EvaluationOf(text)
	if !ok || e.Kind != stmttest.ErrSubqueryRows {
		return "is no error of a subquery that found a second row"
	}
	subs := subqueriesIn(s)
	if subs == nil {
		return "is of a statement without a subquery"
	}
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return fmt.Sprintf("is of a statement that SQLite does not prepare: %v", mattnText(tb, err))
	}
	is.NotError(tb, ps.Close())
	bound := boundArgs(args)
	if rule := p.subqueryRefusal(src, s, bound, o); rule != "" {
		return fmt.Sprintf("comes where s4ql's rule refuses the statement first with %q", rule)
	}
	if p.computesNone(s, bound) {
		return "is of a select of LIMIT 0 or a write in a read-only transaction, which computes no subquery"
	}
	if _, isSelect := s.(*stmt.Select); isSelect {
		if want := run(tb, o, callQuery, firstStatement(src), [][]any{args}, mattnText); want.failed != "" {
			return fmt.Sprintf("is of a select that SQLite fails with %v", want)
		}
	}
	_, where := tableWhere(s)
	for _, c := range where {
		q := c.Value.Subquery
		if q == 0 {
			continue
		}
		rows, known := p.subqueryRows(subs[q-1], bound, o)
		if !known {
			return fmt.Sprintf("comes after subquery %v, whose rows SQLite does not give alone, or which s4ql refuses", q)
		}
		if len(rows) < 2 {
			continue
		}
		if c.Value.Span.Start != e.Span.Start {
			return fmt.Sprintf("is not at subquery %v, at offset %v, the first that finds more than one row in SQLite: %v", q, c.Value.Span.Start, rows)
		}
		return ""
	}
	return "is of a statement whose subqueries each find one row or none in SQLite"
}

// subqueryCheck holds the pre-statement evaluation of a statement's scalar subqueries on SQLite,
// before the statement itself runs and may change tables. Its [subqueryCheck.judge] method reports
// whether an outcome that came past the subqueries should have failed with [s4ql.ErrSubqueryRows]
// first, and records reach when every subquery found one row or none.
type subqueryCheck struct {
	src    string
	args   []any
	index  int
	rows   []string
	judged bool
}

// isRowConstraint reports whether err is SQLite's error of a row that a statement writes, after its
// scalar subqueries have been evaluated: `UNIQUE constraint failed` or `NOT NULL constraint failed`.
func isRowConstraint(err string) bool {
	return slices.Contains([]string{"UNIQUE constraint failed", "NOT NULL constraint failed"}, messageKind(err))
}

// checkSubqueries evaluates the scalar subqueries of s of the text src, with args, on o, as SQLite
// has the tables before s runs, without recording reach yet.
func (p *pair) checkSubqueries(src string, s stmt.Statement, args []any, o runner) subqueryCheck {
	tb := p.tb
	tb.Helper()
	subs := subqueriesIn(s)
	if subs == nil || !reaches(src, args) {
		return subqueryCheck{}
	}
	bound := boundArgs(args)
	if p.computesNone(s, bound) {
		return subqueryCheck{}
	}
	checked := false
	for j, q := range subs {
		if hasExistsAt(s, j) {
			continue
		}
		checked = true
		rows, known := p.subqueryRows(q, bound, o)
		if !known {
			return subqueryCheck{}
		}
		if len(rows) > 1 {
			return subqueryCheck{src: src, args: args, index: j + 1, rows: rows}
		}
	}
	return subqueryCheck{src: src, args: args, judged: checked}
}

// judge reports what is wrong if a run with outcome r came past the subqueries checked by c and one
// found two rows or more, or "" otherwise, recording reach when every subquery found one row or
// none.
func (c subqueryCheck) judge(p *pair, r outcome) string {
	if c.index > 0 {
		return fmt.Sprintf("%q with the arguments %#v: s4ql gives %v, and SQLite finds the rows %v for subquery %v, so that it fails with %q first", c.src, c.args, r, c.rows, c.index, s4ql.ErrSubqueryRows)
	}
	if c.judged {
		p.y.reached("statement whose subqueries each found one row or none, judged")
	}
	return ""
}

// dueSubqueryRows of the run r of the statement s of the text src, with the arguments args, on o,
// where the run ran, as SQLite has the tables that the run saw: where s has scalar subqueries and r
// came past them, what is wrong if one of them finds two rows or more on o, as [pair.subqueryRows]
// gives them, so that s4ql must have failed with [s4ql.ErrSubqueryRows] first, or "". A run came past
// its subqueries if it succeeded, gave no row to a QueryRow, failed with SQLite's error of a row that
// it writes, `UNIQUE constraint failed` or `NOT NULL constraint failed`; and if its statement computes
// its subqueries, as [pair.computesNone] says. A refusal comes before the subqueries, so a run that s4ql
// refused never came past them. An evaluation error of arithmetic of a row after the subqueries is
// not judged here.
func (p *pair) dueSubqueryRows(src string, s stmt.Statement, args []any, r outcome, o runner) string {
	tb := p.tb
	tb.Helper()
	if subqueriesIn(s) == nil || !reaches(src, args) {
		return ""
	}
	switch {
	case r.failed == "" || r.err == "no rows":
	case isRowConstraint(r.err):
	default:
		return ""
	}
	return p.checkSubqueries(src, s, args, o).judge(p, r)
}

// dueSubqueryRowsOf is [pair.dueSubqueryRows] of the run i of runs of the statement s of the text
// src, whose outcome of s4ql is r, on o, which has the tables before the first run: of every run of a
// select, and of the first run of a write. A later run of a write is not judged: SQLite's tables before
// it are those after the runs before it, and running them in SQLite and rolling them back changes
// the count of changes of mattn's connection, which a later select through Exec gives.
func (p *pair) dueSubqueryRowsOf(src string, s stmt.Statement, runs [][]any, i int, r outcome, o runner) string {
	p.tb.Helper()
	if _, isSelect := s.(*stmt.Select); !isSelect && i > 0 {
		return ""
	}
	return p.dueSubqueryRows(src, s, runs[i], r, o)
}

// computesNone reports whether s4ql computes no subquery of the select, the update, or the delete s,
// with the arguments args as SQLite binds them: a select of LIMIT 0, or a write in a read-only
// transaction. Any other statement computes every subquery, in the order of the text, before any of
// its own rows, whatever its other conditions.
func (p *pair) computesNone(s stmt.Statement, args []any) bool {
	if sel, ok := s.(*stmt.Select); ok {
		return sel.Limited() && stmttest.BoundValue(sel.Limit, args) == int64(0)
	}
	return p.tx != nil && p.tx.readOnly
}

// subqueryRows of the subquery q of a statement, with the arguments args of the statement as SQLite
// binds them, on o, where the statement runs: the rows of its column that SQLite finds for it, in the
// order of its ORDER BY, after its LIMIT, and whether they are known. They are not for a subquery
// whose table o does not have, of * of more than one column, with a name that its table does not
// have, which is correlated, with an argument of LIMIT that s4ql refuses, with a value of another
// type than its column, which s4ql refuses, or that SQLite fails.
func (p *pair) subqueryRows(q stmt.Select, args []any, o runner) ([]string, bool) {
	tb := p.tb
	tb.Helper()
	_, inner := p.columnsIn(o, q.Table.Value)
	if inner == nil {
		return nil, false
	}
	if q.HasAggregate() {
		var names []stmt.Name
		for _, r := range q.Results {
			names = append(names, expressionNames(r.Value.Expression)...)
		}
		for _, c := range q.Where {
			names = append(names, conditionNames(c)...)
		}
		if slices.ContainsFunc(names, func(n stmt.Name) bool { return stmttest.ColumnOf(inner, n) < 0 }) {
			return nil, false
		}
		text, bound := stmttest.SelectText(&stmt.Select{Table: q.Table, Results: q.Results, Where: q.Where}, args, "")
		rows := run(tb, o, callQuery, text, [][]any{bound}, mattnText)
		if rows.failed != "" {
			return nil, false
		}
		return rows.rows, true
	}
	if q.Columns == nil && len(inner) != 1 {
		return nil, false
	}
	names := slices.Clone(q.Columns)
	for _, c := range q.Where {
		names = append(names, conditionNames(c)...)
	}
	for _, c := range q.OrderBy {
		names = append(names, c.Name)
	}
	if slices.ContainsFunc(names, func(n stmt.Name) bool { return stmttest.ColumnOf(inner, n) < 0 }) ||
		limitArgument(q.Limit.Parameter, args) != "" {
		return nil, false
	}
	// The types of a WHERE with arithmetic are judged by [stmttest.ArithmeticRefusals], as
	// [pair.subqueryRefusal] does.
	if !stmttest.HasExpression(&stmt.Select{Where: q.Where}) && stmttest.WhereRule("t", inner, q.Where, args) != "" {
		return nil, false
	}
	text, bound := stmttest.SelectText(&stmt.Select{Distinct: q.Distinct, Table: q.Table, Columns: q.Columns, Where: q.Where}, args, orderByClause(q.OrderBy))
	rows := run(tb, o, callQuery, text, [][]any{bound}, mattnText)
	if rows.failed != "" {
		return nil, false
	}
	if q.Limited() {
		if n, ok := stmttest.BoundValue(q.Limit, args).(int64); ok && n < int64(len(rows.rows)) {
			return rows.rows[:n], true
		}
	}
	return rows.rows, true
}

// justify the error text of s4ql's run of the statement s with arithmetic, with the arguments args,
// on o, where the statement runs, as SQLite has the tables that the statement saw: what is wrong
// with it, or "" for an evaluation error that SQLite's own result of its operator justifies, as
// [stmttest.Justify] says.
func (p *pair) justify(src string, s stmt.Statement, args []any, text string, o runner) string {
	tb := p.tb
	tb.Helper()
	e, ok := stmttest.EvaluationOf(text)
	if !ok {
		return "is no evaluation error"
	}
	rows := func(q string, args []any) bool {
		rs, err := o.QueryContext(tb.Context(), q, args...)
		is.NotError(tb, err)
		defer func() { is.NotError(tb, rs.Close()) }()
		found := rs.Next()
		is.NotError(tb, rs.Err())
		return found
	}
	if u := upsertOf(s); u != nil {
		return p.justifyUpsert(src, u, args, e, o)
	}
	return stmttest.Justify(s, boundArgs(args), e.Kind, e.Op, e.Span.Start, nil, rows)
}

// justifyUpsert is [pair.justify] of the upsert s of the text src, with the arguments args, whose
// evaluation error is e, on o, as SQLite has the tables before the call: SQLite must prepare the
// statement, no double-quoted missing column may get pinned SQLite's name error first as
// [insertQuotedMissing] reports, and SQLite's result of the operator of e alone, on its operands,
// must show the quirk of its kind, for its one value where the operator has no column, also inside an
// expression with a column, which the documented rule computes before the insert, and otherwise on
// the row of the conflict that the documented rule evaluates it on, as [pair.upsertQuirk] asks
// SQLite.
func (p *pair) justifyUpsert(src string, s *stmt.Insert, args []any, e *expr.Error, o runner) string {
	tb := p.tb
	tb.Helper()
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		return fmt.Sprintf("is of a statement that SQLite does not prepare: %v", mattnText(tb, err))
	}
	is.NotError(tb, ps.Close())
	_, columns := p.columnsIn(o, s.Table.Value)
	if name, ok := p.insertQuotedMissing(columns, s, o); ok {
		return fmt.Sprintf("is of a statement whose double-quoted missing column %q gets SQLite's name error first", name.Value)
	}
	quirk, at := p.upsertQuirk(src, s, columns, args, e, o)
	switch {
	case quirk:
		return ""
	case !at:
		return "is at no operator of the statement"
	}
	return "SQLite's result of its operator justifies it for no value that the rule evaluates"
}

// upsertQuirk reports whether SQLite shows the quirk of an operator of DO UPDATE of the upsert s of
// the text src, into a table of the columns, with the arguments args, on o, as SQLite has the tables
// before the call, where the documented rule evaluates the operator, as [stmttest.UpsertQuirkQuery]
// gives the query: of the operator of the evaluation error e, of its kind, or, for a nil e, of any
// operator, of any kind of [stmttest.EvaluationKinds]; and whether e, if not nil, is at an operator
// of the statement. The rule evaluates an operator without a column and without a call of
// randomblob, also inside an expression with one, before the insert, and any other only on the row
// of a conflict. The queries of a row
// write, so they run as [upsertProbe] runs them, and SQLite's count of changes is set back after
// them, as [keepChanges] says.
func (p *pair) upsertQuirk(src string, s *stmt.Insert, columns []stmttest.TableColumn, args []any, e *expr.Error, o runner) (quirk, at bool) {
	tb := p.tb
	tb.Helper()
	sites := stmttest.UpsertSites(s.Conflict)
	if len(sites) == 0 {
		return false, false
	}
	if s.More != nil {
		return p.rowsQuirk(src, s, columns, args, e, o)
	}
	defer keepChanges(tb, o)()
	bound := boundArgs(args)
	key := stmttest.KeyNames(columns)
	// The rule evaluates an operator with a column or a call of randomblob only on a conflict, where
	// SQLite takes the proposed row, which the rule checks before it computes such an operator.
	conflict := false
	if slices.ContainsFunc(sites, func(site stmttest.ArithmeticSite) bool { return site.Root.PerRow() }) {
		q, qArgs := stmttest.UpsertConflictQuery(s, src, key, bound)
		_, inserted, failed := upsertProbe(tb, o, q, qArgs)
		conflict = failed == "" && inserted == 0
	}
	for _, site := range sites {
		for _, n := range stmttest.Operators(site.Root) {
			kinds := stmttest.KindsOf(n)
			if e != nil {
				if n.Span.Start != e.Span.Start || n.Kind.String() != e.Op.String() {
					continue
				}
				at, kinds = true, []error{e.Kind}
			}
			if !conflict && !stmttest.Once(site.Root, n) {
				continue
			}
			for _, kind := range kinds {
				q, qArgs := stmttest.UpsertQuirkQuery(s, src, key, site, n, kind, bound)
				found, _, failed := upsertProbe(tb, o, q, qArgs)
				if failed != "" {
					tb.Fatalf("%q: SQLite gives %v", q, failed)
				}
				if found {
					return true, at
				}
			}
		}
	}
	return false, at
}

// upsertProbe runs the query q with the arguments args on o, in a savepoint that is rolled back, or,
// through the pool, in a transaction of its own, and gives whether it gave a row, how many rows it
// changed, as SQLite's count of changes says, and SQLite's error, or "". The savepoint is one of the
// open transaction where the connection of o has one, also for a call beside the transaction on a
// pinned connection. It sets SQLite's count of changes, which [keepChanges] sets back.
func upsertProbe(tb testing.TB, o runner, q string, args []any) (bool, int64, string) {
	tb.Helper()
	ctx := tb.Context()
	r := o
	var end func()
	switch o := o.(type) {
	case *sql.DB:
		tx, err := o.BeginTx(ctx, nil)
		is.NotError(tb, err)
		r, end = tx, func() { is.NotError(tb, tx.Rollback()) }
	default:
		_, err := o.ExecContext(ctx, "savepoint s4ql_quirk")
		is.NotError(tb, err)
		end = func() {
			for _, q := range []string{"rollback to s4ql_quirk", "release s4ql_quirk"} {
				_, err := o.ExecContext(ctx, q)
				is.NotError(tb, err)
			}
		}
	}
	defer end()
	rows, err := r.QueryContext(ctx, q, args...)
	if err != nil {
		return false, 0, mattnText(tb, err)
	}
	found := rows.Next()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		is.NotError(tb, rows.Close())
		return false, 0, mattnText(tb, err)
	}
	is.NotError(tb, rows.Close())
	var changes int64
	is.NotError(tb, r.QueryRowContext(ctx, "select changes()").Scan(&changes))
	return found, changes, ""
}

// keepChanges of SQLite on o, where a probe that writes is to run: a function that sets SQLite's count
// of changes on the connection of o back to what it is now, which a later statement that sets no
// count, such as a create table, gives as its rows affected. It sets the count by an insert of as
// many rows into a temporary table WITHOUT ROWID, which keeps the last insert rowid. On the pool
// outside a transaction it does nothing: there each statement takes a connection of its own, whose
// count of changes no later statement need see.
func keepChanges(tb testing.TB, o runner) func() {
	tb.Helper()
	if _, ok := o.(*sql.DB); ok {
		return func() {}
	}
	ctx := tb.Context()
	changes := func() int64 {
		var n int64
		is.NotError(tb, o.QueryRowContext(ctx, "select changes()").Scan(&n))
		return n
	}
	before := changes()
	return func() {
		tb.Helper()
		if changes() == before {
			return
		}
		for _, q := range []string{"create temp table if not exists s4ql_changes (x int primary key) without rowid", "delete from temp.s4ql_changes"} {
			_, err := o.ExecContext(ctx, q)
			is.NotError(tb, err)
		}
		q := "with recursive c(x) as (select 1 union all select x + 1 from c where x < ?1) insert into temp.s4ql_changes select x from c where ?1 > 0"
		_, err := o.ExecContext(ctx, q, before)
		is.NotError(tb, err)
		is.Equal(tb, before, changes(), "SQLite's count of changes")
	}
}

// subqueriesIn the select, the update, or the delete s: its scalar subqueries, of slice 15, in the
// order of the text, or nil.
func subqueriesIn(s stmt.Statement) []stmt.Select {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Subqueries
	case *stmt.Update:
		return s.Subqueries
	case *stmt.Delete:
		return s.Subqueries
	}
	return nil
}

// refusalKind of the "not supported" want that [pair.typeRefusal] gives for the statement s: the
// kind of the excuse of its class, one of a scalar subquery, or [excusedType].
func refusalKind(s stmt.Statement, want string) string {
	switch {
	case stmttest.OrderRefusal(want):
		return excusedOrder
	case stmttest.IsCorrelatedRefusal(want):
		return excusedCorrelated
	case strings.HasPrefix(want, "s4ql: not supported: second subquery of * of more than one column "):
		return excusedWideSubqueries
	case strings.HasPrefix(want, "s4ql: not supported: subquery "):
		return excusedSubqueryType
	case strings.Contains(want, ", for LIMIT, which takes an integer from 0"):
		for _, q := range subqueriesIn(s) {
			if q.Limit.Parameter > 0 && strings.HasPrefix(want, fmt.Sprintf("s4ql: not supported: argument %v, ", q.Limit.Parameter)) {
				return excusedSubqueryLimit
			}
		}
	}
	return excusedType
}

// scopeName is a name of a statement that SQLite looks up in the columns outer of the table of the
// statement, or, for a name of a scalar subquery, in the columns inner of its table and then in
// outer, where it takes a name that inner does not have, a correlated name.
type scopeName struct {
	name         stmt.Name
	inner, outer []stmttest.TableColumn
}

// missing reports whether no table of the scope of the name has it.
func (n scopeName) missing() bool {
	if n.inner != nil && stmttest.ColumnOf(n.inner, n.name) >= 0 {
		return false
	}
	return stmttest.ColumnOf(n.outer, n.name) < 0
}

// namesOf the select, the update, or the delete s with scalar subqueries, on the tables of o: every
// name that SQLite looks up, of the statement on its table and of each subquery whose table o has on
// its own, not in SQLite's order, and whether every table is there. It gives nil for a statement whose
// own table o does not have.
func (p *pair) namesOf(s stmt.Statement, o runner) ([]scopeName, bool) {
	table, where := tableWhere(s)
	_, outer := p.columnsIn(o, table.Value)
	if outer == nil {
		return nil, false
	}
	var names []stmt.Name
	switch s := s.(type) {
	case *stmt.Select:
		names = append(names, s.Columns...)
		for _, c := range s.OrderBy {
			names = append(names, c.Name)
		}
	case *stmt.Update:
		for _, a := range s.Set {
			names = append(names, expressionNames(a.Value.Expression)...)
			names = append(names, a.Column)
		}
		names = append(names, s.Returning.Columns...)
	case *stmt.Delete:
		names = append(names, s.Returning.Columns...)
	}
	for _, c := range where {
		if c.Operator == stmt.OpExists {
			continue
		}
		names = append(names, conditionNames(c)...)
	}
	var scoped []scopeName
	for _, n := range names {
		scoped = append(scoped, scopeName{name: n, outer: outer})
	}
	tables := true
	for _, q := range subqueriesIn(s) {
		_, inner := p.columnsIn(o, q.Table.Value)
		if inner == nil {
			tables = false
			continue
		}
		names := slices.Clone(q.Columns)
		for _, rc := range q.Results {
			if rc.Column.Raw != "" {
				names = append(names, rc.Column)
			}
			names = append(names, expressionNames(rc.Value.Expression)...)
		}
		for _, c := range q.Where {
			names = append(names, conditionNames(c)...)
		}
		for _, c := range q.OrderBy {
			if c.Result == 0 {
				names = append(names, c.Name)
			}
		}
		for _, n := range names {
			scoped = append(scoped, scopeName{name: n, inner: inner, outer: outer})
		}
	}
	return scoped, tables
}

// checkQuotedSubquery is [pair.checkQuoted] of a select, an update, or a delete s with scalar
// subqueries, of slice 15, whose names SQLite looks up in an order that differs between a select and
// a change, and around each subquery: if a name in double quotes is no column of the tables of its
// scope, as [scopeName.missing] says, the pinned build refuses the statement when it prepares it, for
// that name or for an error of the names before it, where mattn's SQLite may read the name as a
// string and run the statement, or give the error of a name after it, such as `no such table` of a
// subquery of an update or a delete, whose table SQLite finds where its walk over the WHERE reaches
// it. Each run of s4ql must then fail when the statement runs, since
// Prepare checks only the text, with an error of the names: `no such column` of a name that the
// tables of its scope do not have, `no such table`, `row value misused`, or `sub-select returns`.
// Which of them is the first is the engine's differential test's to check, against the pinned build.
// It reports whether s is such a statement, and gives what differs, or "".
func (p *pair) checkQuotedSubquery(src string, s stmt.Statement, got outcome, o runner) (string, bool) {
	p.tb.Helper()
	table, where := tableWhere(s)
	_, outer := p.columnsIn(o, table.Value)
	if outer == nil {
		return "", false
	}
	if u, ok := s.(*stmt.Update); ok {
		for _, a := range u.Set {
			name, status := stmttest.MissingName(outer, a.Value.Expression)
			switch status {
			case stmttest.NameMissing:
				return p.quoted(src, got, name)
			case stmttest.NameMisuse:
				// SQLite gives `misuse of aggregate function` in SET before WHERE or subqueries.
				return "", false
			}
			if stmttest.ColumnOf(outer, a.Column) < 0 {
				return "", false
			}
		}
	}
	names, tables := p.namesOf(s, o)
	if !slices.ContainsFunc(names, func(n scopeName) bool { return len(n.name.Raw) > 0 && n.name.Raw[0] == '"' && n.missing() }) {
		return "", false
	}
	var selCols []stmt.Name
	if sel, ok := s.(*stmt.Select); ok {
		selCols = sel.Columns
	}
	_, isSelect := s.(*stmt.Select)
	subs := subqueriesIn(s)
	quotedMissingIn := func(names []stmt.Name, inner []stmttest.TableColumn) bool {
		return slices.ContainsFunc(names, func(n stmt.Name) bool {
			return len(n.Raw) > 0 && n.Raw[0] == '"' && (scopeName{name: n, inner: inner, outer: outer}).missing()
		})
	}
	subqueryQuotedMissing := func(q stmt.Select, selectListOnly bool) bool {
		_, inner := p.columnsIn(o, q.Table.Value)
		if inner == nil {
			return false
		}
		listNames := slices.Clone(q.Columns)
		for _, rc := range q.Results {
			if rc.Column.Raw != "" {
				listNames = append(listNames, rc.Column)
			}
			listNames = append(listNames, expressionNames(rc.Value.Expression)...)
		}
		if quotedMissingIn(listNames, inner) {
			return true
		}
		if selectListOnly {
			return false
		}
		var rest []stmt.Name
		for _, c := range q.Where {
			rest = append(rest, conditionNames(c)...)
		}
		for _, c := range q.OrderBy {
			if c.Result == 0 {
				rest = append(rest, c.Name)
			}
		}
		return quotedMissingIn(rest, inner)
	}
	prefix := where
	for i, c := range where {
		if c.Value.Subquery == 0 {
			continue
		}
		q := subs[c.Value.Subquery-1]
		if !subqueryQuotedMissing(q, false) {
			continue
		}
		// SQLite resolves a subquery's select list on a pending error only for a SELECT without
		// LIMIT; otherwise a misused aggregate on the left of this condition stops resolution
		// before the subquery's quoted missing name is reached.
		if !c.ValueFirst && (!isSelect || q.Limited() || !subqueryQuotedMissing(q, true)) {
			prefix = where[:i+1]
		} else {
			prefix = where[:i]
		}
		break
	}
	if !isSelect || tables {
		if _, status := stmttest.MissingColumn(outer, &stmt.Select{Columns: selCols, Where: prefix}); status == stmttest.NameMisuse {
			return "", false
		}
	}
	for _, r := range got.runs() {
		ofNames := strings.HasPrefix(r.err, "1/1: no such table: ") || r.err == "1/1: row value misused" || strings.HasPrefix(r.err, "1/1: sub-select returns ")
		for _, n := range names {
			ofNames = ofNames || n.missing() && (r.err == "1/1: no such column: "+n.name.Value || r.err == fmt.Sprintf(`1/1: no such column: "%v" - should this be a string literal in single-quotes?`, n.name.Value))
		}
		if r.failed == "" || r.failed == "prepare" || !ofNames {
			return fmt.Sprintf("%q: s4ql gives %v, and the pinned build of SQLite refuses its names when it prepares the statement", src, got), true
		}
	}
	p.y.excused(excusedQuotedSubquery)
	return "", true
}

// subqueryRefusal is [pair.typeRefusal] of the select, the update, or the delete s of the text src
// with scalar subqueries, of slice 15, with the arguments args as SQLite binds them, on the tables of
// o, as the engine checks them, which its differential test pins against the pinned build. It is ""
// for a statement with a name that the tables of its scope do not have, as [scopeName.missing] says,
// whose error comes first, also for one in double quotes that mattn's SQLite reads as a string. For a
// statement that SQLite does not prepare on o, it is the refusal of a second subquery of * of more
// than one column of an update or a delete, whose error SQLite gives for the one that its plan codes
// first, and otherwise "". For one that SQLite prepares, it is one of [stmttest.CorrelatedRefusals]; then for an update the rule of its SET, but in a read-only
// transaction, which refuses the write first; then, condition by condition in the order of the text,
// the rule of the type of a value, and for a subquery the rule of its conditions on its table, of its
// argument of LIMIT, as [limitRefusal] gives it, and of the type of its column, which must be the
// type of the column that it is compared with, INT and INTEGER being one; and then for a select the
// rule of its LIMIT. Every refusal comes before s4ql computes a subquery, so none depends on the
// values of the subqueries, and an error of a subquery never comes before a refusal.
func (p *pair) subqueryRefusal(src string, s stmt.Statement, args []any, o runner) string {
	tb := p.tb
	tb.Helper()
	names, ok := p.namesOf(s, o)
	if !ok || slices.ContainsFunc(names, func(n scopeName) bool { return n.missing() }) {
		return ""
	}
	table, where := tableWhere(s)
	subs := subqueriesIn(s)
	ps, err := o.PrepareContext(tb.Context(), firstStatement(src))
	if err != nil {
		message := mattnText(tb, err)
		if _, isSelect := s.(*stmt.Select); isSelect || message != "1/1: row value misused" && !strings.HasPrefix(message, "1/1: sub-select returns ") {
			return ""
		}
		var wide []stmt.Term
		for _, c := range where {
			if q := c.Value.Subquery; q > 0 && c.Operator != stmt.OpExists && !subs[q-1].HasAggregate() && len(subs[q-1].GroupBy) == 0 {
				if _, columns := p.columnsIn(o, subs[q-1].Table.Value); subs[q-1].Columns == nil && subs[q-1].Results == nil && len(columns) > 1 {
					wide = append(wide, c.Value)
				}
			}
		}
		if len(wide) < 2 {
			return ""
		}
		return fmt.Sprintf("s4ql: not supported: second subquery of * of more than one column (at offset %v)", wide[1].Span.Start)
	}
	is.NotError(tb, ps.Close())
	name, columns := p.columnsIn(o, table.Value)
	if stmttest.HasExpression(s) {
		// The refusals of a statement with arithmetic come in the engine's own order: one of them, as
		// [pair.arithmeticRefusals] gives them.
		refusals := stmttest.ArithmeticRefusals(name, columns, s, args, p.tx != nil && p.tx.readOnly, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }, p.uniqueOn(o))
		if len(refusals) == 0 {
			return ""
		}
		return refusals[0]
	}
	if refusals := stmttest.CorrelatedRefusals(s, columns, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }); len(refusals) > 0 {
		return refusals[0]
	}
	if u, ok := s.(*stmt.Update); ok && (p.tx == nil || !p.tx.readOnly) {
		set := &stmt.Update{Table: u.Table, Set: u.Set}
		if rule := stmttest.UpdateRule(name, columns, set, args[:set.Parameters()]); rule != "" {
			return rule
		}
	}
	for _, c := range where {
		q := c.Value.Subquery
		if q == 0 {
			if rule := stmttest.WhereRule(name, columns, []stmt.Condition{c}, args); rule != "" {
				return rule
			}
			continue
		}
		sub := subs[q-1]
		innerName, inner := p.columnsIn(o, sub.Table.Value)
		if rule := stmttest.WhereRule(innerName, inner, sub.Where, args); rule != "" {
			return rule
		}
		if rule := limitArgument(sub.Limit.Parameter, args); rule != "" {
			return rule
		}
		if c.Operator == stmt.OpExists {
			continue
		}
		position := 0
		if sub.Columns != nil {
			position = stmttest.ColumnOf(inner, sub.Columns[0])
		}
		in, out := inner[position], columns[stmttest.ColumnOf(columns, c.Column)]
		if storageClass(in.Type) != storageClass(out.Type) {
			return fmt.Sprintf("s4ql: not supported: subquery %v, of the column %v.%v of type %v, compared with the column %v.%v of type %v", q, innerName, in.Name, in.Type, name, out.Name, out.Type)
		}
	}
	if sel, ok := s.(*stmt.Select); ok {
		if rule := limitRefusal(columns, sel, args); rule != "" {
			return rule
		}
	}
	return p.orderRefusal(s, o)
}

// orderRefusal of the select, the update, or the delete s, which SQLite prepares on o: s4ql's refusal
// of its first LIMIT whose ORDER BY does not hold the primary key of its table, as
// [stmttest.OrderRule] gives it, or "".
func (p *pair) orderRefusal(s stmt.Statement, o runner) string {
	return stmttest.OrderRule(s, func(name string) (string, []stmttest.TableColumn) { return p.columnsIn(o, name) }, p.uniqueOn(o))
}

// checkOrderAccepted the statement s of src, with the arguments of each run, which s4ql ran to the
// outcome got and SQLite on o to want: if a run succeeded on both sides, SQLite prepared s and s4ql
// took it, and s4ql's rule, as [pair.orderRefusal] gives it, must refuse none of its LIMITs, which
// depend on the text and the tables alone. [pair.checkRefused] checks the other side, a refusal that
// s4ql gives, and [pair.checkEvaluation] a run that computed a value. It gives what differs, or "".
func (p *pair) checkOrderAccepted(src string, s stmt.Statement, runs [][]any, got, want outcome, o runner) string {
	gotRuns, wantRuns := got.runs(), want.runs()
	both := false
	for i := range min(len(gotRuns), len(wantRuns)) {
		both = both || gotRuns[i].failed == "" && wantRuns[i].failed == ""
	}
	if !both {
		return ""
	}
	if rule := p.orderRefusal(s, o); rule != "" {
		return fmt.Sprintf("%q with the arguments %#v: s4ql and SQLite run it, and s4ql's rule refuses it with %q", src, runs, rule)
	}
	return ""
}

// storageClass of the declared type of a column of a STRICT table: the kind of its values, which is
// one for INT and INTEGER.
func storageClass(typ string) string {
	if typ == "INT" {
		return "INTEGER"
	}
	return typ
}

// limitRefusal of the select s of the table with the columns, in the order of the table, with the
// arguments args, each as SQLite binds it: the engine's "not supported" of the argument of its
// LIMIT, if that is a parameter whose argument is no integer from 0, which the engine gives after
// SQLite's errors of the names, also those of ORDER BY, or "". SQLite would convert a real or text
// that holds an integer, refuse the others with `datatype mismatch`, and read a negative integer as
// no limit.
func limitRefusal(columns []stmttest.TableColumn, s *stmt.Select, args []any) string {
	if s.Limit.Parameter == 0 || len(args) != s.Parameters() {
		return ""
	}
	if _, status := stmttest.MissingColumn(columns, s); status != stmttest.NameOK ||
		slices.ContainsFunc(s.OrderBy, func(c stmt.OrderColumn) bool { return stmttest.ColumnOf(columns, c.Name) < 0 }) {
		return ""
	}
	return limitArgument(s.Limit.Parameter, args)
}

// limitArgument is the engine's "not supported" of the argument of the parameter of the number
// parameter of a LIMIT, of a select or of a scalar subquery, among the arguments args of its
// statement, each as SQLite binds them, if it is no integer from 0, or "", also for a parameter of
// 0, a LIMIT without one.
func limitArgument(parameter int, args []any) string {
	if parameter == 0 {
		return ""
	}
	var which string
	switch v := args[parameter-1].(type) {
	case int64:
		if v >= 0 {
			return ""
		}
		which = "a negative integer"
	case nil:
		which = "NULL"
	case float64:
		which = "a real"
	case string:
		which = "text"
	case []byte:
		which = "a blob"
	default:
		return ""
	}
	return fmt.Sprintf("s4ql: not supported: argument %v, which is %v, for LIMIT, which takes an integer from 0", parameter, which)
}

// columnsIn of the table with the name, as SQLite compares names, in SQLite on o, in the order of
// the table, and the name of the table as the table stores it. They are nil and "" if SQLite has no
// such table there.
func (p *pair) columnsIn(o runner, name string) (string, []stmttest.TableColumn) {
	tb := p.tb
	tb.Helper()
	if strings.EqualFold(name, stmttest.SchemaTable) {
		// SQLite reports it with the columns that s4ql refuses, and without a key.
		return stmttest.SchemaTable, stmttest.SchemaColumns()
	}
	rows, err := o.QueryContext(tb.Context(), `select m.name, p.name, p.type, p.pk, p."notnull", coalesce(p.dflt_value, '') from sqlite_schema m, pragma_table_info(m.name) p where m.type = 'table' and m.name = ? collate nocase order by p.cid`, name)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	var table string
	var columns []stmttest.TableColumn
	for rows.Next() {
		var c stmttest.TableColumn
		var pk, notNull int
		// A column without DEFAULT has the dflt_value NULL, and the text of a literal is never empty.
		is.NotError(tb, rows.Scan(&table, &c.Name, &c.Type, &pk, &notNull, &c.Default))
		// The key of a table WITHOUT ROWID never takes NULL, also when SQLite reports it without NOT
		// NULL.
		c.PrimaryKey, c.Place = pk > 0, pk
		c.Nullable = !c.PrimaryKey && notNull == 0
		columns = append(columns, c)
	}
	is.NotError(tb, rows.Err())
	return table, columns
}

// indexesIn gives the indexes that a create index made on the table of the name on o, in the order in
// which they were created, each with the positions of its columns, or nil for a table that o does
// not have.
func (p *pair) indexesIn(o runner, table string) []stmttest.TableIndex {
	tb := p.tb
	tb.Helper()
	rows, err := o.QueryContext(tb.Context(), `select il.name, ii.cid from pragma_index_list(?) il, pragma_index_info(il.name) ii where il.origin = 'c' order by il.name, ii.seqno`, table)
	is.NotError(tb, err)
	defer func() { is.NotError(tb, rows.Close()) }()
	var indexes []stmttest.TableIndex
	for rows.Next() {
		var name string
		var position int
		is.NotError(tb, rows.Scan(&name, &position))
		if len(indexes) == 0 || indexes[len(indexes)-1].Name != name {
			indexes = append(indexes, stmttest.TableIndex{Name: name})
		}
		last := &indexes[len(indexes)-1]
		last.Columns = append(last.Columns, stmttest.IndexKeyColumn{Position: position})
	}
	is.NotError(tb, rows.Err())
	return indexes
}

// tableWhere gives the table and the WHERE of the select, the update, or the delete s.
func tableWhere(s stmt.Statement) (stmt.Name, []stmt.Condition) {
	switch s := s.(type) {
	case *stmt.Select:
		return s.Table, s.Where
	case *stmt.Update:
		return s.Table, s.Where
	case *stmt.Delete:
		return s.Table, s.Where
	}
	return stmt.Name{}, nil
}

// reachExists counts with count what the statement s of IF NOT EXISTS or IF EXISTS of slice 10 of
// the text src reaches, whose outcome of s4ql is got, on the tables and indexes that SQLite has on o
// before the call, by [stmttest.ExistsRule]: the kind of the statement, such as "drop table if
// exists", and, where the rule says that SQLite does nothing, "did nothing" and the rule's reason, and
// otherwise "did its work" for one that succeeded and the kind of the outcome, as kind gives it, for
// one that failed. Where the rule says that SQLite does nothing, s4ql must succeed. Only the first run
// counts, since a run after it meets what the first did, and nothing counts for a statement without
// the clause, or for runs with arguments, which s4ql refuses by its rule.
func (p *pair) reachExists(src string, s stmt.Statement, runs [][]any, got outcome, o runner, kind func(outcome) string, count func(string)) {
	tb := p.tb
	tb.Helper()
	var what string
	switch s := s.(type) {
	case *stmt.CreateTable:
		what = map[bool]string{true: "create table if not exists"}[s.IfNotExists]
	case *stmt.DropTable:
		what = map[bool]string{true: "drop table if exists"}[s.IfExists]
	case *stmt.CreateIndex:
		what = map[bool]string{true: "create index if not exists"}[s.IfNotExists]
	case *stmt.DropIndex:
		what = map[bool]string{true: "drop index if exists"}[s.IfExists]
	}
	outs := got.runs()
	if what == "" || len(outs) == 0 || slices.ContainsFunc(runs, func(args []any) bool { return len(args) > 0 }) {
		return
	}
	tables := map[string][]stmttest.TableColumn{}
	indexes := map[string]bool{}
	rows, err := o.QueryContext(tb.Context(), "select type, name from sqlite_schema where type = 'table' union all select 'index', l.name from sqlite_schema m, pragma_index_list(m.name) l where m.type = 'table'")
	is.NotError(tb, err)
	var names [][2]string
	for rows.Next() {
		var typ, name string
		is.NotError(tb, rows.Scan(&typ, &name))
		names = append(names, [2]string{typ, name})
	}
	is.NotError(tb, rows.Err())
	is.NotError(tb, rows.Close())
	for _, n := range names {
		fold := stmt.Name{Value: n[1]}.Fold()
		if n[0] == "index" {
			indexes[fold] = true
			continue
		}
		_, tables[fold] = p.columnsIn(o, n[1])
	}
	// A QueryRow of a statement that gives no rows ends with the error of its scan, which is no failure
	// of the statement.
	outcome := kind(outs[0])
	if outcome == "ok" || outcome == "no rows" {
		outcome = "did its work"
	}
	if rule := stmttest.ExistsRule(tables, indexes, s); rule != "" {
		if outcome != "did its work" {
			tb.Errorf("%q: s4ql gives %v, and the rule does nothing: %v", src, got, rule)
		}
		count(what + " did nothing: " + rule)
		return
	}
	count(what + " " + outcome)
}

// checkArguments of the outcome got of src, on o, with the arguments of each run, which is s4ql's
// error of another number of arguments than the statement has parameters: an error of s4ql's own,
// where SQLite binds NULL to a parameter without an argument and mattn refuses an argument too many
// itself. In each run, the number of arguments must differ from the parameters that SQLite counts, as
// [pair.sqliteParameters] counts them, the error must name both numbers, and come when the statement
// runs, since Prepare checks only the text. Where SQLite does not prepare the text, the count is that
// of [engine.Check].
func (p *pair) checkArguments(src string, runs [][]any, got outcome, o runner) string {
	if len(got.runs()) != len(runs) {
		return fmt.Sprintf("%q with %v runs: s4ql gives %v", src, len(runs), got)
	}
	parameters, known := p.sqliteParameters(src, o)
	for i, r := range got.runs() {
		n := len(runs[i])
		want := engine.Check(src, n)
		if known {
			want = nil
			if n != parameters {
				var names []string
				if s, _ := stmt.Check(src); s != nil {
					names = s.ParameterNames()
				}
				want = errors.New(stmttest.WrongCount(n, parameters, names))
			}
		}
		if want == nil || !strings.HasPrefix(want.Error(), wrongArguments) || r.err != want.Error() || r.failed == "prepare" || r.failed == "" {
			counted := fmt.Sprint("SQLite counts ", parameters, " parameters")
			if !known {
				counted = "SQLite does not prepare the text"
			}
			return fmt.Sprintf("%q: s4ql gives %v, where %v, for %v arguments, and the error of the wrong number is %v", src, got, counted, n, want)
		}
	}
	p.y.excused(excusedArguments)
	return ""
}

// startedTable reports whether s4ql's outcome got and SQLite's outcome want for the text src through
// the call c, with the arguments of each run, differ in the one way that the tests accept, which
// [stmttest.ExistsAfterStart] describes: SQLite gives that a table exists, and s4ql gives what SQLite
// gives for src on an empty database.
func (p *pair) startedTable(src string, c call, runs [][]any, got, want outcome) bool {
	tb := p.tb
	tb.Helper()
	w, ok := strings.CutPrefix(want.err, "1/1: ")
	if !ok || !stmttest.ExistsAfterStart(src, w) {
		return false
	}
	// The text is a syntax error, so it changes nothing on the empty database.
	return got.String() == run(tb, p.empty, c, firstStatement(src), runs, mattnText).String()
}

// knownGap of the pass after the parser, as [stmttest.KnownGap] gives it, that s4ql's outcome got and
// SQLite's outcome want fall in, or "".
func knownGap(src string, got, want outcome) string {
	m, ok := strings.CutPrefix(got.err, "1/1: ")
	w, wok := strings.CutPrefix(want.err, "1/1: ")
	if !ok || !wok || got.failed != want.failed {
		return ""
	}
	return stmttest.KnownGap(src, m, w)
}

// compareChanged reads back the table of src, if it holds an update or a delete, after the statement
// ran on s4ql's runner s and SQLite's o, with s4ql's outcome got, whose outcomes were compared, through
// a query of it on each, in the transaction where the statement ran, if it ran in one, and gives what
// differs, or "". A run that failed changed nothing, on either side, also one that s4ql failed with
// an evaluation error after it had changed rows, and that did not run in SQLite. It counts each such
// read under "reached: table read back after an update or a delete", and once more by a run that
// failed with an evaluation error, in a transaction or not.
func (p *pair) compareChanged(src string, got outcome, s, o runner) string {
	tb := p.tb
	tb.Helper()
	var table stmt.Name
	switch st, _ := stmt.Check(src); st := st.(type) {
	case *stmt.Update:
		table = st.Table
	case *stmt.Delete:
		table = st.Table
	default:
		return ""
	}
	if p.y != nil {
		p.y["reached: table read back after an update or a delete"]++
		if slices.ContainsFunc(got.runs(), evaluated) {
			// Every update and delete runs in the open transaction, if there is one, also beside it.
			p.y[map[bool]string{false: "reached: table read back after an evaluation error of an update or a delete, outside a transaction",
				true: "reached: table read back after an evaluation error of an update or a delete, in a transaction"}[p.tx != nil]]++
		}
	}
	q := "select * from " + stmttest.Quote(table.Value)
	held, want := run(tb, s, callQuery, q, nil, s4qlText), run(tb, o, callQuery, q, nil, mattnText)
	if held.full() != want.full() {
		return fmt.Sprintf("%q: after it, the table holds in s4ql\n%v\nand in SQLite\n%v", src, held.full(), want.full())
	}
	return ""
}

// compareTables of SQLite, and the tables that a text created, through a query of each on both
// sides, through the pool, so that a table that only s4ql has is found too. It gives what differs,
// or "".
func (p *pair) compareTables() string {
	p.tb.Helper()
	return p.compareIn(p.s4ql, p.sqlite)
}

// restart the instance of s4ql: close it, and open a new one on the same database, with an empty
// cache if empty and with the cache of the one before otherwise. A pinned connection is pinned again.
func (p *pair) restart(empty bool) {
	tb := p.tb
	tb.Helper()
	if p.tx != nil {
		tb.Fatal("a transaction is open")
	}
	if c, ok := p.s.(*sql.Conn); ok {
		is.NotError(tb, c.Close())
	}
	is.NotError(tb, p.s4ql.Close())
	if empty {
		p.cache = filepath.Join(tb.TempDir(), "cache")
	}
	p.s4ql = p.open()
	p.s = p.s4ql
	if p.pinned {
		// SQLite's connection is pinned again too, so that both counts of changes start at 0.
		if c, ok := p.o.(*sql.Conn); ok {
			is.NotError(tb, c.Close())
		}
		p.pin()
	}
}

// close the instance of s4ql, and fail the test if the close fails.
func (p *pair) close() {
	tb := p.tb
	tb.Helper()
	if p.tx != nil {
		tb.Fatal("a transaction is open")
	}
	if c, ok := p.s.(*sql.Conn); ok {
		is.NotError(tb, c.Close())
	}
	is.NotError(tb, p.s4ql.Close())
}

// step of a sequence: a text and the call that runs it.
type step struct {
	call call
	src  string
	// want is the outcome that both sides must give, as [outcome.String] writes it, with the rows of
	// a query in the order of their texts, whatever the order in which they come, or "" to compare
	// the two sides only. For a QueryRow of a query with several rows, it is [oneOf] the outcomes with
	// each of them.
	want string
}

// oneOf the outcomes, as the want of a [step] whose outcome depends on the order of the rows, which
// SQLite leaves unspecified: a QueryRow of a query with several rows gives whichever comes first.
func oneOf(outcomes ...string) string {
	return strings.Join(outcomes, "\n")
}

const (
	t1 = "create table t1 (v1 int primary key) strict, without rowid"
	// t3 is the table of the example of slice 5: three columns of three types, with the key first.
	t3 = "create table t3 (v1 int primary key, v2 text not null, v3 real not null) strict, without rowid"
	// t4 is the table of the sequences of slice 9, with a column for each index: text and an integer
	// that take NULL, and a real.
	t4 = "create table t4 (v1 int primary key, v2 text, v3 real not null, v4 int) strict, without rowid"
	// t5 is the table of the sequences of slice 14: a column of each type, NULL in all but the key and
	// v3, and a default on v3.
	t5 = "create table t5 (v1 int primary key, v2 text, v3 real not null default 0.5, v4 blob, v5 integer) strict, without rowid"
	// everySpecifier is a format of strftime with each of its specifiers.
	everySpecifier = "%d %e %f %F %G %g %H %k %I %l %j %J %m %M %p %P %R %s %S %T %u %w %U %V %W %Y %%"
)

// sequences written by hand, which cover every statement of slice 1, every error that an
// application can get from it, and each call.
var sequences = map[string][]step{
	// A DEFAULT that is an expression: an insert that leaves its column out computes it, in an order
	// of its own, which [pair.checkDefault] judges.
	// The keys hold when each statement ends, and the count of changes and the rows of RETURNING are of the
	// statement's own rows, without those that the actions of a delete change.
	"foreign keys": {
		{callExec, "create table p (k int primary key, u int unique) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "create table c (k int primary key, p int references p (k) on delete cascade, u int references p (u) on delete set null) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into c values (1, 1, null)", "exec: exec failed with 19/787: FOREIGN KEY constraint failed"},
		{callExec, "insert into p values (1, 10), (2, 20), (3, 30)", "exec: 3 affected, last insert id 0"},
		{callExec, "insert into c values (1, 1, 10), (2, 1, 20), (3, 2, 20), (4, null, 10)", "exec: 4 affected, last insert id 0"},
		{callExec, "update c set u = 11", "exec: exec failed with 19/787: FOREIGN KEY constraint failed"},
		{callPrepareExec, "update p set u = 11 where k = 1", "prepare, exec: exec failed with 19/787: FOREIGN KEY constraint failed"},
		{callQuery, "delete from p where k = 1 returning k", `query: columns "k" of types "INT", rows ["int64:1"]`},
		{callExec, "delete from p where k = 2", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from c", `query: columns "k,p,u" of types "INT,INT,INT", rows ["int64:4" "<nil>:<nil>" "<nil>:<nil>"]`},
		{callBegin, "", ""},
		{callExec, "delete from p", "exec: 1 affected, last insert id 0"},
		{callRollback, "", ""},
		{callExec, "alter table c add column v int references p (k)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into c values (5, 3, null, 4)", "exec: exec failed with 19/787: FOREIGN KEY constraint failed"},
	},
	// The cascades of an update change no count and no row of RETURNING either.
	"foreign keys that cascade an update": {
		{callExec, "create table p (k int primary key, u int unique) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "create table c (p int references p (k) on update cascade, k int, u int references p (u) on update cascade on delete set null, primary key (p, k)) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into p values (1, 10), (2, 20), (3, 30)", "exec: 3 affected, last insert id 0"},
		{callExec, "insert into c values (1, 1, 10), (1, 2, 20), (2, 1, 20)", "exec: 3 affected, last insert id 0"},
		{callExec, "update p set k = k + 10, u = u + 1 where k < 3", "exec: 2 affected, last insert id 0"},
		{callQuery, "select * from c", `query: columns "p,k,u" of types "INT,INT,INT", rows ["int64:11" "int64:1" "int64:11"] ["int64:11" "int64:2" "int64:21"] ["int64:12" "int64:1" "int64:21"]`},
		{callQuery, "update p set k = 9 where k = 11 returning k, u", `query: columns "k,u" of types "INT,INT", rows ["int64:9" "int64:11"]`},
		{callPrepareExec, "update p set k = null where k = 9", "prepare, exec: exec failed with 19/1299: NOT NULL constraint failed: p.k"},
		{callExec, "update p set u = null", "exec: 3 affected, last insert id 0"},
		{callExec, "insert into p values (4, 1), (9, 2) on conflict (k) do update set u = excluded.u", "exec: 2 affected, last insert id 0"},
		{callExec, "insert into p values (7, 2) on conflict (u) do update set k = 6", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from c", `query: columns "p,k,u" of types "INT,INT,INT", rows ["int64:12" "int64:1" "<nil>:<nil>"] ["int64:6" "int64:1" "<nil>:<nil>"] ["int64:6" "int64:2" "<nil>:<nil>"]`},
		{callBegin, "", ""},
		{callExec, "update p set k = k + 20", "exec: 4 affected, last insert id 0"},
		{callRollback, "", ""},
		{callQuery, "select p from c where k = 2", `query: columns "p" of types "INT", rows ["int64:6"]`},
	},
	"a default that is an expression": {
		{callExec, "create table d3 (k int primary key, s text default ('a' || lower('B')), n int not null, c text) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into d3 (k, n) values (1, 1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "insert into d3 (k, n) values (2, 2) returning *", `query: columns "k,s,n,c" of types "INT,TEXT,INT,TEXT", rows ["int64:2" "string:ab" "int64:2" "<nil>:<nil>"]`},
		{callPrepareExec, "insert into d3 (k, n, s) values (3, 3, null)", "prepare, exec: 1 affected, last insert id 0"},
		{callExec, "insert into d3 (k, n) values (1, 5) on conflict (k) do update set c = excluded.s", "exec: 1 affected, last insert id 0"},
		// A value of another type is refused before the default is computed, and so before NOT NULL.
		{callExec, "insert into d3 (k, n, c) values (4, null, 3)", "exec: exec failed with s4ql: not supported: an integer literal for the column d3.c of type TEXT"},
		{callExec, "insert into d3 (k, n, c) values (4, null, 3) on conflict (k) do nothing", "exec: exec failed with s4ql: not supported: an integer literal for the column d3.c of type TEXT"},
		{callExec, "insert into d3 (k, n) values (4, null)", "exec: exec failed with 19/1299: NOT NULL constraint failed: d3.n"},
		// An upsert with DO UPDATE has its refusals in the order of an upsert.
		{callExec, "insert into d3 (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 'x'", "exec: exec failed with s4ql: not supported: a string literal for the column d3.n of type INT"},
		{callQuery, "select * from d3 order by k", `query: columns "k,s,n,c" of types "INT,TEXT,INT,TEXT", rows ["int64:1" "string:ab" "int64:1" "string:ab"] ["int64:2" "string:ab" "int64:2" "<nil>:<nil>"] ["int64:3" "<nil>:<nil>" "int64:3" "<nil>:<nil>"]`},
		// A default that fails when it is computed: the first in the order of the table, before NOT NULL,
		// the key, and the parts of DO UPDATE. SQLite keeps the comment of the second with its text.
		{callExec, "create table o3 (k int primary key, a int default (9223372036854775807 + 1), z int not null default (1 / (2 - 2) -- c\n), n int not null) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into o3 (k, n) values (1, 1)", "exec: exec failed with s4ql: integer overflow in + in the DEFAULT of the column o3.a"},
		{callPrepareExec, "insert into o3 (k, n, a) values (1, null, 2)", "prepare, exec: exec failed with s4ql: division by zero in / in the DEFAULT of the column o3.z"},
		{callQuery, "insert into o3 (k, n) values (1, 1) on conflict (k) do update set n = 1 / (3 - 3) returning *", "query: query failed with s4ql: integer overflow in + in the DEFAULT of the column o3.a"},
		{callExec, "insert into o3 (k, n) values (1, 'x')", "exec: exec failed with s4ql: not supported: a string literal for the column o3.n of type INT"},
		{callExec, "insert into o3 (k, a, z, n) values (1, 2, 3, 4)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from o3", `query: columns "k,a,z,n" of types "INT,INT,INT,INT", rows ["int64:1" "int64:2" "int64:3" "int64:4"]`},
		// A default that is not constant, which SQLite refuses when it prepares the statement.
		{callExec, "create table x3 (k int primary key, v int default (k)) strict, without rowid", "exec: exec failed with 1/1: default value of column [v] is not constant"},
	},
	// A DEFAULT that calls strftime and randomblob, as goqite declares its tables: both sides compute it
	// for each row, with the time of the clock of the pair and the bytes of the stream of the pair, which
	// are a pure function of their length, so that two ids of goqite are equal and the second insert
	// that computes one fails with UNIQUE. A format that gives NULL fails NOT NULL, and a length below 1
	// fails by s4ql's rule, which [pair.checkDefault] judges.
	"a default that calls strftime and randomblob": {
		{callExec, "create table q (id text primary key default ('m_' || lower(hex(randomblob(16)))), created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), " +
			"b blob default (randomblob(4)), n text default (strftime('%Q'))) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into q (b) values (null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into q (b) values (x'00')", "exec: exec failed with 19/1555: UNIQUE constraint failed: q.id"},
		{callQuery, "insert into q (id) values ('x') returning *", ""},
		{callPrepareExec, "insert into q (id, created) values ('y', null)", "prepare, exec: exec failed with 19/1299: NOT NULL constraint failed: q.created"},
		{callQuery, "insert into q (id) values ('x') on conflict (id) do update set created = excluded.created, b = excluded.b, n = excluded.n returning *", ""},
		{callExecArgument, "insert into q (id) values (?) on conflict (id) do nothing", ""},
		{callBegin, "", "begin"},
		{callExec, "insert into q (id) values ('z')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select id, created, hex(b), n from q order by id", ""},
		{callCommit, "", "commit"},
		{callExec, "create table r (k int primary key, v text not null default (strftime('%Q')), w blob default (randomblob(1 - 2))) strict, without rowid", ""},
		{callExec, "insert into r (k, w) values (1, x'00')", "exec: exec failed with 19/1299: NOT NULL constraint failed: r.v"},
		{callExec, "insert into r (k, v) values (1, 'v')", "exec: exec failed with s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column r.w"},
		{callExec, "insert into r (k, v, w) values (1, 'v', x'01')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from q order by id", ""},
		{callExec, "create table x (k int primary key, v text default (strftime('%Y', 'now', 'utc'))) strict, without rowid", "exec: exec failed with s4ql: not supported: modifier of a date and time function (at offset 73)"},
		{callExec, "create table x (k int primary key, v text default current_timestamp, d text default (date()), u int default (unixepoch() - 1), j real default (julianday('now'))) strict, without rowid", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into x (k) values (1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from x", ""},
		{callExec, "create table x (k int primary key, v int default (random())) strict, without rowid", "exec: exec failed with s4ql: not supported: random other than randomblob (at offset 50)"},
	},
	// strftime of 'now', which both sides compute at the time of the clock of the pair, in every place
	// of a statement, and the forms of date and time that s4ql refuses, which are compared as any
	// other refusal.
	"strftime of the time of the statement": {
		{callExec, "create table t4 (k int primary key, s text, at text not null default '') strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 (k, s) values (1, '%Y')", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 (k, s) values (2, '" + everySpecifier + "')", "exec: 1 affected, last insert id 0"},
		{callExec, "update t4 set at = strftime('%Y-%m-%dT%H:%M:%fZ')", "exec: 2 affected, last insert id 0"},
		{callQuery, "select k, strftime(s), strftime('%Y-%m-%dT%H:%M:%fZ', 'now') as now from t4", ""},
		{callQuery, "select strftime('" + everySpecifier + "') as now", ""},
		{callQueryRow, "select strftime('" + everySpecifier + "', 'NOW') as now", ""},
		{callQueryRow, "select k from t4 where k = 1 and at >= strftime('%Y-%m-%dT%H:%M:%fZ')", ""},
		{callPrepareQuery, "select strftime('%f') as f, lower(strftime('%p'))", ""},
		{callPrepareExecRuns, "select strftime('%f') as f, 9223372036854775806 + ? as n", ""},
		{callQueryArgument, "select strftime(?)", "query with an argument: query failed with s4ql: not supported: argument 1 in a call of strftime, which is an integer (at offset 16)"},
		{callExecArgument, "update t4 set at = strftime(?)", "exec with an argument: exec failed with s4ql: not supported: argument 1 in a call of strftime, which is an integer (at offset 28)"},
		{callExec, "update t4 set at = strftime('%Y-%m-%dT%H:%M:%fZ'), s = strftime(s) where k = 2 and at <> strftime('%Y-%m-%dT%H:%M:%fZ')", ""},
		{callExec, "insert into t4 (k, s) values (1, 'x') on conflict (k) do update set at = strftime('%H:%M:%f') where at <> strftime('%H:%M:%f')", ""},
		{callQuery, "select k, at from t4 where at = (select at from t4 where k = 1 and at = strftime('%H:%M:%f'))", ""},
		{callQuery, "select k from t4 where exists (select k from t4 where at = strftime('%H:%M:%f'))", ""},
		{callExec, "delete from t4 where k = 1 and at <> strftime('%H:%M:%f')", ""},
		{callExec, "insert into t4 (k, s) values (1, '%Y') on conflict (k) do nothing", ""},
		{callQuery, "select strftime('%Y', ' now ')", "query: query failed with s4ql: not supported: time value other than 'now' (at offset 22)"},
		{callQuery, "select k from t4 where s <> strftime('%Y', 'now ')", "query: query failed with s4ql: not supported: time value other than 'now' (at offset 43)"},
		{callQuery, "select strftime('%Y', 'now', 'utc')", "query: query failed with s4ql: not supported: modifier of a date and time function (at offset 29)"},
		{callQuery, "select julianday('now'), unixepoch(), current_timestamp, current_date || 'T' || current_time as at, datetime(), date(), time()", ""},
		{callQuery, "select k from t4 where at < current_timestamp and k in (1, unixepoch())", ""},
		{callQuery, "select date('2026-12-23')", "query: query failed with s4ql: not supported: time value other than 'now' (at offset 12)"},
		{callQuery, "select strftime(k) from t4", "query: query failed with s4ql: not supported: column of type INT in a call of strftime (at offset 16)"},
		{callQuery, "select strftime('%Y') from nosuch", "query: query failed with 1/1: no such table: nosuch"},
		{callBegin, "", "begin"},
		{callExec, "update t4 set at = strftime('%s') where k = 1", "exec: 1 affected, last insert id 0"},
		{callQuery, "select strftime(s) from t4", ""},
		{callBeside, "select strftime(at) from t4", ""},
		{callQueryOpen, "select k, strftime('%f') as f from t4", ""},
		{callExec, "update t4 set at = strftime('%f') where k = 2", ""},
		{callCommit, "", "commit"},
		{callExec, "update t4 set s = '%d'; select strftime(s) from t4", ""},
		{callQuery, "select k, s from t4", `query: columns "k,s" of types "INT,TEXT", rows ["int64:1" "string:%d"] ["int64:2" "string:%d"]`},
	},
	// randomblob, whose bytes both sides take from one stream, a pure function of the length of the
	// blob, in every place of a statement, the lengths of NULL and below 1, which s4ql fails where
	// SQLite gives one byte, and the forms that s4ql refuses.
	"randomblob": {
		{callExec, "create table t5 (k int primary key, n int, b blob, h text not null default '') strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "create index t5_b on t5 (b)", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t5 (k, n) values (1, 4)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t5 (k, n) values (2, null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t5 (k, n) values (3, 16)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select randomblob(16) as b, 'm_' || lower(hex(randomblob(16))) as id", ""},
		{callExec, "update t5 set b = randomblob(n), h = 'm_' || lower(hex(randomblob(16))) where n is not null", "exec: 2 affected, last insert id 0"},
		{callQuery, "select k, hex(b) from t5 where b = randomblob(n)", ""},
		{callQueryRow, "select k from t5 where k = 1 and b = randomblob(4)", `query row: row ["int64:1"]`},
		{callQueryArgument, "select hex(randomblob(?)) as x", ""},
		{callPrepareQuery, "select hex(randomblob(k)) as x, k from t5 order by x desc", ""},
		{callPrepareExecRuns, "update t5 set b = randomblob(? + 1) where k = 1", ""},
		{callExecArgument, "update t5 set b = randomblob(?) where k = 3", "exec with an argument: 1 affected, last insert id 0"},
		{callExec, "insert into t5 (k, n) values (1, 0) on conflict (k) do update set b = randomblob(excluded.n + 2) where b <> randomblob(4)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select k from t5 where k = (select k from t5 where b = randomblob(2))", `query: columns "k" of types "INT", rows ["int64:1"]`},
		{callQuery, "select k from t5 where exists (select k from t5 where b = randomblob(1))", ""},
		{callQuery, "select k, randomblob(n) from t5 order by k", ""},
		{callExec, "update t5 set b = randomblob(n - 4)", ""},
		{callQuery, "select randomblob(0)", "query: query failed with s4ql: not supported: length of randomblob below 1 (at offset 18)"},
		{callQuery, "select random()", "query: query failed with s4ql: not supported: random other than randomblob (at offset 7)"},
		{callQuery, "select randomblob(2.5)", "query: query failed with s4ql: not supported: real as the length of randomblob (at offset 18)"},
		{callQuery, "select randomblob(h) from t5", "query: query failed with s4ql: not supported: column of type TEXT as the length of randomblob (at offset 18)"},
		{callExec, "insert into t5 (k, b) values (4, randomblob(4))", "exec: 1 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "update t5 set b = randomblob(8) where k = 2", "exec: 1 affected, last insert id 0"},
		{callBeside, "select hex(b) from t5", ""},
		{callQueryOpen, "select k, randomblob(4) as r from t5", ""},
		{callExec, "delete from t5 where b = randomblob(8)", ""},
		{callCommit, "", "commit"},
		{callQuery, "select k, hex(b), h from t5", ""},
	},
	// Expressions and aliases in the select list, which [pair.checkListed] judges.
	"the select list": {
		{callExec, "create table t3 (k int primary key, n int, s text) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t3 values (1, 10, 'Ab')", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t3 values (2, null, null)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select k, n + 1 as m, lower(s), * from t3 order by m desc, k", `query: columns "k,m,lower(s),k,n,s" of types "INT,,,INT,INT,TEXT", rows ["int64:1" "int64:11" "string:ab" "int64:1" "int64:10" "string:Ab"] ["int64:2" "<nil>:<nil>" "<nil>:<nil>" "int64:2" "<nil>:<nil>" "<nil>:<nil>"]`},
		{callPrepareQuery, "select 'x' || s as x, k from t3 where k = 1", `prepare, query: columns "x,k" of types ",INT", rows ["string:xAb" "int64:1"]`},
		{callQueryRow, "select 1, k as key from t3 order by key limit 1", `query row: row ["int64:1" "int64:1"]`},
		{callQuery, "select k, 6 / (k - 2) from t3 order by k", `query: rows failed with s4ql: division by zero in / (at offset 10)`},
		{callQuery, "select n + 1 as m from t3 where m > 1", `query: query failed with s4ql: not supported: alias in WHERE (at offset 32)`},
		{callExec, "select k + 1 from t3", `exec: 1 affected, last insert id 0`},
		// A scalar subquery whose WHERE fails at a row, before any row of the select, where SQLite gives
		// NULL for the division and so no row of the subquery.
		{callQuery, "select k + 1 as m from t3 where n = (select n from t3 where 10 / (k - 1) = 1)", `query: query failed with s4ql: division by zero in / (at offset 60)`},
	},
	// A write with EXISTS that fails with SQLite's NOT NULL error runs in SQLite too, so that the count
	// of changes after it, which the create index gives, is 0 on both sides, and not the insert's.
	"a write with EXISTS that fails on NOT NULL": {
		{callExec, "create table t4 (k int primary key, n int not null) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 values (1, 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "update t4 set n = null where exists (select * from t4)", "exec: exec failed with 19/1299: NOT NULL constraint failed: t4.n"},
		{callExec, "create index i4 on t4 (n)", "exec: 0 affected, last insert id 0"},
	},
	// A select without FROM, which [pair.checkListed] judges, outside a transaction and in both
	// kinds.
	"a select without FROM": {
		{callQuery, "select 1", `query: columns "1" of types "", rows ["int64:1"]`},
		{callQueryRow, "select 'test' as value", `query row: row ["string:test"]`},
		{callPrepareQuery, "select 1 + 1 as n, lower('AB'), null, x'00', 1.5", `prepare, query: columns "n,lower('AB'),null,x'00',1.5" of types ",,,,", rows ["int64:2" "string:ab" "<nil>:<nil>" "[]uint8:[0]" "float64:1.5"]`},
		{callQueryArgument, "select ? + 1 as n", `query with an argument: columns "n" of types "", rows ["int64:2"]`},
		{callExec, "select 1", `exec: 0 affected, last insert id 0`},
		{callExecArgument, "select ? / 0.5", `exec with an argument: 0 affected, last insert id 0`},
		{callQuery, "select 1 / (1 - 1)", `query: rows failed with s4ql: division by zero in / (at offset 7)`},
		{callQuery, "select *", `query: query failed with 1/1: no tables specified`},
		{callQuery, "select k", `query: query failed with 1/1: no such column: k`},
		{callQuery, `select 1, "k" || 'a'`, `query: query failed with 1/1: no such column: "k" - should this be a string literal in single-quotes?`},
		{callQuery, `select "k", "j"`, `query: query failed with 1/1: no such column: "k" - should this be a string literal in single-quotes?`},
		{callQueryRow, "select 6 * 7", `query row: row ["int64:42"]`},
		{callPrepareQuery, "select *", `prepare, query: query failed with 1/1: no tables specified`},
		{callPrepareExec, "select '' || a", `prepare, exec: exec failed with 1/1: no such column: a`},
		{callQuery, "select 1 where 1", `query: query failed with s4ql: not supported: WHERE without FROM (at offset 9)`},
		{callBegin, "", `begin`},
		{callQuery, "select 1 as n", `query: columns "n" of types "", rows ["int64:1"]`},
		{callStmtQuery, "select 2 as n", `prepare outside, query in the transaction: columns "n" of types "", rows ["int64:2"]`},
		{callCommit, "", `commit`},
		{callBeginReadOnly, "", `begin read-only`},
		{callQueryRow, "select 3 as n", `query row: row ["int64:3"]`},
		{callBeside, "select 4 as n", `query beside the transaction: columns "n" of types "", rows ["int64:4"]`},
		{callRollback, "", `rollback`},
	},
	// A column that only a table without rows takes, on a table that the same text drops and creates
	// again, in a transaction that began when the table had a row, and on one that the text empties.
	"a column on a table that the text makes again": {
		{callExec, "create table t3 (k int primary key) strict, without rowid", ""},
		{callExec, "insert into t3 values (1)", ""},
		{callBegin, "", ""},
		{callExec, "drop table t3; create table t3 (k int primary key) strict, without rowid; alter table t3 add c int not null", `exec: 1 affected, last insert id 0`},
		{callRollback, "", `rollback`},
		{callBegin, "", ""},
		{callExec, "delete from t3; alter table t3 add c int not null", ""},
		{callRollback, "", `rollback`},
		{callBegin, "", ""},
		{callQueryRow, "drop table t3", ""},
		{callExec, "create table t3 (k int primary key) strict, without rowid; alter table t3 add c int not null", ""},
		{callRollback, "", `rollback`},
	},
	// A comparison, a test for NULL, and EXISTS as result columns, and EXISTS as a condition of a
	// select, an update, and a delete: SQLite's 1, 0, and NULL, read once before the first row, in the
	// transaction, also by a prepared statement run several times.
	"comparisons and EXISTS as values": {
		{callExec, "create table migrations (version text primary key) strict, without rowid", `exec: 0 affected, last insert id 0`},
		{callQueryRow, "select exists (select * from migrations)", `query row: row ["int64:0"]`},
		{callExec, "insert into migrations values ('1')", `exec: 1 affected, last insert id 0`},
		{callQueryRow, "select exists (select * from migrations)", `query row: row ["int64:1"]`},
		{callExec, "create table t3 (k int primary key, n int, s text) strict, without rowid", `exec: 1 affected, last insert id 0`},
		{callExec, "insert into t3 values (1, 10, 'a')", `exec: 1 affected, last insert id 0`},
		{callExec, "insert into t3 values (2, null, null)", `exec: 1 affected, last insert id 0`},
		{callQuery, "select k, n = 10, n < 5, s is null, s is not null as filled, exists (select * from migrations where version > '1') as e from t3", `query: columns "k,n = 10,n < 5,s is null,filled,e" of types "INT,,,,,", rows ["int64:1" "int64:1" "int64:0" "int64:0" "int64:1" "int64:0"] ["int64:2" "<nil>:<nil>" "<nil>:<nil>" "int64:1" "int64:0" "int64:0"]`},
		{callQueryArgument, "select k from t3 where exists (select * from t3 where n > ?) and k < 3", `query with an argument: columns "k" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callPrepareExecRuns, "update t3 set n = n + 1 where exists (select * from t3 where k = ?)", `prepare, exec several times: 2 affected, last insert id 0; then: 2 affected, last insert id 0; then: 2 affected, last insert id 0`},
		{callPrepareQuery, "select 1 = 1, null is null, 2 >= 1, exists (select k from t3 where n / (n - n) > 1)", `prepare, query: query failed with s4ql: division by zero in / (at offset 67)`},
		{callExec, "delete from t3 where k = 2 and exists (select * from t3 where n is null)", `exec: 1 affected, last insert id 0`},
		{callQuery, "select n = 'a' from t3", `query: query failed with s4ql: not supported: an integer compared with text (at offset 7)`},
		{callQuery, "select exists (select * from nosuch)", `query: query failed with 1/1: no such table: nosuch`},
		{callQuery, "select k from t3 where exists (select nope from t3)", `query: query failed with 1/1: no such column: nope`},
		{callQuery, "select not exists (select * from t3)", `query: query failed with s4ql: not supported: NOT operator (at offset 7)`},
		{callBegin, "", `begin`},
		{callExec, "delete from migrations", `exec: 1 affected, last insert id 0`},
		{callQueryRow, "select exists (select * from migrations)", `query row: row ["int64:0"]`},
		{callBeside, "select exists (select * from migrations)", `query beside the transaction: columns "exists (select * from migrations)" of types "", rows ["int64:0"]`},
		{callRollback, "", `rollback`},
		{callQueryRow, "select exists (select * from migrations)", `query row: row ["int64:1"]`},
	},
	// Arithmetic, and a column compared with and set from a column: what s4ql computes is SQLite's,
	// its refusals of types are those of its rules, and an evaluation error, which changes nothing, is
	// justified by SQLite's own result of the operator, also in one run of a prepared statement run
	// several times.
	"arithmetic, and a column compared with a column": {
		{callExec, "create table t2 (v2 int primary key, s2 text, i2 int, r2 real) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t2 values (1, 'a', 1, 0.5)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t2 values (2, 'b', null, 1e308)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t2 values (3, 'c', 9223372036854775807, -2.5)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t2 where v2 = s2", "query: query failed with s4ql: not supported: the column t2.s2 of type TEXT compared with the column t2.v2 of type INT"},
		{callQueryRow, "select v2 from t2 where v2 = i2", `query row: row ["int64:1"]`},
		{callPrepareQuery, "select v2 from t2 where v2 + 1 = 2", `prepare, query: columns "v2" of types "INT", rows ["int64:1"]`},
		{callQuery, "select v2 from t2 where v2 / (v2 - v2) = 1", "query: rows failed with s4ql: division by zero in / (at offset 24)"},
		{callQuery, "select v2 from t2 where v2 = (select v2 from t2 where i2 * 2 = 2)",
			// The subquery reads up to its first row, in the direction that the engine draws, and the
			// row of the largest integer fails before the row of 1 where it comes first.
			oneOf(`query: columns "v2" of types "INT", rows ["int64:1"]`, "query: query failed with s4ql: integer overflow in * (at offset 54)")},
		{callQuery, "select v2 from t2 where s2 + 1 = 2", "query: query failed with s4ql: not supported: column of type TEXT in arithmetic (at offset 24)"},
		{callExec, "update t2 set i2 = i2 + 1", "exec: exec failed with s4ql: integer overflow in + (at offset 19)"},
		{callExec, "update t2 set r2 = r2 * 10", "exec: exec failed with s4ql: real result that is not finite in * (at offset 19)"},
		{callExec, "update t2 set i2 = s2", "exec: exec failed with s4ql: not supported: the column t2.s2 of type TEXT for the column t2.i2 of type INT"},
		{callExec, "update t2 set r2 = i2", "exec: exec failed with s4ql: not supported: the column t2.i2 of type INT for the column t2.r2 of type REAL"},
		// In a transaction, an update or a delete that fails with an evaluation error after it changed
		// a row, in the direction that the engine draws, changes nothing either, and the transaction
		// stays open: the table is read back after each.
		{callBegin, "", "begin"},
		{callExec, "update t2 set i2 = i2 + 1", "exec: exec failed with s4ql: integer overflow in + (at offset 19)"},
		{callExec, "update t2 set r2 = r2 * 10", "exec: exec failed with s4ql: real result that is not finite in * (at offset 19)"},
		{callExec, "delete from t2 where 10 / (v2 - 3) < 0", "exec: exec failed with s4ql: division by zero in / (at offset 21)"},
		{callQuery, "select * from t2", `query: columns "v2,s2,i2,r2" of types "INT,TEXT,INT,REAL", rows ["int64:1" "string:a" "int64:1" "float64:0.5"] ["int64:2" "string:b" "<nil>:<nil>" "float64:1e+308"] ["int64:3" "string:c" "int64:9223372036854775807" "float64:-2.5"]`},
		{callCommit, "", "commit"},
		{callExec, "update t2 set i2 = v2 * 2, v2 = v2 + 10 where v2 < 3", "exec: 2 affected, last insert id 0"},
		{callPrepareExecRuns, "update t2 set i2 = i2 + 4611686018427387904 * ? where v2 = 11", "prepare, exec several times: 1 affected, last insert id 0; then: exec failed with s4ql: integer overflow in * (at offset 24); then: exec failed with s4ql: integer overflow in + (at offset 19)"},
		{callExec, "delete from t2 where -i2 < -100", "exec: 2 affected, last insert id 0"},
		{callQuery, "select * from t2", `query: columns "v2,s2,i2,r2" of types "INT,TEXT,INT,REAL", rows ["int64:12" "string:b" "int64:4" "float64:1e+308"]`},
		{callExec, "drop table t2", "exec: 2 affected, last insert id 0"},
	},
	// Text in expressions: what s4ql computes is SQLite's, and its refusals of types are those of its
	// rules, also for a statement that is prepared and then run.
	"text in expressions": {
		{callExec, "create table t3 (v3 text primary key, w3 text, b3 blob, n3 int) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t3 values ('m_00ff', 'A', x'00ff', 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t3 values ('b', 'Bc', x'', 2)", "exec: 1 affected, last insert id 0"},
		{callPrepareExec, "update t3 set w3 = 'a' where lower(w3) = 'a'", "prepare, exec: 1 affected, last insert id 0"},
		{callPrepareQuery, "select v3 from t3 where v3 = 'm_' || lower(hex(b3))", `prepare, query: columns "v3" of types "TEXT", rows ["string:m_00ff"]`},
		{callQueryRow, "select v3 from t3 where lower(w3) || v3 = 'bcb'", `query row: row ["string:b"]`},
		{callQuery, "select v3 from t3 where hex(b3) = ''", `query: columns "v3" of types "TEXT", rows ["string:b"]`},
		{callExecArgument, "update t3 set w3 = lower(w3) || 'x' where n3 = ?", "exec with an argument: 1 affected, last insert id 0"},
		{callQuery, "select v3 from t3 where n3 = lower(w3)", "query: query failed with s4ql: not supported: an expression of type text compared with the column t3.n3 of type INT"},
		{callExec, "update t3 set w3 = n3 || 'a'", "exec: exec failed with s4ql: not supported: column of type INT in a concatenation (at offset 19)"},
		{callPrepareExec, "update t3 set b3 = hex(b3)", "prepare, exec: exec failed with s4ql: not supported: an expression of type text for the column t3.b3 of type BLOB"},
		{callBegin, "", "begin"},
		{callExec, "update t3 set v3 = 'm_' || lower(hex(b3)) || v3 returning v3", ""},
		{callQuery, "select * from t3 where lower(w3) = 'ax'", ""},
		{callRollback, "", "rollback"},
		{callQuery, "select * from t3", ""},
		// SQLite walks on after a missing name inside a call, and a later one replaces it.
		{callExec, `update t3 set w3 = lower("nosuch") || "nosuch2"`, ""},
		{callExec, `update t3 set w3 = lower(nosuch) || "nosuch2"`, ""},
		{callExec, `update t3 set w3 = lower("nosuch") || w3`, ""},
		{callExec, "drop table t3", "exec: 2 affected, last insert id 0"},
	},
	"the example of slice 1": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows `},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"]`},
		{callExec, "drop table t1", "exec: 1 affected, last insert id 0"},
	},
	"several rows, through each call": {
		{callPrepareExec, t1, "prepare, exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (3)", "exec: 1 affected, last insert id 0"},
		{callPrepareExec, "insert into t1 (v1) values (-9223372036854775808)", "prepare, exec: 1 affected, last insert id 0"},
		{callQuery, "insert into t1 (v1) values (9223372036854775807)", "query"},
		{callQueryRow, "insert into t1 (v1) values (0)", "query row: scan failed with no rows"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:-9223372036854775808"] ["int64:0"] ["int64:3"] ["int64:9223372036854775807"]`},
		{callPrepareQuery, "select * from t1", `prepare, query: columns "v1" of types "INT", rows ["int64:-9223372036854775808"] ["int64:0"] ["int64:3"] ["int64:9223372036854775807"]`},
		{callQueryRow, "select * from t1", oneOf(`query row: row ["int64:-9223372036854775808"]`, `query row: row ["int64:0"]`, `query row: row ["int64:3"]`, `query row: row ["int64:9223372036854775807"]`)},
		{callExec, "select * from t1", "exec: 1 affected, last insert id 0"},
		{callPrepareQuery, "drop table t1", "prepare, query"},
		{callQueryRow, "select * from t1", "query row: scan failed with 1/1: no such table: t1"},
	},
	"the count of changes, which a statement that sets none leaves": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callExec, "create table t2 (v2 int primary key) strict, without rowid", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callExec, "create table t3 (v3 int primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t9 (v1) values (2)", "exec: exec failed with 1/1: no such table: t9"},
		{callExec, "drop table t3", "exec: 1 affected, last insert id 0"},
		{callExec, "selec", `exec: exec failed with 1/1: near "selec": syntax error`},
		{callExec, "drop table t2", "exec: 1 affected, last insert id 0"},
	},
	"the errors of slice 1, through Exec and Query": {
		{callQuery, "select * from t1", "query: query failed with 1/1: no such table: t1"},
		{callExec, "insert into t1 (v1) values (1)", "exec: exec failed with 1/1: no such table: t1"},
		{callExec, "drop table t1", "exec: exec failed with 1/1: no such table: t1"},
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callQuery, t1, "query: query failed with 1/1: table t1 already exists"},
		{callExec, `create table "T1" (x int primary key) strict, without rowid`, `exec: exec failed with 1/1: table "T1" already exists`},
		{callExec, "insert into t1 (v2) values (1)", "exec: exec failed with 1/1: table t1 has no column named v2"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "insert into T1 (V1) values (1)", "query: query failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callQuery, "selec * from t1", `query: query failed with 1/1: near "selec": syntax error`},
		{callExec, "insert into t1 (v1) values (", "exec: exec failed with 1/1: incomplete input"},
		{callQueryRow, "insert into t1 (v1) values (1)", "query row: scan failed with 19/1555: UNIQUE constraint failed: t1.v1"},
	},
	"the errors of slice 1, through Prepare": {
		// SQLite gives these errors when it prepares the text, and s4ql when the statement runs.
		{callPrepareQuery, "select * from t1", "prepare, query: query failed with 1/1: no such table: t1"},
		{callPrepareExec, "insert into t1 (v1) values (1)", "prepare, exec: exec failed with 1/1: no such table: t1"},
		{callPrepareExec, "drop table t1", "prepare, exec: exec failed with 1/1: no such table: t1"},
		{callPrepareExec, t1, "prepare, exec: 0 affected, last insert id 0"},
		{callPrepareExec, t1, "prepare, exec: exec failed with 1/1: table t1 already exists"},
		{callPrepareExec, "insert into t1 (v2) values (1)", "prepare, exec: exec failed with 1/1: table t1 has no column named v2"},
		{callPrepareExec, "insert into t1 (v1) values (1)", "prepare, exec: 1 affected, last insert id 0"},
		// These both sides give at the same step.
		{callPrepareExec, "insert into t1 (v1) values (1)", "prepare, exec: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callPrepareQuery, "insert into t1 (v1) values (1)", "prepare, query: query failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callPrepareExec, "select * frm t1", `prepare, exec: prepare failed with 1/1: near "frm": syntax error`},
		{callPrepareQuery, "drop table", "prepare, query: prepare failed with 1/1: incomplete input"},
	},
	"a syntax error after the start of a table that exists": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		// SQLite gives `table t1 already exists`, and s4ql what SQLite gives on an empty database.
		{callExec, "create table t1 (v1 int primary key) strict without rowid", ""},
	},
	"names in quotes and in other cases": {
		{callExec, `create table "Foo bar" ("Bar""x" int primary key) strict, without rowid`, "exec: 0 affected, last insert id 0"},
		{callExec, `insert into "foo BAR" ("bar""X") values (7)`, "exec: 1 affected, last insert id 0"},
		{callQuery, `select * from "FOO BAR"`, `query: columns "Bar\"x" of types "INT", rows ["int64:7"]`},
		{callExec, `insert into "Foo bar" ("Bar""x") values (7)`, `exec: exec failed with 19/1555: UNIQUE constraint failed: Foo bar.Bar"x`},
		{callExec, "create table Été (abort int primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callQuery, "select * from Été", `query: columns "abort" of types "INT", rows `},
		{callExec, "select * from été", "exec: exec failed with 1/1: no such table: été"},
	},
	"statements and texts that are not supported": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert or ignore into t1 (v1) values (1)", ""},
		{callExec, "insert into t1 (v1) values (9223372036854775808)", ""},
		{callQuery, "select v1 from t1", ""},
		{callExec, "insert into t1 (v1) values (?)", "exec: exec failed with s4ql: wrong number of arguments: 0 for a statement with 1 parameter"},
		{callExec, "begin", ""},
		{callQuery, "select * from t1; select * from t1", ""},
		{callExec, "create table t2 (v2 integer primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callPrepareExec, "insert into t1 (v1) values (1.5)", "prepare, exec: exec failed with s4ql: not supported: a real literal for the column t1.v1 of type INT"},
		{callExecArgument, "insert into t2 (v2) values (?)", "exec with an argument: 1 affected, last insert id 0"},
		{callExec, "insert into t2 (v2) values ('1')", "exec: exec failed with s4ql: not supported: a string literal for the column t2.v2 of type INTEGER"},
		{callExec, "insert into t2 (v2) values (1e999)", "exec: exec failed with s4ql: not supported: infinite real number (at offset 28)"},
		{callExec, `insert into t1 (v1) values ("x")`, ""},
		{callPrepareExec, "drop view if exists t1", "prepare, exec: prepare failed with s4ql: not supported: DROP VIEW (at offset 5)"},
		{callExec, "", "exec: exec failed with s4ql: not supported: a text that holds no statement"},
		{callPrepareQuery, " ; -- nothing", "prepare, query: prepare failed with s4ql: not supported: a text that holds no statement"},
		{callExecArgument, "insert into t1 (v1) values (1)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExec, "insert into t1 (v1) values (?1)", "exec: exec failed with s4ql: wrong number of arguments: 0 for a statement with 1 parameter, none for ?1"},
		{callExecArgument, "insert into t1 (v1) values (:v), (@v)", "exec with an argument: exec failed with s4ql: not supported: parameters of two kinds, :v and @v (at offset 34)"},
		{callExecArgument, "insert into t1 (v1) values (+?)", "exec with an argument: exec failed with s4ql: not supported: + sign (at offset 28)"},
		{callBegin, "", "begin"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows `},
	},
	"texts with an argument, each of which is judged before the argument": {
		// The spec: "Errors match SQLite's [...] for text that is a syntax error in SQLite, also when it
		// is SQL that s4ql does not support."
		{callExecArgument, "drop table", "exec with an argument: exec failed with 1/1: incomplete input"},
		{callExecArgument, "selec", `exec with an argument: exec failed with 1/1: near "selec": syntax error`},
		{callExecArgument, "select v1 from t1 where", "exec with an argument: exec failed with 1/1: incomplete input"},
		{callExecArgument, "select * from t1 group by v1", "exec with an argument: exec failed with s4ql: not supported: GROUP BY clause (at offset 17)"},
		{callExecArgument, "select * from t1 where not v1 = 1", "exec with an argument: exec failed with s4ql: not supported: NOT operator (at offset 23)"},
		{callExecArgument, "select * from t1 where v1 = 1", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExecArgument, "select * from t1 order by v1 limit 1", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExecArgument, "insert into t1 (v1) values (? ?)", `exec with an argument: exec failed with 1/1: near "?": syntax error`},
		{callExecArgument, "insert into t1 (v1) values (?)", "exec with an argument: exec failed with 1/1: no such table: t1"},
		{callExecArgument, " ; -- nothing", "exec with an argument: exec failed with s4ql: not supported: a text that holds no statement"},
		// A statement without a parameter that s4ql supports is not run, also where it would fail.
		{callExecArgument, t1, "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExecArgument, "insert into t1 (v1) values (1)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExecArgument, "drop table t1", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExecArgument, "insert into t9 (v1) values (1)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		// SQLite gives `table t1 already exists`, and s4ql what SQLite gives on an empty database.
		{callExecArgument, "create table t1 (v1 int primary key) strict without rowid", `exec with an argument: exec failed with 1/1: near "without": syntax error`},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows `},
		// A statement with a parameter runs with the argument.
		{callExecArgument, "insert into t1 (v1) values (?)", "exec with an argument: 1 affected, last insert id 0"},
		{callExecArgument, "insert into T1 (V1) values ( ? );", "exec with an argument: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callExec, "insert into t1 (v1) values (?)", "exec: exec failed with s4ql: wrong number of arguments: 0 for a statement with 1 parameter"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"]`},
	},
	"selects with WHERE": {
		{callExec, "select * from t1 where v1 = 1", "exec: exec failed with 1/1: no such table: t1"},
		{callExec, "create table t1 (v1 int primary key, v2 text) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 values (1, 'a')", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t1 values (2, null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t1 values (3, 'c')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t1 where v1 >= 2 and v1 < 10 and v2 is not null", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:3" "string:c"]`},
		{callQueryArgument, "select v2 from t1 where v1 = ?", `query with an argument: columns "v2" of types "TEXT", rows ["string:a"]`},
		{callPrepareQuery, "select v1 from t1 where v2 is null", `prepare, query: columns "v1" of types "INT", rows ["int64:2"]`},
		{callQueryArgument, "select v1 from t1 where v1 > ? and v2 != 'c'", `query with an argument: columns "v1" of types "INT", rows `},
		{callQuery, "select v1 from t1 where v2 = null", `query: columns "v1" of types "INT", rows `},
		{callQuery, "select v1 from t1 where x is null and y = 1", "query: query failed with 1/1: no such column: x"},
		{callQuery, "select v1 from t1 where x is null and y is null", "query: query failed with 1/1: no such column: y"},
		{callQuery, "select x from t1 where y = 1", "query: query failed with 1/1: no such column: x"},
		// s4ql's rule for a value of another type than its column, in the order of the text.
		{callQuery, "select * from t1 where v2 is null and v1 = '1' and v2 = 2", "query: query failed with s4ql: not supported: a string literal compared with the column t1.v1 of type INT"},
		{callQueryArgument, "select * from t1 where v2 = ?", "query with an argument: query failed with s4ql: not supported: argument 1, which is an integer, compared with the column t1.v2 of type TEXT"},
		{callPrepareQuery, "select * from t1 where v1 = 1 or v1 = 2", `prepare, query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:a"] ["int64:2" "<nil>:<nil>"]`},
		{callPrepareQuery, "select * from t1 where not v1 = 1", "prepare, query: prepare failed with s4ql: not supported: NOT operator (at offset 23)"},
		{callBegin, "", "begin"},
		{callExec, "insert into t1 values (4, 'd')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select v1 from t1 where v1 > 2", `query: columns "v1" of types "INT", rows ["int64:3"] ["int64:4"]`},
		{callRollback, "", "rollback"},
		{callQuery, "select v1 from t1 where v1 > 2", `query: columns "v1" of types "INT", rows ["int64:3"]`},
	},
	"selects with ORDER BY and LIMIT, with ties, through each call, in transactions, and with rows left open": {
		// The outcomes hold the rows of a query in the order of their texts, so "" leaves their order to
		// the comparison with SQLite. A LIMIT has the key v1 last in its ORDER BY, but for those without
		// ORDER BY, which s4ql refuses, and "" leaves their refusal to s4ql's rule.
		{callExec, t4, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 values (1, 'a', 1.5, null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (2, null, 1.5, 3)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (3, 'a', 0.5, 3)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (4, 'b', 2.5, null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (5, null, 0.5, 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (6, 'a', -0.0, 1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t4 order by v2, v3 desc", ""},
		{callQuery, "select v1, v2 from t4 order by v4 desc, v1", ""},
		{callQuery, "select v1 from t4 order by v2, v1 limit 3", ""},
		{callQuery, "select v1 from t4 limit 2", ""},
		{callQuery, "select v1 from t4 order by v1 desc limit 0", `query: columns "v1" of types "INT", rows `},
		{callQueryRow, "select v1 from t4 order by v3 desc", `query row: row ["int64:4"]`},
		{callQueryRow, "select v2 from t4 order by v2 desc, v1 limit 1", `query row: row ["string:b"]`},
		{callQueryRow, "select v1 from t4 order by v4, v1 limit 0", "query row: scan failed with no rows"},
		{callQueryRow, "select v1 from t4 order by v2", ""},
		{callQueryArgument, "select v1 from t4 order by v3, v1 limit ?", `query with an argument: columns "v1" of types "INT", rows ["int64:6"]`},
		{callPrepareQuery, "select v1 from t4 where v4 is not null order by v4, v1 desc limit 100", ""},
		{callExecArgument, "select v1 from t4 limit ?", ""},
		{callPrepareExecRuns, "select v1 from t4 order by v2, v1 limit ?", ""},
		{callQuery, "select v1 from t4 order by x", "query: query failed with 1/1: no such column: x"},
		{callPrepareQuery, "select v1 from t4 order by v2, nope limit 1", "prepare, query: query failed with 1/1: no such column: nope"},
		{callBegin, "", "begin"},
		{callExec, "insert into t4 values (7, 'a', 9.5, 2)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select v1 from t4 order by v2, v1 limit 4", ""},
		{callQueryOpen, "select v1 from t4 order by v2, v1 desc limit 4", ""},
		{callQuery, "select * from t4 order by v3 desc, v1 limit 2", ""},
		{callQueryOpen, "select v1 from t4 limit 3", ""},
		{callStmtQuery, "select v1, v3 from t4 order by v3, v1 limit 3", ""},
		{callCommit, "", "commit"},
		{callBeginReadOnly, "", "begin read-only"},
		{callQueryRow, "select v1 from t4 order by v3 desc, v1", `query row: row ["int64:7"]`},
		{callStmtQuery, "select v1, v3 from t4 order by v3, v1 limit 3", ""},
		{callQueryOpen, "select v1 from t4 order by v2 desc, v1 desc limit 2", ""},
		{callBeside, "select v1 from t4 order by v4 desc, v1 limit 3", ""},
		{callRollback, "", "rollback"},
	},
	"a prepared statement with a parameter, run several times, and a query with an argument": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		// The runs have the arguments 1, 2, and 1.
		{callPrepareExecRuns, "insert into t1 (v1) values (?)", "prepare, exec several times: 1 affected, last insert id 0; then: 1 affected, last insert id 0; then: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callQueryArgument, "insert into T1 (V1) values ( ? )", "query with an argument: query failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callQueryArgument, "select * from t1", "query with an argument: query failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callPrepareExecRuns, "insert into t1 (v1) values (3)", "prepare, exec several times: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters; then: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters; then: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		// SQLite gives the error when it prepares the text, and s4ql in each run of the statement.
		{callPrepareExecRuns, "insert into t9 (v1) values (?)", "prepare, exec several times: exec failed with 1/1: no such table: t9; then: exec failed with 1/1: no such table: t9; then: exec failed with 1/1: no such table: t9"},
		{callPrepareExecRuns, "insert into t1 (v1) values (?1)", "prepare, exec several times: exec failed with 19/1555: UNIQUE constraint failed: t1.v1; then: exec failed with 19/1555: UNIQUE constraint failed: t1.v1; then: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callPrepareExecRuns, "insert into t1 (v1) values (? ?)", `prepare, exec several times: prepare failed with 1/1: near "?": syntax error`},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
	},
	"a semicolon and a comment after the statement": {
		{callExec, t1 + "; -- c", "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1);;", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (2); /* c */", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t1 ; -- c", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
	},
	"a write transaction that commits, with arguments and prepared statements": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callCommit, "", "commit"},
		{callBegin, "", "begin"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callExecArgument, "insert into t1 (v1) values (?)", "exec with an argument: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callPrepareExecRuns, "insert into t1 (v1) values (?)", "prepare, exec several times: exec failed with 19/1555: UNIQUE constraint failed: t1.v1; then: 1 affected, last insert id 0; then: exec failed with 19/1555: UNIQUE constraint failed: t1.v1"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callQueryRow, "select * from t1", oneOf(`query row: row ["int64:1"]`, `query row: row ["int64:2"]`)},
		{callExec, "create table t2 (v2 int primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		// Through the pool, mattn's Prepare outside the transaction does not find t2.
		{callStmtExec, "insert into t2 (v2) values (5)", "prepare outside, exec in the transaction: 1 affected, last insert id 0"},
		{callStmtQuery, "select * from t2", `prepare outside, query in the transaction: columns "v2" of types "INT", rows ["int64:5"]`},
		{callStmtExec, "insert into t2 (v2) values (?)", "prepare outside, exec in the transaction: exec failed with s4ql: wrong number of arguments: 0 for a statement with 1 parameter"},
		{callPrepareQuery, "select * from t2", `prepare, query: columns "v2" of types "INT", rows ["int64:5"]`},
		{callCommit, "", "commit"},
		{callQuery, "select * from t2", `query: columns "v2" of types "INT", rows ["int64:5"]`},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
	},
	"a write transaction that rolls back, with create table and drop table": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		{callExec, "create table t2 (v2 int primary key) strict, without rowid", "exec: 1 affected, last insert id 0"},
		{callExec, "drop table t1", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from t1", "query: query failed with 1/1: no such table: t1"},
		{callStmtExec, "insert into t1 (v1) values (3)", "prepare outside, exec in the transaction: exec failed with 1/1: no such table: t1"},
		{callExec, "insert into t2 (v2) values (3)", "exec: 1 affected, last insert id 0"},
		{callRollback, "", "rollback"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"]`},
		{callQuery, "select * from t2", "query: query failed with 1/1: no such table: t2"},
	},
	"a read-only transaction": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callBeginReadOnly, "", "begin read-only"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"]`},
		{callExec, "insert into t1 (v1) values (2)", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "create table t2 (v2 int primary key) strict, without rowid", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "drop table t1", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "insert into t9 (v1) values (1)", "exec: exec failed with 1/1: no such table: t9"},
		{callExec, t1, "exec: exec failed with 1/1: table t1 already exists"},
		{callExecArgument, "insert into t1 (v1) values (?)", "exec with an argument: exec failed with 8/8: attempt to write a readonly database"},
		{callPrepareExecRuns, "insert into t1 (v1) values (?)", "prepare, exec several times: exec failed with 8/8: attempt to write a readonly database; then: exec failed with 8/8: attempt to write a readonly database; then: exec failed with 8/8: attempt to write a readonly database"},
		{callStmtQuery, "select * from t1", `prepare outside, query in the transaction: columns "v1" of types "INT", rows ["int64:1"]`},
		{callQueryRow, "select * from t1", `query row: row ["int64:1"]`},
		{callCommit, "", "commit"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		{callBeginReadOnly, "Serializable", "begin read-only"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callRollback, "", "rollback"},
	},
	"rows of a transaction left open": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callQueryOpen, "select * from t1", `query, rows left open: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callExec, "insert into t1 (v1) values (3)", "exec: exec failed with " + rowsOpen},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callQueryOpen, "select * from t1", ""},
		{callExec, "insert into t9 (v1) values (3)", "exec: exec failed with " + rowsOpen},
		{callQueryOpen, "select * from t1", ""},
		{callPrepareExecRuns, "insert into t1 (v1) values (?)", "prepare, exec several times: exec failed with " + rowsOpen + "; then: exec failed with " + rowsOpen + "; then: exec failed with " + rowsOpen},
		{callQueryOpen, "select * from t1", ""},
		{callQueryRow, "select * from t1", "query row: scan failed with " + rowsOpen},
		// The checks of the text and of the arguments come first.
		{callQueryOpen, "select * from t1", ""},
		{callExec, "selec", `exec: exec failed with 1/1: near "selec": syntax error`},
		{callQueryOpen, "select * from t1", ""},
		{callExecArgument, "insert into t1 (v1) values (1)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callQueryOpen, "select * from t1", ""},
		{callExec, "insert or ignore into t1 (v1) values (1)", ""},
		{callQueryOpen, "select * from t1", ""},
		{callCommit, "", "commit"},
		{callBeginReadOnly, "", "begin read-only"},
		{callQueryOpen, "select * from t1", `query, rows left open: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callExec, "insert into t1 (v1) values (3)", "exec: exec failed with " + rowsOpen},
		{callQueryOpen, "select * from t1", ""},
		{callRollback, "", "rollback"},
		{callQuery, "select * from t1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
	},
	"isolation levels, and a begin in a transaction": {
		{callBegin, "Serializable", "begin"},
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callCommit, "", "commit"},
		{callBegin, "Read Committed", "begin: begin failed with s4ql: not supported: the isolation level Read Committed"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callBeginReadOnly, "Linearizable", "begin read-only: begin failed with s4ql: not supported: the isolation level Linearizable"},
		{callBeginReadOnly, "IsolationLevel(99)", "begin read-only: begin failed with s4ql: not supported: the isolation level IsolationLevel(99)"},
		{callBegin, "", "begin"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		// On a pinned connection, s4ql and SQLite refuse a second begin, each with an error of its own;
		// through the pool, the transaction commits first.
		{callBegin, "", "begin: begin failed with " + txOpen},
		{callBeginReadOnly, "Snapshot", "begin read-only: begin failed with s4ql: not supported: the isolation level Snapshot"},
		{callQuery, "select * from t1", ""},
		{callRollback, "", "rollback"},
		{callRollback, "", "rollback"},
		{callQuery, "select * from t1", ""},
	},
	"the example of slice 5, of several columns": {
		{callExec, t3, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t3 values (1, 'a', 1.5)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t3 (v3, v1, v2) values (2.5, 2, 'b')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select v2, v1, v2 from t3", `query: columns "v2,v1,v2" of types "TEXT,INT,TEXT", rows ["string:a" "int64:1" "string:a"] ["string:b" "int64:2" "string:b"]`},
		{callQuery, "select * from t3", `query: columns "v1,v2,v3" of types "INT,TEXT,REAL", rows ["int64:1" "string:a" "float64:1.5"] ["int64:2" "string:b" "float64:2.5"]`},
		{callPrepareQuery, "select V3, \"V1\" from T3", `prepare, query: columns "v3,v1" of types "REAL,INT", rows ["float64:1.5" "int64:1"] ["float64:2.5" "int64:2"]`},
		{callQueryRow, "select v2 from t3", oneOf(`query row: row ["string:a"]`, `query row: row ["string:b"]`)},
	},
	"the errors of slice 5, through Exec, Query, and Prepare": {
		{callExec, t3, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t3 values (1, 'a', 1.5)", "exec: 1 affected, last insert id 0"},
		{callExec, "create table t3 (v int primary key, v text not null) strict, without rowid", "exec: exec failed with 1/1: table t3 already exists"},
		{callExec, "create table t4 (v int primary key, V text not null) strict, without rowid", "exec: exec failed with 1/1: duplicate column name: V"},
		{callExec, "insert into t3 values (2, 'b')", "exec: exec failed with 1/1: table t3 has 3 columns but 2 values were supplied"},
		{callQuery, "insert into t3 (v1, v2) values (2, 'b', 2.5)", "query: query failed with 1/1: 3 values for 2 columns"},
		{callExec, "insert into t3 (v1, x) values (2)", "exec: exec failed with 1/1: table t3 has no column named x"},
		{callExec, "insert into t3 (v1, v2) values (2, 'b')", "exec: exec failed with 19/1299: NOT NULL constraint failed: t3.v3"},
		{callExec, "select * from t3", "exec: 0 affected, last insert id 0"},
		{callQuery, "insert into t3 (v2, v3) values ('b', 2.5)", "query: query failed with 19/1299: NOT NULL constraint failed: t3.v1"},
		{callExec, "insert into t3 values (1, 'b', 2.5)", "exec: exec failed with 19/1555: UNIQUE constraint failed: t3.v1"},
		{callQuery, "select v1, x from t3", "query: query failed with 1/1: no such column: x"},
		// mattn's build reads a name in double quotes that is no column as a string, where the pinned
		// build of s4ql's tests gives `no such column`: [pair.checkQuoted] checks such a select against
		// the pinned build's error instead.
		{callQuery, `select v1, "x" from t3`, `query: query failed with 1/1: no such column: "x" - should this be a string literal in single-quotes?`},
		// The first value of another type than its column in the order of the table is refused, also
		// where a column before it in the list has a value of another type.
		{callExec, "insert into t3 (v3, v1, v2) values ('c', 'x', 'b')", "exec: exec failed with s4ql: not supported: a string literal for the column t3.v1 of type INT"},
		// A column without a value comes first.
		{callExec, "insert into t3 (v3, v2) values ('c', 2)", "exec: exec failed with 19/1299: NOT NULL constraint failed: t3.v1"},
		{callQueryRow, `select V1 from t3`, `query row: row ["int64:1"]`},
		{callQueryRow, `select V1, v3, v2 from t3`, `query row: row ["int64:1" "float64:1.5" "string:a"]`},
		// SQLite gives these errors when it prepares the text, and s4ql when the statement runs.
		{callPrepareExec, "insert into t3 values (2, 'b')", "prepare, exec: exec failed with 1/1: table t3 has 3 columns but 2 values were supplied"},
		{callPrepareExec, "insert into t3 (v1) values (2, 'b')", "prepare, exec: exec failed with 1/1: 2 values for 1 columns"},
		{callPrepareQuery, "select x from t3", "prepare, query: query failed with 1/1: no such column: x"},
		{callPrepareExec, "create table t4 (v int primary key, V text not null) strict, without rowid", "prepare, exec: exec failed with 1/1: duplicate column name: V"},
		// This both sides give at the same step.
		{callPrepareExec, "insert into t3 (v1) values (2)", "prepare, exec: exec failed with 19/1299: NOT NULL constraint failed: t3.v2"},
		{callQuery, "select * from t3", `query: columns "v1,v2,v3" of types "INT,TEXT,REAL", rows ["int64:1" "string:a" "float64:1.5"]`},
	},
	"parameters numbered across the values of an insert of several columns": {
		{callExec, "create table k (a text not null, b int primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callExecArgument, "insert into k (a, b) values ('x', ?)", "exec with an argument: 1 affected, last insert id 0"},
		{callPrepareExecRuns, "insert into k values ('y', ?)", "prepare, exec several times: exec failed with 19/1555: UNIQUE constraint failed: k.b; then: 1 affected, last insert id 0; then: exec failed with 19/1555: UNIQUE constraint failed: k.b"},
		{callExecArgument, "insert into k (b, a) values (?, ?)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 2 parameters"},
		{callExecArgument, "insert into k (b, a) values (3, ?)", "exec with an argument: exec failed with s4ql: not supported: argument 1, which is an integer, for the column k.a of type TEXT"},
		{callQuery, "select * from k", `query: columns "a,b" of types "TEXT,INT", rows ["string:x" "int64:1"] ["string:y" "int64:2"]`},
	},
	"a transaction of several columns, with a failed insert that changes nothing": {
		{callExec, t3, "exec: 0 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "insert into t3 values (1, 'a', 1.5)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t3 (v1, v2) values (2, 'b')", "exec: exec failed with 19/1299: NOT NULL constraint failed: t3.v3"},
		{callExec, "insert into t3 values (1, 'b', 2.5)", "exec: exec failed with 19/1555: UNIQUE constraint failed: t3.v1"},
		{callQuery, "select v2 from t3", `query: columns "v2" of types "TEXT", rows ["string:a"]`},
		{callCommit, "", "commit"},
		{callBeginReadOnly, "", "begin read-only"},
		{callExec, "insert into t3 values (2, 'b')", "exec: exec failed with 1/1: table t3 has 3 columns but 2 values were supplied"},
		{callExec, "insert into t3 (v1, v2) values (2, 'b')", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "insert into t3 values (2, 'b', 'c')", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callQuery, "select v3, v1 from t3", `query: columns "v3,v1" of types "REAL,INT", rows ["float64:1.5" "int64:1"]`},
		{callRollback, "", "rollback"},
	},
	"a query beside the transaction": {
		{callExec, t1, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t1 (v1) values (1)", "exec: 1 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "insert into t1 (v1) values (2)", "exec: 1 affected, last insert id 0"},
		// On a pinned connection in the transaction, and through the pool outside it.
		{callBeside, "select * from t1", `query beside the transaction: columns "v1" of types "INT", rows ["int64:1"] ["int64:2"]`},
		{callBeside, "insert into t1 (v1) values (3)", "query beside the transaction"},
		{callQueryOpen, "select * from t1", ""},
		{callBeside, "select * from t1", ""},
		{callRollback, "", "rollback"},
		{callBeside, "select * from t1", `query beside the transaction: columns "v1" of types "INT", rows ["int64:1"]`},
	},
	"a query beside a transaction that made its table anew, with a value of another type than the column outside it": {
		{callExec, "create table T5 (v1 int primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "drop table t5", "exec: 0 affected, last insert id 0"},
		{callExec, "create table t5 (v1 text primary key) strict, without rowid", "exec: 0 affected, last insert id 0"},
		// On a pinned connection in the transaction, where the column takes the text, and through the
		// pool outside it, whose column of type INT refuses it, by the name that the table has there.
		{callBeside, "select * from t5 where v1 = 'a'", `query beside the transaction: columns "v1" of types "TEXT", rows `},
		{callRollback, "", "rollback"},
	},
	"the example of slice 9, with selects, updates, and deletes through indexes": {
		{callExec, t4, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 values (1, 'a', 1.5, 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (2, 'b', 2.5, 2)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (3, 'a', 3.5, 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (4, null, 0.5, null)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (5, 'c', 2.5, 1)", "exec: 1 affected, last insert id 0"},
		// An index on one column, one on a descending column, and one on two columns, on a table with
		// rows.
		{callExec, "create index i1 on t4 (v2)", "exec: 1 affected, last insert id 0"},
		{callPrepareExec, "create index i2 on t4 (v3 desc)", "prepare, exec: 1 affected, last insert id 0"},
		{callQuery, "create index i3 on t4 (v4, v3 desc)", "query"},
		// With =, with a range, and with IS NULL, on the column of each index.
		{callQuery, "select v1 from t4 where v2 = 'a'", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"]`},
		{callQueryRow, "select v1 from t4 where v2 = 'a'", oneOf(`query row: row ["int64:1"]`, `query row: row ["int64:3"]`)},
		{callPrepareQuery, "select v1, v3 from t4 where v3 > 1.5 and v3 <= 3.5", `prepare, query: columns "v1,v3" of types "INT,REAL", rows ["int64:2" "float64:2.5"] ["int64:3" "float64:3.5"] ["int64:5" "float64:2.5"]`},
		{callQuery, "select * from t4 where v2 is null", `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:4" "<nil>:<nil>" "float64:0.5" "<nil>:<nil>"]`},
		{callQuery, "select v1 from t4 where v4 is null and v3 < 1.0", `query: columns "v1" of types "INT", rows ["int64:4"]`},
		{callQueryArgument, "select v1, v3 from t4 where v4 = ? and v3 < 3.0", `query with an argument: columns "v1,v3" of types "INT,REAL", rows ["int64:1" "float64:1.5"] ["int64:5" "float64:2.5"]`},
		{callQuery, "select v1 from t4 where v2 > 'a' and v2 <= 'c'", `query: columns "v1" of types "INT", rows ["int64:2"] ["int64:5"]`},
		// An update and a delete find their rows through an index, and change the columns of the
		// indexes.
		{callExec, "update t4 set v3 = 9.5 where v2 = 'a'", "exec: 2 affected, last insert id 0"},
		{callQuery, "select v1 from t4 where v3 >= 9.5", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"]`},
		{callExecArgument, "update t4 set v2 = 'd' where v4 = ?", "exec with an argument: 3 affected, last insert id 0"},
		{callQuery, "select v1, v3 from t4 where v2 = 'd'", `query: columns "v1,v3" of types "INT,REAL", rows ["int64:1" "float64:9.5"] ["int64:3" "float64:9.5"] ["int64:5" "float64:2.5"]`},
		{callExec, "delete from t4 where v2 is null", "exec: 1 affected, last insert id 0"},
		{callPrepareExec, "delete from t4 where v3 > 2.0 and v3 < 9.0", "prepare, exec: 2 affected, last insert id 0"},
		{callQuery, "select * from t4", `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:1" "string:d" "float64:9.5" "int64:1"] ["int64:3" "string:d" "float64:9.5" "int64:1"]`},
		{callExec, "insert into t4 values (6, 'd', 9.5, 1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select v1 from t4 where v2 = 'd' and v3 = 9.5", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"] ["int64:6"]`},
		// The same selects without the indexes.
		{callExec, "drop index i1", "exec: 1 affected, last insert id 0"},
		{callPrepareExec, "drop index i3", "prepare, exec: 1 affected, last insert id 0"},
		{callQuery, "select v1 from t4 where v2 = 'd'", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"] ["int64:6"]`},
		{callQueryArgument, "select v1 from t4 where v4 = ?", `query with an argument: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"] ["int64:6"]`},
		{callQuery, "drop index i2", "query"},
		{callQuery, "select v1, v3 from t4 where v3 > 1.5", `query: columns "v1,v3" of types "INT,REAL", rows ["int64:1" "float64:9.5"] ["int64:3" "float64:9.5"] ["int64:6" "float64:9.5"]`},
		{callQueryRow, "select v1 from t4 where v3 > 1.5", oneOf(`query row: row ["int64:1"]`, `query row: row ["int64:3"]`, `query row: row ["int64:6"]`)},
	},
	"the errors of slice 9, through Exec, Query, and Prepare": {
		{callExec, "create index i1 on t4 (v2)", "exec: exec failed with 1/1: no such table: main.t4"},
		{callExec, "drop index i1", "exec: exec failed with 1/1: no such index: i1"},
		{callExec, t4, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 values (1, 'a', 1.5, 1)", "exec: 1 affected, last insert id 0"},
		// SQLite's order: the table, a table of the name of the index, an index of the name, and then
		// the columns.
		{callExec, "create index t4 on t9 (x)", "exec: exec failed with 1/1: no such table: main.t9"},
		{callExec, "create index t4 on t4 (x)", "exec: exec failed with 1/1: there is already a table named t4"},
		{callQuery, "create index T4 on t4 (v2)", "query: query failed with 1/1: there is already a table named T4"},
		{callExec, "create index i1 on t4 (v2, x)", "exec: exec failed with 1/1: no such column: x"},
		{callExec, "create index i1 on t4 (v2)", "exec: 1 affected, last insert id 0"},
		{callExec, "create index i1 on t4 (x)", "exec: exec failed with 1/1: index i1 already exists"},
		{callExec, "create index I1 on t4 (v3 desc)", "exec: exec failed with 1/1: index I1 already exists"},
		{callQuery, "create index i1 on t4 (v2)", "query: query failed with 1/1: index i1 already exists"},
		{callExec, "create index i1 on t9 (v2)", "exec: exec failed with 1/1: no such table: main.t9"},
		{callExec, "create table i1 (v1 int primary key) strict, without rowid", "exec: exec failed with 1/1: there is already an index named i1"},
		{callExec, `create table "I1" (v1 int primary key) strict, without rowid`, "exec: exec failed with 1/1: there is already an index named I1"},
		{callExec, "drop index t4", "exec: exec failed with 1/1: no such index: t4"},
		{callExec, "drop index i9", "exec: exec failed with 1/1: no such index: i9"},
		{callQuery, "drop index i9", "query: query failed with 1/1: no such index: i9"},
		{callExec, "drop table i1", "exec: exec failed with 1/1: no such table: i1"},
		{callExecArgument, "create index i2 on t4 (v2)", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		{callExecArgument, "drop index i1", "exec with an argument: exec failed with s4ql: wrong number of arguments: 1 for a statement with 0 parameters"},
		// The clauses of slice 10, which do nothing here and leave the count of changes as it was.
		{callExec, "create index if not exists i1 on t4 (v2)", "exec: 1 affected, last insert id 0"},
		{callExec, "create index if not exists I1 on t4 (x)", "exec: 1 affected, last insert id 0"},
		{callExec, "drop index if exists i9", "exec: 1 affected, last insert id 0"},
		{callExec, "drop index if exists t4", "exec: 1 affected, last insert id 0"},
		{callExec, "create index if not exists i1 on t9 (v2)", "exec: exec failed with 1/1: no such table: main.t9"},
		// What slice 9 does not support.
		{callExec, "create unique index i2 on t4 (v2) where v2 > 0", "exec: exec failed with s4ql: not supported: partial UNIQUE INDEX (at offset 34)"},
		{callExec, "create index i2 on t4 (v2) where v2 is not null", "exec: exec failed with s4ql: not supported: partial index (at offset 27)"},
		{callExec, "create index i2 on t4 (v2, V2)", "exec: exec failed with s4ql: not supported: column named twice (at offset 27)"},
		{callExec, "create index i2 on t4 ()", `exec: exec failed with 1/1: near ")": syntax error`},
		// SQLite gives these errors when it prepares the text, and s4ql when the statement runs.
		{callPrepareExec, "create index i2 on t9 (v2)", "prepare, exec: exec failed with 1/1: no such table: main.t9"},
		{callPrepareExec, "create index t4 on t4 (v2)", "prepare, exec: exec failed with 1/1: there is already a table named t4"},
		{callPrepareExec, "create index i1 on t4 (v3)", "prepare, exec: exec failed with 1/1: index i1 already exists"},
		{callPrepareExec, "create index i2 on t4 (x)", "prepare, exec: exec failed with 1/1: no such column: x"},
		{callPrepareExec, "create table i1 (v1 int primary key) strict, without rowid", "prepare, exec: exec failed with 1/1: there is already an index named i1"},
		{callPrepareExec, "drop index i9", "prepare, exec: exec failed with 1/1: no such index: i9"},
		{callPrepareQuery, "drop index t4", "prepare, query: query failed with 1/1: no such index: t4"},
		// A drop table drops the indexes of its table, and the names are free again.
		{callExec, "drop table t4", "exec: 1 affected, last insert id 0"},
		{callExec, "drop index i1", "exec: exec failed with 1/1: no such index: i1"},
		{callExec, "create table i1 (v1 int primary key, v2 text) strict, without rowid", "exec: 1 affected, last insert id 0"},
		{callExec, "create index t4 on i1 (v2 desc, v1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into i1 values (1, 'a')", "exec: 1 affected, last insert id 0"},
		{callQuery, "select * from i1 where v2 = 'a'", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:a"]`},
		{callPrepareExec, "drop index t4", "prepare, exec: 1 affected, last insert id 0"},
	},
	"indexes in transactions, with a roll back that undoes a create index and a drop index": {
		{callExec, t4, "exec: 0 affected, last insert id 0"},
		{callExec, "insert into t4 values (1, 'a', 1.5, 1)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (2, 'b', 2.5, 2)", "exec: 1 affected, last insert id 0"},
		{callExec, "create index i1 on t4 (v2)", "exec: 1 affected, last insert id 0"},
		{callBegin, "", "begin"},
		{callExec, "create index i2 on t4 (v3 desc, v4)", "exec: 1 affected, last insert id 0"},
		{callExec, "insert into t4 values (3, 'a', 3.5, 1)", "exec: 1 affected, last insert id 0"},
		{callQuery, "select v1 from t4 where v3 > 2.0", `query: columns "v1" of types "INT", rows ["int64:2"] ["int64:3"]`},
		{callExec, "create index i2 on t4 (v2)", "exec: exec failed with 1/1: index i2 already exists"},
		{callExec, "drop index i1", "exec: 1 affected, last insert id 0"},
		{callExec, "drop index i1", "exec: exec failed with 1/1: no such index: i1"},
		{callQuery, "select v1 from t4 where v2 = 'a'", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"]`},
		// On a pinned connection in the transaction, and through the pool outside it, where i1 is and
		// the new row is not.
		{callBeside, "select v1 from t4 where v2 = 'a'", `query beside the transaction: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"]`},
		{callExec, "update t4 set v2 = 'c' where v3 > 2.0", "exec: 2 affected, last insert id 0"},
		{callRollback, "", "rollback"},
		// The roll back undid the create index, the drop index, and the rows.
		{callExec, "drop index i2", "exec: exec failed with 1/1: no such index: i2"},
		{callExec, "create index i1 on t4 (v2)", "exec: exec failed with 1/1: index i1 already exists"},
		{callQuery, "select v1 from t4 where v2 = 'a'", `query: columns "v1" of types "INT", rows ["int64:1"]`},
		{callQuery, "select v1 from t4 where v3 > 2.0", `query: columns "v1" of types "INT", rows ["int64:2"]`},
		{callBegin, "", "begin"},
		// Through the pool, mattn's Prepare outside the transaction does not find i2 for the drop.
		{callStmtExec, "create index i2 on t4 (v3 desc, v4)", "prepare outside, exec in the transaction: 2 affected, last insert id 0"},
		{callStmtExec, "drop index i2", "prepare outside, exec in the transaction: 2 affected, last insert id 0"},
		{callPrepareExec, "create index i2 on t4 (v4, v2 desc)", "prepare, exec: 2 affected, last insert id 0"},
		{callExec, "insert into t4 values (3, 'c', 3.5, 1)", "exec: 1 affected, last insert id 0"},
		// Rows that are read through an index stay open, and s4ql refuses a drop index and a create
		// index while they are, as it refuses every statement of the transaction.
		{callQueryOpen, "select v1, v2 from t4 where v4 >= 1", `query, rows left open: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:a"] ["int64:2" "string:b"] ["int64:3" "string:c"]`},
		{callExec, "drop index i2", "exec: exec failed with " + rowsOpen},
		{callQueryOpen, "select * from t4 where v2 > 'a'", `query, rows left open: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:2" "string:b" "float64:2.5" "int64:2"] ["int64:3" "string:c" "float64:3.5" "int64:1"]`},
		{callExec, "create index i3 on t4 (v2)", "exec: exec failed with " + rowsOpen},
		{callExecArgument, "delete from t4 where v4 = ?", "exec with an argument: 2 affected, last insert id 0"},
		{callStmtExec, "drop index i1", "prepare outside, exec in the transaction: 2 affected, last insert id 0"},
		{callStmtQuery, "select v1, v2 from t4 where v4 = 2", `prepare outside, query in the transaction: columns "v1,v2" of types "INT,TEXT", rows ["int64:2" "string:b"]`},
		{callCommit, "", "commit"},
		{callExec, "create index i2 on t4 (v2)", "exec: exec failed with 1/1: index i2 already exists"},
		{callExec, "drop index i1", "exec: exec failed with 1/1: no such index: i1"},
		{callQuery, "select * from t4 where v4 = 2", `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:2" "string:b" "float64:2.5" "int64:2"]`},
		{callBeginReadOnly, "", "begin read-only"},
		{callExec, "create index i3 on t4 (v2)", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "drop index i2", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callExec, "create index i2 on t4 (v2)", "exec: exec failed with 1/1: index i2 already exists"},
		{callExec, "create index i3 on t4 (x)", "exec: exec failed with 1/1: no such column: x"},
		{callExec, "drop index i9", "exec: exec failed with 1/1: no such index: i9"},
		{callPrepareExec, "drop index i2", "prepare, exec: exec failed with 8/8: attempt to write a readonly database"},
		{callQuery, "select v1 from t4 where v4 > 1", `query: columns "v1" of types "INT", rows ["int64:2"]`},
		{callCommit, "", "commit"},
		{callBegin, "", "begin"},
		{callExec, "drop table t4", "exec: 2 affected, last insert id 0"},
		{callExec, "drop index i2", "exec: exec failed with 1/1: no such index: i2"},
		{callRollback, "", "rollback"},
		{callExec, "drop index i2", "exec: 2 affected, last insert id 0"},
		{callQuery, "select * from t4", `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:2" "string:b" "float64:2.5" "int64:2"]`},
	},
	"returning on an insert, an update, and a delete, through each call": {
		{callExec, t5, ""},
		{callExec, "create index i5 on t5 (v2)", ""},
		// An insert gives the row as the table stores it, with the default and NULL, and -0.0 with its sign.
		{callQuery, "insert into t5 (v1, v2) values (1, 'a') returning *", `query: columns "v1,v2,v3,v4,v5" of types "INT,TEXT,REAL,BLOB,INTEGER", rows ["int64:1" "string:a" "float64:0.5" "<nil>:<nil>" "<nil>:<nil>"]`},
		{callExec, "insert into t5 (v1, v2, v4) values (2, 'b', x'00') returning v1", "exec: 1 affected, last insert id 0"},
		{callPrepareQuery, "insert into t5 (v1, v2, v3) values (3, 'a', -0.0) returning v3, V1, v3", `prepare, query: columns "v3,v1,v3" of types "REAL,INT,REAL", rows ["float64:-0" "int64:3" "float64:-0"]`},
		{callQueryRow, "insert into t5 (v1, v5) values (4, -9223372036854775808) returning v5", `query row: row ["int64:-9223372036854775808"]`},
		{callPrepareExec, "insert into t5 (v1, v4) values (5, x'') returning *", "prepare, exec: 1 affected, last insert id 0"},
		{callQueryArgument, "insert into t5 (v1, v2) values (6, 'c') returning v1", ""},
		// The errors of an insert, after those of the rest of the statement.
		{callQuery, "insert into t5 (v1) values (1) returning v1", "query: query failed with 19/1555: UNIQUE constraint failed: t5.v1"},
		{callQuery, "insert into t5 (v1, v3) values (7, null) returning v1", "query: query failed with 19/1299: NOT NULL constraint failed: t5.v3"},
		{callQuery, "insert into t5 (v1) values (7) returning nope", "query: query failed with 1/1: no such column: nope"},
		{callPrepareQuery, "insert into t5 (nope) values (7) returning nope2", ""},
		{callExec, "insert into t5 (v1, v2) values (7, 1) returning v1", ""},
		// An update of the rows of an index, with the values that they have, of the key, of one row by
		// an argument, and of no row.
		{callQuery, "update t5 set v2 = 'z' where v2 = 'a' returning v1, v2", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:z"] ["int64:3" "string:z"]`},
		{callQuery, "update t5 set v2 = 'z' where v2 = 'z' returning v1", `query: columns "v1" of types "INT", rows ["int64:1"] ["int64:3"]`},
		{callExec, "update t5 set v2 = 'y' where v1 = 3 returning *", "exec: 1 affected, last insert id 0"},
		{callQuery, "update t5 set v1 = 30 where v1 = 3 returning v1, v2", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:30" "string:y"]`},
		{callQueryArgument, "update t5 set v3 = -0.0 where v1 = ? returning v3, v1", `query with an argument: columns "v3,v1" of types "REAL,INT", rows ["float64:-0" "int64:1"]`},
		{callQuery, "update t5 set v3 = 1.5 where v1 > 100 returning *", `query: columns "v1,v2,v3,v4,v5" of types "INT,TEXT,REAL,BLOB,INTEGER", rows `},
		{callPrepareQuery, "update t5 set v5 = 7 where v2 is null returning v1, v5", ""},
		{callQuery, "update t5 set v1 = 1 where v1 = 2 returning v1", "query: query failed with 19/1555: UNIQUE constraint failed: t5.v1"},
		{callQuery, "update t5 set v3 = null returning v1", "query: query failed with 19/1299: NOT NULL constraint failed: t5.v3"},
		{callQuery, "update t5 set v2 = 'q' where nope = 1 returning nope2", "query: query failed with 1/1: no such column: nope"},
		{callQuery, "select * from t5", ""},
		// A delete gives the values that the row had.
		{callQuery, "delete from t5 where v2 = 'z' returning *", ""},
		{callPrepareExecRuns, "delete from t5 where v1 = ? returning v1", "prepare, exec several times: 0 affected, last insert id 0; then: 1 affected, last insert id 0; then: 0 affected, last insert id 0"},
		{callQuery, "delete from t5 where v1 = 1000 returning v1", `query: columns "v1" of types "INT", rows `},
		{callQuery, "delete from t5 returning v1, v1", ""},
		{callQuery, "select * from t5", `query: columns "v1,v2,v3,v4,v5" of types "INT,TEXT,REAL,BLOB,INTEGER", rows `},
	},
	"returning in transactions, with a commit, a roll back, and rows left open": {
		{callExec, t5, ""},
		{callExec, "insert into t5 (v1, v2) values (1, 'a')", ""},
		{callExec, "insert into t5 (v1, v2) values (2, 'b')", ""},
		{callExec, "insert into t5 (v1, v2) values (3, 'b')", ""},
		{callBegin, "", "begin"},
		{callQuery, "insert into t5 (v1, v2) values (4, 'd') returning v1, v2", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:4" "string:d"]`},
		{callStmtQuery, "update t5 set v2 = 'x' where v1 > 2 returning v1", `prepare outside, query in the transaction: columns "v1" of types "INT", rows ["int64:3"] ["int64:4"]`},
		// The statement runs once, and its outcome is the first row of its rows, which are left open, in
		// either order; the comparison of the rest with SQLite's follows the next call.
		{callQueryOpen, "update t5 set v3 = 2.5 where v2 = 'x' returning v1, v3", oneOf(`query, rows left open: columns "v1,v3" of types "INT,REAL", rows ["int64:3" "float64:2.5"]`, `query, rows left open: columns "v1,v3" of types "INT,REAL", rows ["int64:4" "float64:2.5"]`)},
		{callExec, "delete from t5 where v1 = 1", "exec: exec failed with " + rowsOpen},
		{callQueryOpen, "update t5 set v3 = 3.5 where v1 > 3 returning v1", `query, rows left open: columns "v1" of types "INT", rows ["int64:4"]`},
		{callQuery, "delete from t5 where v1 = 1 returning v1", "query: query failed with " + rowsOpen},
		{callRollback, "", "rollback"},
		{callQuery, "select v1, v2 from t5", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:a"] ["int64:2" "string:b"] ["int64:3" "string:b"]`},
		{callBegin, "", "begin"},
		{callStmtExec, "delete from t5 where v1 >= 2 returning v1", "prepare outside, exec in the transaction: 2 affected, last insert id 0"},
		{callQuery, "update t5 set v2 = 'c' returning *", `query: columns "v1,v2,v3,v4,v5" of types "INT,TEXT,REAL,BLOB,INTEGER", rows ["int64:1" "string:c" "float64:0.5" "<nil>:<nil>" "<nil>:<nil>"]`},
		{callBeside, "select v1 from t5", ""},
		{callCommit, "", "commit"},
		{callQuery, "select v1, v2 from t5", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:c"]`},
		{callBeginReadOnly, "", "begin read-only"},
		{callQuery, "insert into t5 (v1) values (5) returning v1", "query: query failed with 8/8: attempt to write a readonly database"},
		{callExec, "delete from t5 returning *", "exec: exec failed with 8/8: attempt to write a readonly database"},
		{callQuery, "update t5 set v2 = 'q' returning nope", "query: query failed with 1/1: no such column: nope"},
		{callRollback, "", "rollback"},
		{callQuery, "select v1, v2 from t5", `query: columns "v1,v2" of types "INT,TEXT", rows ["int64:1" "string:c"]`},
	},
}

// edges of each type of a column, each as a literal and as an argument of database/sql, in an order
// that is not the order of the keys.
var edges = map[string][]struct {
	literal string
	arg     any
}{
	"int": {
		{"0", 0}, {"9223372036854775807", int64(math.MaxInt64)}, {"-9223372036854775808", int64(math.MinInt64)},
		{"-1", int8(-1)}, {"1", uint16(1)}, {"9223372036854775806", uint64(math.MaxInt64 - 1)},
	},
	"real": {
		{"0.0", 0.0}, {"-0.0", math.Copysign(0, -1)}, {"5e-324", math.SmallestNonzeroFloat64}, {"-5e-324", -math.SmallestNonzeroFloat64},
		{"1.7976931348623157e308", math.MaxFloat64}, {"-1.7976931348623157e308", -math.MaxFloat64},
		{"2.2250738585072014e-308", 0x1p-1022}, {"2.225073858507201e-308", 0x1p-1022 - math.SmallestNonzeroFloat64},
		{"1.5", float32(1.5)}, {"-2.5", -2.5}, {"0.1", 0.1},
	},
	"text": {
		{"''", ""}, {"'a'", "a"}, {"'A'", "A"}, {"'é'", "é"}, {"'日本語'", "日本語"}, {"'🙂'", "🙂"}, {"'it''s'", "it's"},
		{"' '", " "}, {"'a '", "a "}, {"'\U0010ffff'", "\U0010ffff"}, {"'é'", "é"},
	},
	"blob": {
		{"x''", []byte{}}, {"x'00'", []byte{0}}, {"x'0000'", []byte{0, 0}}, {"x'ff'", []byte{0xff}}, {"x'0001'", []byte{0, 1}},
		{"x'6162'", []byte("ab")}, {"x'fffe00'", []byte{0xff, 0xfe, 0}},
	},
}

func TestTypes(t *testing.T) {
	w := newWorld(t)
	types := map[string][]string{"int": {"int", "integer"}, "real": {"real"}, "text": {"text"}, "blob": {"blob"}}
	for _, pinned := range []bool{true, false} {
		for _, kind := range slices.Sorted(maps.Keys(edges)) {
			for _, typ := range types[kind] {
				t.Run(fmt.Sprintf("should give what SQLite gives for the edges of %v, refuse the values of the other types, and replay them, on a pinned connection: %v", typ, pinned), func(t *testing.T) {
					p := newPair(t, w, pinned, nil)
					step := func(src string, c call, runs ...[]any) {
						t.Helper()
						if len(runs) == 0 {
							runs = [][]any{nil}
						}
						if _, failure := p.stepRuns(src, c, true, runs); failure != "" {
							t.Fatal(failure)
						}
					}
					for _, table := range []string{"t", "p"} {
						step(fmt.Sprintf("create table %v (v %v primary key) strict, without rowid", table, typ), callExec)
					}
					var runs [][]any
					// Each value twice: the second time it, or -0.0 after 0.0, is a key that exists.
					for range 2 {
						for _, e := range edges[kind] {
							step("insert into t (v) values ("+e.literal+")", callExec)
							step("insert into t (v) values (?)", callExecArgument, []any{e.arg})
							runs = append(runs, []any{e.arg})
						}
					}
					step("insert into p (v) values (?)", callPrepareExecRuns, runs...)
					for other, es := range edges {
						if other != kind {
							step("insert into t (v) values ("+es[1].literal+")", callExec)
							step("insert into t (v) values (?)", callExecArgument, []any{es[1].arg})
						}
					}
					step("select * from t", callQuery)
					step("select * from p", callPrepareQuery)
					is.Equal(t, "", p.compareTables())
					p.restart(true)
					is.Equal(t, "", p.compareTables())
					step("insert into p (v) values (?)", callPrepareExecRuns, runs[:2]...)
					step("select * from P", callQuery)
					p.close()
				})
			}
		}
	}
}

// literal of the type typ for the number k, and the argument of database/sql with its value: k as an
// integer, k and a half as a real, k as text, and the byte k as a blob.
func literal(typ string, k int) (string, any) {
	switch typ {
	case "int", "integer":
		return fmt.Sprint(k), int64(k)
	case "real":
		return fmt.Sprint(k, ".5"), float64(k) + 0.5
	case "text":
		return fmt.Sprintf("'%v'", k), fmt.Sprint(k)
	}
	return fmt.Sprintf("x'%02x'", k), []byte{byte(k)}
}

func TestColumns(t *testing.T) {
	w := newWorld(t)
	// The names of the columns by position: as the create table writes them, and in another spelling
	// of the same names, which the other statements write.
	created, spelled := []string{"a", `"B b"`, "C"}, []string{"A", `"b B"`, "c"}
	for _, types := range [][]string{{"int", "text"}, {"blob", "real"}, {"text", "integer", "real"}, {"real", "blob", "int"}, {"integer", "text", "blob"}} {
		for key := range types {
			// Every column NOT NULL, every column but the key taking NULL, and for three columns the
			// column after the key alone, so that a column that takes NULL is of each type at each
			// position, beside one that does not.
			nullables := [][]int{nil, slices.DeleteFunc([]int{0, 1, 2}[:len(types)], func(i int) bool { return i == key })}
			if len(types) == 3 {
				nullables = append(nullables, []int{(key + 1) % 3})
			}
			for _, nullable := range nullables {
				for _, pinned := range []bool{true, false} {
					t.Run(fmt.Sprintf("should give what SQLite gives for a table of %v with the key at %v and NULL at %v, on a pinned connection: %v", strings.Join(types, ", "), key, nullable, pinned), func(t *testing.T) {
						columnsSteps(t, w, types, key, nullable, pinned, created, spelled)
					})
				}
			}
		}
	}
}

// columnsSteps runs the steps of [TestColumns] for a table of the types, with the key at the position
// key, the columns at the positions nullable taking NULL, and the names created and spelled.
func columnsSteps(t *testing.T, w *world, types []string, key int, nullable []int, pinned bool, created, spelled []string) {
	t.Helper()
	n := len(types)
	p := newPair(t, w, pinned, nil)
	step := func(src string, c call, runs ...[]any) {
		t.Helper()
		if len(runs) == 0 {
			runs = [][]any{nil}
		}
		if _, failure := p.stepRuns(src, c, true, runs); failure != "" {
			t.Fatal(failure)
		}
	}
	var columns []string
	for i, typ := range types {
		c := created[i] + " " + typ + " not null"
		switch {
		case i == key:
			c = created[i] + " " + typ + " primary key"
		case slices.Contains(nullable, i):
			c = created[i] + " " + typ
		}
		columns = append(columns, c)
	}
	create := "create table t (" + strings.Join(columns, ", ") + ") strict, without rowid"
	// insert of the number k into the columns at the positions, through literals, or
	// through parameters with the arguments of the run.
	insert := func(positions []int, k int, parameters bool) (string, []any) {
		var names, vs []string
		var args []any
		for _, i := range positions {
			l, a := literal(types[i], k)
			names = append(names, spelled[i])
			if parameters {
				l = "?"
				args = append(args, a)
			}
			vs = append(vs, l)
		}
		return fmt.Sprintf("insert into t (%v) values (%v)", strings.Join(names, ", "), strings.Join(vs, ", ")), args
	}
	// insertNull is insert with NULL for the column at the position at, as the literal NULL or as the
	// argument null, and a value of another type than its column for the column at the position
	// wrong, if it is not -1.
	insertNull := func(positions []int, k, at, wrong int, null any, parameters bool) (string, []any) {
		var names, vs []string
		var args []any
		for _, i := range positions {
			l, a := literal(types[i], k)
			switch {
			case i == at:
				l, a = "NULL", null
			case i == wrong && types[i] == "text":
				l, a = literal("int", k)
			case i == wrong:
				l, a = literal("text", k)
			}
			names = append(names, spelled[i])
			if parameters {
				l = "?"
				args = append(args, a)
			}
			vs = append(vs, l)
		}
		return fmt.Sprintf("insert into t (%v) values (%v)", strings.Join(names, ", "), strings.Join(vs, ", ")), args
	}
	all, reversed := make([]int, n), make([]int, n)
	for i := range n {
		all[i], reversed[i] = i, n-1-i
	}
	// nulls inserts NULL into each column: as a literal and as the kinds of nil that database/sql
	// hands the driver, in the order of the table and in another, into a column that takes NULL or
	// one that does not, also with a key that exists, beside a value of another type, and beside a
	// column left out. Every k from base on is for a new key.
	nulls := func(base int) {
		for at := range n {
			k, other := base+10*at, (at+1)%n
			src, _ := insertNull(all, k, at, -1, nil, false)
			step(src, callExec)
			src, _ = insertNull(all, 1, at, -1, nil, false)
			step(src, callExec)
			src, _ = insertNull(all, k+1, at, other, nil, false)
			step(src, callPrepareExec)
			var runs [][]any
			for j, null := range []any{nil, sql.NullString{}, (*int64)(nil)} {
				_, args := insertNull(reversed, k+2+j, at, -1, null, true)
				runs = append(runs, args)
			}
			src, _ = insertNull(reversed, 0, at, -1, nil, true)
			step(src, callPrepareExecRuns, runs...)
			src, args := insertNull(all, k+5, at, other, sql.Null[[]byte]{}, true)
			step(src, callExecArgument, args)
			for q := range n {
				if q != at {
					src, _ := insertNull(slices.DeleteFunc(slices.Clone(all), func(i int) bool { return i == q }), k+6+q, at, -1, nil, false)
					step(src, callExec)
				}
			}
		}
	}

	step(create, callExec)
	step(create, callPrepareExec)
	src, _ := insert(all, 4, false)
	step(src, callExec)
	src, _ = insert(reversed, 1, false)
	step(src, callPrepareExec)
	src, args := insert(reversed, 3, true)
	var runs [][]any
	for _, k := range []int{2, 5, 2} {
		_, a := insert(reversed, k, true)
		runs = append(runs, a)
	}
	step(src, callExec, args)
	step(src, callPrepareExecRuns, runs...)
	step("select * from t", callQuery)
	step(fmt.Sprintf("select %v, %v, %v from T", spelled[n-1], created[0], created[n-1]), callPrepareQuery)
	step(fmt.Sprintf("select %v from t", spelled[key]), callQueryRow)
	step("select x from t", callQuery)
	step("select x from t", callPrepareQuery)
	step("insert into t values (1)", callExec)
	step("insert into t values (1)", callPrepareExec)
	src, _ = insert(all[1:], 6, false)
	step(strings.Replace(src, ") values (", ", "+spelled[0]+") values (", 1), callPrepareExec)
	step(strings.Replace(src, "insert into t (", "insert into t ("+spelled[0]+", ", 1), callExec)
	for left := range n {
		src, _ := insert(slices.DeleteFunc(slices.Clone(all), func(i int) bool { return i == left }), 7, false)
		step(src, callExec)
		step(src, callPrepareExec)
	}
	src, _ = insert(all, 1, false)
	step(src, callQuery)
	nulls(20)
	step("select * from t", callQuery)

	// In a transaction, a statement that fails changes nothing, also with a roll back of
	// the transaction after it.
	for _, end := range []call{callCommit, callRollback} {
		step("", callBegin)
		src, _ = insert(all, 8, false)
		step(src, callExec)
		src, _ = insert(all[:n-1], 9, false)
		step(src, callExec)
		src, _ = insert(all, 8, false)
		step(src, callExec)
		src, _ = insertNull(all, 60, n-1, -1, nil, false)
		step(src, callExec)
		step("select * from t", callQuery)
		step("", end)
	}
	step("", callBeginReadOnly)
	src, _ = insert(all, 10, false)
	step(src, callExec)
	src, _ = insert(all[:n-1], 10, false)
	step(src, callExec)
	step("insert into t values (1)", callExec)
	step("", callRollback)

	is.Equal(t, "", p.finish())
	is.Equal(t, "", p.compareTables())
	p.restart(true)
	is.Equal(t, "", p.compareTables())
	step(fmt.Sprintf("select %v from t", strings.Join(slices.Collect(func(yield func(string) bool) {
		for _, i := range reversed {
			if !yield(spelled[i]) {
				return
			}
		}
	}), ", ")), callQuery)
	// The table of the replay takes NULL where the table did, and nowhere else.
	nulls(120)
	step("select * from t", callQuery)
	is.Equal(t, "", p.compareTables())
	p.close()
}

// TestPair_planted gives the judges of the pair answers that s4ql does not give, and requires that each is reported.
func TestPair_planted(t *testing.T) {
	open := func(t *testing.T) *pair {
		t.Helper()
		p := newPair(t, newWorld(t), true, tally{})
		for _, src := range []string{
			"create table a (k int primary key, g int, s text, r real) strict, without rowid",
			"create table b (k int primary key, a int, n int) strict, without rowid",
			"create index b_a on b (a)",
			"insert into a values (1, 1, 'ax', 0.5), (2, 1, 'ay', 1.5), (3, 2, 'az', null)",
			"insert into b values (1, 1, 1), (2, 2, 2), (3, 3, 3)",
		} {
			_, failure := p.step(src, callExec, true)
			is.Equal(t, "", failure, src)
		}
		return p
	}

	// Each of the writes gives the same rows when it runs again, so that SQLite can judge a second answer.
	writes := []string{
		"update a set g = 5 where k > 0 returning k, r",
		"update a set g = 5 where k = 1 or g >= 1 returning k, s",
		"update a set g = 5 where s like 'a%' returning k",
		"update a set g = 5 where k in (select a from b where n > 0) returning k",
		"update a set g = (select count(*) from b where b.a = a.k) returning k",
		"update a set g = 5 where exists (select 1 from b where b.a = a.k) returning k",
		"insert into a (k, g) values (3, 1), (1, 1), (2, 1) on conflict (k) do update set g = 7 returning k",
	}

	t.Run("should report the rows of RETURNING in another order than that of the direction, for each form of a write", func(t *testing.T) {
		p := open(t)
		defer p.close()
		for _, src := range writes {
			got, failure := p.step(src, callQuery, true)
			is.Equal(t, "", failure, src)
			is.Equal(t, 3, len(got.rows), src)
			is.Equal(t, "", p.compare(src, callQuery, true, [][]any{nil}, got, p.o), src)
			got.rows[0], got.rows[1] = got.rows[1], got.rows[0]
			got.scans[0], got.scans[1] = got.scans[1], got.scans[0]
			is.True(t, p.compare(src, callQuery, true, [][]any{nil}, got, p.o) != "", src)
		}
	})

	t.Run("should report the rows of RETURNING left open in another order than that of the direction, for each form of a write", func(t *testing.T) {
		p := open(t)
		defer p.close()
		_, failure := p.begin("", callBegin)
		is.Equal(t, "", failure)
		for _, planted := range []bool{false, true} {
			for _, src := range writes {
				_, failure := p.step(src, callQueryOpen, true)
				is.Equal(t, "", failure, src)
				if planted {
					all := p.tx.oAll
					all[0], all[1] = all[1], all[0]
				}
				is.Equal(t, planted, p.closeRows() != "", src)
			}
		}
		_, failure = p.end(callRollback)
		is.Equal(t, "", failure)
	})

	t.Run("should take the one refusal of a name that comes before SQLite's error, and no other", func(t *testing.T) {
		p := open(t)
		defer p.close()
		for _, test := range []struct{ src, refused string }{
			{"select max(g) as x from a where g = (select k from b order by g limit 1) and k = (select k from b where n = x)", "g limit"},
			{"select max(g) as x from a where g = (select k from b where n = x) and k = (select k from b order by g limit 1)", "x) and"},
			{"select max(g) as x from a where g = (select distinct g from b where n = x)", "distinct"},
			{"select max(g) as x from a where g = (select k from b where n = x order by x limit 1)", "x limit"},
			{"select max(g) as x from a where g = (select k from b where n = x) and k = (select max(g) from b where n = x)", "x) and"},
			{"select g as x from a where g = (select k from b where n = x) and k = (select max(g) as m from b where min(m) = 1)", "g) as m"},
			{"select g as x from a where max(k) > 0 and k = (select max(g) as m from b where min(m) = 1)", ""},
		} {
			got, failure := p.step(test.src, callQuery, true)
			is.Equal(t, "", failure, test.src)
			want := fmt.Sprintf(" (at offset %v)", strings.Index(test.src, test.refused))
			is.Equal(t, test.refused != "", got.notSupported() && strings.HasSuffix(got.err, want), test.src+": "+got.err)
			for _, at := range []string{" (at offset 7)", " (at offset 8)"} {
				if got.notSupported() {
					wrong := got
					wrong.err = strings.Replace(got.err, want, at, 1)
					is.True(t, p.compare(test.src, callQuery, true, [][]any{nil}, wrong, p.o) != "", test.src)
				}
			}
		}
	})

	t.Run("should report a join whose rows are not those of its text", func(t *testing.T) {
		p := open(t)
		defer p.close()
		for _, src := range []string{
			"select a.k, b.n from a join b on b.a = a.k order by a.k, b.k",
			"select a.k, a.r, 6 / (b.n - 2) as n from a left join b on b.a = a.k where a.k <> 2 order by a.k, b.k",
		} {
			got, failure := p.step(src, callQuery, true)
			is.Equal(t, "", failure, src)
			is.Equal(t, "", p.textRows(src, callQuery, nil, got, p.o), src)
			is.True(t, len(got.rows) > 1, src)
			got.rows[1] = got.rows[0]
			is.True(t, p.textRows(src, callQuery, nil, got, p.o) != "", src)
		}
	})

	t.Run("should report a grouped select under a limit that an aggregate ranks, with another error, no error, or a row before it", func(t *testing.T) {
		p := open(t)
		defer p.close()
		const src = "select g, 10 / (count(*) - 1), count(*) from a group by g order by count(*), g limit 2"
		got, failure := p.step(src, callQuery, true)
		is.Equal(t, "", failure)
		is.Equal(t, "s4ql: division by zero in / (at offset 10)", got.err)
		other, none, late := got, got, got
		other.err = "s4ql: division by zero in / (at offset 14)"
		none.failed, none.err, none.rows, none.scans = "", "", []string{`"int64:2"`}, []string{""}
		late.before = []string{`"int64:2"`}
		for _, wrong := range []outcome{other, none, late} {
			is.True(t, p.compare(src, callQuery, true, [][]any{nil}, wrong, p.o) != "", wrong.full())
		}
	})
}

// TestPair_staleCounts has the statements that set no count of changes: RowsAffected gives the count
// of the statement before on the connection, in s4ql and in mattn's driver.
func TestPair_staleCounts(t *testing.T) {
	t.Run("should give the same RowsAffected as mattn's driver, the count of the statement before, for every statement that sets none", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, nil)
		defer p.close()
		step := func(src string) string {
			t.Helper()
			got, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
			is.Equal(t, "", got.failed, src+": "+got.err)
			return got.affected
		}
		is.Equal(t, "0", step("create table l (k int primary key, v text) strict, without rowid"))
		is.Equal(t, "3", step("insert into l values (1, 'a'), (2, 'b'), (3, 'c')"))
		for _, src := range []string{
			"create table n (k int primary key) strict, without rowid",
			"create table if not exists n (k int primary key) strict, without rowid",
			"create table if not exists n2 (k int primary key) strict, without rowid",
			"alter table l add column w int",
			"alter table l add column x int not null default 5",
			"create index i on l (v)",
			"create unique index j on l (k, v)",
			"create index if not exists i on l (v)",
			"select k from l",
			"select k from l where k = 99",
			"select count(*) from l",
			"with c as (select k from l) select k from c",
			"select k from l union all select k from n",
			"drop index i",
			"drop index if exists i",
			"drop table n",
			"drop table if exists n",
			"drop table if exists l",
		} {
			is.Equal(t, "3", step(src), src)
		}
	})
}

func TestSequences(t *testing.T) {
	w := newWorld(t)
	for _, name := range slices.Sorted(maps.Keys(sequences)) {
		for _, pinned := range []bool{true, false} {
			t.Run(fmt.Sprintf("should give what SQLite gives for %v, on a pinned connection: %v", name, pinned), func(t *testing.T) {
				p := newPair(t, w, pinned, nil)
				for _, s := range sequences[name] {
					got, failure := p.step(s.src, s.call, false)
					if failure != "" {
						t.Fatal(failure)
					}
					// Through the pool, the count of changes is that of whichever connection database/sql
					// takes, so the outcomes written down hold on a pinned connection. A new line separates
					// the outcomes of [oneOf], and an outcome whose text held one would match none of them.
					if wants := strings.Split(s.want, "\n"); s.want != "" && pinned && !slices.Contains(wants, got.String()) {
						t.Fatalf("%q gives\n%v\nand the test expects\n%v", s.src, got, strings.Join(wants, "\nor\n"))
					}
				}
				is.Equal(t, "", p.finish())
				is.Equal(t, "", p.compareTables())
				p.close()
			})
		}
	}
}

func TestPair(t *testing.T) {
	t.Run("should begin a write transaction of SQLite as the writer, as s4ql does", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, nil)
		_, err := p.sqlite.ExecContext(t.Context(), t1)
		is.NotError(t, err)
		tx, err := p.o.BeginTx(t.Context(), nil)
		is.NotError(t, err)
		defer func() { is.NotError(t, tx.Rollback()) }()
		// The connection waits for no lock, and fails at once.
		c, err := p.sqlite.Conn(t.Context())
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		_, err = c.ExecContext(t.Context(), "pragma busy_timeout = 0")
		is.NotError(t, err)
		_, err = c.ExecContext(t.Context(), "insert into t1 (v1) values (1)")
		is.Equal(t, "5/5: database is locked", mattnText(t, err))
		p.close()
	})

	t.Run("should judge a length past the limit in a comparison of the key or of an index as SQLite's for s4ql's order, where SQLite's plan computes it once as the bound of its search", func(t *testing.T) {
		p := newPair(t, newWorld(t), false, tally{})
		defer p.close()
		for _, src := range []string{
			"create table t (k blob primary key, a text) strict, without rowid",
			"create index t_a on t (a)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		forms := []string{
			"select * from t where k = randomblob(1000000001)",
			"select * from t where randomblob(1000000001) <= k",
			"select * from t where a = hex(randomblob(1000000001))",
			"update t set a = 'x' where k >= randomblob(1000000001)",
			"delete from t where a = 'q' and k > randomblob(1000000001)",
		}
		for _, src := range forms {
			// mattn's SQLite, as written, computes the call once before any row.
			_, err := p.sqlite.ExecContext(t.Context(), src)
			is.Equal(t, "18/18: string or blob too big", mattnText(t, err), src)
			got, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
			is.Equal(t, "", got.err, src)
		}
		_, failure := p.step("insert into t values (x'01', 'b')", callExec, false)
		is.Equal(t, "", failure)
		// No row has a = 'q', so none reaches the call.
		unreached := "delete from t where a = 'q' and k > randomblob(1000000001)"
		got, failure := p.step(unreached, callExec, false)
		is.Equal(t, "", failure, unreached)
		is.Equal(t, "", got.err, unreached)
		// Where a row reaches the call, both fail.
		got, failure = p.step("update t set a = 'x' where k >= randomblob(1000000001)", callExec, false)
		is.Equal(t, "", failure)
		is.True(t, strings.HasSuffix(got.err, "string or blob too big"), got.full())
	})

	t.Run("should give what SQLite gives for strftime in every place of a statement, with every specifier, at chosen times on both sides", func(t *testing.T) {
		const now = "strftime('%Y-%m-%dT%H:%M:%fZ')"
		// The times go back only, from before the time at which the pair's clock starts, as the clock of
		// a pair does.
		times := []time.Time{
			// A Monday in the first ISO week of the next year, at midnight.
			time.Date(1996, 12, 30, 0, 0, 0, 0, time.UTC),
			// A Sunday early in a month, at noon.
			time.Date(1996, 3, 3, 12, 0, 0, 500_000_000, time.UTC),
			// The last millisecond of a leap day, and a nanosecond more, which both sides drop.
			time.Date(1996, 2, 29, 23, 59, 59, 999_999_999, time.UTC),
			// A Sunday in the last ISO week of the year before.
			time.Date(1995, 1, 1, 1, 2, 3, 4_000_000, time.UTC),
			time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(1969, 12, 31, 23, 59, 59, 1_000_000, time.UTC),
			time.Date(1000, 6, 15, 13, 14, 15, 16_000_000, time.UTC),
			time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
		}
		// texts at each time, with the number of rows of a query, and the outcome of an exec on a pinned
		// connection: every condition holds at the time of the statement.
		texts := []struct {
			call call
			src  string
			rows int
			exec string
		}{
			{call: callExec, src: "update t4 set at = " + now, exec: "exec: 3 affected, last insert id 0"},
			{call: callQuery, src: "select k, strftime(s), strftime('" + everySpecifier + "') as now from t4 where at = " + now, rows: 3},
			{call: callQuery, src: "select k from t4 where exists (select k from t4 where at = " + now + ")", rows: 3},
			{call: callQuery, src: "select k from t4 where k = (select k from t4 where k = 1 and at = " + now + ")", rows: 1},
			{call: callExec, src: "update t4 set s = strftime('" + everySpecifier + "') where k = 2 and at = " + now, exec: "exec: 1 affected, last insert id 0"},
			{call: callExec, src: "insert into t4 (k, s) values (1, 'x') on conflict (k) do update set at = " + now + ", s = strftime('%u %e %w') where at = " + now, exec: "exec: 1 affected, last insert id 0"},
			{call: callExec, src: "delete from t4 where k = 3 and at = " + now, exec: "exec: 1 affected, last insert id 0"},
			{call: callQuery, src: "select k, s, at from t4", rows: 2},
			{call: callExec, src: "insert into t4 (k, s) values (3, '%j %U %W') on conflict (k) do nothing", exec: "exec: 1 affected, last insert id 0"},
		}
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			p := newPair(t, w, pinned, nil)
			// The clock stands from the start, so that every time that the test sets is before it: the
			// wall clock of s4ql must never move forward past its lease.
			p.still = true
			for _, src := range []string{
				"create table t4 (k int primary key, s text, at text not null default '') strict, without rowid",
				"insert into t4 (k, s) values (1, '%Y')",
				"insert into t4 (k, s) values (2, '" + everySpecifier + "')",
				"insert into t4 (k, s) values (3, '%j %U %W')",
			} {
				got, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
				is.Equal(t, "", got.failed, src)
			}
			for _, at := range times {
				p.clock.set(at)
				for _, c := range texts {
					got, failure := p.step(c.src, c.call, false)
					is.Equal(t, "", failure, at, c.src)
					is.Equal(t, "", got.failed, at, c.src)
					is.Equal(t, c.rows, len(got.rows), at, c.src)
					if c.exec != "" && pinned {
						is.Equal(t, c.exec, got.String(), at, c.src)
					}
				}
			}
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should run goqite's send and receive with RETURNING as far as the slices take them, with arguments and prepared statements, and keep their changes after a restart with an empty cache", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			p := newPair(t, w, pinned, nil)
			goqite := "create table goqite (id text primary key, created text not null, updated text not null, queue text not null, " +
				"body blob not null, timeout text not null, received int not null default 0, priority int not null default 0) strict, without rowid"
			for _, src := range []string{goqite, "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			now := "2026-11-23T12:00:00.000Z"
			// goqite's send, with the id from the caller, since the default of the id is an expression.
			send := "insert into goqite (id, created, updated, queue, body, timeout, priority) values (?, ?, ?, ?, ?, ?, ?) returning id"
			for n, id := range []string{"m_1", "m_2", "m_3"} {
				got, failure := p.stepRuns(send, []call{callQuery, callPrepareQuery, callQueryRow}[n], false, [][]any{{id, now, now, "default", []byte("body " + id), now, n % 2}})
				is.Equal(t, "", failure)
				is.True(t, len(got.rows) == 1 && strings.Contains(got.rows[0], id), got.String())
			}
			// goqite's receive, with the id that its select of the next message gives, since a scalar
			// subquery and arithmetic are not supported.
			next := "select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1"
			got, failure := p.stepRuns(next, callQuery, false, [][]any{{"default", now, 3}})
			is.Equal(t, "", failure)
			is.EqualSlice(t, []string{`["string:m_2"]`}, got.rows)
			receive := "update goqite set timeout = ?, received = ? where id = ? returning id, body"
			got, failure = p.stepRuns(receive, callPrepareQuery, false, [][]any{{"2026-11-23T12:01:00.000Z", 1, "m_2"}})
			is.Equal(t, "", failure)
			is.EqualSlice(t, []string{`["string:m_2" "[]uint8:[98 111 100 121 32 109 95 50]"]`}, got.rows)
			is.Equal(t, "", p.compareTables())
			p.restart(true)
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should take the engine's refusal of an argument of LIMIT that is no integer from 0 by the rule, after the errors of the names, and run one that is", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			p := newPair(t, w, pinned, nil)
			for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, null)", "insert into t4 values (2, null, 0.5, 3)", "insert into t4 values (3, 'a', 0.5, 3)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			for _, c := range []struct {
				src  string
				args []any
				want string
			}{
				{src: "select v1 from t4 order by v2 limit ?", args: []any{nil}, want: "NULL"},
				{src: "select * from t4 limit ?", args: []any{2.0}, want: "a real"},
				{src: "select v1 from t4 order by v3 desc limit ?", args: []any{"2"}, want: "text"},
				{src: "select v1 from t4 order by v3 desc limit ?", args: []any{[]byte("2")}, want: "a blob"},
				{src: "select v1 from t4 where v1 > ? order by v4 limit ?", args: []any{int64(0), int64(-1)}, want: "a negative integer"},
				{src: "select v1 from t4 where v1 > ? order by v4 limit ?", args: []any{int64(0), int(-2)}, want: "a negative integer"},
				// The errors of the names and the type of a condition come first.
				{src: "select v1 from t4 order by x limit ?", args: []any{nil}},
				{src: "select x from t4 order by v1 limit ?", args: []any{2.0}},
				{src: "select v1 from t4 where v1 > ? limit ?", args: []any{"a", nil}},
				// An integer from 0 runs.
				{src: "select v1 from t4 order by v3, v1 desc limit ?", args: []any{int64(2)}},
				{src: "select v1 from t4 where v1 > ? order by v2 desc limit ?", args: []any{int64(1), uint8(0)}},
			} {
				got, failure := p.stepRuns(c.src, callQuery, false, [][]any{c.args})
				is.Equal(t, "", failure, c.src)
				if c.want != "" {
					is.Equal(t, fmt.Sprintf("s4ql: not supported: argument %v, which is %v, for LIMIT, which takes an integer from 0", len(c.args), c.want), got.err, c.src)
				} else {
					is.True(t, !strings.Contains(got.err, "for LIMIT"), c.src, got.err)
				}
			}
			p.close()
		}
	})

	t.Run("should run upserts as SQLite does, through Exec, Query with RETURNING, Prepare, in transactions, and among several statements, and judge their refusals and evaluation errors by s4ql's rules", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			p := newPair(t, w, pinned, nil)
			for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, null)", "insert into t4 values (2, 'b', 2.5, 7)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			for _, c := range []struct {
				src  string
				call call
				runs [][]any
				want string
			}{
				{"insert into t4 values (3, 'c', 3.5, 3) on conflict (v1) do nothing", callExec, nil, "exec: 1 affected, last insert id 0"},
				{"insert into t4 values (3, 'd', 4.5, 4) on conflict (v1) do nothing", callExec, nil, "exec: 0 affected, last insert id 0"},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = excluded.v2 || '', v4 = 1 returning *", callQuery, nil, `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:1" "<nil>:<nil>" "float64:1.5" "int64:1"]`},
				{"insert into t4 (v1, v2, v3) values (1, 'B', 0.5) on conflict (v1) do update set v2 = lower(excluded.v2) || v2 returning v2", callQuery, nil, `query: columns "v2" of types "TEXT", rows ["<nil>:<nil>"]`},
				{"insert into t4 (v1, v2, v3) values (1, 'B', 0.5) on conflict (v1) do update set v2 = lower(excluded.v2) returning v2", callQuery, nil, `query: columns "v2" of types "TEXT", rows ["string:b"]`},
				{"insert into t4 (v1, v2, v3) values (1, 'b', 0.5) on conflict (v1) do update set v2 = excluded.v2, v4 = 1 returning *", callQuery, nil, `query: columns "v1,v2,v3,v4" of types "INT,TEXT,REAL,INT", rows ["int64:1" "string:b" "float64:1.5" "int64:1"]`},
				{"insert into t4 (v1, v3, v4) values (?, ?, ?) on conflict (v1) do update set v4 = v4 + excluded.v4 where v4 < ? returning v1, v4", callPrepareQuery, [][]any{{int64(2), 0.5, int64(10), int64(100)}}, `prepare, query: columns "v1,v4" of types "INT,INT", rows ["int64:2" "int64:17"]`},
				{"insert into t4 (v1, v3, v4) values (?, ?, ?) on conflict (v1) do update set v4 = v4 + excluded.v4 where v4 < ?", callPrepareExecRuns, [][]any{{int64(2), 0.5, int64(10), int64(100)}, {int64(2), 0.5, int64(10), int64(20)}, {int64(5), 0.5, int64(1), int64(0)}, {int64(2), 0.5, int64(9223372036854775807), int64(100)}},
					"prepare, exec several times: 1 affected, last insert id 0; then: 0 affected, last insert id 0; then: 1 affected, last insert id 0; then: exec failed with s4ql: integer overflow in + (at offset 81)"},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v3", callExec, nil, "exec: exec failed with s4ql: not supported: the column excluded.v3 of type REAL for the column t4.v4 of type INT"},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = lower(excluded.v2)", callPrepareExec, nil, "prepare, exec: 1 affected, last insert id 0"},
				{"insert into t4 (v1, v3) values (?, ?) on conflict (v1) do update set v2 = lower(excluded.v2)", callPrepareExec, [][]any{{int64(1), math.NaN()}}, "prepare, exec: exec failed with s4ql: not supported: argument 2, which is a real that is not a number"},
				// Text of both rows, prepared and run several times, with NULL, and its refusals.
				{"insert into t4 (v1, v2, v3) values (?, ?, 0.5) on conflict (v1) do update set v2 = 'm_' || lower(hex(?)) || v2 where excluded.v2 || '' = ? returning v2", callPrepareQuery, [][]any{{int64(2), "q", []byte{0xab}, "q"}}, `prepare, query: columns "v2" of types "TEXT", rows ["string:m_abb"]`},
				{"insert into t4 (v1, v2, v3) values (?, ?, 0.5) on conflict (v1) do update set v2 = v2 || excluded.v2", callPrepareExecRuns, [][]any{{int64(2), "c"}, {int64(2), nil}, {int64(1), "d"}, {int64(2), "e"}},
					"prepare, exec several times: 1 affected, last insert id 0; then: 1 affected, last insert id 0; then: 1 affected, last insert id 0; then: 1 affected, last insert id 0"},
				{"insert into t4 (v1, v3) values (2, 0.5) on conflict (v1) do update set v4 = lower(excluded.v2)", callExec, nil, "exec: exec failed with s4ql: not supported: an expression of type text for the column t4.v4 of type INT"},
				{"insert into t4 (v1, v3) values (2, 0.5) on conflict (v1) do update set v2 = 'a' where lower(v2) = excluded.v3", callExec, nil, "exec: exec failed with s4ql: not supported: an expression of type real compared with an expression of type text"},
				{"insert into t4 (v1, v3) values (2, 0.5) on conflict (v1) do update set v2 = ? || v2", callPrepareExecRuns, [][]any{{int64(1)}, {2.5}},
					"prepare, exec several times: exec failed with s4ql: not supported: argument 1 in a concatenation, which is an integer (at offset 76); then: exec failed with s4ql: not supported: argument 1 in a concatenation, which is a real (at offset 76)"},
				{"insert into t4 (v1, v3) values (?, ?) on conflict (v1) do update set v2 = lower(excluded.v2)", callExec, [][]any{{int64(1), math.NaN()}}, "exec: exec failed with s4ql: not supported: argument 2, which is a real that is not a number"},
				{"insert into t4 (v1) values (1) on conflict (v1) do update set v4 = 9223372036854775807 + 1, v3 = v3 * 2.0", callExec, nil, "exec: exec failed with s4ql: integer overflow in + (at offset 67)"},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v2) do nothing", callExec, nil, "exec: exec failed with 1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = 9223372036854775807 + v1", callExec, nil, "exec: exec failed with s4ql: integer overflow in + (at offset 76)"},
				// A part without a column of an expression with a column is computed before the insert, also
				// where the table has no row of the key, where SQLite inserts the row.
				{"insert into t4 (v1, v3, v4) values (7, 0.5, 1) on conflict (v1) do update set v4 = (2 / ?) + excluded.v4", callExec, [][]any{{int64(0)}}, "exec: exec failed with s4ql: division by zero in / (at offset 84)"},
				{"insert into t4 (v1, v3) values (1, null) on conflict (v1) do nothing", callExec, nil, "exec: exec failed with 19/1299: NOT NULL constraint failed: t4.v3"},
				{"", callBegin, nil, ""},
				{"insert into t4 (v1, v2, v3) values (1, 'q', 0.5) on conflict (v1) do update set v2 = excluded.v2 returning v2", callQuery, nil, `query: columns "v2" of types "TEXT", rows ["string:q"]`},
				{"insert into t4 (v1, v2, v3) values (9, 'q', 0.5) on conflict (v1) do nothing", callExec, nil, "exec: 1 affected, last insert id 0"},
				{"", callRollback, nil, ""},
				{"", callBeginReadOnly, nil, ""},
				{"insert into t4 (v1, v2, v3) values (1, 'q', 0.5) on conflict (v1) do nothing", callExec, nil, "exec: exec failed with 8/8: attempt to write a readonly database"},
				{"", callRollback, nil, ""},
				{"insert into t4 (v1, v2, v3) values (1, 'r', 0.5) on conflict (v1) do nothing; insert into t4 (v1, v2, v3) values (1, 's', 0.5) on conflict (v1) do update set v2 = excluded.v2 || excluded.v2", callExec, nil, "exec: 1 affected, last insert id 0"},
				{"insert into t4 (v1, v2, v3) values (1, 'r', 0.5) on conflict (v1) do nothing; insert into t4 (v1, v2, v3) values (1, 's', 0.5) on conflict (v1) do update set v2 = excluded.v2; insert into t4 (v1, v2, v3) values (8, 't', 0.5) on conflict (v1) do nothing", callExec, nil, "exec: 1 affected, last insert id 0"},
			} {
				runs := c.runs
				if runs == nil {
					runs = fixedRuns(c.call)
				}
				got, failure := p.stepRuns(c.src, c.call, false, runs)
				is.Equal(t, "", failure, c.src)
				if c.want != "" {
					is.Equal(t, c.want, got.String(), c.src)
				}
			}
			is.Equal(t, "", p.compareTables())
			p.restart(true)
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should take the pinned build's error of a name in double quotes of an upsert's clause, which mattn's SQLite reads as a string, and SQLite's error at prepare of a target that is not the key", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), true, y)
		for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, null)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		for _, c := range []struct {
			src, want string
			call      call
		}{
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict ("zz") do nothing`, `no such column: "zz" - should this be a string literal in single-quotes?`, callExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = "zz"`, `no such column: "zz" - should this be a string literal in single-quotes?`, callExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = 'a' where "zz" = 'b'`, `no such column: "zz" - should this be a string literal in single-quotes?`, callExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set "zz" = 'a' returning "yy"`, `no such column: zz`, callExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do nothing returning "zz"`, `no such column: "zz" - should this be a string literal in single-quotes?`, callQuery},
			// The value of an assignment before its column.
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set "zz" = "yy"`, `no such column: "yy" - should this be a string literal in single-quotes?`, callExec},
			// A target that is not the key gets SQLite's error before any later name, in both builds.
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v2) do nothing`, `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`, callPrepareExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v2) do nothing returning "zz"`, `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`, callQuery},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v2) do update set v4 = 1 where "zz" = 'b'`, `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`, callExec},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v3) do update set v2 = "zz"`, `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`, callExec},
		} {
			got, failure := p.step(c.src, c.call, false)
			is.Equal(t, "", failure, c.src)
			is.Equal(t, "1/1: "+c.want, got.err, c.src)
		}
		is.Equal(t, 5, y["excused: "+excusedQuoted])
		is.Equal(t, 1, y["excused: "+excusedPrepare])
	})

	t.Run("should give SQLite's count of changes of a statement with RETURNING prepared outside the transaction through the pool, whose table only the transaction has", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), false, y)
		for _, c := range []struct {
			src  string
			call call
		}{
			{t4, callExec},
			{"update t4 set v4 = 0 where v1 = 99", callExec},
			{"", callBegin},
			{"create table t9 (v1 int primary key, v2 int) strict, without rowid", callExec},
			{"insert into t9 values (1, 2) returning *", callStmtExec},
			{"", callCommit},
		} {
			_, failure := p.step(c.src, c.call, false)
			is.Equal(t, "", failure, c.src)
		}
		is.Equal(t, 1, y["excused: "+excusedOutside])
	})

	t.Run("should leave SQLite's count of changes as it was after it judges and counts an upsert with its probes, outside a transaction, in one, and beside one", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, tally{})
		for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, 9223372036854775807)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		exists := strings.Replace(t4, "table", "table if not exists", 1)
		for _, inTx := range []bool{false, true} {
			if inTx {
				_, failure := p.step("", callBegin, false)
				is.Equal(t, "", failure)
			}
			// The probes of the first and of the refused insert a row where the table has none of the
			// key, and those of the second change the row of the conflict where SQLite shows the quirk;
			// each sets SQLite's count of changes to 1, where s4ql leaves it at 0. The last runs beside
			// the transaction, on the pinned connection, where a probe must not begin a transaction.
			for _, c := range []struct {
				src  string
				args []any
				call call
			}{
				{"insert into t4 (v1, v3, v4) values (7, 0.5, 1) on conflict (v1) do update set v4 = (2 / ?) + excluded.v4", []any{int64(0)}, callExec},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = v4 + 1", nil, callExec},
				{"insert into t4 (v1, v3) values (7, 0.5) on conflict (v1) do update set v4 = excluded.v3", nil, callExec},
				{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = v4 + 1 returning v1", nil, callBeside},
			} {
				if c.call == callBeside && !inTx {
					continue
				}
				got, failure := p.step("update t4 set v4 = 0 where v1 = 99", callExec, false)
				is.Equal(t, "", failure)
				is.Equal(t, "exec: 0 affected, last insert id 0", got.String())
				got, failure = p.stepRuns(c.src, c.call, false, [][]any{c.args})
				is.Equal(t, "", failure, c.src)
				is.True(t, got.failed != "", got.String())
				got, failure = p.step(exists, callExec, false)
				is.Equal(t, "", failure, c.src)
				is.Equal(t, "exec: 0 affected, last insert id 0", got.String())
			}
		}
		_, failure := p.step("", callCommit, false)
		is.Equal(t, "", failure)
		is.Equal(t, "", p.compareTables())

		// Through the pool, where the probes take a connection of their own, and where the count of a
		// statement that sets none, also of a run after the first, is not compared.
		p = newPair(t, newWorld(t), false, tally{})
		for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, 9223372036854775807)", "update t4 set v4 = 0 where v1 = 99"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		got, failure := p.step("insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = v4 + 1", callExec, false)
		is.Equal(t, "", failure)
		is.True(t, evaluated(got), got.String())
		_, failure = p.stepRuns("select * from t4", callPrepareExecRuns, false, [][]any{nil, nil, nil})
		is.Equal(t, "", failure)
	})

	t.Run("should fail an upsert's refusal that is none of the rules', a refusal that was due and not given, and an evaluation error that SQLite does not justify", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, nil)
		for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, null)", "insert into t4 values (2, 'b', 2.5, 7)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		// check compares s4ql's outcome got of src with the runs, and requires that it fails where fails.
		check := func(src string, runs [][]any, got outcome, fails bool) {
			t.Helper()
			failure := p.compare(src, callExec, false, runs, got, p.o)
			is.Equal(t, fails, failure != "", fmt.Sprint(src, " with the runs ", runs, " and the outcome ", got, ": ", failure))
		}
		const refused = "insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v3"
		refusal := run(t, p.s, callExec, refused, [][]any{nil}, s4qlText)
		is.Equal(t, "exec: exec failed with s4ql: not supported: the column excluded.v3 of type REAL for the column t4.v4 of type INT", refusal.String())
		check(refused, [][]any{nil}, refusal, false)

		// A refusal that is none of the rules', of a statement that the rules refuse, and of one that
		// they take; and a type refusal where a double-quoted missing column gets pinned SQLite's name
		// error first, in SET, in WHERE, and in RETURNING.
		wrong := refusal
		wrong.err = "s4ql: not supported: the column excluded.v2 of type TEXT for the column t4.v4 of type INT"
		check(refused, [][]any{nil}, wrong, true)
		check("insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v4", [][]any{nil}, refusal, true)
		for _, src := range []string{
			`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v3 returning "zz"`,
			`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v3, v2 = "zz"`,
			`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = excluded.v3 where "zz" = 'a'`,
		} {
			failure := p.compare(src, callExec, false, [][]any{nil}, refusal, p.o)
			is.True(t, strings.Contains(failure, `where the rule gives "one of []"`), fmt.Sprint(src, ": ", failure))
		}

		// An evaluation error of an expression with a column, which SQLite justifies on the row of the
		// conflict and not for another value or where the table has no row of the key, and of a constant.
		const onRow = "insert into t4 (v1, v3, v4) values (?, 0.5, ?) on conflict (v1) do update set v4 = v4 + excluded.v4"
		overflow := run(t, p.s, callExec, onRow, [][]any{{int64(2), int64(math.MaxInt64)}}, s4qlText)
		is.Equal(t, "exec: exec failed with s4ql: integer overflow in + (at offset 83)", overflow.String())
		check(onRow, [][]any{{int64(2), int64(math.MaxInt64)}}, overflow, false)
		check(onRow, [][]any{{int64(2), int64(1)}}, overflow, true)
		check(onRow, [][]any{{int64(9), int64(math.MaxInt64)}}, overflow, true)
		const constant = "insert into t4 (v1, v3, v4) values (9, 0.5, 1) on conflict (v1) do update set v4 = ? + 1"
		overflow = run(t, p.s, callExec, constant, [][]any{{int64(math.MaxInt64)}}, s4qlText)
		is.True(t, evaluated(overflow), overflow.String())
		check(constant, [][]any{{int64(math.MaxInt64)}}, overflow, false)
		check(constant, [][]any{{int64(1)}}, overflow, true)

		// An evaluation error where SQLite does not prepare the statement (missing table, non-key
		// target with a column-referencing operator, missing unquoted column) or where a double-quoted
		// missing column gets pinned SQLite's name error first (in SET, WHERE, or RETURNING).
		for _, c := range []struct {
			src, needle, want string
		}{
			{"insert into missing (v1) values (1) on conflict (v1) do update set v2 = 9223372036854775807 + 1", "9223372036854775807 + 1", "SQLite does not prepare"},
			{"insert into t4 (v1, v3, v4) values (2, 0.5, 9223372036854775807) on conflict (v2) do update set v4 = v4 + excluded.v4", "v4 + excluded.v4", "SQLite does not prepare"},
			{"insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = 9223372036854775807 + 1, v2 = zz", "9223372036854775807 + 1", "SQLite does not prepare"},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = 9223372036854775807 + 1, v2 = "zz"`, "9223372036854775807 + 1", "double-quoted missing column"},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = 9223372036854775807 + 1 where "zz" = 'a'`, "9223372036854775807 + 1", "double-quoted missing column"},
			{`insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v4 = 9223372036854775807 + 1 returning "zz"`, "9223372036854775807 + 1", "double-quoted missing column"},
		} {
			parsed, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.NotNil(t, upsertOf(parsed), c.src)
			at := strings.Index(c.src, c.needle)
			is.True(t, at >= 0, c.src)
			eval := outcome{call: callExec, failed: "exec", err: fmt.Sprintf("s4ql: integer overflow in + (at offset %v)", at)}
			failure := p.compare(c.src, callExec, false, [][]any{nil}, eval, p.o)
			is.True(t, strings.Contains(failure, c.want), fmt.Sprint(c.src, ": ", failure))
		}

		// A refusal of text, by the rules of text in an update, and one that the rules do not give.
		const text = "insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = excluded.v4 || v2"
		refusal = run(t, p.s, callExec, text, [][]any{nil}, s4qlText)
		is.Equal(t, "exec: exec failed with s4ql: not supported: column of type INT in a concatenation (at offset 76)", refusal.String())
		check(text, [][]any{nil}, refusal, false)
		wrong = refusal
		wrong.err = "s4ql: not supported: an expression of type text for the column t4.v2 of type TEXT"
		check(text, [][]any{nil}, wrong, true)

		// No error where a refusal was due, where SQLite converts the value that s4ql refuses, of DO
		// UPDATE and of the proposed row, also in a run of a prepared statement after one with an
		// evaluation error. They come last, since a rule that missed them would run them in SQLite.
		done := outcome{call: callExec, affected: "1", lastID: "0"}
		check(text, [][]any{nil}, done, true)
		check("insert into t4 (v1, v3) values (9, 0.5) on conflict (v1) do update set v4 = lower(excluded.v2)", [][]any{nil}, done, true)
		const due = "insert into t4 (v1, v3) values (1, 0.5) on conflict (v1) do update set v2 = 'a' where lower(v2) = ?"
		failure := p.compare(due, callExec, false, [][]any{{int64(1)}}, outcome{call: callExec, affected: "0", lastID: "0"}, p.o)
		is.True(t, strings.Contains(failure, "the rules refuse it"), failure)
		check("insert into t4 (v1, v3) values (1, 2.0) on conflict (v1) do update set v4 = excluded.v3", [][]any{nil}, done, true)
		check("insert into t4 (v1, v3, v4) values (9, 0.5, 2.0) on conflict (v1) do nothing", [][]any{nil}, done, true)
		// No error (or NOT NULL constraint failed) where an evaluation error was due, where SQLite
		// gives the same outcome: NULL of a division by zero on the row of the conflict, also in a
		// WHERE that QueryRow finds no row for, or masked by NOT NULL on the updated row; the row that
		// SQLite inserts without a conflict, or rejects with proposed-row NOT NULL, where a part
		// without a column fails; and the first run of a prepared statement whose second run fails
		// with an evaluation error.
		const parts = "insert into t4 (v1, v3, v4) values (?, 0.5, 1) on conflict (v1) do update set v4 = (2 / ?) + excluded.v4"
		second := run(t, p.s, callExec, parts, [][]any{{int64(9), int64(0)}}, s4qlText)
		is.True(t, evaluated(second), second.String())
		second.call = ""
		notNull := outcome{call: callExec, failed: "exec", err: "19/1299: NOT NULL constraint failed: t4.v3"}
		for _, c := range []struct {
			src  string
			call call
			runs [][]any
			got  outcome
		}{
			{"insert into t4 (v1, v3, v4) values (2, 0.5, 0) on conflict (v1) do update set v4 = v4 / excluded.v4", callExec, [][]any{nil}, done},
			{"insert into t4 (v1, v3, v4) values (2, 0.5, 0) on conflict (v1) do update set v4 = 1 where v4 / excluded.v4 = 1 returning v1", callQueryRow, [][]any{nil}, outcome{call: callQueryRow, failed: "scan", err: "no rows"}},
			{parts, callExec, [][]any{{int64(9), int64(0)}}, done},
			{parts, callPrepareExecRuns, [][]any{{int64(9), int64(0)}, {int64(9), int64(0)}}, outcome{call: callPrepareExecRuns, affected: "1", lastID: "0", next: []outcome{second}}},
			{"insert into t4 (v1, v3) values (2, 0.0) on conflict (v1) do update set v3 = 1.0 / excluded.v3", callExec, [][]any{nil}, notNull},
			{"insert into t4 (v1, v3, v4) values (2, 0.5, 0) on conflict (v1) do update set v3 = null, v4 = v4 / excluded.v4", callExec, [][]any{nil}, notNull},
			{"insert into t4 (v1, v3, v4) values (9, null, 1) on conflict (v1) do update set v4 = 1 / ?", callExec, [][]any{{int64(0)}}, notNull},
			{"insert into t4 (v1, v3, v4) values (9, null, 1) on conflict (v1) do update set v4 = 9223372036854775807 + 1", callExec, [][]any{nil}, notNull},
		} {
			failure := p.compare(c.src, c.call, false, c.runs, c.got, p.o)
			is.True(t, strings.Contains(failure, "SQLite shows the quirk of an operator of DO UPDATE"), fmt.Sprint(c.src, " ", c.got, ": ", failure))
		}
		// Valid NOT NULL outcomes with no due evaluation error still pass: proposed-row NOT NULL before
		// a column-referencing DO UPDATE operator, and updated-row NOT NULL whose DO UPDATE expressions
		// succeed.
		for _, src := range []string{
			"insert into t4 (v1, v3, v4) values (2, null, 0) on conflict (v1) do update set v4 = v4 / excluded.v4",
			"insert into t4 (v1, v3, v4) values (2, 0.5, 1) on conflict (v1) do update set v3 = null, v4 = v4 / excluded.v4",
		} {
			got := run(t, p.s, callExec, src, [][]any{nil}, s4qlText)
			is.Equal(t, notNull.String(), got.String(), src)
			check(src, [][]any{nil}, got, false)
		}
		const runsOf = "insert into t4 (v1, v3, v4) values (?, ?, ?) on conflict (v1) do update set v4 = v4 + excluded.v4"
		runs := [][]any{{int64(2), 0.5, int64(math.MaxInt64)}, {int64(1), 0.5, 2.0}}
		failed := run(t, p.s, callExec, runsOf, runs[:1], s4qlText)
		is.True(t, evaluated(failed), failed.String())
		failed.call, failed.next = callPrepareExecRuns, []outcome{{affected: "1", lastID: "0"}}
		failure = p.compare(runsOf, callPrepareExecRuns, false, runs, failed, p.o)
		is.True(t, strings.Contains(failure, "the rules refuse it"), failure)

		// Among several statements, a DO UPDATE refusal that SQLite accepts must still be refused.
		walk := func(src string, args []any, got outcome) string {
			t.Helper()
			parts, splitErr := stmt.Split(src)
			_, err := p.o.ExecContext(t.Context(), "savepoint walk")
			is.NotError(t, err)
			defer func() {
				_, err := p.o.ExecContext(t.Context(), "rollback to walk")
				is.NotError(t, err)
				_, err = p.o.ExecContext(t.Context(), "release walk")
				is.NotError(t, err)
			}()
			_, _, failure := p.severalWalk(src, false, parts, splitErr, args, got, p.o, nil)
			return failure
		}
		const severalUpsert = "insert into t4 (v1, v3) values (1, 2.0) on conflict (v1) do update set v4 = excluded.v3; select v1 from t4"
		failure = walk(severalUpsert, nil, done)
		is.True(t, strings.Contains(failure, "rules for a statement alone refuse"), failure)
		severalRefusal := run(t, p.s, callExec, severalUpsert, [][]any{nil}, s4qlText)
		is.True(t, severalRefusal.notSupported(), severalRefusal.String())
		is.Equal(t, "", walk(severalUpsert, nil, severalRefusal))
	})

	t.Run("should run goqite's receive with its scalar subquery, through Query and a prepared statement run several times, with rows that tie broken by goqite's index, and none on an empty queue", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			p := newPair(t, w, pinned, nil)
			goqite := "create table goqite (id text primary key, created text not null, updated text not null, queue text not null, " +
				"body blob not null, timeout text not null, received int not null default 0, priority int not null default 0) strict, without rowid"
			for _, src := range []string{goqite, "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			now := "2026-11-23T12:00:00.000Z"
			send := "insert into goqite (id, created, updated, queue, body, timeout, priority) values (?, ?, ?, ?, ?, ?, ?)"
			// m_2 and m_3 tie under goqite's ORDER BY of the receive, which its key, at the end of the
			// ORDER BY, orders.
			for _, m := range []struct {
				id, created string
				priority    int
			}{{"m_1", now, 0}, {"m_3", now, 1}, {"m_2", now, 1}, {"m_4", "2026-11-23T11:00:00.000Z", 0}} {
				_, failure := p.stepRuns(send, callExec, false, [][]any{{m.id, m.created, now, "default", []byte("body " + m.id), now, m.priority}})
				is.Equal(t, "", failure)
			}
			// goqite's receive without its arithmetic, which slice 15 does not have.
			receive := "update goqite set timeout = ? where queue = ? and id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created, id limit 1) returning id, body, received"
			later := "2026-11-23T12:01:00.000Z"
			got, failure := p.stepRuns(receive, callPrepareQuery, false, [][]any{{later, "default", "default", now, 3}})
			is.Equal(t, "", failure)
			is.EqualSlice(t, []string{`["string:m_2" "[]uint8:[98 111 100 121 32 109 95 50]" "int64:0"]`}, got.rows)
			// The timeout of m_2 is later now, so the next receives take m_3, m_4, and m_1, and then none.
			got, failure = p.stepRuns(receive, callPrepareExecRuns, false, [][]any{{later, "default", "default", now, 3}, {later, "default", "default", now, 3}, {later, "default", "default", now, 3}, {later, "default", "default", now, 3}})
			is.Equal(t, "", failure)
			is.Equal(t, "prepare, exec several times: 1 affected, last insert id 0; then: 1 affected, last insert id 0; then: 1 affected, last insert id 0; then: 0 affected, last insert id 0", got.String())
			is.Equal(t, "", p.compareTables())
			p.restart(true)
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should take each refusal of a scalar subquery that SQLite runs by s4ql's rule, under the excuse of its class, after the errors of the names", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			y := tally{}
			p := newPair(t, w, pinned, y)
			for _, src := range []string{t1, t3, t4, t5, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)", "insert into t3 values (1, 'b', 2.5)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			at := func(src, sub string) string { return fmt.Sprint(strings.Index(src, sub)) }
			for _, c := range []struct {
				src  string
				args []any
				// want is s4ql's error, kind the excuse, and want "" for one that the comparison takes.
				want, kind string
			}{
				{src: "select v1 from t4 where v1 = (select v2 from t1)", want: "s4ql: not supported: subquery 1, of the column t4.v2 of type TEXT, compared with the column t4.v1 of type INT", kind: excusedListedRefusal},
				{src: "delete from t4 where v1 = (select v1 from t1 order by v3)", want: "s4ql: not supported: column outside a subquery in its ORDER BY (at offset " + at("delete from t4 where v1 = (select v1 from t1 order by v3)", "v3)") + ")", kind: excusedCorrelated},
				{src: "select v1 from t4 where v2 = (select v1 from t1)", want: "s4ql: not supported: subquery 1, of the column t1.v1 of type INT, compared with the column t4.v2 of type TEXT", kind: excusedSubqueryType},
				{src: "update t4 set v2 = 'z' where v4 = (select v1 from t1) and (select v3 from t3) > v1", want: "s4ql: not supported: subquery 2, of the column t3.v3 of type REAL, compared with the column t4.v1 of type INT", kind: excusedSubqueryType},
				{src: "select v1 from t4 where v1 = (select v1 from t1 limit ?)", args: []any{int64(-1)}, want: "s4ql: not supported: argument 1, which is a negative integer, for LIMIT, which takes an integer from 0", kind: excusedSubqueryLimit},
				{src: "delete from t4 where v1 = ? and v1 = (select v1 from t1 limit ?)", args: []any{int64(1), "1"}, want: "s4ql: not supported: argument 2, which is text, for LIMIT, which takes an integer from 0", kind: excusedSubqueryLimit},
				{src: "update t4 set v2 = 'z' where v1 = (select * from t5) and v4 in (select -v1 from t3)", want: "1/1: sub-select returns 5 columns - expected 1"},
				{src: "update t4 set v2 = 'z' where v1 = (select * from t5) and v4 = (select * from t3)", want: "s4ql: not supported: second subquery of * of more than one column (at offset " + at("update t4 set v2 = 'z' where v1 = (select * from t5) and v4 = (select * from t3)", "(select * from t3)") + ")", kind: excusedWideSubqueries},
				{src: "select v1 from t4 where v1 = (select v1 from t1 where v1 = 'a')", want: "s4ql: not supported: a string literal compared with the column t1.v1 of type INT", kind: excusedType},
				{src: `select v1 from t4 where v1 = (select v1 from t1 where "nope" = 1)`, want: `1/1: no such column: "nope" - should this be a string literal in single-quotes?`, kind: excusedQuotedSubquery},
				{src: `delete from t4 where "nope" = 1 and v1 = (select v1 from nope)`, want: `1/1: no such column: "nope" - should this be a string literal in single-quotes?`, kind: excusedQuotedSubquery},
				// A LIMIT of a subquery whose ORDER BY does not hold the key of its table, which SQLite runs.
				{src: "select v1 from t4 where v1 = (select v1 from t1 limit 1)", want: "s4ql: not supported: LIMIT without ORDER BY (at offset " + at("select v1 from t4 where v1 = (select v1 from t1 limit 1)", "1)") + ")", kind: excusedOrder},
				{src: "delete from t4 where v1 = (select v1 from t3 order by v2 limit 1)", want: "s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset " + at("delete from t4 where v1 = (select v1 from t3 order by v2 limit 1)", "1)") + ")", kind: excusedOrder},
				{src: "update t4 set v2 = 'z' where v1 = (select v1 from t3 order by v3 desc limit 1)", want: "s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset " + at("update t4 set v2 = 'z' where v1 = (select v1 from t3 order by v3 desc limit 1)", "1)") + ")", kind: excusedOrder},
				// The errors of the names come first, and are compared with SQLite's; a decided subquery runs.
				{src: "select v1 from t4 where nope = (select v2 from t1)", want: "1/1: no such column: nope"},
				{src: "select v1 from t4 where v1 = (select v1 from t1 order by v1) and v2 = (select v2 from t3 order by v1 limit 1)"},
				{src: "update t4 set v2 = 'z' where v1 = (select * from t5) returning v1", want: "1/1: sub-select returns 5 columns - expected 1"},
			} {
				before := maps.Clone(y)
				got, failure := p.stepRuns(c.src, callQuery, false, [][]any{c.args})
				is.Equal(t, "", failure, c.src)
				is.Equal(t, c.want, got.err, c.src)
				for kind, n := range y {
					if strings.HasPrefix(kind, "excused: ") && n != before[kind] {
						is.Equal(t, "excused: "+c.kind, kind, c.src)
						is.Equal(t, before[kind]+1, n, c.src)
					}
				}
				if c.kind != "" {
					is.Equal(t, before["excused: "+c.kind]+1, y["excused: "+c.kind], c.src)
				}
			}
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should fail a statement that s4ql and SQLite both run whose LIMIT s4ql's rule refuses, also where s4ql fails with an evaluation error", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, nil)
		for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		// check compares the outcome got, given as s4ql's, of src with SQLite's, and requires that it
		// fails where fails, by the rule.
		check := func(src string, runs [][]any, got outcome, fails bool) {
			t.Helper()
			failure := p.compare(src, callQuery, false, runs, got, p.o)
			is.Equal(t, fails, failure != "", fmt.Sprint(src, " with the outcome ", got, ": ", failure))
			if fails {
				is.True(t, strings.Contains(failure, "s4ql's rule refuses it") && strings.Contains(failure, "\"s4ql: not supported: LIMIT "), failure)
			}
		}
		// The rows of the keyed query are the rows of the unkeyed ones on these tables of one row.
		const keyed = "select v1 from t4 where v1 = (select v1 from t1 order by v1 limit 1)"
		ran := run(t, p.s, callQuery, keyed, [][]any{nil}, s4qlText)
		is.Equal(t, "", ran.failed, ran.String())
		check(keyed, [][]any{nil}, ran, false)
		check("select v1 from t4 where v1 = (select v1 from t1 limit 1)", [][]any{nil}, ran, true)
		check("select v1 from t4 where v1 >= (select v1 from t1 order by v1 limit 1) limit 1", [][]any{nil}, ran, true)

		const constant = "select v1 from t4 where v1 = (select v1 from t1 order by v1 limit 1) and v4 = ? + 1"
		overflow := run(t, p.s, callQuery, constant, [][]any{{int64(math.MaxInt64)}}, s4qlText)
		is.True(t, evaluated(overflow), overflow.String())
		check(constant, [][]any{{int64(math.MaxInt64)}}, overflow, false)
		check("select v1 from t4 where v1 = (select v1 from t4 order by v4 limit 1) and v4 = ? + 1", [][]any{{int64(math.MaxInt64)}}, overflow, true)
	})

	t.Run("should take s4ql's ErrSubqueryRows where a computed subquery finds a second row in SQLite, and its value where it finds one row or none", func(t *testing.T) {
		w := newWorld(t)
		for _, pinned := range []bool{true, false} {
			y := tally{}
			p := newPair(t, w, pinned, y)
			for _, src := range []string{t1, t3, t4, "insert into t1 values (1)", "insert into t1 values (2)", "insert into t3 values (1, 'b', 2.5)", "insert into t4 values (1, 'a', 1.5, 1)", "insert into t4 values (2, 'b', 2.5, 2)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			for _, c := range []struct {
				src  string
				c    call
				args []any
				// fails is the start of the subquery that fails, at whose opening parenthesis s4ql's error
				// is, or "" for none, and rows are the rows of a query that does not fail.
				fails string
				rows  []string
				// evaluation is the start of the arithmetic that fails with s4ql's division by zero, at
				// whose left operand the error is, where it comes before any subquery's error.
				evaluation string
			}{
				{src: "select v1 from t4 where v1 = (select v1 from t1)", c: callQuery, fails: "(select"},
				{src: "select v1 from t4 where v1 >= (select v1 from t1 order by v1 desc)", c: callQueryRow, fails: "(select"},
				{src: "update t4 set v2 = 'z' where v1 = (select v1 from t1)", c: callExec, fails: "(select"},
				{src: "delete from t4 where (select v1 from t1 order by v1 limit ?) <= v1 returning v1", c: callQuery, args: []any{int64(2)}, fails: "(select"},
				// One row, and none.
				{src: "select v1 from t4 where v1 = (select v1 from t3)", c: callQuery, rows: []string{`["int64:1"]`}},
				{src: "select v1 from t4 where v1 = (select v1 from t1 where v1 > ?)", c: callQuery, args: []any{int64(5)}},
				{src: "update t4 set v2 = 'y' where v1 = (select v1 from t1 where v1 = 2) returning v2", c: callQuery, rows: []string{`["string:y"]`}},
				// LIMIT 1 under an ORDER BY with the key.
				{src: "select v1 from t4 where v1 = (select v1 from t1 order by v1 desc limit 1)", c: callQuery, rows: []string{`["int64:2"]`}},
				// The second of two subqueries finds two rows, after the first found one.
				{src: "select v1 from t4 where v1 = (select v1 from t3) and v4 = (select v1 from t1)", c: callQuery, fails: "(select v1 from t1)"},
				{src: "delete from t4 where v1 = (select v1 from t3) and v4 = (select v1 from t1)", c: callExec, fails: "(select v1 from t1)"},
				// Both subqueries find two rows: s4ql computes them in the order of the text, and the
				// error is that of the first.
				{src: "select v1 from t4 where v1 = (select v1 from t1) and v4 = (select v1 from t1 order by v1 desc)", c: callQuery, fails: "(select"},
				{src: "update t4 set v2 = 'x' where v4 >= (select v1 from t1 order by v1 desc) and (select v1 from t1) = v1", c: callExec, fails: "(select"},
				// The first fails by a division by zero in its first row, before its second, and the
				// second by its rows: the error is that of the first. And the reverse.
				{src: "select v1 from t4 where v1 = (select v1 from t1 where 10 / (v1 - 1) > 0) and v4 = (select v1 from t1)", c: callQuery, evaluation: "10 /"},
				{src: "delete from t4 where v1 = (select v1 from t1) and v4 = (select v1 from t1 where 10 / (v1 - 1) > 0)", c: callExec, fails: "(select"},
				// A select of LIMIT 0 computes no subquery, and one beside a condition that is never true
				// computes them.
				{src: "select v1 from t4 where v1 = (select v1 from t1) order by v1 limit 0", c: callQuery},
				{src: "select v1 from t4 where v1 = (select v1 from t1) and v4 = ?", c: callQuery, args: []any{nil}, fails: "(select"},
				{src: "delete from t4 where v1 is null and v1 = (select v1 from t1)", c: callExec, fails: "(select"},
			} {
				want := ""
				if c.fails != "" {
					want = fmt.Sprint("s4ql: subquery used as a value gave more than one row (at offset ", strings.Index(c.src, c.fails), ")")
				}
				before := y["excused: "+excusedSubqueryRows]
				got, failure := p.stepRuns(c.src, c.c, false, [][]any{c.args})
				is.Equal(t, "", failure, c.src)
				if c.evaluation != "" {
					is.Equal(t, fmt.Sprint("s4ql: division by zero in / (at offset ", strings.Index(c.src, c.evaluation), ")"), got.err, c.src)
					is.Equal(t, before, y["excused: "+excusedSubqueryRows], c.src)
					continue
				}
				is.Equal(t, want, got.err, c.src)
				if want != "" {
					is.True(t, subqueryRowsFailed(got), got.String())
					is.Equal(t, before+1, y["excused: "+excusedSubqueryRows], c.src)
					continue
				}
				is.Equal(t, before, y["excused: "+excusedSubqueryRows], c.src)
				if c.c == callQuery {
					is.EqualSlice(t, c.rows, got.rows, c.src)
				}
			}
			// s4ql refuses the SET of an update, of an integer for a column of type TEXT, before it computes
			// its subquery, whether the subquery finds two rows or one.
			for _, src := range []string{"update t4 set v2 = 1 where v1 = (select v1 from t1)", "update t4 set v2 = 1 where v1 = (select v1 from t3)"} {
				got, failure := p.stepRuns(src, callExec, false, [][]any{nil})
				is.Equal(t, "", failure, src)
				is.True(t, got.notSupported(), got.String())
			}
			// A prepared delete with RETURNING through Exec, whose first run fails and whose second
			// deletes a row, which SQLite counts by its rows.
			const runs = "delete from t4 where v1 = (select v1 from t1 where v1 >= ?) returning v1"
			got, failure := p.stepRuns(runs, callPrepareExecRuns, false, [][]any{{int64(1)}, {int64(2)}})
			is.Equal(t, "", failure)
			is.True(t, subqueryRowsFailed(got), got.String())
			is.Equal(t, "1", got.next[0].affected, got.String())
			is.Equal(t, "", p.compareTables())
			p.close()
		}
	})

	t.Run("should fail a subquery's value where SQLite finds two rows, and ErrSubqueryRows where it finds fewer, at another subquery, before a rule, or where nothing is computed", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), true, y)
		for _, src := range []string{t1, t3, t4, "insert into t1 values (1)", "insert into t1 values (2)", "insert into t3 values (1, 'b', 2.5)", "insert into t4 values (1, 'a', 1.5, 1)", "insert into t4 values (2, 'b', 2.5, 2)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		// check compares the outcome got, given as s4ql's, of src through c with SQLite's, and requires
		// that it fails where fails, with a message that holds why.
		check := func(src string, c call, got outcome, fails bool, why string) {
			t.Helper()
			failure := p.compare(src, c, false, [][]any{nil}, got, p.o)
			is.Equal(t, fails, failure != "", fmt.Sprint(src, " with the outcome ", got, ": ", failure))
			is.True(t, strings.Contains(failure, why), failure)
		}
		// A value where the subquery finds two rows, which SQLite gives as that of its first: the
		// outcome is that of the same statement with LIMIT 1, which SQLite gives too.
		first := run(t, p.s, callQuery, "select v1 from t4 where v1 = (select v1 from t1 order by v1 limit 1)", [][]any{nil}, s4qlText)
		is.EqualSlice(t, []string{`["int64:1"]`}, first.rows)
		check("select v1 from t4 where v1 = (select v1 from t1 order by v1)", callQuery, first, true, "so that it fails with")
		updated := run(t, p.s, callExec, "update t4 set v2 = v2 where v1 = (select v1 from t1 order by v1 limit 1)", [][]any{nil}, s4qlText)
		is.Equal(t, "exec: 1 affected, last insert id 0", updated.String())
		check("update t4 set v2 = v2 where v1 = (select v1 from t1 order by v1)", callExec, updated, true, "so that it fails with")

		// ErrSubqueryRows where the subquery finds one row, or none.
		const one = "select v1 from t4 where v1 = (select v1 from t3)"
		failed := outcome{call: callQuery, failed: "query", err: "s4ql: subquery used as a value gave more than one row (at offset 29)"}
		check(one, callQuery, failed, true, "each find one row or none")
		check("delete from t4 where v1 = (select v1 from t1 where v1 > 5)", callExec, outcome{call: callExec, failed: "exec", err: "s4ql: subquery used as a value gave more than one row (at offset 26)"}, true, "each find one row or none")
		// At the first of two subqueries, where the second finds two rows; and at the second.
		const two = "select v1 from t4 where v1 = (select v1 from t3) and v4 = (select v1 from t1)"
		check(two, callQuery, failed, true, "is not at subquery 2")
		failed.err = fmt.Sprint("s4ql: subquery used as a value gave more than one row (at offset ", strings.LastIndex(two, "("), ")")
		check(two, callQuery, failed, false, "")
		// Where a select of LIMIT 0 computes no subquery; beside a condition that is never true it
		// computes them.
		check("select v1 from t4 where v1 = (select v1 from t1) order by v1 limit 0", callQuery, outcome{call: callQuery, failed: "query", err: "s4ql: subquery used as a value gave more than one row (at offset 29)"}, true, "computes no subquery")
		check("select v1 from t4 where v1 = (select v1 from t1) and v4 = null", callQuery, outcome{call: callQuery, failed: "query", err: "s4ql: subquery used as a value gave more than one row (at offset 29)"}, false, "")
		// Where s4ql's rule refuses the statement first: a subquery of a column of another type.
		check("select v1 from t4 where v2 = (select v1 from t1)", callQuery, outcome{call: callQuery, failed: "query", err: "s4ql: subquery used as a value gave more than one row (at offset 29)"}, true, "refuses the statement first")
		// Where a value without a column is NULL, which does not keep s4ql from computing the subqueries.
		failure := p.compare("select v1 from t4 where v1 = (select v1 from t1) and v4 = ? + 1", callQuery, false, [][]any{{nil}}, outcome{call: callQuery, failed: "query", err: "s4ql: subquery used as a value gave more than one row (at offset 29)"}, p.o)
		is.Equal(t, "", failure)

		// The refusal of SET comes before the subqueries, so it is right whether the subquery finds one
		// row or two. SQLite's error of a row that the update writes comes after them, where one finds two
		// rows, as SQLite gives it with the value of the first row.
		set := run(t, p.s, callExec, "update t4 set v2 = 1 where v1 = (select v1 from t3)", [][]any{nil}, s4qlText)
		is.True(t, set.notSupported(), set.String())
		check("update t4 set v2 = 1 where v1 = (select v1 from t3)", callExec, set, false, "")
		check("update t4 set v2 = 1 where v1 = (select v1 from t1)", callExec, set, false, "")
		notNull := run(t, p.o, callExec, "update t3 set v2 = null where v1 = (select v1 from t1)", [][]any{nil}, mattnText)
		is.True(t, strings.Contains(notNull.err, "NOT NULL constraint failed"), notNull.String())
		check("update t3 set v2 = null where v1 = (select v1 from t1)", callExec, notNull, true, "so that it fails with")

		// Among several statements, a scalar subquery that finds two rows must fail with
		// ErrSubqueryRows even when a later statement fails, when the statement itself writes to
		// the subquery's table, or when the statement itself fails on a row constraint; a statement
		// that fails before its subqueries must neither fail the check nor record reach.
		walk := func(src string, args []any, got outcome) string {
			t.Helper()
			parts, splitErr := stmt.Split(src)
			_, err := p.o.ExecContext(t.Context(), "savepoint walk")
			is.NotError(t, err)
			defer func() {
				_, err := p.o.ExecContext(t.Context(), "rollback to walk")
				is.NotError(t, err)
				_, err = p.o.ExecContext(t.Context(), "release walk")
				is.NotError(t, err)
			}()
			_, _, failure := p.severalWalk(src, false, parts, splitErr, args, got, p.o, nil)
			return failure
		}
		noSuchTable := run(t, p.o, callExec, "insert into nosuch values (1)", [][]any{nil}, severalMattnText)
		is.True(t, strings.Contains(noSuchTable.err, "no such table: nosuch"), noSuchTable.String())
		failure = walk("select v1 from t4 where v1 = (select v1 from t1); insert into nosuch values (1)", nil, noSuchTable)
		is.True(t, strings.Contains(failure, "so that it fails with"), failure)
		failure = walk("delete from t1 where v1 = (select v1 from t1); insert into nosuch values (1)", nil, noSuchTable)
		is.True(t, strings.Contains(failure, "so that it fails with"), failure)
		failure = walk("update t3 set v2 = null where v1 = (select v1 from t1); select 1", nil, notNull)
		is.True(t, strings.Contains(failure, "so that it fails with"), failure)
		const judgedKey = "reached: statement whose subqueries each found one row or none, judged"
		beforeJudged := y[judgedKey]
		is.Equal(t, "", walk("select v1 from nosuch where v1 = (select v1 from t1); select 1", nil, noSuchTable))
		is.Equal(t, "", walk("select v1 from nosuch where v1 = (select v1 from t3); select 1", nil, noSuchTable))
		is.Equal(t, beforeJudged, y[judgedKey])
		is.Equal(t, "", walk("select v1 from t4 where v1 = (select v1 from t3); insert into nosuch values (1)", nil, noSuchTable))
		is.Equal(t, beforeJudged+1, y[judgedKey])
		is.Equal(t, "", p.compareTables())
	})

	t.Run("should fail an evaluation error or a constraint error where a type refusal is due first", func(t *testing.T) {
		p := newPair(t, newWorld(t), true, nil)
		for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, 1)"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure)
		}
		t.Run("update arithmetic division by zero before SET type refusal", func(t *testing.T) {
			const src = "update t4 set v2 = 1 / ?"
			divZero := outcome{call: callExec, failed: "exec", err: fmt.Sprint("s4ql: division by zero in / (at offset ", strings.Index(src, "1 /"), ")")}
			failure := p.compare(src, callExec, false, [][]any{{int64(0)}}, divZero, p.o)
			is.True(t, strings.Contains(failure, "the rules refuse it first") && strings.Contains(failure, "t4.v2 of type TEXT"), failure)
		})
		t.Run("upsert DO UPDATE division by zero before proposed row type refusal", func(t *testing.T) {
			const src = "insert into t4 (v1, v2, v3, v4) values (7, 1, 0.5, 1) on conflict (v1) do update set v4 = (2 / ?) + excluded.v4"
			divZero := outcome{call: callExec, failed: "exec", err: fmt.Sprint("s4ql: division by zero in / (at offset ", strings.Index(src, "2 /"), ")")}
			failure := p.compare(src, callExec, false, [][]any{{int64(0)}}, divZero, p.o)
			is.True(t, strings.Contains(failure, "the rules refuse it first") && strings.Contains(failure, "t4.v2 of type TEXT"), failure)
		})
		t.Run("update NOT NULL before SET type refusal", func(t *testing.T) {
			const src = "update t4 set v3 = null, v2 = 1"
			notNull := run(t, p.o, callExec, src, [][]any{nil}, mattnText)
			is.True(t, strings.Contains(notNull.err, "NOT NULL constraint failed: t4.v3"), notNull.String())
			failure := p.compare(src, callExec, false, [][]any{nil}, notNull, p.o)
			is.True(t, strings.Contains(failure, "s4ql's rule refuses it first") && strings.Contains(failure, "t4.v2 of type TEXT"), failure)
		})
		t.Run("precedence of plain INSERT NOT NULL, double-quoted missing column, and read-only transaction", func(t *testing.T) {
			got, failure := p.step("insert into t4 (v1, v2, v3, v4) values (7, 1, null, 1)", callExec, false)
			is.Equal(t, "", failure)
			is.True(t, strings.Contains(got.err, "NOT NULL constraint failed: t4.v3"), got.String())
			got, failure = p.step(`update t4 set v2 = 1 where "missing" = 1`, callExec, false)
			is.Equal(t, "", failure)
			is.True(t, strings.Contains(got.err, `no such column: "missing"`), got.String())
			_, failure = p.step("", callBeginReadOnly, false)
			is.Equal(t, "", failure)
			got, failure = p.step("update t4 set v2 = 1 where v1 = 1", callExec, false)
			is.Equal(t, "", failure)
			is.True(t, strings.Contains(got.err, "readonly"), got.String())
			_, failure = p.step("", callRollback, false)
			is.Equal(t, "", failure)
			is.Equal(t, "", p.compareTables())
		})
	})

	t.Run("should judge select lists and EXISTS writes, QueryRow, multi-run calls, arguments, read-only refusals, runner dispatch, and double-quoted columns", func(t *testing.T) {
		w := newWorld(t)

		t.Run("checkListed checks RowsAffected and LastInsertId of writes with EXISTS on single-run and multi-run calls", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)", "insert into t4 values (2, 'b', 2.5, 2)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Single-run UPDATE with EXISTS: wrong RowsAffected must fail.
			wrongUpdate := outcome{call: callExec, affected: "99", lastID: "0"}
			failure := p.compare("update t4 set v2 = 'x' where exists (select * from t1)", callExec, false, [][]any{nil}, wrongUpdate, p.o)
			is.True(t, failure != "", "expected wrong RowsAffected on UPDATE with EXISTS to fail")
			// Single-run DELETE with EXISTS: wrong RowsAffected must fail.
			wrongDelete := outcome{call: callExec, affected: "0", lastID: "0"}
			failure = p.compare("delete from t4 where v1 = 1 and exists (select * from t1)", callExec, false, [][]any{nil}, wrongDelete, p.o)
			is.True(t, failure != "", "expected wrong RowsAffected on DELETE with EXISTS to fail")

			// Multi-run write loop: run 0 excused (not supported), run 1 has wrong RowsAffected.
			p2 := newPair(t, w, true, nil)
			defer p2.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := p2.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			const multiSrc = "update t4 set v2 = 'z' where exists (select * from t1 where v1 = ?)"
			runs := [][]any{{"bad"}, {int64(1)}}
			refused := run(t, p2.s, callExec, multiSrc, runs[:1], s4qlText)
			is.True(t, refused.notSupported(), refused.String())
			wrongMulti := outcome{
				call:   callPrepareExecRuns,
				failed: "exec",
				err:    refused.err,
				next:   []outcome{{affected: "99", lastID: "0"}},
			}
			failure = p2.compare(multiSrc, callPrepareExecRuns, false, runs, wrongMulti, p2.o)
			is.True(t, failure != "", "expected wrong RowsAffected on run 1 of multi-run UPDATE with EXISTS to fail")

			// Positive: real multi-run UPDATE with EXISTS (run 0 refused, run 1 updates 1 row) passes.
			p3 := newPair(t, w, true, nil)
			defer p3.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := p3.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			got, failure := p3.stepRuns(multiSrc, callPrepareExecRuns, false, runs)
			is.Equal(t, "", failure)
			is.True(t, got.notSupported(), got.String())
			is.Equal(t, "1", got.next[0].affected, got.String())
			is.Equal(t, "", p3.compareTables())
		})

		t.Run("checkListed checks the QueryRow value of EXISTS on selects without and with FROM", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				"create table migrations (version text primary key) strict, without rowid",
				"insert into migrations values ('1')",
				t4,
				"insert into t4 values (1, 'a', 1.5, 1)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Positive: real QueryRow on select without FROM passes and gives 1.
			got, failure := p.step("select exists (select * from migrations)", callQueryRow, false)
			is.Equal(t, "", failure)
			is.EqualSlice(t, []string{`["int64:1"]`}, got.rows)

			// Negative: wrong QueryRow value (0 instead of 1) without FROM must fail.
			wrongZero := outcome{call: callQueryRow, rows: []string{`["int64:0"]`}}
			failure = p.compare("select exists (select * from migrations)", callQueryRow, false, [][]any{nil}, wrongZero, p.o)
			is.True(t, failure != "", "expected wrong QueryRow value on select exists without FROM to fail")

			// Negative: wrong QueryRow value (0 instead of 1) with FROM must fail.
			failure = p.compare("select exists (select * from migrations) from t4", callQueryRow, false, [][]any{nil}, wrongZero, p.o)
			is.True(t, failure != "", "expected wrong QueryRow value on select exists with FROM to fail")
		})

		t.Run("multi-run callPrepareExecRuns and unsupported Go arguments in compare and checkListed", func(t *testing.T) {
			y := tally{}
			p := newPair(t, w, true, y)
			defer p.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}

			// A select list: run 0 fails by the rules (division by zero), run 1 wrong must fail.
			const selExpr = "select 10 / ?"
			selDivZero := run(t, p.s, callExec, selExpr, [][]any{{int64(0)}}, s4qlText)
			is.True(t, evaluated(selDivZero), selDivZero.String())
			wrongRun1 := outcome{
				call:   callPrepareExecRuns,
				failed: "exec",
				err:    selDivZero.err,
				next:   []outcome{{failed: "exec", err: "1/1: bogus error"}},
			}
			failure := p.compare(selExpr, callPrepareExecRuns, false, [][]any{{int64(0)}, {int64(2)}}, wrongRun1, p.o)
			is.True(t, failure != "", "expected checkListed to fail when run 0 fails by the rules and run 1 is wrong")

			// A select list: run 0 ok, run 1 evaluation error must pass.
			got, failure := p.stepRuns(selExpr, callPrepareExecRuns, false, [][]any{{int64(2)}, {int64(0)}})
			is.Equal(t, "", failure)
			is.Equal(t, "", got.failed, got.String())
			is.True(t, evaluated(got.next[0]), got.String())

			// EXISTS: run 0 fails by the rules (division by zero), run 1 wrong must fail.
			const existsExpr = "select exists (select * from t4 where v1 = 10 / ?)"
			exDivZero := run(t, p.s, callExec, existsExpr, [][]any{{int64(0)}}, s4qlText)
			is.True(t, evaluated(exDivZero), exDivZero.String())
			wrongExistsRun1 := outcome{
				call:   callPrepareExecRuns,
				failed: "exec",
				err:    exDivZero.err,
				next:   []outcome{{failed: "exec", err: "1/1: bogus error"}},
			}
			failure = p.compare(existsExpr, callPrepareExecRuns, false, [][]any{{int64(0)}, {int64(2)}}, wrongExistsRun1, p.o)
			is.True(t, failure != "", "expected checkListed to fail on EXISTS when run 0 fails by the rules and run 1 is wrong")

			// EXISTS: run 0 ok, run 1 evaluation error must pass.
			got, failure = p.stepRuns(existsExpr, callPrepareExecRuns, false, [][]any{{int64(2)}, {int64(0)}})
			is.Equal(t, "", failure)
			is.Equal(t, "", got.failed, got.String())
			is.True(t, evaluated(got.next[0]), got.String())

			// wrongArguments on run 1 (not run 0) is judged by SQLite's count of parameters: s4ql's error
			// with both numbers passes, and one with another count fails.
			rightArgRun1 := outcome{
				call:     callPrepareExecRuns,
				affected: "1",
				lastID:   "0",
				next:     []outcome{{failed: "exec", err: wrongArguments + "2 for a statement with 1 parameter"}},
			}
			failure = p.compare(existsExpr, callPrepareExecRuns, false, [][]any{{int64(2)}, {int64(2), int64(3)}}, rightArgRun1, p.o)
			is.Equal(t, "", failure)
			wrongArgRun1 := rightArgRun1
			wrongArgRun1.next = []outcome{{failed: "exec", err: wrongArguments + "2 for a statement with 2 parameters"}}
			failure = p.compare(existsExpr, callPrepareExecRuns, false, [][]any{{int64(2)}, {int64(2), int64(3)}}, wrongArgRun1, p.o)
			is.True(t, strings.Contains(failure, "SQLite counts 1 parameters"), failure)

			// Unsupported Go arguments (NaN, overflowing uint64) are refused by the rule before anything else.
			for _, tc := range []struct {
				src  string
				args []any
			}{
				{src: "select ? + 1", args: []any{math.NaN()}},
				{src: "select ? + 1", args: []any{uint64(math.MaxUint64)}},
				{src: "select exists (select * from t1 where v1 = ?)", args: []any{math.NaN()}},
				{src: "select exists (select * from t1 where v1 = ?)", args: []any{uint64(math.MaxUint64)}},
			} {
				beforeArg := y["excused: "+excusedArgument]
				got, failure := p.stepRuns(tc.src, callQuery, false, [][]any{tc.args})
				is.Equal(t, "", failure, tc.src)
				is.True(t, got.notSupported(), got.String())
				is.Equal(t, beforeArg+1, y["excused: "+excusedArgument], tc.src)
				// Accepting an unsupported Go argument instead of refusing it must fail.
				bogusOk := outcome{call: callQuery, columns: "c", types: "", rows: []string{`["int64:1"]`}}
				failure = p.compare(tc.src, callQuery, false, [][]any{tc.args}, bogusOk, p.o)
				is.True(t, strings.Contains(failure, "the rule refuses the arguments"), failure)
			}
		})

		t.Run("refused UPDATE and DELETE with EXISTS in a read-only transaction", func(t *testing.T) {
			y := tally{}
			p := newPair(t, w, true, y)
			defer p.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			_, failure := p.step("", callBeginReadOnly, false)
			is.Equal(t, "", failure)
			for _, src := range []string{
				"delete from t4 where v1 = 'a' and exists (select * from t1)",
				"delete from t4 where exists (select * from t1 where v1 = 'a')",
				"update t4 set v2 = 'z' where exists (select * from t1 where v1 = 'a')",
			} {
				before := y["excused: "+excusedListedRefusal]
				got, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure, src)
				is.True(t, got.notSupported(), got.String())
				is.Equal(t, before+1, y["excused: "+excusedListedRefusal], src)
			}
			// A write whose where has no type to refuse gets SQLite's error of the write, and no excuse.
			before := y["excused: "+excusedListedRefusal]
			got, failure := p.step("update t4 set v2 = 1 where exists (select * from t1)", callExec, false)
			is.Equal(t, "", failure)
			is.Equal(t, "8/8: attempt to write a readonly database", got.err)
			is.Equal(t, before, y["excused: "+excusedListedRefusal])
			// Negative: a refusal that is no refusal of a type of where, in a read-only transaction, must fail.
			bogusType := outcome{call: callExec, failed: "exec", err: "s4ql: not supported: bogus"}
			failure = p.compare("update t4 set v2 = 1 where exists (select * from t1)", callExec, false, [][]any{nil}, bogusType, inTx{Tx: p.tx.o, outer: p.o})
			is.True(t, failure != "", "expected a refusal that is no refusal of a type of where in a read-only tx to fail")
			// Negative: a refusal where SQLite fails on a missing table (not readonly) must still fail.
			bogusRefusal := outcome{call: callExec, failed: "exec", err: "s4ql: not supported: bogus"}
			failure = p.compare("delete from t4 where exists (select * from nosuch)", callExec, false, [][]any{nil}, bogusRefusal, inTx{Tx: p.tx.o, outer: p.o})
			is.True(t, failure != "", "expected refusal on missing table in read-only tx to fail")
			// Negative: an evaluation error on a write with EXISTS in a read-only tx must fail.
			bogusEval := outcome{call: callExec, failed: "exec", err: "s4ql: division by zero in / (at offset 0)"}
			failure = p.compare("delete from t4 where exists (select * from t1)", callExec, false, [][]any{nil}, bogusEval, inTx{Tx: p.tx.o, outer: p.o})
			is.True(t, failure != "", "expected evaluation error on write with EXISTS in read-only tx to fail")
			_, failure = p.step("", callRollback, false)
			is.Equal(t, "", failure)
		})

		t.Run("shared inTx, RETURNING, and unpinned pool runner dispatch in checkListed", func(t *testing.T) {
			// RETURNING through callExec after a prior statement with a different RowsAffected count.
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)", "insert into t4 values (2, 'b', 2.5, 2)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Prior insert had 1 affected; UPDATE affects 2 rows with RETURNING.
			got, failure := p.step("update t4 set v2 = 'z' where exists (select * from t1) returning v1", callExec, false)
			is.Equal(t, "", failure)
			is.Equal(t, "2", got.affected, got.String())
			// QueryRow on write with EXISTS and RETURNING.
			got, failure = p.step("delete from t4 where v1 = 1 and exists (select * from t1) returning v1", callQueryRow, false)
			is.Equal(t, "", failure)
			is.EqualSlice(t, []string{`["int64:1"]`}, got.rows)

			// inTx + callStmtExec on select list and EXISTS select, followed by drop table in the same tx.
			_, failure = p.step("", callBegin, false)
			is.Equal(t, "", failure)
			_, failure = p.step("select v1 + 1 from t4", callStmtExec, false)
			is.Equal(t, "", failure)
			_, failure = p.step("select exists (select * from t1) from t4", callStmtExec, false)
			is.Equal(t, "", failure)
			_, failure = p.step("drop table t4", callExec, false)
			is.Equal(t, "", failure)
			_, failure = p.step("", callRollback, false)
			is.Equal(t, "", failure)

			// Unpinned pool: table created inside tx, queried via callStmtQuery on select list and EXISTS.
			y := tally{}
			pu := newPair(t, w, false, y)
			defer pu.close()
			_, failure = pu.step("", callBegin, false)
			is.Equal(t, "", failure)
			_, failure = pu.step("create table tx_only (k int primary key) strict, without rowid", callExec, false)
			is.Equal(t, "", failure)
			_, failure = pu.step("insert into tx_only values (1)", callExec, false)
			is.Equal(t, "", failure)
			// They are judged by the rules on the tables of the transaction, and need no excuse.
			beforeOutside := y["excused: "+excusedOutside]
			_, failure = pu.step("select k + 1 from tx_only", callStmtQuery, false)
			is.Equal(t, "", failure)
			_, failure = pu.step("select exists (select * from tx_only)", callStmtQuery, false)
			is.Equal(t, "", failure)
			is.Equal(t, beforeOutside, y["excused: "+excusedOutside])
			_, failure = pu.step("", callRollback, false)
			is.Equal(t, "", failure)
		})

		t.Run("checkListed gives the pinned build's error of a missing double-quoted column", func(t *testing.T) {
			y := tally{}
			p := newPair(t, w, true, y)
			defer p.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Negative: bogus double-quoted column error when no double-quoted column is missing must fail.
			bogusQuery := outcome{call: callQuery, failed: "query", err: `1/1: no such column: "bogus" - should this be a string literal in single-quotes?`}
			bogusExec := outcome{call: callExec, failed: "exec", err: `1/1: no such column: "bogus" - should this be a string literal in single-quotes?`}
			for _, tc := range []struct {
				src string
				c   call
				got outcome
			}{
				{src: "select exists (select * from t1)", c: callQuery, got: bogusQuery},
				{src: "delete from t4 where exists (select * from t1)", c: callExec, got: bogusExec},
				{src: `select "v1" from t4 where exists (select * from t1)`, c: callQuery, got: outcome{call: callQuery, failed: "query", err: `1/1: no such column: "v1" - should this be a string literal in single-quotes?`}},
				{src: `select "nope" from t4 where exists (select * from t1)`, c: callQuery, got: bogusQuery},
			} {
				failure := p.compare(tc.src, tc.c, false, [][]any{nil}, tc.got, p.o)
				is.True(t, failure != "", tc.src)
			}
			// Positive: actual missing double-quoted columns in outer select, without FROM, subquery, and writes pass.
			pPos := newPair(t, w, true, y)
			defer pPos.close()
			for _, src := range []string{t1, t4, "insert into t1 values (1)", "insert into t4 values (1, 'a', 1.5, 1)"} {
				_, failure := pPos.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			for _, tc := range []struct {
				src  string
				c    call
				name string // the missing name, "nope" if empty
			}{
				{src: `select "nope", exists (select * from t1)`, c: callQuery},
				{src: `select exists (select "nope" from t1)`, c: callQuery},
				{src: `select v1 as "x", exists (select * from t1 where "x" = 1) from t4`, c: callQuery, name: "x"},
				{src: `select v1 from t4 where "nope" = 1 and exists (select * from t1)`, c: callQuery},
				{src: `delete from t4 where "nope" = 1 and exists (select * from t1)`, c: callExec},
				{src: `update t4 set v2 = 'z' where exists (select "nope" + 1 from t1)`, c: callExec},
			} {
				const pinned = "reached: listed: SQLite's error when it prepares the text"
				before := y[pinned]
				got, failure := pPos.step(tc.src, tc.c, false)
				is.Equal(t, "", failure, tc.src)
				name := cmp.Or(tc.name, "nope")
				is.Equal(t, fmt.Sprintf(`1/1: no such column: "%v" - should this be a string literal in single-quotes?`, name), got.err, tc.src)
				is.Equal(t, before+1, y[pinned], tc.src)
			}
		})

		t.Run("openWrite handles writes with EXISTS and RETURNING", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				t1, t4,
				"insert into t1 values (1)",
				"insert into t1 values (2)",
				"insert into t4 values (1, 'a', 1.5, 1)",
				"insert into t4 values (2, 'b', 2.5, 2)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			_, failure := p.step("", callBegin, false)
			is.Equal(t, "", failure)
			got, failure := p.step("delete from t4 where exists (select * from t1) returning v1", callQueryOpen, false)
			is.Equal(t, "", failure, "callQueryOpen on DELETE with EXISTS and 2 rows in t1")
			is.Equal(t, "", got.failed)
			is.Equal(t, 1, len(got.rows))
			_, failure = p.step("", callCommit, false)
			is.Equal(t, "", failure)
			is.Equal(t, "", p.compareTables())

			// Negative: listedOpenWrite must catch missed prepare errors, SelectListRefusals, constant/EXISTS/row eval errors, and scalar ErrSubqueryRows.
			pNeg := newPair(t, w, true, nil)
			defer pNeg.close()
			for _, src := range []string{
				t1, t4,
				"insert into t1 values (1)",
				"insert into t1 values (2)",
				"insert into t4 values (1, 'a', 1.5, 1)",
			} {
				_, failure := pNeg.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			bogusRow := outcome{call: callQueryOpen, columns: "v1", types: "INT", rows: []string{`["int64:1"]`}, scans: []string{`["int64:1"]`}}
			for _, tc := range []struct {
				src  string
				args []any
				want string
			}{
				{src: `delete from t4 where "nope" = 1 and exists (select * from t1) returning v1`, want: "the pinned build of SQLite gives"},
				{src: "delete from t4 where exists (select v2 + 1 from t4) returning v1", want: "the rules refuse it"},
				{src: "delete from t4 where exists (select * from t1 order by v2) returning v1", want: "the rules refuse it"},
				{src: "delete from t4 where v1 = 1 / ? and exists (select * from t1) returning v1", args: []any{int64(0)}, want: "an expression without a column fails first"},
				{src: "delete from t4 where exists (select * from t1 where 1 / (v1 - 1) = 0) returning v1", want: "subquery 1 fails first"},
				{src: "delete from t4 where v1 = (select v1 from t1) and exists (select * from t1) returning v1", want: "subquery 1 fails first, as it finds two rows"},
				{src: "update t4 set v4 = 1 / (v1 - 1) where exists (select * from t1) returning v1", want: "was due"},
			} {
				st, err := stmt.Check(tc.src)
				is.NotError(t, err, tc.src)
				_, failure := pNeg.listedOpenWrite(tc.src, st, tc.args, bogusRow, pNeg.o)
				is.True(t, strings.Contains(failure, tc.want), tc.src+": "+failure)
			}
		})

		t.Run("severalWalk and refusedAlone handle EXISTS, select lists, and double-quoted missing columns", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				t1, t4,
				"insert into t1 values (1)",
				"insert into t1 values (2)",
				"insert into t4 values (1, 'a', 1.5, 1)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}

			// Multi-statement Exec with EXISTS followed by a double-quoted missing column.
			got, failure := p.step(`select v1 from t4 where exists (select * from t1); select "nope"`, callExec, false)
			is.Equal(t, "", failure)
			is.Equal(t, `1/1: no such column: "nope" - should this be a string literal in single-quotes?`, got.err)

			// Multi-statement Exec starting with a double-quoted missing column without FROM.
			got, failure = p.step(`select "nope"; select 1`, callExec, false)
			is.Equal(t, "", failure)
			is.Equal(t, `1/1: no such column: "nope" - should this be a string literal in single-quotes?`, got.err)

			// Multi-statement Exec with EXISTS over a 2-row table must not falsely fail with ErrSubqueryRows.
			got, failure = p.step("select exists (select * from t1); select 1", callExec, false)
			is.Equal(t, "", failure)
			is.Equal(t, "", got.failed)

			// Refused select-list in multi-statement Exec: real s4ql refuses and passes.
			got, failure = p.step("select v2 + 1 from t4; select 1", callExec, false)
			is.Equal(t, "", failure)
			is.True(t, got.notSupported(), got.String())

			// Negative: s4ql wrongly succeeding on a refused select-list in multi-statement Exec must fail.
			for _, src := range []string{
				"select v2 + 1 from t4; select 1",
				"select v1 as a from t4 where a = 1; select 1",
				"select exists (select v2 + 1 from t4); select 1",
				`select "nope"; select 1`,
			} {
				parts, splitErr := stmt.Split(src)
				is.NotError(t, splitErr, src)
				_, _, failure := p.severalWalk(src, false, parts, splitErr, nil, outcome{call: callExec, affected: "0", lastID: "0"}, p.o, nil)
				is.True(t, failure != "", src)
			}

			// Negative: s4ql wrongly adding a column to a table that the transaction emptied must fail.
			_, failure = p.step("", callBegin, false)
			is.Equal(t, "", failure)
			emptied := "delete from t4; alter table t4 add v9 int not null"
			emptiedParts, splitErr := stmt.Split(emptied)
			is.NotError(t, splitErr)
			_, _, failure = p.severalWalk(emptied, false, emptiedParts, splitErr, nil, outcome{call: callExec, affected: "1", lastID: "0"}, p.tx.o, nil)
			is.True(t, strings.Contains(failure, "which its rules for a statement alone refuse with"), failure)
			_, failure = p.step("", callRollback, false)
			is.Equal(t, "", failure)

			// Negative: wrong error on select "nope"; select 1 must fail.
			src := `select "nope"; select 1`
			parts, splitErr := stmt.Split(src)
			is.NotError(t, splitErr)
			_, _, failure = p.severalWalk(src, false, parts, splitErr, nil, outcome{call: callExec, failed: "exec", err: "1/1: no such table: bogus"}, p.o, nil)
			is.True(t, failure != "", "wrong error on select \"nope\"; select 1")
		})

		t.Run("listedWrite rejects non-key UPDATE or non-PRIMARYKEY UNIQUE excuse on NOT NULL collision", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				t1,
				"create table t_nn (v1 int primary key, v2 int not null) strict, without rowid",
				"insert into t1 values (1)",
				"insert into t_nn values (1, 10)",
				"insert into t_nn values (2, 20)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Non-key UPDATE where row 1 changes and row 2 divides by zero (SQLite gives NOT NULL 19/1299).
			// A buggy s4ql returning UNIQUE (19/1555) must FAIL because the statement does not assign the primary key.
			nonKeySrc := "update t_nn set v2 = 1 / (v1 - 2) where exists (select * from t1)"
			bogusPK := outcome{call: callExec, failed: "exec", err: "19/1555: UNIQUE constraint failed: t_nn.v1"}
			failure := p.compare(nonKeySrc, callExec, false, [][]any{nil}, bogusPK, p.o)
			is.True(t, failure != "", "non-key UPDATE returning UNIQUE must fail")

			// Key-updating UPDATE returning non-PRIMARYKEY UNIQUE (19/2067) must FAIL too.
			keySrc := "update t_nn set v1 = v1 + 1, v2 = 1 / (v1 - 2) where exists (select * from t1)"
			bogusUnique := outcome{call: callExec, failed: "exec", err: "19/2067: UNIQUE constraint failed: t_nn.v1"}
			failure = p.compare(keySrc, callExec, false, [][]any{nil}, bogusUnique, p.o)
			is.True(t, failure != "", "key UPDATE returning 19/2067 instead of 19/1555 must fail")
		})

		t.Run("listedRun checks two-wide-star subquery refusal before SQLite's prepare error", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				t1, t3, t4, t5,
				"insert into t1 values (1)",
				"insert into t3 values (1, 'a', 1.5)",
				"insert into t4 values (1, 'a', 1.5, 1)",
				"insert into t5 values (1, 'a', 1.5, x'01', 1)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Two wide scalar * subqueries beside EXISTS: s4ql refuses the second before SQLite's sub-select error.
			twoWide := "update t4 set v2 = 'z' where exists (select * from t1) and v1 = (select * from t5) and v4 = (select * from t3)"
			got, failure := p.step(twoWide, callExec, false)
			is.Equal(t, "", failure, twoWide)
			is.True(t, strings.Contains(got.err, "second subquery of * of more than one column"), got.String())

			// Negative: returning SQLite's sub-select error instead of the refusal must fail.
			wrongErr := outcome{call: callExec, failed: "exec", err: "1/1: sub-select returns 3 columns - expected 1"}
			failure = p.compare(twoWide, callExec, false, [][]any{nil}, wrongErr, p.o)
			is.True(t, failure != "", "expected two-wide-star refusal to be required")

			// Control: one wide EXISTS (*) + one wide scalar (*) is only one wide scalar subquery, so SQLite's error applies.
			oneWide := "update t4 set v2 = 'z' where exists (select * from t5) and v1 = (select * from t3)"
			got, failure = p.step(oneWide, callExec, false)
			is.Equal(t, "", failure, oneWide)
			is.Equal(t, "1/1: sub-select returns 3 columns - expected 1", got.err)
		})

		t.Run("negative checkListed oracle checks", func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, src := range []string{
				t1, t4,
				"insert into t1 values (1)",
				"insert into t1 values (2)",
				"insert into t4 values (1, 'a', 1.5, 10)",
				"insert into t4 values (2, 'b', 2.5, 20)",
			} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}

			// listedColumns: wrong column name and wrong column type must fail.
			colSrc := "select v1 + 1 as total from t4 where v1 = 1"
			realCol := run(t, p.s, callQuery, colSrc, [][]any{nil}, s4qlText)
			is.Equal(t, "", realCol.failed)
			wrongName := realCol
			wrongName.columns = "wrong"
			failure := p.compare(colSrc, callQuery, false, [][]any{nil}, wrongName, p.o)
			is.True(t, strings.Contains(failure, "the columns are"), failure)
			wrongType := realCol
			wrongType.types = "INT"
			failure = p.compare(colSrc, callQuery, false, [][]any{nil}, wrongType, p.o)
			is.True(t, strings.Contains(failure, "the columns are"), failure)

			// listedSorted: wrong row order must fail.
			sortSrc := "select v1, v1 * -1 as neg from t4 order by neg"
			realSort := run(t, p.s, callQuery, sortSrc, [][]any{nil}, s4qlText)
			is.Equal(t, "", realSort.failed)
			is.Equal(t, 2, len(realSort.rows))
			swapped := realSort
			swapped.rows = []string{realSort.rows[1], realSort.rows[0]}
			swapped.scans = []string{realSort.scans[1], realSort.scans[0]}
			failure = p.compare(sortSrc, callQuery, false, [][]any{nil}, swapped, p.o)
			is.True(t, strings.Contains(failure, "in their order"), failure)

			// listedGiven: wrong failure stage and wrong r.before must fail.
			failSrc := "select 10 / (v1 - 2) from t4 order by v1"
			realFail := run(t, p.s, callQuery, failSrc, [][]any{nil}, s4qlText)
			is.Equal(t, "rows", realFail.failed)
			is.Equal(t, 1, len(realFail.before))
			wrongStage := realFail
			wrongStage.failed = "query"
			failure = p.compare(failSrc, callQuery, false, [][]any{nil}, wrongStage, p.o)
			is.True(t, strings.Contains(failure, "by the rules of order the first failure is"), failure)
			missingBefore := realFail
			missingBefore.before = nil
			failure = p.compare(failSrc, callQuery, false, [][]any{nil}, missingBefore, p.o)
			is.True(t, strings.Contains(failure, "before its failure"), failure)
			wrongBefore := realFail
			wrongBefore.before = []string{`["int64:999"]`}
			failure = p.compare(failSrc, callQuery, false, [][]any{nil}, wrongBefore, p.o)
			is.True(t, strings.Contains(failure, "before its failure"), failure)

			// listedOutcome: missed ErrSubqueryRows must fail.
			subRowsSrc := "select v1 + 1 from t4 where v1 = (select v1 from t1)"
			bogusOk := outcome{call: callQuery, columns: "v1 + 1", types: "", rows: []string{`["int64:2"]`}, scans: []string{`["int64:2"]`}}
			failure = p.compare(subRowsSrc, callQuery, false, [][]any{nil}, bogusOk, p.o)
			is.True(t, strings.Contains(failure, "fails first, as it finds two rows"), failure)

			// listedRun: missed SelectListRefusals must fail.
			for _, refusedSrc := range []string{
				"select v2 + 1 from t4",
				"select v1 as a from t4 where a = 1",
				"select exists (select v2 + 1 from t4)",
			} {
				failure = p.compare(refusedSrc, callQuery, false, [][]any{nil}, bogusOk, p.o)
				is.True(t, strings.Contains(failure, "the rules refuse it"), refusedSrc+": "+failure)
			}

			// checkArguments: wrong parameter count in error message must fail (both listed and non-listed).
			wrongCountListed := outcome{call: callQuery, failed: "query", err: wrongArguments + "2 for a statement with 9 parameters"}
			failure = p.compare("select ? + 1", callQuery, false, [][]any{{int64(1), int64(2)}}, wrongCountListed, p.o)
			is.True(t, strings.Contains(failure, "SQLite counts 1 parameters"), failure)
			wrongCountPlain := outcome{call: callQuery, failed: "query", err: wrongArguments + "2 for a statement with 9 parameters"}
			failure = p.compare("select v1 from t4 where v1 = ?", callQuery, false, [][]any{{int64(1), int64(2)}}, wrongCountPlain, p.o)
			is.True(t, strings.Contains(failure, "SQLite counts 1 parameters"), failure)
		})

		t.Run("listedSelect and listedSorted reach counters do not mask rows or sort-key failures", func(t *testing.T) {
			y := tally{}
			p := newPair(t, w, true, y)
			defer p.close()
			for _, src := range []string{t4, "insert into t4 values (1, 'a', 1.5, 10)"} {
				_, failure := p.step(src, callExec, false)
				is.Equal(t, "", failure)
			}
			// Select without FROM succeeding must count "listed: a select without FROM" and NOT "listed: rows".
			_, failure := p.step("select 1 + 2", callQuery, false)
			is.Equal(t, "", failure)
			is.Equal(t, 1, y["reached: listed: a select without FROM"])
			is.Equal(t, 0, y["reached: listed: rows"])

			// Select without FROM failing must still count "listed: a failure at the first row".
			_, failure = p.stepRuns("select 1 / ?", callQuery, false, [][]any{{int64(0)}})
			is.Equal(t, "", failure)
			is.Equal(t, 2, y["reached: listed: a select without FROM"])
			is.Equal(t, 1, y["reached: listed: a failure at the first row"])

			// Select sorted by an alias of an expression: WHERE failure counts as first-row failure, NOT sort-key failure.
			_, failure = p.step("select v1 + 1 as k from t4 where 1 / (v1 - 1) = 0 order by k", callQuery, false)
			is.Equal(t, "", failure)
			is.Equal(t, 2, y["reached: listed: a failure at the first row"])
			is.Equal(t, 0, y["reached: listed: a key of the sort failed"])

			// Actual sort-key failure counts as "listed: a key of the sort failed".
			_, failure = p.step("select 1 / (v1 - 1) as k from t4 order by k", callQuery, false)
			is.Equal(t, "", failure)
			is.Equal(t, 1, y["reached: listed: a key of the sort failed"])
		})
	})

	t.Run("should judge an insert that computes a default by s4ql's rule: the refusal of a type before the default, the first default that fails, and no error of a default where none is due", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), true, y)
		for _, src := range []string{
			"create table d (k int primary key, s text default ('a' || lower('B')), n int not null, c text) strict, without rowid",
			"create table o (k int primary key, a int default (9223372036854775807 + 1), z int not null default (1 / (2 - 2) -- c\n), n int not null, c text) strict, without rowid",
			// The smallest integer, which no evaluation error of the default may give, whatever the pass
			// reads.
			"create table s (k int primary key, v int default (-9223372036854775807 - 1), n int not null) strict, without rowid",
			"insert into d (k, n) values (1, 1)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		// check compares s4ql's outcome got of src with the runs, through the call c, and requires that
		// it fails where fails.
		check := func(src string, c call, runs [][]any, got outcome, fails bool) {
			t.Helper()
			failure := p.compare(src, c, false, runs, got, p.o)
			is.Equal(t, fails, failure != "", fmt.Sprint(src, " with the runs ", runs, " and the outcome ", got, ": ", failure))
		}
		const overflowed = "exec: exec failed with s4ql: integer overflow in + in the DEFAULT of the column o.a"

		// What s4ql gives is what the rule gives, and the rule decides it without SQLite.
		decided := 0
		for _, c := range []struct {
			src  string
			call call
			runs [][]any
			want string
		}{
			{"insert into o (k, n) values (1, 1)", callExec, [][]any{nil}, overflowed},
			{"insert into o (k, n) values (1, null)", callExec, [][]any{nil}, overflowed},
			{"insert into o (k, n, a) values (?, ?, 2)", callExec, [][]any{{int64(1), int64(1)}}, "exec: exec failed with s4ql: division by zero in / in the DEFAULT of the column o.z"},
			{"insert into o (k, n) values (1, 1) on conflict (k) do nothing", callExec, [][]any{nil}, overflowed},
			{"insert into o (k, n) values (1, 1) on conflict (k) do update set n = 1 / (3 - 3)", callExec, [][]any{nil}, overflowed},
			{"insert into o (k, n) values (1, ?)", callExec, [][]any{{"x"}}, "exec: exec failed with s4ql: not supported: argument 1, which is text, for the column o.n of type INT"},
			{"insert into d (k, n, c) values (2, null, 3)", callExec, [][]any{nil}, "exec: exec failed with s4ql: not supported: an integer literal for the column d.c of type TEXT"},
			{"insert into d (k, n, c) values (2, null, 3) on conflict (k) do nothing", callExec, [][]any{nil}, "exec: exec failed with s4ql: not supported: an integer literal for the column d.c of type TEXT"},
			// Every run of a prepared statement fails alike, since a default reads no row.
			{"insert into o (k, n) values (?, ?)", callPrepareExecRuns, [][]any{{int64(1), int64(1)}, {nil, nil}, {int64(2), "x"}},
				"prepare, exec several times: exec failed with s4ql: integer overflow in + in the DEFAULT of the column o.a; then: exec failed with s4ql: integer overflow in + in the DEFAULT of the column o.a; then: exec failed with s4ql: not supported: argument 2, which is text, for the column o.n of type INT"},
		} {
			got := run(t, p.s, c.call, c.src, c.runs, s4qlText)
			is.Equal(t, c.want, got.String(), c.src)
			check(c.src, c.call, c.runs, got, false)
			decided++
			is.Equal(t, decided, y["excused: "+excusedDefault], c.src)
		}

		// The rule decides nothing: no default fails, the insert gives the column, an upsert with DO
		// UPDATE has a refusal of its own, and SQLite's error of the statement comes first.
		for _, src := range []string{
			"insert into d (k, n) values (2, 2)",
			"insert into d (k, n) values (3, null)",
			"insert into d (k, n) values (1, 1) on conflict (k) do update set c = excluded.s",
			"insert into o (k, a, z, n) values (1, 2, 3, 4)",
			"insert into o (k, a, z, n) values (2, 2, 3, 'x')",
			"insert into o (k, n, nosuch) values (3, 1, 2)",
			"insert into d (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 'x'",
			"insert into d (k, n, c) values (4, null, 3) on conflict (k) do update set n = 'x'",
			"insert into o (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 'x'",
			"insert into o (k, n) values (4, 1) on conflict (k) do update set n = 'x'",
			"insert into s (k) values (1)",
			"insert into s (k, n) values (1, 1)",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		is.Equal(t, decided, y["excused: "+excusedDefault])
		// A text of several statements stops at the insert whose default fails.
		_, failure := p.step("insert into d (k, n) values (5, 5); insert into o (k, n) values (5, 5); insert into d (k, n) values (6, 6)", callExec, false)
		is.Equal(t, "", failure)
		is.Equal(t, decided+1, y["excused: "+excusedDefault])
		// In a read-only transaction nothing is computed.
		_, failure = p.step("", callBeginReadOnly, false)
		is.Equal(t, "", failure)
		got, failure := p.step("insert into o (k, n) values (7, 7)", callExec, false)
		is.Equal(t, "", failure)
		is.True(t, !evaluated(got), got.String())
		_, failure = p.step("", callRollback, false)
		is.Equal(t, "", failure)
		is.Equal(t, decided+1, y["excused: "+excusedDefault])

		// An outcome that the rule does not allow.
		failed := func(err string) outcome { return outcome{call: callExec, failed: "exec", err: err} }
		ok := outcome{call: callExec, affected: "1", lastID: "0"}
		for _, c := range []struct {
			name, src string
			got       outcome
		}{
			{"no error where a default fails", "insert into o (k, n) values (8, 8)", ok},
			{"SQLite's error where a default fails", "insert into o (k, n) values (8, null)", failed("19/1299: NOT NULL constraint failed: o.n")},
			{"the error of a later default", "insert into o (k, n) values (8, 8)", failed("s4ql: division by zero in / in the DEFAULT of the column o.z")},
			{"another kind of error of the default", "insert into o (k, n) values (8, 8)", failed("s4ql: division by zero in + in the DEFAULT of the column o.a")},
			{"another operator of the default", "insert into o (k, n) values (8, 8)", failed("s4ql: integer overflow in - in the DEFAULT of the column o.a")},
			{"the error of the default with an offset", "insert into o (k, n) values (8, 8)", failed("s4ql: integer overflow in + (at offset 52)")},
			{"the error of a part of DO UPDATE where a default fails", "insert into o (k, n) values (8, 8) on conflict (k) do update set n = 1 / (3 - 3)", failed("s4ql: division by zero in / (at offset 67)")},
			{"the error of a default at prepare", "insert into o (k, n) values (8, 8)", outcome{call: callExec, failed: "prepare", err: "s4ql: integer overflow in + in the DEFAULT of the column o.a"}},
			{"the error of a default where the insert gives its column", "insert into o (k, a, z, n) values (8, 2, 3, 4)", failed("s4ql: integer overflow in + in the DEFAULT of the column o.a")},
			{"the error of a default where none fails", "insert into d (k, n) values (8, 8)", failed("s4ql: integer overflow in + in the DEFAULT of the column d.s")},
			{"the error of a default where a refusal comes first", "insert into o (k, n) values (8, 'x')", failed("s4ql: integer overflow in + in the DEFAULT of the column o.a")},
			{"the error of a default where a refusal of DO UPDATE comes first", "insert into o (k, n) values (8, 8) on conflict (k) do update set n = 'x'", failed("s4ql: integer overflow in + in the DEFAULT of the column o.a")},
			{"NOT NULL where a refusal comes first", "insert into d (k, n, c) values (8, null, 3)", failed("19/1299: NOT NULL constraint failed: d.n")},
			{"no error where a refusal comes first", "insert into d (k, n, c) values (8, 8, 3)", ok},
		} {
			failure := p.compare(c.src, callExec, false, [][]any{nil}, c.got, p.o)
			is.True(t, failure != "", c.name)
		}
		is.Equal(t, "", p.finish())
		is.Equal(t, "", p.compareTables())
		p.close()
	})

	t.Run("should judge a default that calls randomblob with a length below 1 by s4ql's rule, which SQLite's byte justifies, and the values of strftime and randomblob exactly", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newWorld(t), true, y)
		for _, src := range []string{
			"create table r (k int primary key, w blob default (randomblob(1 - 2)), n int not null) strict, without rowid",
			"create table q (k int primary key, c text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), b blob default (randomblob(4))) strict, without rowid",
		} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		const below = "exec: exec failed with s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column r.w"
		src := "insert into r (k, n) values (1, 1)"
		got := run(t, p.s, callExec, src, [][]any{nil}, s4qlText)
		is.Equal(t, below, got.String())
		is.Equal(t, "", p.compare(src, callExec, false, [][]any{nil}, got, p.o))
		is.Equal(t, 1, y["excused: "+excusedDefault])
		ok := outcome{call: callExec, affected: "1", lastID: "0"}
		is.True(t, p.compare(src, callExec, false, [][]any{nil}, ok, p.o) != "", "no error where the length is below 1")

		// SQLite and s4ql store the same time and the same bytes, which compareTables checks.
		for _, src := range []string{"insert into q (k) values (1)", "insert into q (k, b) values (2, null)", "insert into r (k, n, w) values (1, 1, x'00')"} {
			_, failure := p.step(src, callExec, false)
			is.Equal(t, "", failure, src)
		}
		is.Equal(t, "", p.compareTables())
		_, err := p.sqlite.ExecContext(t.Context(), "update q set c = strftime('%Y-%m-%dT%H:%M:%fZ', c, '+1 second') where k = 1")
		is.NotError(t, err)
		is.True(t, p.compareTables() != "", "another time")
		_, err = p.sqlite.ExecContext(t.Context(), "update q set c = (select c from q where k = 2), b = randomblob(5) where k = 1")
		is.NotError(t, err)
		is.True(t, p.compareTables() != "", "other bytes")
		p.close()
	})
}

// pick the call of a text of a sequence, which is a query if query, from r, in a transaction if inTx:
// one call in begins outside a transaction a begin, of a read-only transaction one time in three, or
// in a transaction an end, one call in seven, a commit two times in three, and otherwise a call for a
// query or for a statement that is no query, of which one in eight is a prepared statement that runs
// several times. In a transaction, a call also prepares its statement outside the transaction, leaves
// the rows of its query open, which half of the queries do, or queries beside the transaction, and
// one call in forty is a begin. While rows of the transaction are open, if open, one call in four is
// an end, a commit or a roll back as often, since a statement and an end of a transaction while its
// rows are open are rare otherwise.
func pick(r stmttest.Rand, query, inTx, open bool, begins int) call {
	ends, rollbacks := 7, 3
	if open {
		ends, rollbacks = 4, 2
	}
	switch {
	case !inTx && r.IntN(begins) == 0, inTx && r.IntN(40) == 0:
		if r.IntN(3) == 0 {
			return callBeginReadOnly
		}
		return callBegin
	case inTx && r.IntN(ends) == 0:
		if r.IntN(rollbacks) == 0 {
			return callRollback
		}
		return callCommit
	}
	if query && inTx {
		return []call{callPrepareQuery, callQueryRow, callStmtQuery, callBeside, callQuery, callQueryOpen, callQueryOpen, callQueryOpen, callQueryOpen, callQueryOpen}[r.IntN(10)]
	}
	if query {
		switch r.IntN(4) {
		case 0:
			return callPrepareQuery
		case 1:
			return callQueryRow
		}
		return callQuery
	}
	switch r.IntN(8) {
	case 0, 1:
		return callPrepareExec
	case 2:
		return callPrepareExecRuns
	case 3:
		if inTx {
			return callStmtExec
		}
	}
	return callExec
}

// pickLevel of a begin from r: mostly the default, one time in eight serializable, and one time in
// eight another level, which s4ql does not support.
func pickLevel(r stmttest.Rand) string {
	switch r.IntN(8) {
	case 0:
		return levelName(sql.LevelSerializable)
	case 1:
		others := slices.DeleteFunc(slices.Clone(levels), func(l sql.IsolationLevel) bool {
			return l == sql.LevelDefault || l == sql.LevelSerializable
		})
		return levelName(others[r.IntN(len(others))])
	}
	return ""
}

// again are the arguments args of a call of q for another run of its prepared statement: each value
// replaced by another value of q of the same Go type, as [stmttest.Sequence.Like] gives it, so that
// the run has the same number and the same types of arguments. An argument of the LIMIT of the select
// src that is an integer stays, so that s4ql takes or refuses every run alike, as [pair.checkRefused]
// and the comparison with SQLite require: another integer could be negative where the first is one
// from 0, or the other way round, where every value of another type that s4ql refuses for LIMIT is
// refused again. An argument of a length of randomblob stays too, as [stmttest.RandomLengths] says.
func again(q *stmttest.Sequence, src string, args []any) []any {
	var keep []int
	if s, err := stmt.Check(src); err == nil {
		var limits []stmt.Term
		if sel, ok := s.(*stmt.Select); ok {
			limits = append(limits, sel.Limit)
		}
		for _, q := range subqueriesIn(s) {
			limits = append(limits, q.Limit)
		}
		for _, l := range limits {
			if l.Parameter > 0 && l.Parameter <= len(args) {
				if _, ok := args[l.Parameter-1].(int64); ok {
					keep = append(keep, l.Parameter-1)
				}
			}
		}
		for _, n := range stmttest.RandomLengths(s) {
			keep = append(keep, n-1)
		}
	}
	next := slices.Clone(args)
	for i, a := range next {
		// Each argument draws, so that the stream draws as it would without the ones that stay.
		if like := q.Like(a); !slices.Contains(keep, i) {
			next[i] = like
		}
	}
	return next
}

// nils are kinds of nil that database/sql hands the driver as nil, which is NULL: nil, a nil
// pointer, also one to a [driver.Valuer] with a value receiver, and a sql.Null* value that is not
// valid.
var nils = []any{nil, (*int64)(nil), (*float64)(nil), (*string)(nil), (*[]byte)(nil), (*sql.NullString)(nil),
	sql.NullInt64{}, sql.NullFloat64{}, sql.NullString{}, sql.Null[[]byte]{}}

// nilBytes are kinds of a nil []byte, which database/sql hands the driver as a nil []byte, and s4ql
// refuses: one given directly, a pointer to one, and a valid sql.Null[[]byte] whose value is nil.
var nilBytes = []any{[]byte(nil), new([]byte), sql.Null[[]byte]{Valid: true}}

// withNils are the arguments args of a call with each nil one of [nils] and each nil []byte one of
// [nilBytes], at random from r.
func withNils(r stmttest.Rand, args []any) []any {
	args = slices.Clone(args)
	for i, a := range args {
		if b, ok := a.([]byte); ok && b == nil {
			args[i] = nilBytes[r.IntN(len(nilBytes))]
		} else if a == nil {
			args[i] = nils[r.IntN(len(nils))]
		}
	}
	return args
}

// generated runs the sequence of n texts from seed on a new pair in the world w, each with its
// arguments, and compares what each side gives for each, and at the end every table. A prepared
// statement that runs several times runs one to three more times, with other values. Transactions
// begin and end within the sequence, as [pick] chooses, the calls between run in them, and every
// table is compared after each; one that is open at the end commits or rolls back. Of the seeds of
// a profile, every second sequence runs on pinned connections, and every other one through the
// pool, and half of them then restart the instance of s4ql, with an empty cache or with its own, and
// compare every table again. The queries of s4ql read in directions that follow from seed, so a
// sequence gives y the same counts in every run.
func generated(t *testing.T, w *world, seed uint64, n int, y tally) {
	t.Helper()
	q, err := stmttest.NewSequence(seed)
	is.NotError(t, err)
	// What the test draws for itself, its calls, the number of runs of a prepared statement, the nils
	// of the arguments, and the end of a transaction, draws from a stream of its own, so that it moves
	// no statement. The values of the runs after the first come from [stmttest.Sequence.Like], which
	// draws them after those of the statement.
	r := q.Stream("calls")
	// The variant of the sequence, its pinned connections and its restart, comes from the number of
	// the seed among the seeds of its profile, so that each profile runs with every variant.
	k := seed / stmttest.Slots
	p := newDirectedPair(t, w, k%2 == 0, &seed, y)
	p.timed, p.json, p.answers = q.Profile() == stmttest.Time, q.Profile() == stmttest.JSON, q.Profile() == stmttest.BodyAnswers
	switch q.Profile() {
	case stmttest.Or, stmttest.Like:
		p.filters = q.Profile().Name
	case stmttest.InSubquery:
		p.filters, p.sets = "in", true
	}
	p.exprs = q.Profile() == stmttest.ValuesExprs
	p.returnings = q.Profile() == stmttest.ReturningExprs
	var log []string
	fail := func(failure string) {
		t.Helper()
		t.Fatalf("seed %v, profile %v, pinned %v, after\n%v\n%v", seed, q.Profile().Name, p.pinned, strings.Join(log, "\n"), failure)
	}
	// One call in begins outside a transaction is a begin: one in ten for the odds of most profiles,
	// [stmttest.Profile.Transactions] 4, and one in five for 2.
	begins := 5 * q.Profile().Transactions / 2
	p.countDistinct, p.windows = q.Profile() == stmttest.CountDistinct, q.Profile() == stmttest.Windows || q.Profile() == stmttest.UniqueOrder || q.Profile() == stmttest.LimitText
	p.uniques, p.uniqueOrders = q.Profile() == stmttest.Unique, q.Profile() == stmttest.UniqueOrder || q.Profile() == stmttest.LimitText
	p.lookups = q.Profile() == stmttest.InLookups
	p.keys = q.Profile() == stmttest.Keys || p.uniques || p.uniqueOrders || p.lookups
	p.correlated = q.Profile() == stmttest.CorrelatedSubqueries
	if q.Profile().JudgedByText() {
		p.crosses = q.Profile()
	}
	p.retypes = true
	p.foreigns, p.drops = q.Profile().HasForeignKeys(), q.Profile() == stmttest.DropColumns
	p.keyPrefix, p.refusedPrefix = q.Profile().KeyExcuseKind(), q.Profile().KeyRefusalKind()
	p.renames, p.nested = q.Profile() == stmttest.AlterRename, q.Profile() == stmttest.Nested
	p.schemas = q.Profile() == stmttest.Schema
	p.insertErrors = q.Profile() == stmttest.InsertErrors
	p.inserting = q.Profile() == stmttest.InsertSelect
	p.forward = q.Profile() == stmttest.Forward
	// Keep the later grouped scalars, including those after a write.
	for range max(n, q.OpeningLen()) {
		next := q.NextOfColumns()
		if len(next.Mistyped) > 0 && (next.Typed == nil || !next.Typed.Direct) {
			// The models here do not hold each refusal of such an argument.
			continue
		}
		if failure, ok := p.params(next); ok {
			log = append(log, fmt.Sprintf("%v -- with %#v of the names %q", next.Src, next.Args, next.Named))
			if failure != "" {
				fail(failure)
			}
			continue
		}
		c := pick(r, next.Query, p.tx != nil, p.tx != nil && p.tx.sRows != nil, begins)
		if next.Statements > 0 && (c == callPrepareExec || c == callPrepareExecRuns || c == callStmtExec) && r.IntN(3) != 0 {
			// A text of several statements runs through Exec, as glue's migrations do, two times in three of
			// those that would run through a prepared statement, which s4ql refuses for its second statement.
			c = callExec
		}
		src, supported, runs := next.Src, next.Supported, [][]any{next.Args}
		p.supports = nil
		if next.Statements > 0 && c == callExec {
			// Each statement of a text of several statements in one Exec is judged as a statement alone, by
			// its own support, as [pair.several] says, and every other call refuses the text for its second
			// statement.
			supported, p.supports = next.Each, next.Supports
		}
		switch c {
		case callBegin, callBeginReadOnly:
			src, supported, runs = pickLevel(r), false, nil
		case callCommit, callRollback:
			src, supported, runs = "", false, nil
		case callPrepareExecRuns:
			for range 1 + r.IntN(3) {
				if q.Profile() == stmttest.Params {
					// A parameter in two places has one value in each run.
					runs = append(runs, next.Args)
					continue
				}
				runs = append(runs, again(q, next.Src, next.Args))
			}
		}
		for i := range runs {
			runs[i] = withNils(r, runs[i])
		}
		log = append(log, fmt.Sprintf("%v: %v -- with %#v", c, src, runs))
		if src == next.Src {
			p.join, p.distinct, p.body, p.union, p.refusalPrefix = next, q.Profile() == stmttest.Distinct, q.Profile() == stmttest.CTE || q.Profile() == stmttest.Union || q.Profile() == stmttest.BodyJoins || p.answers, q.Profile() == stmttest.Union, q.Profile().RefusalKind()
		}
		p.join.Sound = p.join.Sound && !p.unsound
		p.unsound = p.unsound || len(runs) > 1 && len(next.Args) > 0 && !next.Query
		p.asDrawn = false
		got, failure := p.stepRuns(src, c, supported, runs)
		if q.Profile() == stmttest.Ordered && src == next.Src {
			p.orderedReached(src, got)
		}
		if next.Decided != "" && src == next.Src && slices.ContainsFunc(got.runs(), func(o outcome) bool { return o.err == "" }) {
			p.y.reached(q.Profile().RefusalKind() + next.Decided)
		}
		if q.Profile() == stmttest.Params && src == next.Src {
			p.countParams(next, got)
		}
		p.supports, p.join, p.distinct, p.body, p.union = nil, stmttest.Call{}, false, false, false
		if failure == "" && (c == callCommit || c == callRollback || stmttest.ChangesSchema(src)) {
			failure = p.sameSchema(src)
		}
		if failure != "" {
			fail(failure)
		}
	}
	if p.tx != nil {
		c := callCommit
		if r.IntN(3) == 0 {
			c = callRollback
		}
		log = append(log, string(c))
		if _, failure := p.end(c); failure != "" {
			fail(failure)
		}
	}
	if failure := p.compareTables(); failure != "" {
		fail(failure)
	}
	if k%4 >= 2 {
		empty := k%8 >= 4
		log = append(log, fmt.Sprint("-- restart, with an empty cache: ", empty))
		p.restart(empty)
		if failure := p.compareTables(); failure != "" {
			fail(failure)
		}
	}
	p.close()
}

// costsText is the file of what the tests of this package take: see [testshard.Costs].
//
//go:embed testdata/costs.tsv
var costsText string

// TestGenerated runs sequences of each profile of [stmttest.Profiles], of the generator that the
// engine's differential test uses, through each call, with their arguments, on both sides, and
// requires the same outcomes and the same tables.
//
// What each profile must reach is in testdata/reached/TestGenerated, as [stmttest.Reached] says: every
// kind of the files of kinds there that the tally counts three times or more in the profile, at least
// a third as often, and the texts that the comparison excuses, by kind, exactly, so that a change that
// excuses more cannot pass unseen. After a change of the generator or of the test, S4QL_RECOUNT=1
// writes the counts of the profiles that run again. The profiles of a file of kinds together must
// reach each kind at least as often as the number before it, which is written by hand, so that a
// recount cannot lower a floor.
//
// With S4QL_TEST_SHARD, it runs only the profiles that the shard holds by what they cost, and with
// S4QL_PROFILES only those that it names. It then checks what is required of these, and not what is
// required of all profiles together. See [testshard] and [stmttest.Chosen]. A run with
// [stmttest.MergeVariable] checks the shards together, from what each saved.
func TestGenerated(t *testing.T) {
	const length = 48
	w := newWorld(t)
	total := tally{}
	runs := map[string]map[string]int{}
	var all, costNames []string
	for _, p := range stmttest.Profiles {
		all, costNames = append(all, p.Name), append(costNames, testshard.Name(t.Name(), p.Name))
	}
	costs, ok := testshard.CheckCosts(t, costsText, all, "race", "asan")
	if !ok {
		return
	}
	shard := testshard.Get(t)
	var share []*stmttest.Profile
	for i, holds := range shard.HoldsByCost(costs, testshard.Kind(), costNames) {
		if p := stmttest.Profiles[i]; holds {
			share = append(share, p)
		}
	}
	share = stmttest.Chosen(t, share)
	merged, merging := stmttest.MergedRuns(t)
	// left are the sequences of each profile that have not run, which a filter of go test leaves out.
	left := map[string]uint64{}
	for _, p := range share {
		if merging {
			// What every shard reached, in place of a run of the sequences.
			runs[p.Name] = merged[p.Name]
			continue
		}
		runs[p.Name], left[p.Name] = tally{}, generatedOf(p)
	}
	// Each sequence runs on a pair of its own and draws from its own seed, so the sequences run in
	// parallel subtests, named by the profile and the number of the sequence in it, such as
	// aggregates-17, which -run TestGenerated/sequences/aggregates-17 runs alone. Each counts in a
	// tally of its own, which is added to that of its profile when it ends; the totals and the checks
	// below wait for every sequence, so they see the same counts as one sequence after another would.
	var mu sync.Mutex
	sequence := func(t *testing.T, p *stmttest.Profile, k uint64, counted bool) {
		t.Run(fmt.Sprint(p.Name, "-", k), func(t *testing.T) {
			t.Parallel()
			var y tally
			if counted {
				y = tally{}
			}
			generated(t, w, p.Seed(k), length, y)
			mu.Lock()
			defer mu.Unlock()
			if counted {
				left[p.Name]--
			}
			for kind, count := range y {
				runs[p.Name][kind] += count
			}
		})
	}
	t.Run("sequences", func(t *testing.T) {
		if merging {
			return
		}
		for _, p := range share {
			for k := range generatedOf(p) {
				sequence(t, p, k, true)
			}
		}
		// An update whose SET fails with an evaluation error on a row after it changed another is rare
		// in the profile of arithmetic: about 15 sequences in 1,000 write one outside a transaction and
		// 7 in one, the first at the 202nd and the 233rd. The 400 first sequences hold 4 and 3, so the
		// profile runs up to 400, and [pair.compareChanged] reads each table back. The sequences after
		// those of [generatedOf] are compared as every other, and not counted.
		if slices.Contains(share, stmttest.Arithmetic) {
			for k := generatedOf(stmttest.Arithmetic); k < 400; k++ {
				sequence(t, stmttest.Arithmetic, k, false)
			}
		}
	})
	if t.Failed() {
		// A sequence failed, so the counts are short, and their checks would only add to the noise.
		return
	}
	for _, p := range share {
		if left[p.Name] > 0 {
			delete(runs, p.Name)
			t.Logf("NOT CHECKED: what the profile %v reaches, of which %v sequences did not run", p.Name, left[p.Name])
			continue
		}
		y := runs[p.Name]
		t.Logf("%v, %v sequences of at least %v texts: %v", p.Name, generatedOf(p), length, y)
		for kind, count := range y {
			total[kind] += count
		}
	}
	t.Logf("%v calls ran in SQLite, and were compared with it", total[comparedWithSQLite])
	if len(runs) == 0 {
		if stmttest.Recounting() {
			t.Errorf("%v=1 needs every sequence of a profile", stmttest.RecountVariable)
		}
		stmttest.SaveRuns(t, shard, share, runs)
		return
	}
	if len(runs) == len(stmttest.Profiles) {
		checkTogether(t, total)
	}
	reachedOf(everyProfile()).Test(t, runs, false)
	stmttest.SaveRuns(t, shard, share, runs)
}

// checkTogether checks what the profiles of [TestGenerated] reach together that no file of kinds holds.
func checkTogether(t *testing.T, total tally) {
	t.Helper()
	// The excuse of a refusal of a LIMIT by s4ql's rule is pinned exactly for each profile, which a
	// recount can lower, and a file of kinds takes no exact kind, so its floor is here: a third of its
	// total of 48 on 2026-11-30, as the floors of these files are a third of a total.
	is.True(t, total["excused: "+excusedOrder] >= 16, "the refusals of a LIMIT checked against s4ql's rule are not fewer than their floor")
	// Kinds that the generator writes too rarely for a profile to reach three times in the sequences
	// that the test runs, which the run must reach once at least: a value on the left of != in a
	// select that finds rows, which the values on the left reach about 4 times in 100 sequences, and
	// a column that the table does not have under IS NULL or IS NOT NULL alone in a WHERE, which the
	// profile of the WHERE reaches about 3 times in 100; an insert of NULL beside a value of another
	// type in a column that does not take NULL, which the profiles reach 6 times in all, mixed twice;
	// and an insert with two faults, one a value of another type, which mixed, order, arithmetic, and
	// several reach twice each; and a write with EXISTS that fails by the rules, which the profile of
	// the select list reaches twice.
	for _, kind := range []string{
		"reached: listed: a write failed by the rules",
		"reached: value on the left of != finds rows",
		"reached: WHERE with a column that the table does not have under IS NULL or IS NOT NULL, alone no such column",
		"reached: insert of NULL beside a value of another type NOT NULL constraint failed",
		"reached: insert with two faults: a value of another type",
	} {
		if total[kind] == 0 {
			t.Errorf("no profile reaches %q", kind)
		}
	}
	// Every profile runs its texts with numbers and names in place of a plain ?, by [pair.typed], and none has a
	// row for it.
	for _, kind := range stmttest.TypedKinds {
		is.True(t, total["reached: typed: "+kind] >= 5000, fmt.Sprint("too few texts have parameters written as ", kind, ": ", total["reached: typed: "+kind]))
	}
}

// reachedOf gives what the profiles of the names must reach in [TestGenerated], in its files in
// testdata/reached. The excuses are pinned exactly, since they tell how much of the test escapes the
// comparison with SQLite, but for that of an evaluation error, which the profiles are required to
// reach, with a floor in a file of kinds.
func reachedOf(names []string) stmttest.Reached {
	return stmttest.Reached{Dir: filepath.Join("testdata", "reached", "TestGenerated"), Name: "TestGenerated of the driver check", Runs: names,
		Exact: func(kind string) bool {
			return strings.HasPrefix(kind, "excused: ") && kind != "excused: "+excusedEvaluation
		}}
}

// everyProfile gives the names of [stmttest.Profiles].
func everyProfile() []string {
	var names []string
	for _, p := range stmttest.Profiles {
		names = append(names, p.Name)
	}
	return names
}

func TestReachedFiles(t *testing.T) {
	t.Run("should have a file of counts for each profile and for no other, which together satisfy the files of kinds", func(t *testing.T) {
		failures, err := reachedOf(everyProfile()).Files()
		is.NotError(t, err)
		for _, failure := range failures {
			t.Error(failure)
		}
	})
}

func TestGenerated_replay(t *testing.T) {
	t.Run("should reach the same kinds as often when a sequence runs again", func(t *testing.T) {
		w := newWorld(t)
		// The tally of a join names the directions that s4ql draws for its loops.
		directions := 0
		for k := range uint64(6) {
			var runs [2]tally
			for i := range runs {
				runs[i] = tally{}
				generated(t, w, stmttest.Joins.Seed(k), 48, runs[i])
			}
			for kind, n := range runs[0] {
				if strings.HasPrefix(kind, "reached: joins: loops ") {
					directions += n
				}
			}
			is.Equal(t, fmt.Sprint(runs[0]), fmt.Sprint(runs[1]), fmt.Sprint("joins-", k))
		}
		is.True(t, directions >= 3, fmt.Sprint("the sequences reach ", directions, " joins whose directions are drawn"))
	})
}

// generatedOf the profile p: the number of sequences of it that [TestGenerated] runs. The mixed
// profile runs 128, the most that the time of the package allows: it is the only one in which every
// area meets the others, such as a default with an index or a clause of slice 10 with a value on the
// left, and no tally of a focused profile counts what only such a meeting reaches. The 250 of the
// one sequence of all areas before the profiles each met them. A focused profile runs as many as its
// rarest kinds of outcome need: each reaches the least number of every row of its own that
// testdata/reached had when it ran more, though a row of a kind that it then reached three to five
// times can have gone, and the profiles of the clauses of slice 10, the defaults, and the values on
// the left reach a kind that no other profile reaches three times. Each runs every variant of
// [generated] once at least.
// The profile of the ORDER BY runs 50 for its rarest refusals of an argument of LIMIT, a blob and
// NULL, each about once in ten sequences.
// The defaults and the transactions also reach the statements of a transaction while its rows are
// open the most, of which a read-only transaction's insert is the rarest. The profile of RETURNING
// runs 50 for the rows of RETURNING left open in a transaction, and for goqite's receive by id, an
// update with RETURNING of several rows, and a delete with RETURNING through a prepared statement run
// several times, each reached three to five times. The profile of the subqueries runs 60 for goqite's
// receive with its subquery, and for the statements with subqueries through a prepared statement run
// several times. The profile of arithmetic runs 40 for its evaluation errors of each kind, in SET and
// in WHERE, and for its refusals of types, each reached in a few sequences in ten; [TestGenerated]
// runs more of it, which it does not count. The profile of the
// values on the left runs 70 for a value on the left of != in a select that finds rows, which
// [TestGenerated] requires once: since the fixes after the review of the workload of arithmetic of
// 2026-11-25, mixed no longer reaches it. The profile of several statements runs 80 for a text whose
// last statement has RETURNING and whose result in mattn is the count of the statement before, which
// [pair.several] excuses, and for an evaluation error after a statement ran, each reached about once
// in twenty sequences. The profile of the upserts runs 60 for its evaluation errors on a conflict
// and its DO UPDATE whose WHERE is false, each reached a few times in twenty sequences. The profile
// of the select list runs 120 for a failure at a later row, a key of a sort that fails, and a write
// with EXISTS that fails by the rules, each reached a few times in twenty sequences. The profile of
// the computed values runs 40 for the evaluation errors of its defaults and of randomblob, and for
// its upserts that compute a default, each reached a few times in ten sequences. The profile of the
// inserts of several rows runs 60 for a later row that fails with each error, in each call.
func generatedOf(p *stmttest.Profile) uint64 {
	switch p {
	case stmttest.Mixed:
		return 128
	case stmttest.Exists, stmttest.Defaults:
		return 56
	case stmttest.Arguments:
		return 40
	case stmttest.ValueFirst:
		return 70
	case stmttest.Transactions:
		return 33
	case stmttest.Where:
		return 20
	case stmttest.Indexes:
		return 16
	case stmttest.Order:
		return 50
	case stmttest.Subquery:
		return 60
	case stmttest.Arithmetic, stmttest.Computed:
		return 40
	case stmttest.Returning:
		return 50
	case stmttest.Tables:
		return 14
	case stmttest.Several:
		return 80
	case stmttest.Upserts:
		return 60
	case stmttest.SelectList:
		return 120
	case stmttest.Aggregates:
		// Include grouped scalars that fail after earlier writes in the transaction.
		return 600
	case stmttest.Inserts:
		return 60
	case stmttest.Joins, stmttest.Joins3:
		// Include each error of a join, and each statement that follows a refusal.
		return 200
	case stmttest.Distinct, stmttest.CountDistinct, stmttest.Windows, stmttest.UniqueOrder, stmttest.LimitText:
		// Include each error, and each statement that follows a refusal.
		return 100
	case stmttest.Time:
		// Include each form in each place, and each statement that follows a refusal.
		return 80
	case stmttest.Or, stmttest.Like, stmttest.InSubquery, stmttest.ValuesExprs, stmttest.AddColumns, stmttest.DropColumns, stmttest.CorrelatedSubqueries, stmttest.InsertErrors, stmttest.InsertSelect, stmttest.Nested:
		// Include each statement that follows a refusal, and a write that fails.
		return 200
	case stmttest.Conditional, stmttest.ReturningExprs, stmttest.TextFns, stmttest.JSON:
		// Include each statement that follows a refusal, and an upsert that chooses or each error.
		return 100
	case stmttest.Keys, stmttest.Unique, stmttest.ForeignKeys, stmttest.Schema, stmttest.InLookups, stmttest.Params, stmttest.AlterRename, stmttest.KeyUpdates:
		// Include each statement that follows a refusal.
		return 150
	case stmttest.Snapshots:
		// Include a default that is computed, and each kind of drop.
		return 60
	case stmttest.Forward:
		// Include an answer that another order of the rows changes, over each kind of body.
		return 250
	case stmttest.CTE, stmttest.Union, stmttest.BodyJoins, stmttest.BodyAnswers, stmttest.Crossed, stmttest.UnionOrder, stmttest.InsertOrder, stmttest.BodyChain, stmttest.OrderedSums, stmttest.Ordered:
		// Include each error, and each statement that follows a refusal.
		return 150
	}
	return 13
}

// fuzzSeparator separates the texts of the input of [FuzzSequence]. SQLite reads it as no token, so
// a text with it is a syntax error.
const fuzzSeparator = "\x1e"

// FuzzSequence runs the texts of its input, each through the call that a byte of calls chooses, with
// the arguments of that call in [fixedRuns], on a new pair, pinned if pinned, and compares as
// [TestGenerated] does. A begin takes the isolation level that its text names, or, if it names none,
// the level of [levels] at the length of the text, and a transaction that is open at the end
// commits. Its seeds are the sequences of
// [TestSequences], and each text of [stmttest.Others].
func FuzzSequence(f *testing.F) {
	for _, name := range slices.Sorted(maps.Keys(sequences)) {
		var texts []string
		var cs []byte
		for _, s := range sequences[name] {
			texts = append(texts, s.src)
			cs = append(cs, byte(slices.Index(calls, s.call)))
		}
		f.Add(strings.Join(texts, fuzzSeparator), cs, true)
	}
	for i, form := range stmttest.Others {
		src := form
		if strings.Contains(form, "%") {
			src = fmt.Sprintf(form, "t1", "v1", 1)
		}
		f.Add(t1+fuzzSeparator+src, []byte{0, byte(i)}, i%2 == 0)
	}
	// goqite's table, whose defaults call strftime and randomblob, with an insert in a transaction and
	// one that fails, which the sequences hold beyond the statements that one input runs.
	f.Add(strings.Join([]string{
		"create table q (id text primary key default ('m_' || lower(hex(randomblob(16)))), created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), " +
			"timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), b blob default (randomblob(1 - 2))) strict, without rowid",
		"insert into q (b) values (x'00') returning id, created",
		"", "insert into q (b) values (null)", "insert into q (id) values ('x')", "",
	}, fuzzSeparator), []byte{byte(slices.Index(calls, callExec)), byte(slices.Index(calls, callQuery)), byte(slices.Index(calls, callBegin)),
		byte(slices.Index(calls, callExec)), byte(slices.Index(calls, callExec)), byte(slices.Index(calls, callCommit))}, true)
	// IN and NOT IN of a list: with an argument, with literals, as a value, with an element that fails,
	// and refused; each text with its call, from [calls].
	for i, seed := range []struct {
		texts []string
		cs    []byte
	}{
		{[]string{"insert into t1 values (1)", "insert into t1 values (2)", "select * from t1 where v1 in (?, 2)", "select * from t1 where v1 in (1, 2)"}, []byte{0, 0, 7, 1}},
		{[]string{"insert into t1 values (1)", "update t1 set v1 = v1 + 10 where v1 not in (2, null) returning *", "update t1 set v1 = v1 + 10 where v1 not in (?, 3) returning *"}, []byte{0, 1, 8}},
		{[]string{"insert into t1 values (3)", "select v1 in (1, 3), v1 not in (?) from t1", "delete from t1 where v1 in (3, v1 / 0)"}, []byte{0, 7, 0}},
		{[]string{"select * from t1 where v1 in ()", "select * from t1 where v1 in ('1')", "select * from t1 where v1 in (v1 + 1, 'a')"}, []byte{1, 1, 3}},
	} {
		f.Add(strings.Join(append([]string{t1}, seed.texts...), fuzzSeparator), append([]byte{0}, seed.cs...), i%2 == 1)
	}
	w := newWorld(f)
	f.Fuzz(func(t *testing.T, texts string, cs []byte, pinned bool) {
		p := newPair(t, w, pinned, nil)
		p.foreigns = true
		for i, src := range strings.SplitN(texts, fuzzSeparator, 17)[:min(16, strings.Count(texts, fuzzSeparator)+1)] {
			c := callExec
			if len(cs) > 0 {
				c = calls[int(cs[i%len(cs)])%len(calls)]
			}
			if (c == callBegin || c == callBeginReadOnly) && !slices.ContainsFunc(levels, func(l sql.IsolationLevel) bool { return levelName(l) == src }) {
				src = levelName(levels[len(src)%len(levels)])
			}
			if _, failure := p.step(src, c, false); failure != "" {
				t.Fatal(failure)
			}
		}
		if failure := p.finish(); failure != "" {
			t.Fatal(failure)
		}
		if failure := p.compareTables(); failure != "" {
			t.Fatal(failure)
		}
		p.close()
	})
}

// several runs src through c, an Exec, with the arguments of runs, one run, if [stmt.Split] reads the
// text as several statements, or refuses it as a whole for its spaces, or the oracle's rule of spaces
// [spaceRule] refuses it, and reports whether it did, with s4ql's outcome and what differs, or "".
// Open rows of the transaction are read to their end and closed first, as [pair.closeRows] does.
//
// The whole text runs in one Exec on s4ql's side. What SQLite's side runs depends on s4ql's outcome:
//
//   - The errors that come before any statement runs are checked against the oracle's rules, and
//     nothing runs in SQLite: the spaces that mattn trims and SQLite reads as part of a token, as
//     [spaceRule] gives the error, which s4ql must give exactly where the rule does, and nowhere
//     else; more arguments than the statements have parameters; and an argument of a Go type that
//     s4ql does not support, which the driver judges for the whole call, as [driverRefusal] gives
//     it.
//   - Every other text is walked in SQLite, as [pair.severalWalk] says, in a savepoint that is
//     rolled back after it: statement by statement, each that s4ql ran checked against the rules of
//     a statement alone, up to the statement at which s4ql stopped. Then mattn's own Exec runs on
//     the connection, as [pair.severalMattn] says: of the whole text, which must give s4ql's result
//     if s4ql ran the text to its end, and the error at which the walk stopped if SQLite gave it
//     there; or of the text up to the statement at which s4ql stopped with an error of its own,
//     which must run.
//
// Then every table is read back on both sides where the call ran, in the transaction if one is open,
// also after a call that failed.
func (p *pair) several(src string, c call, supported bool, runs [][]any) (outcome, string, bool) {
	tb := p.tb
	tb.Helper()
	p.reachForms(src)
	parts, failed := stmt.Split(src)
	ns, _ := errors.AsType[*stmt.NotSupportedError](failed)
	splitSpaces := ns != nil && len(parts) == 0 && strings.HasPrefix(ns.What, "space ")
	rule := spaceRule(src)
	if rule == "" && !splitSpaces && (len(parts) == 0 || len(parts) == 1 && failed == nil) {
		return outcome{}, "", false
	}
	if p.tx != nil && p.tx.sRows != nil {
		if failure := p.closeRows(); failure != "" {
			return outcome{}, failure, true
		}
	}
	var args []any
	if len(runs) > 0 {
		args = runs[0]
	}
	if n := named(args); n >= 0 && len(args) == 1 && failed != nil {
		// Which statement fails for the name depends on which have parameters, so the argument has none here.
		args = []any{args[n].(sql.NamedArg).Value}
		runs = [][]any{args}
	}
	s, o, scope := p.where(c, src)
	typed := p.typed(src, runs)
	written := run(tb, s, c, typed.src, typed.runs, s4qlText)
	got := typed.plain(written)
	p.y.add(scope, src, got, runs)
	switch {
	case rule != "":
		p.y.excused(excusedSpaces)
		if got.failed != "exec" || got.err != rule {
			return got, fmt.Sprintf("%q: s4ql gives %v, and must refuse it with %v", src, got, rule), true
		}
		return got, "", true
	case splitSpaces:
		return got, fmt.Sprintf("%q: s4ql gives %v, and mattn and SQLite read its spaces alike", src, got), true
	}
	if q, ok := o.(*sql.DB); ok {
		// mattn's count of changes is that of the connection that ran the text.
		conn, err := q.Conn(tb.Context())
		is.NotError(tb, err)
		defer func() { is.NotError(tb, conn.Close()) }()
		o = conn
	}
	var failure string
	var stopped int
	switch total := parameters(parts); {
	case named(args) >= 0:
		want := argumentRefusal(args)
		if len(args) == 1 && total == 0 {
			want = fmt.Sprintf("%vthe argument named %q, and no parameter", wrongNames, args[0].(sql.NamedArg).Name)
		}
		if got.failed != "exec" || got.err != want {
			failure = fmt.Sprintf("s4ql gives %v, where the rule gives %q", got, want)
		}
		p.y.excused(excusedArgument)
		stopped = -1
	case failed == nil && len(args) > total:
		failure = p.severalArguments(src, got, fmt.Sprintf("%v%v for a text whose %v statements have %v %v", wrongArguments, len(args), len(parts), total, parameterNoun(total)))
		stopped = -1
	case driverRefusal(args) != "":
		if want := driverRefusal(args); got.failed != "exec" || got.err != want {
			failure = fmt.Sprintf("s4ql gives %v, where the rule gives %q", got, want)
		}
		p.y.excused(excusedArgument)
		stopped = -1
	default:
		savepoint := func(q string) {
			_, err := o.ExecContext(tb.Context(), q)
			is.NotError(tb, err)
		}
		savepoint("savepoint several")
		var at outcome
		ordered := &orderedText{src: src, parts: slices.Clone(parts), failedAt: typed.failedAt(written)}
		stopped, at, failure = p.severalWalk(src, supported, parts, failed, args, got, o, ordered)
		if ordered.failedAt != nil {
			got = ordered.failedAt(stopped)
		}
		savepoint("rollback to several")
		savepoint("release several")
		var beforeChanges, afterChanges int64
		if failure == "" {
			if p.tx != nil && scope == p.tx.kind() {
				is.NotError(tb, o.QueryRowContext(tb.Context(), "select total_changes()").Scan(&beforeChanges))
			}
			failure = p.severalMattn(ordered.src, ordered.parts, stopped, at, args, got, severalExcuse(parts), o)
			if failure == "" && p.tx != nil && scope == p.tx.kind() {
				is.NotError(tb, o.QueryRowContext(tb.Context(), "select total_changes()").Scan(&afterChanges))
				if afterChanges > beforeChanges {
					p.tx.written = true
				}
			}
		}
	}
	p.reachSeveral(src, parts, args, got, stopped, scope)
	for i, part := range parts {
		if ct, ok := part.Statement.(*stmt.CreateTable); ok && i < stopped {
			p.created[ct.Table.Value] = true
		}
		if p.tx != nil && scope == p.tx.kind() && i <= stopped {
			ran := outcome{}
			if i == stopped {
				ran = got
			}
			p.note(src[part.Span.Start:part.Span.End], ran, nil)
		}
	}
	if p.tx != nil && scope == p.tx.kind() && got.failed != "" && (stopped < 0 || stopped == len(parts)) {
		// A failure before any statement, or of the statement that Split refused.
		p.note(src, got, nil)
	}
	if failure == "" {
		failure = p.compareIn(s, o)
	}
	if failure != "" {
		failure = fmt.Sprintf("the text of several statements %q with the arguments %#v:\n%v", src, args, failure)
	}
	return got, failure, true
}

// parameters of the statements of parts, together.
func parameters(parts []stmt.Part) int {
	n := 0
	for _, part := range parts {
		n += part.Statement.Parameters()
	}
	return n
}

// parameterNoun for n parameters.
func parameterNoun(n int) string {
	if n == 1 {
		return "parameter"
	}
	return "parameters"
}

// severalArguments checks s4ql's outcome got of the text src of several statements against want, its
// rule's error of the wrong number of arguments, which mattn does not give: it drops the arguments
// that the statements do not take, and gives an error of its own for too few after the statements
// before. It gives what differs, or "".
func (p *pair) severalArguments(src string, got outcome, want string) string {
	p.y.excused(excusedSeveralArguments)
	if got.failed != "exec" || got.err != want {
		return fmt.Sprintf("%q: s4ql gives %v, where the rule gives %q", src, got, want)
	}
	return ""
}

// driverRefusal is the "not supported" of the first argument of args that the driver refuses for the
// whole call, before any statement runs, by its number in the call, as [argumentRefusal] gives it:
// one with a name, a []byte that is nil, an unsigned integer above the largest int64, and one of a
// type that no column holds. It is "" if there is none. An argument whose value no column holds, a
// real that is not finite or text that is no valid UTF-8 or holds NUL, is its statement's to refuse.
func driverRefusal(args []any) string {
	if named(args) >= 0 {
		return argumentRefusal(args)
	}
	for i, a := range args {
		switch v := converted(a).(type) {
		case int64, float64, string, nil:
			continue
		case []byte:
			if v != nil {
				continue
			}
		}
		if _, ok := stmttest.Integers([]any{a}); ok {
			continue
		}
		// The number of the argument in the call.
		return argumentRefusal(append(make([]any, i), a))
	}
	return ""
}

// severalMattn runs mattn's own Exec on o after [pair.severalWalk] of the text src of several
// statements, with the arguments args, whose walk stopped at the part of the number stopped of
// parts, with SQLite's outcome at of the statement there if the walk ran it in SQLite, and checks
// it against s4ql's outcome got, with the excuse of [severalExcuse] for the text. It gives what differs,
// or "":
//
//   - A text that s4ql ran to its end runs whole, as [pair.severalRan] says.
//   - A text at whose statement SQLite gave the error at which the walk stopped runs whole, and
//     mattn's Exec must fail with the same error.
//   - A text at whose statement s4ql stopped with an error of its own, which the walk judged
//     without SQLite, runs up to the end of the statement before it, with the arguments of the
//     statements there, and mattn's Exec must run it. Too few arguments for a statement is such an
//     error: mattn prepares the statement before it counts its arguments, and may fail on its names
//     where s4ql counts first.
func (p *pair) severalMattn(src string, parts []stmt.Part, stopped int, at outcome, args []any, got outcome, excuse string, o runner) string {
	tb := p.tb
	tb.Helper()
	ctx := tb.Context()
	switch {
	case got.failed == "":
		return p.severalRan(src, parts, args, got, excuse, o)
	case at.failed != "":
		p.y.compared()
		if stopped == len(parts) {
			// The walk ran the statement after the parts that Split refused without arguments, and
			// mattn's Exec binds the arguments after those of the parts to it.
			args = args[:parameters(parts)]
		}
		_, err := o.ExecContext(ctx, src, args...)
		if err == nil {
			return fmt.Sprintf("s4ql gives %v, and mattn's Exec runs the text to its end", got)
		}
		text := severalMattnText(tb, err)
		if text != at.err {
			return fmt.Sprintf("s4ql gives %v, and mattn's Exec fails with %v, where its statements one after another fail with %v", got, text, at.err)
		}
		return ""
	case stopped > 0:
		p.y.compared()
		n := parameters(parts[:min(stopped, len(parts))])
		if _, err := o.ExecContext(ctx, src[:parts[stopped-1].Span.End], args[:n]...); err != nil {
			return fmt.Sprintf("s4ql gives %v, and mattn's Exec of the statements before the one at which s4ql stopped fails with %v", got, severalMattnText(tb, err))
		}
	}
	return ""
}

// severalRan compares the text src of several statements, with the arguments args, which s4ql ran to
// its end with the outcome got, with one Exec of it in mattn on o, as [pair.several] says, and gives
// what differs, or "". The excuse is that of [severalExcuse] for mattn's result.
func (p *pair) severalRan(src string, parts []stmt.Part, args []any, got outcome, excuse string, o runner) string {
	tb := p.tb
	tb.Helper()
	ctx := tb.Context()
	p.y.compared()
	before := ""
	if returns(parts[len(parts)-1].Statement) {
		before = severalBeforeLast(tb, src, parts, args, o)
	}
	res, err := o.ExecContext(ctx, src, args...)
	if err != nil {
		return fmt.Sprintf("s4ql gives %v, and mattn fails with %v", got, severalMattnText(tb, err))
	}
	want := result(tb, outcome{}, res)
	var changes int64
	is.NotError(tb, o.QueryRowContext(ctx, "select changes()").Scan(&changes))
	sets := slices.ContainsFunc(parts, func(part stmt.Part) bool {
		switch part.Statement.(type) {
		case *stmt.Insert, *stmt.Update, *stmt.Delete:
			return true
		}
		return false
	})
	if (!p.pinned || p.foreigns || p.drops) && !sets {
		// The count is of another connection, or of a table that references itself: see [pair.poolAffected].
		return ""
	}
	if got.affected != fmt.Sprint(changes) {
		return fmt.Sprintf("s4ql gives %v, and SQLite's count of changes after the text in mattn is %v", got, changes)
	}
	if want.affected != fmt.Sprint(changes) {
		if excuse == excusedSeveralReturning && want.affected != before {
			excuse = ""
		}
		if excuse == "" {
			return fmt.Sprintf("mattn's result has %v rows affected, and SQLite's count of changes after the text is %v", want.affected, changes)
		}
		p.y.excused(excuse)
	}
	return ""
}

// severalBeforeLast is SQLite's count of changes on o before the last statement of the text src of
// several statements runs, with the arguments args, which is mattn's result of a last statement with
// RETURNING that gives a row: mattn steps it once, and SQLite counts its changes when it ends. It
// runs the statements before the last in mattn, in a savepoint that it rolls back, which leaves the
// count of changes as they set it, or as it was if none sets one, as the whole text then sets it too.
func severalBeforeLast(tb testing.TB, src string, parts []stmt.Part, args []any, o runner) string {
	tb.Helper()
	ctx := tb.Context()
	savepoint := func(q string) {
		_, err := o.ExecContext(ctx, q)
		is.NotError(tb, err)
	}
	savepoint("savepoint before_last")
	defer savepoint("release before_last")
	defer savepoint("rollback to before_last")
	if len(parts) > 1 {
		if _, err := o.ExecContext(ctx, src[:parts[len(parts)-2].Span.End], args[:parameters(parts[:len(parts)-1])]...); err != nil {
			// The Exec of the whole text fails too, which is a failure of its own.
			return ""
		}
	}
	var changes int64
	is.NotError(tb, o.QueryRowContext(ctx, "select changes()").Scan(&changes))
	return fmt.Sprint(changes)
}

// severalExcuse of mattn's count of rows affected by a text of the parts, where that is not SQLite's
// count of changes after the text: [excusedSeveralReturning] if the last statement has RETURNING, for
// which mattn gives SQLite's count before that statement, and otherwise "".
func severalExcuse(parts []stmt.Part) string {
	if returns(parts[len(parts)-1].Statement) {
		return excusedSeveralReturning
	}
	return ""
}

// severalMattnText of an error of mattn: SQLite's error, as [mattnText] gives it, or mattn's own,
// such as `not enough args to execute query: want 1 got 0`, as it is.
func severalMattnText(tb testing.TB, err error) string {
	tb.Helper()
	if _, ok := errors.AsType[sqlite3.Error](err); ok {
		return mattnText(tb, err)
	}
	return err.Error()
}

// severalWalk runs in SQLite on o the statements of the text src that s4ql, with the outcome got,
// ran, as mattn runs them, one after another, each with the arguments of its parameters of args, and
// checks the one at which s4ql failed, if it did. It walks the parts of the text in order, and before
// each part runs in SQLite it asks whether s4ql's error is the part's:
//
//   - If the part has more parameters than the arguments after those of the statements before, s4ql
//     must give its rule's error of the wrong number of arguments.
//   - An error of s4ql's own with an offset, "not supported" or an evaluation error, is the part's
//     whose span holds the offset, and is judged as an Exec of the text of the part alone, with the
//     offset in it, by [pair.compare]: against s4ql's rules, and not run in SQLite. Such an error
//     without an offset, of an argument or of the type of a value, is the first part's that the
//     rules give it for.
//   - SQLite's error of a name in double quotes that is no column, which the pinned build gives and
//     mattn's SQLite reads as a string, is the part's that [pair.checkQuoted] gives it for, and the
//     part does not run in SQLite.
//   - Every other error is SQLite's: the part runs in SQLite, and is the one at which s4ql stopped if
//     SQLite fails with the same error, or with an error that [knownGap] or [pair.startedTable]
//     accepts.
//
// A part that SQLite runs, s4ql ran too, and so it must be one that s4ql's rules of a statement alone
// do not refuse, as [pair.refusedAlone] gives them, on the state before it. A text that s4ql ran to
// its end is walked so to its end. A statement after the parts that Split refused gets the same
// judgement, without arguments. It gives the number of the part at which s4ql stopped, SQLite's
// outcome of that part if it ran there, and what differs, or "".
//
// An error without an offset that two parts give alike, as a statement of the text again does, is
// taken for the first, where s4ql stops if it follows its rules. An s4ql that ran the first and
// failed at the second changed the state that the tables read back after the text show, but for a
// first that changes nothing, such as a select, which the checks of a statement alone judge.
//
// It runs each statement in s4ql's order of rows, as [pair.inOrder] writes it, and leaves the text of the
// statements so in ordered, if that is not nil.
func (p *pair) severalWalk(src string, supported bool, parts []stmt.Part, failed error, args []any, got outcome, o runner, ordered *orderedText) (int, outcome, string) {
	tb := p.tb
	tb.Helper()
	spans := make([]stmt.Span, len(parts))
	for i, part := range parts {
		spans[i] = part.Span
	}
	if failed != nil {
		spans = append(spans, stmt.Span{Start: parts[len(parts)-1].Span.End, End: len(src)})
	}
	used := 0
	for i, span := range spans {
		if ordered != nil && ordered.failedAt != nil {
			got = ordered.failedAt(i)
		}
		n := 0
		if i < len(parts) {
			n = parts[i].Statement.Parameters()
		}
		text := src[span.Start:span.End]
		if used+n > len(args) {
			if got.failed == "" {
				return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the statement %q has %v %v without an argument", got, text, used+n-len(args), parameterNoun(used+n-len(args)))
			}
			return i, outcome{}, p.severalArguments(src, got, fmt.Sprintf("%v%v for a text whose statements up to the one at offset %v have %v %v", wrongArguments, len(args),
				parts[i].Statement.Bounds().Start, used+n, parameterNoun(used+n)))
		}
		a := args[used : used+n]
		used += n
		part := got
		part.err = shifted(got.err, span.Start)
		at, ok := errorOffset(got.err)
		checkedListed := false
		switch {
		case got.failed == "":
		case ok && (at < span.Start || at >= span.End):
			// The offset is in another part.
		case ok || got.notSupported() || evaluated(got):
			alone := supported && i < len(parts)
			if p.supports != nil && i < len(parts) {
				if i >= len(p.supports) {
					return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the walk reaches its statement %v of %v, of which the generator wrote %v, so the oracle cannot tell whether s4ql supports it", got, i+1, len(parts), len(p.supports))
				}
				// Each statement is judged by whether it itself is one that s4ql supports.
				alone = p.supports[i]
			}
			if failure := p.compare(text, callExec, alone, [][]any{a}, part, o); failure == "" || ok {
				return i, outcome{}, failure
			}
		default:
			st, _ := stmt.Check(text)
			if st == nil {
				break
			}
			if listedStatement(st) || p.lateral(st, o) {
				checkedListed = true
				if want, refusals := p.listedPrepare(text, st, boundArgs(a), o); want != "" {
					if len(refusals) > 0 {
						return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the rules refuse %q with one of %q", got, text, refusals)
					}
					if part.failed == "prepare" || part.err != want {
						return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the pinned build of SQLite fails at the statement %q with %q", got, text, want)
					}
					return i, outcome{}, ""
				}
				break
			}
			check := p.checkQuoted
			if subqueriesIn(st) != nil {
				check = p.checkQuotedSubquery
			}
			if failure, ok := check(text, st, part, o); ok {
				return i, outcome{}, failure
			}
		}
		refusal, inOrder := "", text
		var sub subqueryCheck
		if i < len(parts) {
			st, err := stmt.Check(text)
			if err != nil {
				// Not run in SQLite, where a statement of a transaction, such as a COMMIT, would end the
				// savepoint of the walk.
				return i, outcome{}, fmt.Sprintf("s4ql gives %v, and runs the statement %q, whose check alone refuses it with %v", got, text, err)
			}
			if st != nil && (listedStatement(st) || p.lateral(st, o)) && !checkedListed {
				if want, refusals := p.listedPrepare(text, st, boundArgs(a), o); want != "" {
					if len(refusals) > 0 {
						return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the rules refuse %q with one of %q", got, text, refusals)
					}
					return i, outcome{}, fmt.Sprintf("s4ql gives %v, and the pinned build of SQLite fails at the statement %q with %q", got, text, want)
				}
			}
			refusal = p.refusedAlone(text, a, o)
			if st != nil {
				inOrder = p.inOrder(st, text, [][]any{a}, o)
				if ordered != nil {
					ordered.replace(i, inOrder)
				}
				// Evaluate scalar subqueries against the state before this part runs, since a write
				// changes it; judge only after SQLite shows whether this part came past them.
				sub = p.checkSubqueries(text, st, a, o)
			}
		}
		want := run(tb, o, callExec, inOrder, [][]any{a}, severalMattnText)
		p.y.compared()
		if want.failed == "" {
			if refusal != "" {
				return i, outcome{}, fmt.Sprintf("s4ql gives %v, and runs the statement %q with the arguments %#v, which its rules for a statement alone refuse with %v", got, text, a, refusal)
			}
			if failure := sub.judge(p, got); failure != "" {
				return i, outcome{}, failure
			}
			if s, err := stmt.Check(text); err == nil && p.tx != nil {
				if drop, ok := s.(*stmt.DropTable); ok {
					// A table that a later part creates is not one that the transaction emptied.
					filled := p.tx.filled
					p.tx.filled = maps.Clone(filled)
					delete(p.tx.filled, drop.Table.Fold())
					defer func() { p.tx.filled = filled }()
				}
			}
			continue
		}
		switch {
		case got.failed == "" || got.notSupported() || evaluated(got) || strings.HasPrefix(got.err, wrongArguments):
		case part.err == want.err:
			if refusal != "" {
				return i, outcome{}, fmt.Sprintf("s4ql gives %v, and runs the statement %q with the arguments %#v, which its rules for a statement alone refuse with %v", got, text, a, refusal)
			}
			if isRowConstraint(want.err) {
				if failure := sub.judge(p, got); failure != "" {
					return i, outcome{}, failure
				}
			}
			return i, want, ""
		case knownGap(text, part, want) != "":
			p.y.excused(knownGap(text, part, want) + knownGapSuffix)
			return i, want, ""
		case p.startedTable(text, callExec, [][]any{a}, part, want):
			p.y.excused(excusedStartedTable)
			return i, want, ""
		}
		return i, outcome{}, fmt.Sprintf("s4ql gives %v, and SQLite fails at the statement %q with %v", got, text, want)
	}
	if got.failed == "" {
		return len(parts), outcome{}, ""
	}
	return len(parts), outcome{}, fmt.Sprintf("s4ql gives %v, and SQLite runs every statement", got)
}

// refusedAlone is the refusal that s4ql's rules of a statement alone give for the text src of a part
// of a text of several statements, with args, the arguments of its parameters, on o, as SQLite has
// the tables there before the part runs, or "" if they give none: the check of the text, an
// argument that s4ql does not support, as [argumentRefusal] gives it, and, as [pair.checkRefused]
// judges a statement alone, that of a column that is added, as [pair.addRefusal] gives it, or dropped, as [pair.dropRefusal] does, one of the
// refusals of an upsert, as [pair.upsertRefusals] gives them, one of the refusals of its arithmetic,
// as [pair.arithmeticRefusals] gives them, or of the type of a value, as [pair.typeRefusal] gives it.
func (p *pair) refusedAlone(src string, args []any, o runner) string {
	s, err := stmt.Check(src)
	keyed := ""
	if err == nil && s != nil {
		_, keyed = p.keyRefusal(s, o)
	}
	switch {
	case err != nil:
		return err.Error()
	case s == nil:
		return ""
	case argumentRefusal(args) != "":
		return argumentRefusal(args)
	case keyed != "":
		return keyed
	case addOf(s) != nil:
		return p.addRefusal(addOf(s), o)
	case dropOf(s) != nil:
		return p.dropRefusal(dropOf(s), o)
	case upsertOf(s) != nil:
		if refusals := p.upsertRefusals(src, upsertOf(s), boundArgs(args), o); len(refusals) > 0 {
			return refusals[0]
		}
		return ""
	case listedStatement(s) || p.lateral(s, o):
		bound := boundArgs(args)
		if want, refusals := p.listedPrepare(src, s, bound, o); want != "" {
			if len(refusals) > 0 {
				return refusals[0]
			}
			return ""
		}
		if refusals := p.listedRefusals(src, s, bound, o); len(refusals) > 0 {
			return refusals[0]
		}
		return ""
	case stmttest.HasExpression(s):
		if refusals := p.arithmeticRefusals(src, s, boundArgs(args), o); len(refusals) > 0 {
			return refusals[0]
		}
		return ""
	}
	return p.typeRefusal(src, s, args, o)
}

// sqliteStatement is a statement of a text as [sqliteStatements] reads it: its span, from its first
// token to the end of the semicolon that ends it, or of its last token, and whether a semicolon ends
// it.
type sqliteStatement struct {
	stmt.Span
	semi bool
}

// sqliteStatements of the text src, as SQLite's sqlite3_complete (complete.c) reads where a
// statement ends, on the tokens of SQLite's tokenizer: a semicolon ends a statement, but within the
// body of a CREATE TRIGGER, which a semicolon after END ends. Spaces, comments, and empty statements
// are in no statement. The oracle reads the statements of a text so, and not as [stmt.Split] does.
func sqliteStatements(src string) []sqliteStatement {
	// The classes of tokens of sqlite3_complete, and its table of states: invalid, start, normal,
	// explain, create, trigger, semi, and end.
	const (
		semi = iota
		ws
		other
		explain
		create
		temp
		trigger
		end
	)
	trans := [8][8]int{
		{1, 0, 2, 3, 4, 2, 2, 2},
		{1, 1, 2, 3, 4, 2, 2, 2},
		{1, 2, 2, 2, 2, 2, 2, 2},
		{1, 3, 3, 2, 4, 2, 2, 2},
		{1, 4, 2, 2, 2, 4, 5, 2},
		{6, 5, 5, 5, 5, 5, 5, 5},
		{6, 6, 5, 5, 5, 5, 5, 7},
		{1, 7, 5, 5, 5, 5, 5, 5},
	}
	var statements []sqliteStatement
	state, from, last := 0, 0, 0
	for _, t := range token.Tokens(src) {
		class := other
		switch t.Kind {
		case token.Semi:
			class = semi
		case token.Space, token.Comment:
			class = ws
		case token.Explain:
			class = explain
		case token.Create:
			class = create
		case token.Temp:
			class = temp
		case token.Trigger:
			class = trigger
		case token.End:
			class = end
		}
		next := trans[state][class]
		switch {
		case state <= 1 && class != semi && class != ws:
			from = t.Offset
		case next == 1 && state > 1:
			statements = append(statements, sqliteStatement{Span: stmt.Span{Start: from, End: t.Offset + t.Len}, semi: true})
		}
		if class != ws {
			last = t.Offset + t.Len
		}
		state = next
	}
	if state > 1 {
		statements = append(statements, sqliteStatement{Span: stmt.Span{Start: from, End: last}})
	}
	return statements
}

// spaceRule is the oracle's rule of the spaces of a text of several statements: the "not supported"
// with which s4ql must refuse the text src before any statement runs, or "". mattn hands SQLite each
// statement after the first as the text after the semicolon of the statement before it, with Go's
// strings.TrimSpace applied, so mattn and SQLite read the text differently where the trim removes a
// character that SQLite does not read as a space, or a space that SQLite reads as part of a token:
// at the start of the text after a statement, "space after a statement", and, if text follows the
// first statement, at the end of the text, as [trimmedEndAt] says. s4ql reads the statements, as
// [sqliteStatements] gives them, up to the first that its check refuses, and the rule looks at the
// end after the first statement, and then at the start of the text after each statement that s4ql
// reads.
func spaceRule(src string) string {
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		// The text is refused as a whole, for its bytes.
		return ""
	}
	trimmed := len(strings.TrimRightFunc(src, unicode.IsSpace))
	for i, s := range sqliteStatements(src) {
		if st, err := stmt.Check(src[s.Start:s.End]); err != nil || st == nil || !s.semi {
			return ""
		}
		if i == 0 && s.End < len(src) {
			if at, ok := trimmedEndAt(src, trimmed); ok {
				return fmt.Sprintf("s4ql: not supported: space at the end of the text that SQLite reads as part of a token (at offset %v)", at)
			}
		}
		if s.End >= trimmed {
			return ""
		}
		// SQLite's tokens of the spaces that the trim removes there: a token of SQLite's spaces starts
		// with a space, a tab, a line break, or a form feed, and may hold a vertical tab after it, which
		// starts no token.
		spaces := src[s.End : len(src)-len(strings.TrimLeftFunc(src[s.End:], unicode.IsSpace))]
		for _, t := range token.Tokens(spaces) {
			if t.Kind != token.Space {
				return fmt.Sprintf("s4ql: not supported: space after a statement that SQLite reads as part of a token (at offset %v)", s.End+t.Offset)
			}
		}
	}
	return ""
}

// trimmedEndAt is where SQLite reads the end of src from the offset trimmed on, which Go's TrimSpace
// removes, otherwise than it reads src without it, and true: at trimmed, if a token runs past it that
// is no comment that stays one without the end, such as a string without its closing quote, a name
// that ends in a no-break space, or a block comment of which only `/*` is left, which SQLite reads as
// a slash at the end of a text; or at the first token after it that is not of SQLite's spaces. It
// reports false if SQLite reads both alike.
func trimmedEndAt(src string, trimmed int) (int, bool) {
	for _, t := range token.Tokens(src) {
		switch {
		case t.Offset+t.Len <= trimmed:
		case t.Offset < trimmed && t.Kind == token.Comment:
			if src[t.Offset:trimmed] == "/*" {
				return trimmed, true
			}
		case t.Offset < trimmed:
			return trimmed, true
		case t.Kind != token.Space:
			return t.Offset, true
		}
	}
	return 0, false
}

// reachForms counts in the tally the forms of the text src, of several statements as
// [sqliteStatements] reads them, that a split must read as SQLite does, by the position of the
// statement in the text, first, in the middle, or last: a CREATE TRIGGER, whose body holds
// semicolons; a name in double quotes and a string that hold a semicolon; statements that depend on
// each other, a create table and a later statement of its table, by the first of them, or the last
// if the first is not the first of the text; and a comment that holds a semicolon before the
// statements, between two, and after them. It counts every such text of an Exec, also one that
// [pair.several] leaves to the checks of a statement alone because [stmt.Split] refuses its first
// statement, as it refuses a CREATE TRIGGER first: there s4ql's error must be the check's of the
// whole text, which a split that read the trigger otherwise would not give.
func (p *pair) reachForms(src string) {
	ss := sqliteStatements(src)
	if p.y == nil || len(ss) < 2 {
		return
	}
	count := func(what string, i int) {
		position := "in the middle"
		switch i {
		case 0:
			position = "first"
		case len(ss) - 1:
			position = "last"
		}
		p.y["reached: several statements: "+what+" "+position]++
	}
	created := map[string]int{}
	dependent := false
	for i, s := range ss {
		var kinds []token.Kind
		quoted, text := false, false
		for _, t := range token.Tokens(src[s.Start:s.End]) {
			value := src[s.Start+t.Offset : s.Start+t.Offset+t.Len]
			switch t.Kind {
			case token.Space, token.Comment:
				continue
			case token.ID:
				quoted = quoted || strings.HasPrefix(value, `"`) && strings.Contains(value, ";")
				if c, ok := created[strings.ToLower(value)]; ok && !dependent && len(kinds) > 0 && kinds[0] != token.Create {
					dependent = true
					if c == 0 {
						count("statements that depend on each other", 0)
					} else {
						count("statements that depend on each other", i)
					}
				}
				if len(kinds) >= 2 && kinds[0] == token.Create && kinds[1] == token.Table && !slices.Contains(kinds, token.ID) {
					created[strings.ToLower(value)] = i
				}
			case token.String:
				text = text || strings.Contains(value, ";")
			}
			kinds = append(kinds, t.Kind)
		}
		if len(kinds) >= 2 && kinds[0] == token.Create && (kinds[1] == token.Trigger || len(kinds) >= 3 && kinds[1] == token.Temp && kinds[2] == token.Trigger) {
			count("create trigger", i)
		}
		if quoted {
			count("name in double quotes with a semicolon", i)
		}
		if text {
			count("string with a semicolon", i)
		}
	}
	positions := map[string]bool{}
	for _, t := range token.Tokens(src) {
		if t.Kind != token.Comment || !strings.Contains(src[t.Offset:t.Offset+t.Len], ";") {
			continue
		}
		switch {
		case t.Offset < ss[0].Start:
			positions["before the first statement"] = true
		case t.Offset >= ss[len(ss)-1].End:
			positions["after the last statement"] = true
		case !slices.ContainsFunc(ss, func(s sqliteStatement) bool { return s.Start <= t.Offset && t.Offset < s.End }):
			positions["between statements"] = true
		}
	}
	for position := range positions {
		p.y["reached: several statements: comment with a semicolon "+position]++
	}
}

// errorOffset of the error text err: the offset that it ends with, as "(at offset 12)", and true, or
// false if it ends with none.
func errorOffset(err string) (int, bool) {
	i := strings.LastIndex(err, " (at offset ")
	if i < 0 || !strings.HasSuffix(err, ")") {
		return 0, false
	}
	var at int
	if _, scanned := fmt.Sscanf(err[i:], " (at offset %d)", &at); scanned != nil {
		return 0, false
	}
	return at, true
}

// shifted is the error text err with the offset that it ends with, if it has one, less start: the
// offset in the text of a part of the text that starts at start.
func shifted(err string, start int) string {
	at, ok := errorOffset(err)
	if !ok {
		return err
	}
	return fmt.Sprintf("%v (at offset %v)", err[:strings.LastIndex(err, " (at offset ")], at-start)
}

// compareIn compares every table of SQLite on o and every table that a text created, through a query
// of each on s4ql's s and on o, where the call ran, in the transaction if it ran in one, and gives
// what differs, or "".
func (p *pair) compareIn(s, o runner) string {
	tb := p.tb
	tb.Helper()
	rows, err := o.QueryContext(tb.Context(), "select name from sqlite_schema where type = 'table' order by name collate binary")
	is.NotError(tb, err)
	var names []string
	for rows.Next() {
		var name string
		is.NotError(tb, rows.Scan(&name))
		names = append(names, name)
	}
	is.NotError(tb, rows.Err())
	is.NotError(tb, rows.Close())
	for name := range p.created {
		if !slices.ContainsFunc(names, func(n string) bool { return stmt.Name{Value: n}.Fold() == stmt.Name{Value: name}.Fold() }) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		q := "select * from " + stmttest.Quote(name)
		held, want := run(tb, s, callQuery, q, nil, s4qlText), run(tb, o, callQuery, q, nil, mattnText)
		if held.full() != want.full() {
			return fmt.Sprintf("after it, the table %q holds in s4ql\n%v\nand in SQLite\n%v", name, held.full(), want.full())
		}
	}
	return ""
}

// reachSeveral counts in the tally what the text src of several statements, with the parts that
// [stmt.Split] gives and the arguments args, reached with s4ql's outcome got, which stopped at the part
// of the number stopped, -1 before any part, and len(parts) after every part, in the scope of the
// call: the number of its statements, the kinds of the statements that ran, the arguments, too few
// and too many, a statement that failed after one ran and one that failed before the last, by its
// error, the empty statements and comments before, between, and after the statements, and a last
// statement with RETURNING that ran.
func (p *pair) reachSeveral(src string, parts []stmt.Part, args []any, got outcome, stopped int, scope string) {
	if p.y == nil {
		return
	}
	count := func(what string) {
		p.y["reached: several statements: "+what]++
		if scope != "" {
			p.y[scope+": reached: several statements: "+what]++
		}
	}
	outcome := "ok"
	if got.failed != "" {
		outcome = "failed"
	}
	count(outcome)
	count(fmt.Sprint(min(len(parts), 5), " statements ", outcome))
	if len(args) > 0 {
		count("with arguments " + outcome)
	}
	for i, part := range parts[:max(0, min(stopped, len(parts)))] {
		count(statementKind(src[part.Span.Start:part.Span.End]) + " that ran")
		if i == len(parts)-1 && returns(part.Statement) {
			count("last statement with RETURNING that ran")
		}
	}
	switch {
	case strings.HasPrefix(got.err, wrongArguments) && stopped < 0:
		count("more arguments than parameters")
	case strings.HasPrefix(got.err, wrongArguments):
		count("fewer arguments than parameters")
	}
	if got.failed != "" && stopped > 0 && stopped <= len(parts) {
		what := messageKind(got.err)
		switch {
		case got.notSupported():
			what = "not supported"
		case evaluated(got):
			what = "evaluation error"
		case what == got.err:
			what = "another error"
		}
		count("failed after a statement ran: " + what)
		if stopped < len(parts)-1 {
			count("failed before the last statement: " + what)
		}
	}
	first, last := parts[0].Statement.Bounds(), parts[len(parts)-1].Statement.Bounds()
	if fills(src[:first.Start]) {
		count("empty statement or comment before the first statement")
	}
	for i := 1; i < len(parts); i++ {
		if fills(src[parts[i-1].Statement.Bounds().End:parts[i].Statement.Bounds().Start]) {
			count("empty statement or comment between statements")
			break
		}
	}
	if fills(src[last.End:]) {
		count("empty statement or comment after the last statement " + outcome)
	}
}

// fills reports whether src holds a semicolon or a comment.
func fills(src string) bool {
	return slices.ContainsFunc(token.Tokens(src), func(t token.Token) bool { return t.Kind == token.Semi || t.Kind == token.Comment })
}

// severalText of the outcome of an Exec of a text of several statements on r: the rows affected of
// its result, or its error. If changes, it ends with the count of changes that SQLite has on the
// connection of r after it, as `select changes()` gives it, which only mattn's SQLite answers.
// mattn's own errors, such as `not enough args to execute query: want 1 got 0`, are given as they
// are.
func severalText(tb testing.TB, r runner, src string, args []any, changes bool) string {
	tb.Helper()
	ctx := tb.Context()
	res, err := r.ExecContext(ctx, src, args...)
	var text string
	switch {
	case err == nil:
		o := result(tb, outcome{}, res)
		text = "affected " + o.affected
	case changes:
		if _, ok := errors.AsType[sqlite3.Error](err); ok {
			text = "failed with " + mattnText(tb, err)
		} else {
			text = "failed with " + err.Error()
		}
	default:
		text = "failed with " + s4qlText(tb, err)
	}
	if changes {
		var n int64
		is.NotError(tb, r.QueryRowContext(ctx, "select changes()").Scan(&n))
		text += fmt.Sprint(", changes() ", n)
	}
	return text
}

// TestSeveral runs texts of several statements through Exec on both sides, on a pinned connection
// and in transactions, and compares what each gives and the tables after it. Where mattn's driver
// gives what s4ql does not copy, the test pins both outcomes and what s4ql's rule leaves of the
// tables, as the comment of the case says.
func TestSeveral(t *testing.T) {
	ins := func(v int) string { return fmt.Sprint("insert into t1 (v1) values (", v, ")") }
	tests := []struct {
		name  string
		setup []string
		src   string
		args  []any
		// s4ql and mattn are the outcomes of each, as severalText gives them. The count of changes of
		// s4ql's result must be the changes() of mattn's SQLite after the same text, unless the case
		// has an oracle.
		s4ql, mattn string
		// oracle, if set, is what mattn runs on the database that the tables are compared with, so
		// that it holds what s4ql's rule leaves of them, and "-" for nothing. The text itself then runs
		// in mattn on a database of its own, with the same set-up.
		oracle string
	}{
		{name: "statements with arguments, a comment, an empty statement, and a select", src: t1 + "; ;-- c\n" + "insert into t1 (v1) values (?);\nupdate t1 set v1 = ? where v1 = ?; select * from t1 where v1 = ?",
			args: []any{1, 2, 1, 2}, s4ql: "affected 1", mattn: "affected 1, changes() 1"},
		{name: "a create table and a select after an insert", setup: []string{t1}, src: ins(1) + "; " + ins(2) + "; delete from t1; create table t2 (v1 int primary key) strict, without rowid; select * from t2",
			s4ql: "affected 2", mattn: "affected 2, changes() 2"},
		{name: "a failed insert in the middle, which sets the count to 0", setup: []string{t1}, src: ins(1) + "; " + ins(1) + "; " + ins(2),
			s4ql: "failed with 19/1555: UNIQUE constraint failed: t1.v1", mattn: "failed with 19/1555: UNIQUE constraint failed: t1.v1, changes() 0"},
		{name: "a syntax error in the middle", setup: []string{t1}, src: ins(1) + "; insert into t1 (v1) valus (2); " + ins(3),
			s4ql: `failed with 1/1: near "valus": syntax error`, mattn: `failed with 1/1: near "valus": syntax error, changes() 1`},
		{name: "an error of the names in the middle", setup: []string{t1}, src: ins(1) + "; insert into t9 (v1) values (2); " + ins(3),
			s4ql: "failed with 1/1: no such table: t9", mattn: "failed with 1/1: no such table: t9, changes() 1"},
		{name: "an incomplete statement at the end", setup: []string{t1}, src: ins(1) + "; insert into",
			s4ql: "failed with 1/1: incomplete input", mattn: "failed with 1/1: incomplete input, changes() 1"},
		{name: "a RETURNING in the middle", setup: []string{t1}, src: ins(1) + " returning v1; " + ins(2) + "; select * from t1",
			s4ql: "affected 1", mattn: "affected 1, changes() 1"},
		{name: "too few arguments, which runs the statements before the one that lacks them", setup: []string{t1},
			src: "insert into t1 (v1) values (?); insert into t1 (v1) values (?)", args: []any{1},
			s4ql:  "failed with s4ql: wrong number of arguments: 1 for a text whose statements up to the one at offset 32 have 2 parameters",
			mattn: "failed with not enough args to execute query: want 1 got 0, changes() 1"},
		{name: "a comment at the end", setup: []string{t1}, src: ins(1) + "; -- c", s4ql: "affected 1", mattn: "affected 1, changes() 1"},
		{name: "a semicolon at the end", setup: []string{t1}, src: ins(1) + ";;", s4ql: "affected 1", mattn: "affected 1, changes() 1"},
		{name: "a semicolon and a space at the end", setup: []string{t1}, src: ins(1) + "; \n", s4ql: "affected 1", mattn: "affected 1, changes() 1"},
		// mattn steps a statement with RETURNING once, and its result has the count of the statement
		// before; SQLite's count after it is that of the RETURNING, which s4ql gives.
		{name: "a RETURNING at the end", setup: []string{t1, ins(1), ins(2)}, src: ins(3) + "; delete from t1 returning v1",
			s4ql: "affected 3", mattn: "affected 1, changes() 3", oracle: ins(3) + "; delete from t1"},
		// It is SQLite's count before the last statement, which a call before sets where no statement
		// of the text before the last does.
		{name: "a RETURNING at the end after a statement that sets no count", setup: []string{t1, ins(1), ins(2), ins(3), "delete from t1 where v1 > 1"},
			src:  "create table t2 (v1 int primary key) strict, without rowid; " + ins(4) + " returning v1",
			s4ql: "affected 1", mattn: "affected 2, changes() 1", oracle: "create table t2 (v1 int primary key) strict, without rowid; " + ins(4)},
		// Each of these, s4ql refuses before any statement runs.
		{name: "more arguments than parameters, which mattn drops", setup: []string{t1}, src: "insert into t1 (v1) values (?); " + ins(2), args: []any{1, 9},
			s4ql:  "failed with s4ql: wrong number of arguments: 2 for a text whose 2 statements have 1 parameter",
			mattn: "affected 1, changes() 1", oracle: "-"},
		{name: "a no-break space after a semicolon, which mattn's TrimSpace removes and SQLite reads as a name", setup: []string{t1}, src: ins(1) + ";\u00a0" + ins(2),
			s4ql:  "failed with s4ql: not supported: space after a statement that SQLite reads as part of a token (at offset 31)",
			mattn: "affected 1, changes() 1", oracle: "-"},
		{name: "a vertical tab after a semicolon, which SQLite does not read as a space where a token starts", setup: []string{t1}, src: ins(1) + ";\v" + ins(2),
			s4ql:  "failed with s4ql: not supported: space after a statement that SQLite reads as part of a token (at offset 31)",
			mattn: "affected 1, changes() 1", oracle: "-"},
		{name: "a no-break space at the end", setup: []string{t1}, src: ins(1) + "; " + ins(2) + "\u00a0",
			s4ql:  "failed with s4ql: not supported: space at the end of the text that SQLite reads as part of a token (at offset 62)",
			mattn: "affected 1, changes() 1", oracle: "-"},
		{name: "a block comment that the trim makes a slash", setup: []string{t1}, src: ins(1) + "; /* ",
			s4ql:  "failed with s4ql: not supported: space at the end of the text that SQLite reads as part of a token (at offset 34)",
			mattn: `failed with 1/1: near "/": syntax error, changes() 1`, oracle: "-"},
		{name: "a string without its closing quote, whose spaces the trim takes from the message", setup: []string{t1}, src: ins(1) + "; select 'abc  ",
			s4ql:  "failed with s4ql: not supported: space at the end of the text that SQLite reads as part of a token (at offset 43)",
			mattn: `failed with 1/1: unrecognized token: "'abc", changes() 1`, oracle: "-"},
		// A statement that s4ql does not support ends the run after the statements before it.
		{name: "a statement that s4ql does not support in the middle", setup: []string{t1}, src: ins(1) + "; drop view if exists v; " + ins(2),
			s4ql:  "failed with s4ql: not supported: DROP VIEW (at offset 37)",
			mattn: "affected 1, changes() 1", oracle: ins(1)},
	}
	w := newWorld(t)
	for _, test := range tests {
		t.Run("should give what mattn gives for "+test.name, func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, s := range test.setup {
				_, err := p.s.ExecContext(t.Context(), s)
				is.NotError(t, err)
				_, err = p.o.ExecContext(t.Context(), s)
				is.NotError(t, err)
			}
			got := severalText(t, p.s, test.src, test.args, false)
			is.Equal(t, test.s4ql, got)
			if test.oracle == "" {
				is.Equal(t, test.mattn, severalText(t, p.o, test.src, test.args, true))
				if !strings.HasPrefix(got, "failed") {
					is.Equal(t, "affected "+strings.TrimPrefix(test.mattn[strings.LastIndex(test.mattn, "changes() "):], "changes() "), got)
				}
			} else {
				scratch, err := sql.Open(anyOrderDriver, filepath.Join(t.TempDir(), "scratch.db"))
				is.NotError(t, err)
				defer func() { is.NotError(t, scratch.Close()) }()
				scratch.SetMaxOpenConns(1)
				for _, s := range test.setup {
					_, err := scratch.ExecContext(t.Context(), s)
					is.NotError(t, err)
				}
				is.Equal(t, test.mattn, severalText(t, scratch, test.src, test.args, true))
				if test.oracle != "-" {
					_, err := p.o.ExecContext(t.Context(), test.oracle)
					is.NotError(t, err)
				}
			}
			is.Equal(t, "", p.compareTables())
		})
	}

	for _, commit := range []bool{true, false} {
		t.Run(fmt.Sprintf("should keep the statements before one that fails in a transaction, which goes on, and commits them: %v", commit), func(t *testing.T) {
			p := newPair(t, w, false, nil)
			defer p.close()
			for _, r := range []queryer{p.s, p.o} {
				_, err := r.ExecContext(t.Context(), t1)
				is.NotError(t, err)
			}
			var txs []*sql.Tx
			for _, r := range []queryer{p.s, p.o} {
				tx, err := r.BeginTx(t.Context(), nil)
				is.NotError(t, err)
				txs = append(txs, tx)
			}
			src := ins(1) + "; " + ins(2) + "; " + ins(1) + "; " + ins(3)
			is.Equal(t, "failed with 19/1555: UNIQUE constraint failed: t1.v1", severalText(t, txs[0], src, nil, false))
			is.Equal(t, "failed with 19/1555: UNIQUE constraint failed: t1.v1, changes() 0", severalText(t, txs[1], src, nil, true))
			src = ins(4) + "; " + ins(5)
			is.Equal(t, "affected 1", severalText(t, txs[0], src, nil, false))
			is.Equal(t, "affected 1, changes() 1", severalText(t, txs[1], src, nil, true))
			for _, tx := range txs {
				if commit {
					is.NotError(t, tx.Commit())
				} else {
					is.NotError(t, tx.Rollback())
				}
			}
			is.Equal(t, "", p.compareTables())
		})
	}
}

// TestChanges runs, on a pinned connection of each side, an upsert that fails in s4ql, and then twice
// a create table if not exists of a table that is there, which sets no count of changes, so that its
// rows affected is SQLite's count of changes after the upsert. No probe of the pair runs: each side
// is a plain connection. An upsert that fails in both sets SQLite's count to 0, and s4ql's rows
// affected after it must be the changes() of mattn's SQLite after the same calls. One that fails with
// s4ql's evaluation error, where SQLite runs the statement, leaves the count as it was, as every
// evaluation error does, being s4ql's own refusal, so it is not run in SQLite, whose count is then
// that of the calls before it.
func TestChanges(t *testing.T) {
	const (
		table  = "create table t (k int primary key, n int not null, v int) strict, without rowid"
		exists = "create table if not exists t (k int primary key) strict, without rowid"
	)
	tests := []struct {
		name  string
		setup []string
		src   string
		args  []any
		// evaluation is set for an upsert that fails with s4ql's evaluation error, which is not run in
		// SQLite.
		evaluation bool
		// s4ql and mattn are what each gives for the upsert and the two create table if not exists
		// after it, as severalText gives them, joined by "; ", and mattn's "not run" for an upsert that
		// is not run in SQLite.
		s4ql, mattn string
	}{
		{name: "an upsert whose DO UPDATE breaks NOT NULL on a conflict", setup: []string{table, "insert into t values (1, 1, 1)"},
			src:   "insert into t values (1, 2, 3) on conflict (k) do update set n = null",
			s4ql:  "failed with 19/1299: NOT NULL constraint failed: t.n; affected 0; affected 0",
			mattn: "failed with 19/1299: NOT NULL constraint failed: t.n, changes() 0; affected 0, changes() 0; affected 0, changes() 0"},
		{name: "an upsert with DO NOTHING whose proposed row breaks NOT NULL on a conflict", setup: []string{table, "insert into t values (1, 1, 1)"},
			src:   "insert into t values (1, null, 3) on conflict (k) do nothing",
			s4ql:  "failed with 19/1299: NOT NULL constraint failed: t.n; affected 0; affected 0",
			mattn: "failed with 19/1299: NOT NULL constraint failed: t.n, changes() 0; affected 0, changes() 0; affected 0, changes() 0"},
		{name: "an upsert with DO UPDATE whose proposed row breaks NOT NULL without a conflict", setup: []string{table, "insert into t values (1, 1, 1)"},
			src:   "insert into t values (5, null, 3) on conflict (k) do update set v = 1",
			s4ql:  "failed with 19/1299: NOT NULL constraint failed: t.n; affected 0; affected 0",
			mattn: "failed with 19/1299: NOT NULL constraint failed: t.n, changes() 0; affected 0, changes() 0; affected 0, changes() 0"},
		{name: "an upsert whose DO UPDATE overflows on a conflict, after a count of 1", setup: []string{table, "insert into t values (1, 1, 9223372036854775807)"},
			src: "insert into t values (1, 2, 3) on conflict (k) do update set v = v + 1", evaluation: true,
			s4ql:  "failed with s4ql: integer overflow in + (at offset 65); affected 1; affected 1",
			mattn: "not run; affected 1, changes() 1; affected 1, changes() 1"},
		{name: "an upsert whose DO UPDATE overflows on a conflict, after a count of 0", setup: []string{table, "insert into t values (1, 1, 9223372036854775807)", "update t set v = 0 where k = 9"},
			src: "insert into t values (1, 2, 3) on conflict (k) do update set v = v + 1", evaluation: true,
			s4ql:  "failed with s4ql: integer overflow in + (at offset 65); affected 0; affected 0",
			mattn: "not run; affected 0, changes() 0; affected 0, changes() 0"},
		{name: "an upsert whose part without a column of DO UPDATE divides by zero without a conflict, after a count of 0", setup: []string{table, "insert into t values (1, 1, 1)", "update t set v = 0 where k = 9"},
			src: "insert into t values (5, 2, 3) on conflict (k) do update set v = (2 / ?) + excluded.v", args: []any{0}, evaluation: true,
			s4ql:  "failed with s4ql: division by zero in / (at offset 66); affected 0; affected 0",
			mattn: "not run; affected 0, changes() 0; affected 0, changes() 0"},
	}
	w := newWorld(t)
	for _, test := range tests {
		t.Run("should give mattn's count of changes after "+test.name, func(t *testing.T) {
			p := newPair(t, w, true, nil)
			defer p.close()
			for _, s := range test.setup {
				for _, r := range []runner{p.s, p.o} {
					_, err := r.ExecContext(t.Context(), s)
					is.NotError(t, err)
				}
			}
			got := []string{severalText(t, p.s, test.src, test.args, false)}
			want := []string{"not run"}
			if !test.evaluation {
				want[0] = severalText(t, p.o, test.src, test.args, true)
			}
			for range 2 {
				s4ql, mattn := severalText(t, p.s, exists, nil, false), severalText(t, p.o, exists, nil, true)
				got, want = append(got, s4ql), append(want, mattn)
				is.Equal(t, "affected "+mattn[strings.LastIndex(mattn, "changes() ")+len("changes() "):], s4ql)
			}
			is.Equal(t, test.s4ql, strings.Join(got, "; "))
			is.Equal(t, test.mattn, strings.Join(want, "; "))
			is.Equal(t, "", p.compareTables())
		})
	}
}

// reachComputed counts with count what the statement s of the text src, with the arguments of each
// run, whose outcome of s4ql is got, reaches of a value that it computes as it runs, on the tables
// that SQLite has on o before the call, each run by its outcome, as kind names it, or by the kind of
// its evaluation error, of a default or not. For a create table, each default that is an expression,
// on the key or another column, and each that calls strftime or randomblob. For an insert that
// leaves out a column whose default is an expression, by SQLite's table: the insert, or the upsert
// with DO NOTHING or DO UPDATE; one whose computed default calls strftime or randomblob; one that
// computes the default of the key; and one whose default of a column that does not take NULL gives
// NULL in SQLite, which fails with `NOT NULL constraint failed`. For a statement with randomblob in
// the SET of an update or in a WHERE, as [stmttest.RandomSites] finds it, the statement by its kind
// and where randomblob is.
func (p *pair) reachComputed(src string, s stmt.Statement, runs [][]any, got outcome, o runner, kind func(outcome) string, count func(string)) {
	tb := p.tb
	tb.Helper()
	outcomeOf := func(out outcome) string {
		for _, e := range stmttest.EvaluationKinds {
			name := strings.TrimPrefix(e.Error(), "s4ql: ")
			switch {
			case !strings.HasPrefix(out.err, e.Error()):
			case strings.Contains(out.err, " in the DEFAULT of the column "):
				return "evaluation error of a default: " + name
			default:
				return "evaluation error: " + name
			}
		}
		return kind(out)
	}
	calls := func(e stmt.Expression, f stmt.Function) bool {
		var walk func(e stmt.Expression) bool
		walk = func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprCall && e.Function == f || slices.ContainsFunc(e.Operands, walk)
		}
		return walk(e)
	}
	functions := []stmt.Function{stmt.FuncStrftime, stmt.FuncRandomblob}
	switch s := s.(type) {
	case nil:
		return
	case *stmt.CreateTable:
		for _, c := range s.Columns {
			e := c.Default.Expression
			if !e.Present() {
				continue
			}
			on := map[bool]string{true: "the key", false: "another column"}[c.PrimaryKey]
			count("create table with a default expression on " + on + " " + outcomeOf(got))
			for _, f := range functions {
				if calls(e, f) {
					count("create table with a default expression that calls " + f.String() + " " + outcomeOf(got))
				}
			}
		}
		return
	case *stmt.Insert:
		_, columns := p.columnsIn(o, s.Table.Value)
		positions, ok := stmttest.Positions(columns, s)
		if columns == nil || !ok {
			return
		}
		var computed []stmttest.TableColumn
		var es []stmt.Expression
		for at, c := range columns {
			if slices.Contains(positions, at) {
				continue
			}
			if e, ok := stmttest.DefaultExpression(c.Type, c.Default); ok {
				computed, es = append(computed, c), append(es, e)
			}
		}
		if computed == nil {
			return
		}
		what := "insert"
		switch {
		case s.Conflict.Action == stmt.DoUpdate:
			what = "upsert with DO UPDATE"
		case s.Conflict.Present():
			what = "upsert with DO NOTHING"
		}
		for _, out := range got.runs() {
			count(what + " that computes a default expression: " + outcomeOf(out))
			for _, f := range functions {
				if slices.ContainsFunc(es, func(e stmt.Expression) bool { return calls(e, f) }) {
					count("insert that computes a default expression that calls " + f.String() + ": " + outcomeOf(out))
				}
			}
			if slices.ContainsFunc(computed, func(c stmttest.TableColumn) bool { return c.PrimaryKey }) {
				count("insert that computes the default expression of the key: " + outcomeOf(out))
			}
			if strings.Contains(out.err, "NOT NULL constraint failed") && slices.ContainsFunc(computed, func(c stmttest.TableColumn) bool {
				var null bool
				return !c.Nullable && o.QueryRowContext(tb.Context(), "select ("+c.Default+"\n) is null").Scan(&null) == nil && null
			}) {
				count("insert whose default expression gives NULL to a column that does not take NULL")
			}
		}
		return
	}
	set, where := stmttest.RandomSites(s)
	statement := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	for _, out := range got.runs() {
		if set {
			count("update with randomblob in SET: " + outcomeOf(out))
		}
		if where {
			count(statement + " with randomblob in WHERE: " + outcomeOf(out))
		}
	}
}
