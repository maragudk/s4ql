package engine

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

var (
	// ErrNoStatement is the error of a text that holds no statement: one that is empty or holds only
	// spaces, comments, and semicolons. SQLite prepares such a text into no statement and gives no
	// error, so this error is not SQLite's, and is not a failure of the text either.
	ErrNoStatement = errors.New("s4ql: the text holds no statement")

	// ErrInternal is matched by the error of a fault of s4ql: something happened that the engine
	// rules out, such as a refusal of the storage core for a table that the engine had checked. It
	// is never SQLite's error.
	ErrInternal = errors.New("s4ql: internal error")

	// ErrArguments is matched by the error of a statement that is given another number of arguments
	// than it has parameters. Its message says both numbers. SQLite binds NULL to a parameter that is
	// given no argument, and refuses an argument for a parameter that the statement does not have;
	// s4ql refuses both, and runs nothing. It is not SQLite's error, and not "not supported".
	ErrArguments = errors.New("s4ql: wrong number of arguments")

	// ErrTooLarge is matched by the error of a commit whose commit object is larger than the store
	// takes in one write. Nothing of the transaction is committed, and the same changes would give a
	// commit object of the same size again. The error also matches [core.ErrTooLarge].
	ErrTooLarge = errors.New("s4ql: the transaction is too large to commit")

	// ErrRowsOpen is the error of a statement in a transaction that spans statements, and of a begin
	// of such a transaction, on a connection whose rows of an earlier query have not ended; and of a
	// commit of a write transaction while a loop over the rows of one of its queries runs, which then
	// rolls the transaction back. A connection runs one query at a time.
	ErrRowsOpen = errors.New("s4ql: the rows of an earlier query of the connection are open")

	// ErrTxOpen is the error of a begin on a connection whose transaction is open.
	ErrTxOpen = errors.New("s4ql: a transaction is open on the connection")

	// ErrNoTx is the error of a commit or a roll back on a connection without a transaction.
	ErrNoTx = errors.New("s4ql: no transaction is open on the connection")

	// ErrTxDone is the last error of rows whose transaction ended while a loop over them ran: the
	// loop ends at its next row with it, and reads nothing more.
	ErrTxDone = errors.New("s4ql: the transaction of the rows has ended")

	// ErrSubqueryRows is the kind of the evaluation error of a scalar subquery that finds a second
	// row, where SQLite takes the first, which no order decides. The error matches
	// [expr.ErrEvaluation] too, and has the effect of every other evaluation error on its statement
	// and its transaction: see [subqueryRowsError].
	ErrSubqueryRows = errors.New("s4ql: subquery used as a value gave more than one row")

	// errPanicked is the error in the event of a statement that panicked in the engine. The panic goes
	// on to the caller, and the error is only in the event.
	errPanicked = fmt.Errorf("%w: the statement panicked", ErrInternal)
	// errTxPanicked is the error in the span of a transaction whose end or whose event panicked in the
	// engine. The panic goes on to the caller, and the error is only in the span.
	errTxPanicked = fmt.Errorf("%w: the transaction panicked", ErrInternal)
)

// checkArguments of a statement with the given number of parameters: the error of [countArguments],
// and then "not supported" for the first argument that is not a value that a column can hold, as
// [checkArgument] says. Whether it is of the type of its column is checked when the statement runs,
// after SQLite's errors of the names. No value of an argument is in an error.
func checkArguments(parameters int, args []*s4qlpb.Value) error {
	if err := countArguments(parameters, len(args)); err != nil {
		return err
	}
	return checkValues(args)
}

// checkValues args, the arguments of a statement, as [checkArgument] checks each, by its number.
func checkValues(args []*s4qlpb.Value) error {
	for i, a := range args {
		if err := checkArgument(i+1, a); err != nil {
			return err
		}
	}
	return nil
}

