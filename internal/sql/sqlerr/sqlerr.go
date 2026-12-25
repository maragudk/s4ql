// Package sqlerr holds the one type of SQLite's errors as s4ql gives them: an error that SQLite
// gives for the same statement, with SQLite's result code, extended result code, and message, all
// three exactly as SQLite gives them.
//
// The type is for errors that s4ql reproduces. It is never an error that the SQLite library itself
// returned at run time, which is an error of another kind.
package sqlerr

// The result codes that s4ql gives, from https://sqlite.org/rescode.html. An extended result code
// whose low eight bits are a primary code is that primary code with more detail; a primary code is
// also an extended code of its own.
const (
	// CodeError is SQLITE_ERROR, the code of a syntax error and of an error about the schema.
	CodeError = 1
	// CodeConstraint is SQLITE_CONSTRAINT, the primary code of a constraint that a statement broke.
	CodeConstraint = 19
	// CodeConstraintPrimaryKey is SQLITE_CONSTRAINT_PRIMARYKEY, the extended code of a primary key
	// that a statement would have twice.
	CodeConstraintPrimaryKey = CodeConstraint | 6<<8
	// CodeConstraintUnique is SQLITE_CONSTRAINT_UNIQUE, the extended code of the values of a constraint
	// of uniqueness, or of a unique index, that a statement would have twice.
	CodeConstraintUnique = CodeConstraint | 8<<8
	// CodeConstraintNotNull is SQLITE_CONSTRAINT_NOTNULL, the extended code of a column of NOT NULL
	// that a statement would leave without a value.
	CodeConstraintNotNull = CodeConstraint | 5<<8
	// CodeConstraintForeignKey is SQLITE_CONSTRAINT_FOREIGNKEY, the extended code of a row that a statement
	// would leave without the row that its foreign key references.
	CodeConstraintForeignKey = CodeConstraint | 3<<8
	// CodeReadOnly is SQLITE_READONLY, the code of a write that the connection may not make, such as
	// one under `pragma query_only`.
	CodeReadOnly = 8
	// CodeTooBig is SQLITE_TOOBIG, the code of a text or a blob, or a row, that is longer than SQLite's
	// limit.
	CodeTooBig = 18
)

// Error of SQLite, with its result codes.
type Error struct {
	// Code is SQLite's primary result code.
	Code int

	// ExtendedCode is SQLite's extended result code.
	ExtendedCode int

	// Message of SQLite, such as `near "frm": syntax error` or `no such table: t1`.
	Message string

	// Offset in bytes from the start of the text of the token that the error is about, as SQLite
	// gives it, or -1 where it is not known. It is extra information: SQLite does not give the same
	// offset on every connection, and s4ql does not promise it.
	Offset int

	// Advice is s4ql's own, and no part of SQLite's message: what to write instead, where there is a
	// statement that does what the one that failed was to do. It is empty where there is none.
	Advice string
}

// Error gives SQLite's message, and the advice after it if there is some.
func (e *Error) Error() string {
	if e.Advice != "" {
		return e.Message + "; " + e.Advice
	}
	return e.Message
}
