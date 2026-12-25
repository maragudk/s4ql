package expr

import (
	"errors"
	"fmt"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/sql/stmt"
)

var (
	// ErrEvaluation is matched by every [*Error]: an operation of an expression whose operands give
	// no value in s4ql, where SQLite gives a value that s4ql refuses, a real for an integer overflow,
	// NULL for a division by zero, an infinity, NULL for a time out of range, one byte for a length
	// of randomblob, or a text of invalid bytes; or where SQLite fails too, for a text or a blob longer
	// than the length limit, for the absolute value of the smallest integer, or for a pattern or an escape
	// character that LIKE does not take.
	ErrEvaluation = errors.New("s4ql: evaluation error")

	// ErrOverflow is the kind of an [*Error] of an operation on integers whose result does not fit a
	// signed 64-bit integer, where SQLite computes the result as a real: also the negation of the
	// smallest integer, and its division by -1.
	ErrOverflow = errors.New("s4ql: integer overflow")

	// ErrDivisionByZero is the kind of an [*Error] of a division by the integer 0 or the real 0.0 or
	// -0.0, where SQLite gives NULL.
	ErrDivisionByZero = errors.New("s4ql: division by zero")

	// ErrNotFinite is the kind of an [*Error] of an operation on reals whose result is infinite, or
	// not a number, where SQLite gives the infinity, or NULL.
	ErrNotFinite = errors.New("s4ql: real result that is not finite")

	// ErrTooLong is the kind of an [*Error] of a concatenation or a call whose text is longer than
	// the length limit of [Program.Bind], where SQLite fails with SQLITE_TOOBIG, `string or blob too
	// big`, and of a literal longer than the limit, which SQLite refuses as well, or reads as NULL
	// for a blob. For strftime it comes also for a shorter text, where SQLite asks for room for the
	// number of a %f or a %J beyond the limit.
	ErrTooLong = errors.New("s4ql: text or blob longer than the length limit")

	// ErrTimeRange is the kind of an [*Error] of a call of a function of date and time at a time before
	// the first millisecond after noon of -4713-11-24 or after the last of 9999-12-31, outside the range
	// of SQLite's functions of date and time, where SQLite gives NULL, but for strftime(format) and the
	// calls without 'now' after 9999, which it computes from a date of no time at all.
	ErrTimeRange = errors.New("s4ql: time outside the range of the date and time functions")

	// ErrRandomLength is the kind of an [*Error] of a call of randomblob whose length is NULL or below
	// 1, where SQLite gives a blob of one byte.
	ErrRandomLength = errors.New("s4ql: length of randomblob that is NULL or below 1")

	// ErrLikePattern is the kind of an [*Error] of a LIKE whose pattern is longer than 50,000 bytes,
	// where SQLite fails too, with SQLITE_ERROR, `LIKE or GLOB pattern too complex`.
	ErrLikePattern = errors.New("s4ql: pattern of LIKE longer than 50000 bytes")

	// ErrLikeEscape is the kind of an [*Error] of a LIKE whose escape is the empty text or one of more
	// than one character, where SQLite fails too, with SQLITE_ERROR, `ESCAPE expression must be a single
	// character`.
	ErrLikeEscape = errors.New("s4ql: escape of LIKE that is not one character")

	// ErrAbsolute is the kind of an [*Error] of abs of the smallest integer, whose absolute value does
	// not fit a signed 64-bit integer, where SQLite fails too, with `integer overflow`.
	ErrAbsolute = errors.New("s4ql: absolute value of the smallest integer")

	// ErrInvalidText is the kind of an [*Error] of a cast of a blob to text, or of a call of char, whose
	// result is not valid UTF-8 or has the character NUL, which SQLite gives as a text and s4ql has no
	// text for.
	ErrInvalidText = errors.New("s4ql: text that is not valid UTF-8 or has the character NUL")

	// ErrJSONMalformed is the kind of an [*Error] of -> or ->> of a text that is no JSON for SQLite either,
	// where SQLite fails too, with SQLITE_ERROR, `malformed JSON`.
	ErrJSONMalformed = errors.New("s4ql: malformed JSON")

	// ErrJSON5 is the kind of an [*Error] of -> or ->> of a text that is no JSON by RFC 8259 and that SQLite
	// reads as JSON5.
	ErrJSON5 = errors.New("s4ql: document that is JSON5 and no JSON")

	// ErrJSONDuplicate is the kind of an [*Error] of -> or ->> of a document with an object that has a name
	// twice, of which SQLite reads the first and other engines the last.
	ErrJSONDuplicate = errors.New("s4ql: document with a name twice in one object")

	// ErrJSONSurrogate is the kind of an [*Error] of -> or ->> of a document with an escape for half of a
	// surrogate pair without the other half, which is no character.
	ErrJSONSurrogate = errors.New("s4ql: document with an unpaired surrogate")

	// ErrJSONName is the kind of an [*Error] of -> or ->> of a document with a name that has the character
	// NUL, which SQLite takes for the end of the name.
	ErrJSONName = errors.New("s4ql: document with the character NUL in a name")

	// ErrJSONType is the kind of an [*Error] of a CAST of a ->> whose value has another type than the CAST
	// names, which SQLite converts, an object to 0.
	ErrJSONType = errors.New("s4ql: JSON value of another type than its CAST")

	// ErrInternal is matched by the error of a fault of s4ql: something happened that the evaluator
	// rules out, such as a value of another type than its column in a row.
	ErrInternal = errors.New("s4ql: internal error")
)