// checkArgument a, the argument of the given number: "not supported" for a value of no kind, which
// no column holds, for a real that is not a number or is infinite, which SQLite stores as NULL or as
// itself, and for text that is not valid UTF-8 or holds the character NUL, which s4ql never stores.
// An integer, a blob, NULL, and every other real and text are values that a column can hold.
func checkArgument(number int, a *s4qlpb.Value) error {
	var which string
	switch a.WhichKind() {
	case s4qlpb.Value_Integer_case, s4qlpb.Value_Blob_case, s4qlpb.Value_Null_case:
		return nil
	case s4qlpb.Value_Real_case:
		switch r := a.GetReal(); {
		case math.IsNaN(r):
			which = "is a real that is not a number"
		case math.IsInf(r, 0):
			which = "is an infinite real"
		default:
			return nil
		}
	case s4qlpb.Value_Text_case:
		switch text := a.GetText(); {
		case !utf8.ValidString(text):
			which = "is text that is not valid UTF-8"
		case strings.IndexByte(text, 0) >= 0:
			which = "is text that holds the character NUL"
		default:
			return nil
		}
	default:
		which = "has no value"
	}
	return fmt.Errorf("%w: argument %v, which %v", stmt.ErrNotSupported, number, which)
}

// checkValueLength is [checkLength] of the value v of e, a literal or a parameter of a statement with the
// arguments args. SQLite measures a literal when it steps the statement, after it has bound every
// argument, so the error of one is a [stepError] unless an argument is too long as well.
func checkValueLength(e Expr, v *s4qlpb.Value, args []*s4qlpb.Value, limit int) error {
	err := checkLength(v, limit)
	if _, argument := e.(*Parameter); err == nil || argument {
		return err
	}
	return literalTooBig(args, limit)
}

// literalTooBig is the error of a literal that is longer than the limit: see [checkValueLength].
func literalTooBig(args []*s4qlpb.Value, limit int) error {
	for _, a := range args {
		if err := checkLength(a, limit); err != nil {
			return err
		}
	}
	return &stepError{err: tooBig()}
}

// checkLength of the value v: SQLite's error for a text or a blob that is longer than limit bytes,
// which SQLite gives when it binds such an argument.
func checkLength(v *s4qlpb.Value, limit int) error {
	var n int
	switch v.WhichKind() {
	case s4qlpb.Value_Text_case:
		n = len(v.GetText())
	case s4qlpb.Value_Blob_case:
		n = len(v.GetBlob())
	}
	if n > limit {
		return tooBig()
	}
	return nil
}

// checkType of the value v for the column at position of the table t: "not supported" unless the
// value has the type of the column, an integer for INT and INTEGER, a real for REAL, text for TEXT,
// and a blob for BLOB, also where SQLite would convert it or give an error of its own. NULL has no
// type, and is never refused: an insert checks the NOT NULL of a column before, and a comparison
// with NULL is neither true nor false. The value comes from the expression e, an argument or a
// literal, which the message names, and use says in the message how the value meets the column:
// "for" for a value of an insert, and "compared with" for one that a condition compares with it.
func checkType(t *s4qlpb.CreateTable, position int, v *s4qlpb.Value, e Expr, use string) error {
	c := t.GetColumns()[position]
	var holds bool
	switch c.GetType() {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		holds = v.HasInteger()
	case s4qlpb.Type_TYPE_REAL:
		holds = v.HasReal()
	case s4qlpb.Type_TYPE_TEXT:
		holds = v.HasText()
	case s4qlpb.Type_TYPE_BLOB:
		holds = v.HasBlob()
	case expr.ColumnNumber, expr.ColumnMixed:
		// Of a body, whose values no value meets, not even NULL.
		what, err := valueName(e, v)
		if err != nil {
			return err
		}
		class := columnClass(c.GetType())
		return unmet(fmt.Sprintf("%v %v %v", what, use, columnName(t, position)), class, class)
	default:
		return internalError("a column of type %v", c.GetType())
	}
	if holds || v.HasNull() {
		return nil
	}
	what, err := valueName(e, v)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %v %v %v", stmt.ErrNotSupported, what, use, columnName(t, position))
}

