package s4ql

import (
	"errors"
	"strings"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Error of SQLite: the error that SQLite gives for the same statement, with SQLite's result code,
// extended result code, and message. An error of a statement is one if [errors.As] finds a *Error
// in it. The codes are listed at https://sqlite.org/rescode.html.
//
// It is never an error of s4ql's own: "not supported", and the errors of the instance, carry no
// result code.
type Error struct {
	// Code is SQLite's primary result code, such as 19 for SQLITE_CONSTRAINT.
	Code int

	// ExtendedCode is SQLite's extended result code, such as 1555 for SQLITE_CONSTRAINT_PRIMARYKEY
	// and 2067 for SQLITE_CONSTRAINT_UNIQUE.
	ExtendedCode int

	// Message of SQLite, such as `no such table: t1`.
	Message string
}

// Error gives SQLite's message, which is [Error.Message].
func (e *Error) Error() string { return e.Message }

// The errors of s4ql's own, which an error of the driver matches with [errors.Is]. An error matches
// at most one of them, but for an evaluation error, which matches [ErrEvaluation] and at most one of
// its kinds. Its message says more, such as what is not supported or why the instance stopped.
var (
	// ErrNotSupported is matched by the error of SQL that s4ql does not support and that is not a
	// syntax error in SQLite, also where SQLite would give an error of its own for it, and of a call
	// of database/sql that s4ql does not support. The message starts with
	// "s4ql: not supported: " and names what is not supported. The statement was not run, but for the
	// error of [database/sql.Result.LastInsertId], whose statement has run.
	ErrNotSupported = errors.New("s4ql: not supported")

	// ErrEvaluation is matched by the error of a statement whose arithmetic has no value that s4ql
	// gives, where SQLite would give a value that s4ql refuses as a quirk: an integer overflow, where
	// SQLite gives a real; a division by zero, where SQLite gives NULL; and a real result that is not
	// finite, where SQLite gives an infinity. It is matched too by the error of a scalar subquery that
	// finds more than one row, where SQLite gives the first, by that of a function of date and time,
	// such as strftime, date, or current_timestamp, at a time of the statement outside the range of
	// SQLite's date and time functions, where SQLite gives NULL, zeros, or a time past the range, and
	// by that of randomblob of a length that is NULL or below 1, where SQLite gives one byte, and by
	// that of a cast to text or a char whose text is not valid UTF-8 or has the character NUL. It is
	// matched by the errors of -> and ->> too, where SQLite gives a value: of a document that is JSON5
	// and no JSON, that has a name twice in one object, or that has an unpaired surrogate or a name with
	// the character NUL, and of a value of another type than the cast around its ->>. The error
	// also matches the kind: [ErrOverflow], [ErrDivisionByZero], [ErrNotFinite], [ErrSubqueryRows],
	// [ErrNegativeZero], or [ErrOpenZero];
	// those of a function of date and time, of randomblob, of such a text, and of JSON match no kind, and
	// their messages are "s4ql: time outside the range of the date and time functions in strftime (at
	// offset 7)", "s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 7)", for a
	// text, one that names cast or char, and for JSON, such as "s4ql: a string at $.a in a CAST to REAL,
	// which takes a number (at offset 14)". Its message
	// names the kind and its offset in the text, that of the operator of arithmetic, such as "s4ql:
	// integer overflow in + (at offset 42)", that of the opening parenthesis of the subquery, or that
	// of the function, and no value; for the DEFAULT of a column it names the column in place of the
	// offset. The statement changed nothing, and a transaction that it ran in
	// stays open, as after SQLite's error of a constraint.
	ErrEvaluation = errors.New("s4ql: evaluation error")

	// ErrOverflow is matched by the error of an integer result of arithmetic that does not fit 64
	// bits, which also matches [ErrEvaluation].
	ErrOverflow = errors.New("s4ql: integer overflow")

	// ErrDivisionByZero is matched by the error of a division of arithmetic by 0, 0.0, or -0.0, which
	// also matches [ErrEvaluation].
	ErrDivisionByZero = errors.New("s4ql: division by zero")

	// ErrNotFinite is matched by the error of a real result of arithmetic, or of a cast, that is not
	// finite, which also matches [ErrEvaluation].
	ErrNotFinite = errors.New("s4ql: real result that is not finite")

	// ErrSubqueryRows is matched by the error of a scalar subquery that finds more than one row,
	// which also matches [ErrEvaluation]. SQLite takes the first row then, which no order decides,
	// and s4ql refuses, as the SQL standard does. Its message gives the offset of the subquery's
	// opening parenthesis, such as "s4ql: subquery used as a value gave more than one row (at offset
	// 22)". The subquery stops at its second row, and an evaluation error of a row before that comes
	// first.
	ErrSubqueryRows = errors.New("s4ql: subquery used as a value gave more than one row")

	// ErrNegativeZero is matched by the error of a write of -0.0 into a REAL column, which also matches
	// [ErrEvaluation]. SQLite stores the value. 0.0 and -0.0 are equal and still differ, so which of them stands for a
	// group of equal values would depend on the order in which the rows are read. The message names the column, such
	// as "s4ql: negative zero for the REAL column t.price". Adding 0.0 to a value makes 0.0 of both.
	ErrNegativeZero = errors.New("s4ql: negative zero")

	// ErrOpenZero is matched by the error of a statement that would return or store a zero of which the order of the
	// rows decides the sign, which also matches [ErrEvaluation]: where 0.0 and -0.0 come together in one group of a GROUP
	// BY, a DISTINCT, or a UNION, in a min or a max, or in rows that tie in an ORDER BY. SQLite gives one of the two.
	// The message names the place, such as "s4ql: 0.0 or -0.0 by the order of the rows in the result column 1". Only
	// a value that is computed can be -0.0, and adding 0.0 to it makes 0.0 of both.
	ErrOpenZero = errors.New("s4ql: 0.0 or -0.0 by the order of the rows")

	// ErrNotServing is matched by the error of a statement that the instance refused because it
	// does not hold a valid lease of the database now: it has just started, another instance holds
	// the lease, or the object store cannot be reached. The statement is not committed. The error is
	// temporary: the instance keeps trying to get the lease, and [database/sql.DB.PingContext] waits
	// until it serves.
	ErrNotServing = errors.New("s4ql: the instance does not serve now")

	// ErrOutcomeUnknown is matched by the error of a statement whose context ended before the
	// instance knew whether its commit was applied, and of one whose commit the instance has to look
	// for in a log that it cannot read. The statement may be committed, may not be, and may still
	// become committed. It is the one error of a statement that does not mean "not committed", so a
	// statement that is run again after it can be applied twice. The instance serves nothing until
	// it has found out.
	ErrOutcomeUnknown = errors.New("s4ql: the outcome of the commit is unknown")

	// ErrStopped is matched by the error of every statement that reaches an instance that has
	// stopped for good, of every ping of it, of the commit and the roll back of a transaction on it,
	// of the end of rows and the close of rows and of a statement, and of preparing a statement and
	// opening a connection on it, but for a roll back and a close after the close of the database,
	// and for the close of a connection: its cache or a temporary file failed, the log in
	// the object store does not hold what its cache has, it met a manifest or a log there that it
	// cannot read, or it was closed. The message carries the cause. Nothing brings the
	// instance back: the application closes the [database/sql.DB] and opens the database again.
	ErrStopped = errors.New("s4ql: the instance has stopped")

	// ErrSpoolLimit is matched when a statement exceeds [Options.SpoolLimit]
	// or a single encoded spool row would exceed SQLite's record limit.
	// The transaction can continue.
	ErrSpoolLimit = errors.New("s4ql: statement spool size limit exceeded")

	// ErrTooLarge is matched by the error of a commit whose commit object is larger than the object
	// store takes in one write: the commit of a transaction, or of a statement of its own. Nothing is
	// committed, and the same changes fail in the same way again. The limit is 5 GiB, or less on a
	// store that takes less. The message starts with "s4ql: the transaction is too large to commit: ".
	ErrTooLarge = errors.New("s4ql: the transaction is too large to commit")
)

// failure is an error of s4ql's own: one that matches is with [errors.Is], if is is not nil, and
// kind, if kind is not nil, and that unwraps to its cause, if it has one.
type failure struct {
	is      error
	kind    error
	message string
	cause   error
}

func (f *failure) Error() string {
	return f.message
}

func (f *failure) Is(target error) bool {
	return f.is != nil && target == f.is || f.kind != nil && target == f.kind
}

func (f *failure) Unwrap() error {
	return f.cause
}

// notSupported error of what, which names what is not supported.
func notSupported(what string) error {
	return &failure{is: ErrNotSupported, message: "s4ql: not supported: " + what}
}

// publicError of err, an error of the engine or of the storage core, or nil: SQLite's error as an
// [*Error], and every other error as one whose message starts with "s4ql: " and which matches the
// public error for its state, if there is one.
//
// No error that it gives is or wraps [database/sql/driver.ErrBadConn], because nothing below the
// driver gives that error. database/sql runs a statement again when a driver returns it, and a
// write whose outcome is unknown must never run again by itself.
func publicError(err error) error {
	if err == nil {
		return nil
	}
	if se, ok := errors.AsType[*sqlerr.Error](err); ok {
		return &Error{Code: se.Code, ExtendedCode: se.ExtendedCode, Message: se.Message}
	}
	if ns, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
		// The message of the error itself, which starts with "s4ql: not supported: ".
		return &failure{is: ErrNotSupported, message: ns.Error(), cause: err}
	}
	if errors.Is(err, stmt.ErrNotSupported) {
		// An argument that the engine does not support, or a value of another type than its column,
		// whose message starts with "s4ql: not supported: ".
		return &failure{is: ErrNotSupported, message: err.Error(), cause: err}
	}
	if errors.Is(err, engine.ErrSubqueryRows) {
		return &failure{is: ErrEvaluation, kind: ErrSubqueryRows, message: err.Error(), cause: err}
	}
	if errors.Is(err, engine.ErrNegativeZero) {
		return &failure{is: ErrEvaluation, kind: ErrNegativeZero, message: err.Error(), cause: err}
	}
	if errors.Is(err, engine.ErrOpenZero) {
		return &failure{is: ErrEvaluation, kind: ErrOpenZero, message: err.Error(), cause: err}
	}
	if ee, ok := errors.AsType[*expr.Error](err); ok {
		f := &failure{is: ErrEvaluation, message: ee.Error(), cause: err}
		if de, ok := errors.AsType[*engine.DefaultError](err); ok {
			// The error of the default of a column, which names the column and no offset.
			f.message = de.Error()
		}
		switch {
		case errors.Is(ee, expr.ErrOverflow):
			f.kind = ErrOverflow
		case errors.Is(ee, expr.ErrDivisionByZero):
			f.kind = ErrDivisionByZero
		case errors.Is(ee, expr.ErrNotFinite):
			f.kind = ErrNotFinite
		}
		return f
	}
	if errors.Is(err, engine.ErrNoStatement) {
		return &failure{is: ErrNotSupported, message: "s4ql: not supported: a text that holds no statement", cause: err}
	}
	if errors.Is(err, engine.ErrRowsOpen) {
		// A statement in a transaction runs on the connection of the transaction, where the rows hold
		// a statement of the cache, as do the rows of a transaction whose end waits for a loop over
		// them, which only the driver's own interfaces leave.
		return &failure{is: ErrNotSupported, message: "s4ql: not supported: a statement while the rows of a query of a transaction on its connection are open", cause: err}
	}
	if errors.Is(err, core.ErrReaderBusy) {
		// A connection runs one read at a time, on its one reader.
		return &failure{is: ErrNotSupported, message: "s4ql: not supported: a statement that reads on a connection whose rows of an earlier query are open", cause: err}
	}

	f := &failure{message: err.Error(), cause: err}
	if !strings.HasPrefix(f.message, "s4ql: ") {
		f.message = "s4ql: " + f.message
	}
	switch {
	case errors.Is(err, core.ErrOutcomeUnknown):
		f.is = ErrOutcomeUnknown
	case errors.Is(err, core.ErrStopped):
		f.is = ErrStopped
	case errors.Is(err, core.ErrNoLease):
		f.is = ErrNotServing
	case errors.Is(err, core.ErrSpoolLimit):
		f.is = ErrSpoolLimit
	case errors.Is(err, core.ErrTooLarge):
		f.is = ErrTooLarge
	}
	return f
}