// Error of an operation of an expression whose operands give no value that s4ql gives. It matches
// [ErrEvaluation] and its Kind with [errors.Is]. Its message names no value, since a value may come
// from a row or an argument.
type Error struct {
	// Kind of the error: [ErrOverflow], [ErrDivisionByZero], [ErrNotFinite], [ErrTooLong],
	// [ErrTimeRange], [ErrRandomLength], [ErrLikePattern], [ErrLikeEscape], [ErrAbsolute],
	// [ErrInvalidText], [ErrJSONMalformed], [ErrJSON5], [ErrJSONDuplicate], [ErrJSONSurrogate],
	// [ErrJSONName], or [ErrJSONType].
	Kind error
	// Op is the operator that failed, [stmt.ExprCall] for a scalar call,
	// [stmt.ExprAggregate] for an aggregate, or [stmt.ExprValue] for a literal.
	Op stmt.ExpressionKind
	// Function of a call that failed, and 0 for an operator.
	Function stmt.Function
	// Aggregate of a failed aggregate, or 0.
	Aggregate stmt.Aggregate
	// Span of the operator's node in the text of the statement, as [stmt.Expression] has it.
	Span stmt.Span
	// found at the path of a document, such as "a string", where Kind is [ErrJSONType].
	found string
	path  *jsondoc.Path
}

// Error gives the message of the kind, the operator, function, or aggregate, and the offset of its node,
// such as "s4ql: integer overflow in + (at offset 17)" or "s4ql: text or blob longer than the length
// limit in hex (at offset 17)". That of an [ErrJSONType] says what is at which path: "s4ql: a string at $.n in a
// CAST to INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean (at offset 7)".
func (e *Error) Error() string {
	if e.found != "" {
		return fmt.Sprintf("%v (at offset %v)", typeMessage(e.Function, e.found, e.path), e.Span.Start)
	}
	name := nodeName(e.Op, e.Function)
	if e.Op == stmt.ExprAggregate {
		name = e.Aggregate.String()
	}
	return fmt.Sprintf("%v in %v (at offset %v)", e.Kind, name, e.Span.Start)
}

// Is reports whether target is [ErrEvaluation] or the Kind of e.
func (e *Error) Is(target error) bool {
	return target == ErrEvaluation || target == e.Kind
}

// internalError gives an error that matches [ErrInternal], with a message of format and args.
func internalError(format string, args ...any) error {
	return fmt.Errorf("%w: %v", ErrInternal, fmt.Sprintf(format, args...))
}