// limitCount is the number of rows of a LIMIT whose expression e, a literal or a parameter, has the
// value v: an integer from 0. Every other value is "not supported", by the rule of exact types, as
// [checkType] refuses a value of another type than its column: a negative integer, which SQLite
// reads as no limit; a real and a text, which SQLite converts to an integer where they hold one, and
// refuses with `datatype mismatch` where they do not; and a blob and NULL, which SQLite refuses with
// `datatype mismatch`. The statement pass has refused every such literal, so the value is the
// argument of a parameter, which the message names by its number, without its value.
func limitCount(e Expr, v *s4qlpb.Value) (int64, error) {
	var which string
	switch {
	case v.HasInteger() && v.GetInteger() >= 0:
		return v.GetInteger(), nil
	case v.HasInteger():
		which = "a negative integer"
	case v.HasNull():
		which = "NULL"
	default:
		which = kindName(v)
	}
	p, ok := e.(*Parameter)
	if !ok {
		return 0, internalError("a LIMIT of an expression of type %T, which is %v", e, which)
	}
	return 0, fmt.Errorf("%w: argument %v, which is %v, for LIMIT, which takes an integer from 0", stmt.ErrNotSupported, p.Number, which)
}

// kindName of the kind of the value v, in a sentence: "an integer", "a real", "text",
// "a blob", or "NULL".
func kindName(v *s4qlpb.Value) string {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return "an integer"
	case s4qlpb.Value_Real_case:
		return "a real"
	case s4qlpb.Value_Text_case:
		return "text"
	case s4qlpb.Value_Blob_case:
		return "a blob"
	case s4qlpb.Value_Null_case:
		return "NULL"
	}
	return fmt.Sprint("a value of kind ", v.WhichKind())
}

// countArguments: [ErrArguments] if n arguments are not one for each of the given number of
// parameters, with both numbers in its message, and nil otherwise.
func countArguments(parameters, n int) error {
	if n == parameters {
		return nil
	}
	return fmt.Errorf("%w: %v for a statement with %v %v", ErrArguments, n, parameters, parameterNoun(parameters))
}

// internalError that matches [ErrInternal], and wraps nothing else.
func internalError(format string, args ...any) error {
	return fmt.Errorf("%w: %v", ErrInternal, fmt.Sprintf(format, args...))
}

// The errors of SQLite that the supported statements can give, with the names in the form that
// SQLite prints in each.

// tableExists is `table %s already exists`, with the name of the table as the statement writes it,
// quotes and all, as SQLite prints its token.
func tableExists(raw string, offset int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: fmt.Sprintf("table %v already exists", raw), Offset: offset}
}

// noSuchTable is `no such table: %s`, with the value of the name of the table that the statement
// writes.
func noSuchTable(value string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "no such table: " + value, Offset: -1}
}

// indexNamed is `there is already an index named %s`, for a create table under the name of an index,
// with the value of the name that the statement writes.
func indexNamed(value string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "there is already an index named " + value, Offset: -1}
}

// tableNamed is `there is already a table named %s`, for a create index under the name of a table,
// with the value of the name of the index that the statement writes.
func tableNamed(value string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "there is already a table named " + value, Offset: -1}
}

// indexExists is `index %s already exists`, with the value of the name of the index that the
// statement writes.
func indexExists(value string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "index " + value + " already exists", Offset: -1}
}

// noSuchIndex is `no such index: %s`, with the value of the name of the index that the statement
// writes.
func noSuchIndex(value string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "no such index: " + value, Offset: -1}
}

// constraintIndexDropped is `index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped`,
// for a drop index of the index that SQLite makes for a constraint of a table.
func constraintIndexDropped() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError,
		Message: "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped", Offset: -1}
}

// noSuchColumn is `table %s has no column named %s`, with the values of the names that the statement
// writes.
func noSuchColumn(table, column string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: fmt.Sprintf("table %v has no column named %v", table, column), Offset: -1}
}

// noTablesSpecified is `no tables specified`, for a `*` in the select list of a select without FROM.
func noTablesSpecified() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "no tables specified", Offset: -1}
}

// noSuchResultColumn is `no such column: %s`, for the name of a column of a select list or of a
// condition that the table does not have, with the value of the name. For a name in double quotes, SQLite, whose build
// takes double quotes for names only, adds that it may have been meant as a string: `no such column:
// "%s" - should this be a string literal in single-quotes?`.
func noSuchResultColumn(name stmt.Name) error {
	message := "no such column: " + name.Value
	if strings.HasPrefix(name.Raw, `"`) {
		message = `no such column: "` + name.Value + `" - should this be a string literal in single-quotes?`
	}
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: name.Offset}
}

// valuesSupplied is `table %s has %d columns but %d values were supplied`, for an insert without a
// list of columns, with the value of the name of the table that the statement writes.
func valuesSupplied(table string, columns, values int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError,
		Message: fmt.Sprintf("table %v has %v columns but %v values were supplied", table, columns, values), Offset: -1}
}

// valuesForColumns is `%d values for %d columns`, for an insert whose list of columns has another
// number of columns than it has values.
func valuesForColumns(values, columns int) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError,
		Message: fmt.Sprintf("%v values for %v columns", values, columns), Offset: -1}
}

// notNullFailed is `NOT NULL constraint failed: %s.%s`, for a column that does not take NULL and that
// an insert gives NULL or leaves out, with the names as the table stores them.
func notNullFailed(table, column string) error {
	return &sqlerr.Error{Code: sqlerr.CodeConstraint, ExtendedCode: sqlerr.CodeConstraintNotNull,
		Message: "NOT NULL constraint failed: " + table + "." + column, Offset: -1}
}

// tooBig is `string or blob too big`, which SQLite gives for a text or a blob, and a row, that is
// longer than its limit.
func tooBig() error {
	return &sqlerr.Error{Code: sqlerr.CodeTooBig, ExtendedCode: sqlerr.CodeTooBig, Message: "string or blob too big", Offset: -1}
}

// likeError is SQLite's error of LIKE with the message, which it gives where a row reaches the LIKE.
func likeError(message string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: -1}
}

// malformedJSON is SQLite's error of -> and ->> for a text that is no JSON.
func malformedJSON() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "malformed JSON", Offset: -1}
}

// subqueryRowsError is the error of a scalar subquery, at the offset of its opening parenthesis, that
// found a second row: "s4ql: subquery used as a value gave more than one row (at offset 22)". It
// matches [ErrSubqueryRows] and [expr.ErrEvaluation] with [errors.Is], and is not SQLite's error.
type subqueryRowsError struct {
	offset int
}

func (e *subqueryRowsError) Error() string {
	return fmt.Sprintf("%v (at offset %v)", ErrSubqueryRows, e.offset)
}

// Is reports whether target is [ErrSubqueryRows] or [expr.ErrEvaluation].
func (e *subqueryRowsError) Is(target error) bool {
	return target == ErrSubqueryRows || target == expr.ErrEvaluation
}

// stepError marks an error SQLite gives when it steps a statement, even
// when the engine computes the failing value before reading the outer rows.
// A failed write then sets the count of changes to zero, as [built] says.
type stepError struct {
	err error
}

func (e *stepError) Error() string { return e.err.Error() }

func (e *stepError) Unwrap() error { return e.err }

// built is the result of a statement whose sink's build failed with err: that of a statement that
// changed nothing and leaves the count of changes, as SQLite's errors of preparing and of binding
// leave it, but for a [stepError] error, which SQLite gives when it steps the statement, and
// which sets the count to 0 for a statement that sets it, as the plan p says.
func built(p Plan, err error) Result {
	if _, ok := errors.AsType[*stepError](err); ok {
		return Result{SetsChanges: setsChanges(p)}
	}
	return Result{}
}

// schemaTooBig reports whether SQLite refuses the create table of the table with the name, which
// keeps the text sql, as too big under the length limit. SQLite writes the table into its schema
// with an UPDATE of sqlite_schema whose text it formats under the limit, with the name twice and
// sql, each in single quotes and with every single quote doubled, and it gives `string or blob too
// big` when it prepares the statement if that text is limit bytes or longer. The register numbers
// in the text, #2 and #1, are those of every create table that s4ql supports.
func schemaTooBig(name, sql string, limit int) bool {
	quoted := func(s string) int { return len(s) + strings.Count(s, "'") + 2 }
	const rest = len("UPDATE 'main'.sqlite_master SET type='table', name=, tbl_name=, rootpage=#2, sql= WHERE rowid=#1")
	return rest+2*quoted(name)+quoted(sql) >= limit
}

// indexTooBig reports whether SQLite refuses the create index of the index with the name on the
// table, whose name is given as the table stores it, which keeps the text sql, as too big under the
// length limit. SQLite writes the index into its schema with an INSERT into sqlite_schema whose text
// it formats under the limit, with the two names and sql, each in single quotes and with every single
// quote doubled, and it gives `string or blob too big` when it prepares the statement if that text is
// limit bytes or longer. The register number in the text, #1, is that of every create index that
// s4ql supports.
func indexTooBig(name, table, sql string, limit int) bool {
	quoted := func(s string) int { return len(s) + strings.Count(s, "'") + 2 }
	const rest = len("INSERT INTO 'main'.sqlite_master VALUES('index',,,#1,);")
	return rest+quoted(name)+quoted(table)+quoted(sql) >= limit
}

// columnTooBig is the error of an ALTER TABLE ADD COLUMN whose text of the column, sql, is too long
// for SQLite under the length limit, or nil. SQLite writes the column into its schema with an UPDATE of
// sqlite_schema whose text it formats under the limit, with the name of the table and sql, each in
// single quotes and with every single quote doubled, and it gives `string or blob too big` when it
// prepares the statement if that text is limit bytes or longer.
//
// The text also has, twice, the offset in the statement of the table at which the column goes, which
// is of two digits or more, and only SQLite knows that statement as it was written. So a text that is
// too long for some offset below the limit, and not for one of two digits, is not supported. Nor is one
// that is longer than the limit by itself, for which SQLite can run out of memory first.
func columnTooBig(table, column, sql string, limit int) error {
	quoted := func(s string) int { return len(s) + strings.Count(s, "'") + 2 }
	const rest = len(`UPDATE "main".sqlite_master SET sql = printf('%.s, ',sql) ||  || substr(sql,1+length(printf('%.s',sql))) WHERE type = 'table' AND name = `)
	size := rest + quoted(table) + quoted(sql)
	switch digits := len(fmt.Sprint(limit)); {
	case size+2*digits < limit:
		return nil
	case len(sql) > limit || size+2*2 < limit:
		return columnTooLong(table, column)
	}
	return tooBig()
}

// columnTooLong is s4ql's "not supported" for a column for which the statement that SQLite writes to
// add it, or that of the table in the cache, is longer than the length limit, or so near it that s4ql
// cannot tell whether SQLite takes it.
func columnTooLong(table, column string) error {
	return fmt.Errorf("%w: the column %v of the table %v, for which the cache or SQLite writes a statement that may be longer than the length limit", stmt.ErrNotSupported, column, table)
}

// tooLongForCache is s4ql's "not supported" for a table or an index, what, of the name, that SQLite
// takes under the length limit and whose statement in the cache is longer than the limit, which the
// storage refuses. The cache writes every name in double quotes, NOT NULL after every column outside
// the key that does not take NULL, and each default in its canonical form, so its statement can be
// longer than the text of the statement by an amount that grows with the columns and the defaults,
// and a statement under the limit can meet it, where SQLite gives no error and creates the table or
// the index.
func tooLongForCache(what, name string) error {
	return fmt.Errorf("%w: the %v %v, whose statement in the cache is longer than the length limit", stmt.ErrNotSupported, what, name)
}

// renameTooLong is s4ql's "not supported" for the new name of a table or a column, what, with which a
// statement of the cache is longer than the length limit, that of the table, of one of its indexes, or of a
// table that references it, or with which one that SQLite writes to rename it may be.
func renameTooLong(what, name string) error {
	return fmt.Errorf("%w: the name %v of the %v, with which a statement in the cache or one of SQLite's may be longer than the length limit; choose a shorter one", stmt.ErrNotSupported, name, what)
}

// renameTooBig is the error of a rename of a table to the name to, or of one of its columns, what, for which
// SQLite may write a statement that is too long under the length limit, or nil. SQLite renames with UPDATE
// statements of sqlite_schema whose text it formats under the limit, with the name of the table and the new
// name in single quotes and with every single quote doubled, and it can give `string or blob too big` if such
// a text is limit bytes or longer. For a table, 3.55.0 has both names there four times beside less than 720
// bytes, and 3.54.1 at most three times beside less than 320. For a column, both have the table there twice
// and the new name once beside less than 300.
//
// SQLite also refuses a rename after which the statement of the table as it was written is too long, which
// only SQLite knows.
func renameTooBig(what, table, to string, limit int) error {
	quoted := func(s string) int { return len(s) + strings.Count(s, "'") + 2 }
	size := func(to string) int {
		if what == "column" {
			return 300 + 2*quoted(table) + quoted(to)
		}
		return 720 + 4*quoted(table) + 4*quoted(to)
	}
	switch {
	case size(to) < limit:
		return nil
	case what == "table" && size("x") >= limit:
		// No other name helps. For a column, one always does, since a table whose name is too long for that
		// has no room in the schema.
		return fmt.Errorf("%w: the rename of the table %v, for whose name a statement of SQLite's may be longer than the length limit", stmt.ErrNotSupported, table)
	}
	return renameTooLong(what, to)
}

// columnOfCast is s4ql's "not supported" for a column whose default is a CAST of a literal, on a table
// with rows. SQLite computes the CAST for them, and the storage takes a literal there.
func columnOfCast(table, column string) error {
	return fmt.Errorf("%w: the column %v, whose default is a CAST, on the table %v, which has rows; write the value that the default gives as a literal",
		stmt.ErrNotSupported, column, table)
}

// columnOfEmptied is s4ql's "not supported" for a column that only a table without rows takes, on a
// table whose rows the transaction deleted. SQLite adds it, and the storage cannot record it: see
// [core.ErrTableEmptied].
func columnOfEmptied(table, column string) error {
	return fmt.Errorf("%w: the column %v, which only a table without rows takes, on the table %v, whose rows the transaction deleted; add the column in a transaction of its own after this one, or give it a constant default other than NULL",
		stmt.ErrNotSupported, column, table)
}

// readOnlyDatabase is `attempt to write a readonly database`, which SQLite gives for a statement that
// would write on a connection under `pragma query_only = 1`, when it steps the statement.
func readOnlyDatabase() error {
	return &sqlerr.Error{Code: sqlerr.CodeReadOnly, ExtendedCode: sqlerr.CodeReadOnly, Message: "attempt to write a readonly database", Offset: -1}
}

// conflictTarget is `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`, for an
// upsert whose conflict target is not the primary key of its table.
func conflictTarget() error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", Offset: -1}
}

// noSuchSetColumn is `no such column: %s`, for a column of the SET of an update that the table does
// not have, with the value of the name, also for a name in double quotes: SQLite's update gives it
// itself, and not its resolver of names, which adds the question about quotes.
func noSuchSetColumn(name stmt.Name) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "no such column: " + name.Value, Offset: -1}
}

// misuseAggregateFunction is `misuse of aggregate function %s()`, which SQLite gives when an
// aggregate appears in WHERE or SET of a non-aggregate query, update, delete, or upsert.
func misuseAggregateFunction(name stmt.Name) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "misuse of aggregate function " + name.Value + "()", Offset: name.Offset}
}

// wrongArgumentCount is `wrong number of arguments to function %s()`, which SQLite gives for a call of
// a function that takes another number of arguments.
func wrongArgumentCount(name stmt.Name) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "wrong number of arguments to function " + name.Value + "()", Offset: name.Offset}
}

// misuseAggregate is `misuse of aggregate: %s()`, which SQLite gives when an aggregate appears in
// the WHERE of an aggregate query, after all names in the WHERE have resolved.
func misuseAggregate(name stmt.Name) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "misuse of aggregate: " + name.Value + "()", Offset: name.Offset}
}

// misuseAliasedAggregate is `misuse of aliased aggregate %s`, which SQLite gives when an alias of
// an aggregate result column is referenced where aggregates are not allowed (such as inside an
// aggregate in WHERE).
func misuseAliasedAggregate(name string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "misuse of aliased aggregate " + name, Offset: -1}
}

// misuseAliasedWindow is `misuse of aliased window function %s`, which SQLite gives when an alias of
// a window function appears outside the ORDER BY. SQLite keeps no offset for it.
func misuseAliasedWindow(name string) error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: "misuse of aliased window function " + name, Offset: -1}
}

// checkInRecordLength checks that a text or blob value v fits inside SQLite's 1-column ephemeral
// index record under limit, failing with SQLite's step-time `string or blob too big` otherwise.
func checkInRecordLength(v *s4qlpb.Value, limit int) error {
	if limit <= 0 {
		return nil
	}
	switch v.WhichKind() {
	case s4qlpb.Value_Text_case:
		if expr.InRecordLength(len(v.GetText()), true) > limit {
			return &stepError{err: tooBig()}
		}
	case s4qlpb.Value_Blob_case:
		if expr.InRecordLength(len(v.GetBlob()), false) > limit {
			return &stepError{err: tooBig()}
		}
	}
	return nil
}
