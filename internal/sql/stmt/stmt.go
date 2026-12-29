// Package stmt is the pass after the parser: it reads SQL text into a statement that s4ql supports,
// or says why it cannot.
//
// [Check] gives one of four answers for a text:
//
//   - SQLite's syntax error, as a [*sqlerr.Error] with the result codes 1 and 1, when the text is a
//     syntax error in SQLite, also when it is SQL that s4ql does not support.
//   - "Not supported", as a [*NotSupportedError] that matches [ErrNotSupported], when SQLite's parser
//     accepts the text and it is not, token for token, a statement that s4ql supports. Text that is
//     not valid UTF-8, or that has a NUL byte, is not supported either, and is rejected before it is
//     parsed.
//   - A supported statement: a [*CreateTable], an [*Insert], a [*Select], an [*Update], a [*Delete],
//     a [*DropTable], a [*CreateIndex], a [*DropIndex], an [*AddColumn], a [*DropColumn], a
//     [*RenameColumn], or a [*RenameTable]. Its [Statement.Parameters] says how many arguments it takes.
//   - No statement, for a text of only spaces, comments, and semicolons, which SQLite prepares into no
//     statement and no error.
//
// The supported statements are those of slices 1 and 2 of docs/roadmap.md, with the column types and
// the literals of slice 4, the columns of slice 5, the NULL of slice 6, the WHERE of slice 7, the
// UPDATE and DELETE of slice 8, the CREATE INDEX and DROP INDEX of slice 9, the IF NOT EXISTS and
// IF EXISTS of slice 10, the DEFAULT of slice 11, the value on the left of a comparison of slice 12,
// the ORDER BY and LIMIT of a select of slice 13, the RETURNING of an insert, an update, and a
// delete of slice 14, the scalar subquery in a WHERE of slice 15, and ALTER TABLE ADD COLUMN, RENAME COLUMN, and RENAME TO. The
// README next to this file defines them token for token, and lists the names that a "not supported" error gives.
//
// Names compare as SQLite compares them, by [Name.Fold]. What a statement means for a table, such as
// whether its columns exist, its values are as many as the columns, or a value has the type of its
// column, is not decided here, since it depends on the database.
//
// A statement is built only from what the pass has recognized. The pass reads the syntax tree of
// internal/sql/parser in the order of the text and takes each token that the supported form expects
// there, one after the other. A statement is supported only if every token of the tree was taken, so a
// node, a clause, or a keyword that the pass does not know makes the statement not supported without a
// check of its own.
package stmt

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"maragu.dev/s4ql/internal/sql/sqlerr"
)

// ErrNotSupported is matched by every [*NotSupportedError], with [errors.Is].
var ErrNotSupported = errors.New("s4ql: not supported")

// NotSupportedError says what of a text that SQLite's parser accepts s4ql does not support, and where.
// It carries no result code of SQLite.
type NotSupportedError struct {
	// What is not supported: a short description from the vocabulary in the README, such as
	// "WHERE clause".
	What string

	// Offset in bytes from the start of the text: of the first token that is not part of a supported
	// statement, or of where a part that the statement lacks would go.
	Offset int
}

// Error gives "s4ql: not supported: " and what is not supported, with its offset.
func (e *NotSupportedError) Error() string {
	return fmt.Sprintf("s4ql: not supported: %v (at offset %v)", e.What, e.Offset)
}

// Is reports whether target is [ErrNotSupported].
func (e *NotSupportedError) Is(target error) bool {
	return target == ErrNotSupported
}

// Span of bytes [Start, End) of the text.
type Span struct {
	Start, End int
}

// Name of a table or a column as a statement writes it. A name is bare, or in double quotes with ""
// for a quote inside.
type Name struct {
	// Qualifier is the table name or alias of a qualified column.
	Qualifier string
	// Raw text of the name as written, with its quotes. SQLite prints it so in `table "t1" already
	// exists`.
	Raw string

	// Value of the name without its quotes: what SQLite stores, compares, and prints in `no such
	// table: t1`, `table t1 has no column named v2`, and, for the names that CREATE TABLE stores,
	// `UNIQUE constraint failed: t1.v1`.
	Value string

	// Offset of the name's token in the text.
	Offset int
}

// Fold of the name: its value with the ASCII letters in lower case. SQLite takes two names for the
// same name when their folds are equal; it folds no other letter, so `ÆØÅ` and `æøå` are two names.
func (n Name) Fold() string {
	if n.Qualifier != "" {
		// A NUL cannot occur in an identifier, even inside quotes.
		return asciiLower(n.Qualifier + "\x00" + n.Value)
	}
	return asciiLower(n.Value)
}

// asciiLower of s: s with A to Z in lower case and every other byte as it is.
func asciiLower(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) {
		// This copies nothing where nothing changes.
		return strings.ToLower(s)
	}
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Statement that s4ql supports: a [*CreateTable], an [*Insert], a [*Select], an [*Update], a [*Delete],
// a [*DropTable], a [*CreateIndex], a [*DropIndex], an [*AddColumn], a [*DropColumn], a [*RenameColumn], or a
// [*RenameTable].
type Statement interface {
	// Bounds of the statement in the text, from its first token to the end of its semicolon, or of
	// its last token if it has none.
	Bounds() Span

	// Parameters of the statement: how many arguments it takes, as sqlite3_bind_parameter_count
	// gives it: the largest number of a parameter, which for plain ? is the number of them.
	Parameters() int

	// ParameterNames of the statement by their number less one, as [parameterNames.ParameterNames] says, or
	// nil for a statement whose parameters are plain, or that has none.
	ParameterNames() []string

	// Shared reports whether several runs of the statement may use it, also at the same time, since none
	// changes it. A select whose GROUP BY names an alias of its select list is finished by
	// [Select.ResolveGroups] for each run, with what is left of the recognizer, and may not.
	Shared() bool

	setSpan(Span)
	setUnshared()
	setParameterNames(names []numberedName, number int)
}

// CreateTable of one table, with one or more columns, of which one or more are its primary key. The
// table is STRICT and WITHOUT ROWID. A column outside the primary key takes NULL unless it is
// declared NOT NULL. A column may have a DEFAULT.
type CreateTable struct {
	parameterNames

	Span Span
	// IfNotExists reports whether the statement says IF NOT EXISTS. With it, SQLite does nothing and
	// gives no error when a table of the name exists, whatever its columns are: not the error of
	// [CreateTable.ColumnsError] either. The errors that come before SQLite looks for the table, such
	// as `object name reserved for internal use`, stay, and so does every error of the plain
	// statement when no table has the name, such as `there is already an index named t1`.
	IfNotExists bool
	Table       Name
	// Columns of the table, in the order of the text. Two of them may have one name, as
	// [Name.Fold] compares names, and there may be more than SQLite allows: SQLite refuses both
	// once it has found that no table of the name exists, with the error of
	// [CreateTable.ColumnsError].
	Columns []Column
	// PrimaryKey holds the columns of the table constraint PRIMARY KEY (columns), in its order, which
	// is that of the key, or nil where a column says PRIMARY KEY itself. No two have one name, as
	// [Name.Fold] compares names, and there are at most 250. SQLite refuses a column that the table
	// does not have after the errors of the columns, also in [CreateTable.ColumnsError].
	PrimaryKey []Name
	// Unique holds the constraints UNIQUE of the columns and of the table, in the order of the text, or
	// nil if the table has none.
	Unique []Unique
	// ForeignKeys holds the constraints REFERENCES of the columns and FOREIGN KEY of the table, in the order
	// of the text, or nil if the table has none.
	ForeignKeys []ForeignKey
	// SQL is the text that SQLite keeps for the table in sqlite_schema: "CREATE TABLE ", and the
	// text from the name of the table up to the semicolon of the statement, or to the end of the
	// text if it has none, with its spaces and comments. It never holds IF NOT EXISTS, which comes
	// before the name.
	SQL string
}

// Unique is a constraint UNIQUE of a table: no two rows have the same values in its columns, unless one
// of the values is NULL.
type Unique struct {
	// Columns of the constraint: the column that says UNIQUE, or those of the table constraint, one or
	// more and at most 250. No two have one name, as [Name.Fold] compares names, and no other constraint
	// of the table, and not its primary key, has the same columns in the same order. SQLite refuses a
	// column that the table does not have as [CreateTable.ColumnsError] says.
	Columns []Name
	// BeforePrimaryKey reports whether SQLite makes the index of the constraint before that of the
	// primary key: where the constraint comes first in the text, and always where the key is one column
	// of the type INTEGER, whose index SQLite makes last. SQLite checks a row against the index that it
	// made last first, so this says which error a row gives that breaks both.
	BeforePrimaryKey bool
}

// Column of a table, as CREATE TABLE declares it.
type Column struct {
	Name Name
	// Type of the column as it is declared: INT and INTEGER are two types here, as SQLite records
	// them, though they behave the same.
	Type Type
	// PrimaryKey reports whether the column is the primary key of its table or one of its columns, by
	// the constraint of the column or by [CreateTable.PrimaryKey].
	PrimaryKey bool
	// NotNull reports whether the column is declared NOT NULL. A column outside the primary key
	// that is not declared NOT NULL takes NULL. A column of the primary key may be declared NOT NULL
	// too, which changes nothing: the primary key of a WITHOUT ROWID table never takes NULL.
	NotNull bool
	// Default of the column, which an INSERT whose list of columns leaves the column out stores, or
	// the zero Default if the column says no DEFAULT.
	Default Default
}

// Default of a [Column]: the literal after DEFAULT, or the expression in parentheses after it. At
// most one of Value, Expression, and NotConstant is set, and none for a column without a DEFAULT.
//
// A literal has the type of its column, or is NULL, which a column of every type may say, also one
// that is NOT NULL or the primary key: SQLite takes such a declaration, and an insert that leaves the
// column out gives `NOT NULL constraint failed`, as it does for the column without the DEFAULT. A
// literal alone in the parentheses, as in `default ('x')` and `default (-1)`, is the literal, and
// `default (null)` is DEFAULT NULL, as SQLite reads them.
//
// An expression has the type of its column too, by the types that its text shows, as [TypeOf] gives
// them: SQLite takes an expression of any type and converts or refuses its value at each insert,
// which s4ql, by its exact types, could never store.
type Default struct {
	// Value of the literal, as for a [Term], or nil if the default is none. DEFAULT NULL has the
	// value [Null].
	Value Value
	// Expression of the default, an operator or a call, or the zero Expression. It has no column and
	// no parameter, so it has no kind but [ExprValue], [ExprNegate], [ExprAdd], [ExprSubtract],
	// [ExprMultiply], [ExprDivide], [ExprConcat], and [ExprCall], each call of a function that a
	// default takes, and it is at most [MaxDefaultDepth] nodes deep and has at most
	// [MaxDefaultNodes] nodes.
	Expression Expression
	// NotConstant reports whether the expression in the parentheses names a column, is or holds a
	// parameter, or is a subquery or EXISTS, for which SQLite gives `default value of column [v1] is
	// not constant` while it parses; see [CreateTable.ColumnsError]. Its expression is not kept.
	NotConstant bool
	// Parameters of a default that is NotConstant: how many it holds, in its subquery too. 0 for
	// every other default.
	Parameters int
	// Span of the literal in the text, its sign included, or of what the parentheses hold, without
	// the spaces at its ends. Its text is what SQLite keeps as the default of the column, which
	// pragma_table_info gives as dflt_value.
	Span Span
}

// Present reports whether d is a default, and not the zero Default of a column without one.
func (d Default) Present() bool {
	return d.Value != nil || d.Expression.Present() || d.NotConstant
}

// CastOfLiteral reports whether the expression of d is a literal under CAST, nested or not and with a
// minus sign or not, which is the only expression that SQLite computes for the rows of a table when it
// adds the column.
func (d Default) CastOfLiteral() bool {
	return d.literal().Present()
}

// null reports whether d gives NULL to the rows of a table to which its column is added: there is no
// default, or it is NULL, also under CAST or a sign.
func (d Default) null() bool {
	return !d.Present() || d.Value == Null{} || d.literal().Value == Null{}
}

// literal under the CASTs and the signs of the expression of d, or the zero Expression if there is
// anything else.
func (d Default) literal() Expression {
	if !d.Expression.Present() {
		return Expression{}
	}
	e := d.Expression
	for e.Kind != ExprValue {
		switch {
		case e.Kind == ExprNegate:
		case e.Kind == ExprCall && e.Function >= FuncCastInteger && e.Function <= FuncCastBlob:
		default:
			return Expression{}
		}
		e = e.Operands[0]
	}
	return e
}

// MaxDefaultNodes is the most nodes, literals, operators, and calls together, that the expression of
// a [Default] has. A default of more is not supported, so that the work of computing one is bounded.
const MaxDefaultNodes = 10_000

// MaxDefaultDepth is the most nodes that the expression of a [Default] is deep, where a literal is 1
// deep and an operator or a call is one deeper than its deepest operand. It is SQLite's limit on the
// depth of an expression, to which the pass holds every expression, a default's too, as SQLite
// counts it: SQLite counts each node of the expression and a negative literal as two, so the
// expression is never deeper than SQLite counts it, and no default that SQLite takes is refused for
// its depth.
const MaxDefaultDepth = maxDepth

// TypeOf the values of the expression e, by what its text shows, or 0 where the text does not show
// it: [TypeInteger], [TypeReal], [TypeText], or [TypeBlob] for a literal; that of its operand for a
// negation; [TypeReal] for +, -, *, and / with an operand that is real, and [TypeInteger] with two
// integers; [TypeText] for || and for a call of lower, hex, strftime, date, time, or datetime;
// [TypeInteger] for a call of unixepoch, and [TypeReal] for one of julianday; and [TypeBlob] for a call
// of randomblob. Count gives [TypeInteger], avg gives [TypeReal], min and max take their argument's
// type, and sum takes its argument's numeric type. A CASE or a function that chooses, as
// [Expression.Chooses] says, has the type that all its choices but NULL have, if it is one. CAST has
// the type that it names, and a function of [Function.Computes] that of [Function.Result], or that of
// its first argument where it has none, with an integer for abs of nothing but NULL. The type is that
// of the values that are not NULL: strftime gives NULL for some formats, which ||, lower, and strftime
// pass on. A parameter, a column, a comparison, and an expression with one of them where it decides the
// type have none. [TypeInteger] stands for both INT and INTEGER,
// which hold the same values.
func TypeOf(e Expression) Type {
	switch e.types() {
	case hasInteger:
		return TypeInteger
	case hasReal:
		return TypeReal
	case hasText:
		return TypeText
	case hasBlob:
		return TypeBlob
	}
	return 0
}

// types is the set of the types of the values of an expression that are not NULL, by what its text
// shows. The empty set is that of an expression whose every value is NULL.
type types uint8

const (
	hasInteger types = 1 << iota
	hasReal
	hasText
	hasBlob
	// notShown is that of an expression whose type a parameter, a column, or a condition decides.
	notShown
)

// one reports whether the set has one type or none.
func (t types) one() bool {
	return t&(t-1) == 0
}

// types of the values of e, as [TypeOf] says. Arithmetic of nothing but NULL is an integer.
func (e Expression) types() types {
	switch e.Kind {
	case ExprValue:
		switch e.Value.(type) {
		case Integer:
			return hasInteger
		case Real:
			return hasReal
		case Text:
			return hasText
		case Blob:
			return hasBlob
		case Null:
			return 0
		}
	case ExprNegate, ExprAdd, ExprSubtract, ExprMultiply, ExprDivide:
		var all types
		real := false
		for _, o := range e.Operands {
			t := o.types()
			all |= t
			real = real || t == hasReal
		}
		switch {
		case all&^(hasInteger|hasReal) != 0:
			return notShown
		case real:
			return hasReal
		case all == 0:
			return hasInteger
		}
		return all
	case ExprConcat:
		return hasText
	case ExprCase, ExprMatch, ExprCall:
		switch e.Function {
		case FuncLower, FuncHex, FuncStrftime, FuncDate, FuncTime, FuncDatetime:
			return hasText
		case FuncUnixepoch:
			return hasInteger
		case FuncJulianday:
			return hasReal
		case FuncRandomblob:
			return hasBlob
		}
		if e.Function.Computes() {
			switch e.Function.Result() {
			case TypeInteger:
				return hasInteger
			case TypeReal:
				return hasReal
			case TypeText:
				return hasText
			case TypeBlob:
				return hasBlob
			}
			t := e.Operands[0].types()
			if t == 0 && e.Function == FuncAbs {
				return hasInteger
			}
			return t
		}
		if !e.Chooses() {
			break
		}
		var all types
		for _, i := range e.Choices() {
			all |= e.Operands[i].types()
		}
		return all
	case ExprWindow:
		return hasInteger
	case ExprAggregate:
		switch e.Aggregate {
		case AggCountStar, AggCount, AggCountDistinct:
			return hasInteger
		case AggAvg, AggTotal:
			return hasReal
		case AggMin, AggMax:
			return e.Operands[0].types()
		case AggSum:
			if t := e.Operands[0].types(); t != 0 && t&^(hasInteger|hasReal) == 0 {
				return t
			}
		}
	}
	return notShown
}

// nodes of e: itself and those of its operands.
func (e Expression) nodes() int {
	n := 1
	for _, o := range e.Operands {
		n += o.nodes()
	}
	return n
}

// maxColumns of a table, and most terms of GROUP BY, in SQLite, the default of SQLITE_MAX_COLUMN.
const maxColumns = 2000

// Key of the table: the indexes in Columns of the columns of its primary key, in the order of the
// key. It leaves a column out that PRIMARY KEY names and the table does not have, for which
// [CreateTable.ColumnsError] gives SQLite's error.
func (s *CreateTable) Key() []int {
	if s.PrimaryKey == nil {
		i := slices.IndexFunc(s.Columns, func(c Column) bool { return c.PrimaryKey })
		if i < 0 {
			panic("stmt: a table without a primary key")
		}
		return []int{i}
	}
	var key []int
	for _, n := range s.PrimaryKey {
		if i := s.column(n); i >= 0 {
			key = append(key, i)
		}
	}
	return key
}

// column of the name, as [Name.Fold] compares names: its index in Columns, or -1.
func (s *CreateTable) column(n Name) int {
	name := n.Fold()
	return slices.IndexFunc(s.Columns, func(c Column) bool { return c.Name.Fold() == name })
}

// ColumnsError of the statement: the error that SQLite gives for its columns once it has found that
// no table of the name exists, or nil. SQLite adds the columns in order, and refuses the first column
// after the 2000th with `too many columns on t1`, and before that the first column whose name an
// earlier column has, as [Name.Fold] compares them, with `duplicate column name: v1`, with the name
// of the later column. A column that it has added and whose default is not constant, as
// [Default.NotConstant] says, it refuses with `default value of column [v1] is not constant`, before
// it reads the next column, and so it does a REFERENCES of the column with more than one parent column, with
// `foreign key on v1 should reference only one column of table p`. Each prints the value of the name, and has
// the offset -1, as SQLite gives, but for the last, which prints the parent as it is written and has its
// offset. After the columns it refuses the first of these in the order
// of the text: a column of [CreateTable.PrimaryKey] and of the constraints UNIQUE that the table does not
// have, with `no such column: v1`, at the name; a FOREIGN KEY with another number of parent columns than of
// child columns, with `number of columns in foreign key does not match the number of columns in the
// referenced table`; and one with a child column that the table does not have, with `unknown column "v1" in
// foreign key definition`, both with the offset -1. When a table of the name exists, SQLite
// gives `table t1 already exists` instead, with the name as written.
func (s *CreateTable) ColumnsError() *sqlerr.Error {
	seen := map[string]bool{}
	for i, c := range s.Columns {
		message := ""
		switch {
		case i == maxColumns:
			message = "too many columns on " + s.Table.Value
		case seen[c.Name.Fold()]:
			message = "duplicate column name: " + c.Name.Value
		}
		if message != "" {
			return addError(message)
		}
		if e := c.textError(s.keysOf(c), s); e != nil {
			return e
		}
		seen[c.Name.Fold()] = true
	}
	// The first foreign key of the table with an error, which comes before a name that follows it.
	var keyError *sqlerr.Error
	keyOffset := 0
	for _, k := range s.ForeignKeys {
		if e := k.columnsError(s); e != nil {
			keyError, keyOffset = e, k.Offset
			break
		}
	}
	// The primary key comes after the constraints that say so. Those of a key of one INTEGER column
	// say so too where they follow it in the text, but then the table has the column of the key.
	var names []Name
	for _, u := range s.Unique {
		if u.BeforePrimaryKey {
			names = append(names, u.Columns...)
		}
	}
	names = append(names, s.PrimaryKey...)
	for _, u := range s.Unique {
		if !u.BeforePrimaryKey {
			names = append(names, u.Columns...)
		}
	}
	for _, n := range names {
		if s.column(n) >= 0 {
			continue
		}
		if keyError != nil && keyOffset < n.Offset {
			break
		}
		message := "no such column: " + n.Value
		if strings.HasPrefix(n.Raw, `"`) {
			message = `no such column: "` + n.Value + `" - should this be a string literal in single-quotes?`
		}
		return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: n.Offset}
	}
	return keyError
}

// keysOf the column c of the table: the foreign keys that it says itself, as [ForeignKey.OfColumn] reports.
func (s *CreateTable) keysOf(c Column) []ForeignKey {
	var keys []ForeignKey
	for _, k := range s.ForeignKeys {
		if k.OfColumn && k.Columns[0].Offset == c.Name.Offset {
			keys = append(keys, k)
		}
	}
	return keys
}

// Type of a column, as a STRICT table of SQLite declares it.
type Type int

// The types of a column. The zero value is no type.
const (
	TypeInt Type = iota + 1
	TypeInteger
	TypeReal
	TypeText
	TypeBlob
)

// String of the type as SQLite records it, in upper case, such as INT, or "" for no type.
func (t Type) String() string {
	switch t {
	case TypeInt:
		return "INT"
	case TypeInteger:
		return "INTEGER"
	case TypeReal:
		return "REAL"
	case TypeText:
		return "TEXT"
	case TypeBlob:
		return "BLOB"
	}
	return ""
}

// Value of a literal: an [Integer], a [Real], a [Text], a [Blob], or [Null], each with the value that
// SQLite gives the literal.
type Value interface {
	isValue()
}

// Integer value, of a decimal integer literal that fits a signed 64-bit integer.
type Integer int64

// Real value, of a real literal, as SQLite reads it: bit for bit the same 64-bit float, negative zero
// included. It is never infinite and never NaN.
type Real float64

// Text value, of a string literal: the bytes between its quotes, with two quotes read as one. It is
// valid UTF-8 without a NUL byte, as the text of every statement is.
type Text string

// Blob value, of a blob literal: the bytes that its hex digits give. It is never nil, also when it is
// empty.
type Blob []byte

// Null value, of the literal NULL in any case of its letters. It is a value of its own, so that the
// [Term] of a NULL, whose Value is Null, is never taken for that of a parameter, whose Value is nil.
type Null struct{}

func (Integer) isValue() {}
func (Real) isValue()    {}
func (Text) isValue()    {}
func (Blob) isValue()    {}
func (Null) isValue()    {}

// Insert of one or more rows, which [Insert.Rows] gives. Without a list of columns, the values are for
// the columns of the table, in the order of the table.
type Insert struct {
	parameterNames

	Span  Span
	Table Name
	// Columns of the list of columns, in the order of the text, or nil if the statement has none. No
	// two of them have one name, as [Name.Fold] compares names.
	Columns []Name
	// Values of the first row, in the order of the text, each a literal, a parameter, or an
	// expression, which is no aggregate and has no subquery. A column in one is a name that SQLite does
	// not find, since VALUES reads no table. Their number may differ from that of the columns, which
	// SQLite refuses once it has found the table.
	Values []Term
	// More holds the values of each row after the first, in the order of the text, or nil for an
	// insert of one row. A row may have another number of values than the first, which SQLite refuses as
	// [RowsError] and [NamesError] say.
	More [][]Term
	// Select whose rows the statement inserts in place of those of Values, which is then nil, or nil. Its value
	// at a position goes to the column at that position, whatever the names of the two. The number of its result
	// columns may differ from that of the columns, which SQLite refuses once it has every name of the select.
	Select *Select
	// failed reports whether the error of Select is one that SQLite gives before it looks for the table.
	failed bool
	// Conflict of the ON CONFLICT clause, after the values, which says what the statement does in
	// place of the insert of a row that has the key of a row of the table, or the zero Conflict if the
	// statement has none; see [Conflict.Present].
	Conflict Conflict
	// Returning of the RETURNING clause, which gives each row that the statement inserts, with its
	// values as the table stores them, or the row that its DO UPDATE changes, with the values after
	// the change, or the zero Returning if the statement has none.
	Returning Returning
}

// Conflict clause of an [Insert], an upsert: ON CONFLICT, the columns of its target in parentheses,
// and DO NOTHING or DO UPDATE SET with assignments and an optional WHERE. When the row of the insert
// has the values of the target of a row that the table holds, or without a target those of any key or
// constraint of uniqueness of the table, the statement does not insert it: with
// DO NOTHING it changes nothing, and with DO UPDATE it changes the row that the table holds, if the
// conditions of the WHERE hold for it.
type Conflict struct {
	// Span of the clause in the text, from the keyword ON to the end of its last token, or the zero
	// Span if the statement has no ON CONFLICT.
	Span Span
	// Target holds the columns of the conflict target, in the order of the text, each with its offset,
	// or nil for DO NOTHING without a target. No two of them have one name, as [Name.Fold] compares
	// names. Whether they are the primary key of the table, or the columns of a constraint of
	// uniqueness or of a unique index, is not decided here.
	Target []Name
	// Action is [DoNothing] or [DoUpdate].
	Action ConflictAction
	// Set holds the assignments of DO UPDATE, as [Update.Set] holds those of an update, or nil for DO
	// NOTHING. A value names a column of the row that the table holds as a column, [ExprColumn], and
	// one of the row that the insert proposes as excluded.c, [ExprExcluded]. No assignment is to a
	// column of Target.
	Set []Assignment
	// Where holds the conditions of the WHERE of DO UPDATE, in the order of the text, as for an
	// [Update], or nil if the clause has none. They test the columns of both rows, and no condition
	// has a subquery. A test for NULL tests a column of the row of the table, or one of the row of
	// the insert, whose [Condition.Expression] is then of the kind [ExprExcluded].
	Where []Condition
}

// Present reports whether the statement has an ON CONFLICT clause.
func (c Conflict) Present() bool {
	return c.Span != Span{}
}

// ConflictAction of a [Conflict]. The zero value is no action.
type ConflictAction int

// The actions of a [Conflict].
const (
	// DoNothing is DO NOTHING: the statement changes nothing.
	DoNothing ConflictAction = iota + 1
	// DoUpdate is DO UPDATE: the statement changes the row of the table that has the values of the
	// target, with the assignments of [Conflict.Set], if the conditions of [Conflict.Where] hold.
	DoUpdate
)

// String of the action as SQL writes it, DO NOTHING or DO UPDATE, or "" for no action.
func (a ConflictAction) String() string {
	switch a {
	case DoNothing:
		return "DO NOTHING"
	case DoUpdate:
		return "DO UPDATE"
	}
	return ""
}

// Returning clause of an [Insert], an [Update], or a [Delete]: the statement gives a row for each row
// that it inserts, updates, or deletes, with the columns that the clause names, as a select gives the
// columns of its select list. An insert and an update give the values of the row after the change,
// and a delete the values of the row before it. The rows come in no order that the statement says.
type Returning struct {
	// Span of the clause in the text, from the keyword RETURNING to the end of its last column, or
	// the zero Span if the statement has no RETURNING; see [Returning.Present].
	Span Span
	// Columns that the clause names, in the order of the text, each as often as it names it, as the
	// select list of a [Select] does, or nil for *, which is every column in the order of the table.
	// Whether the table has them is not decided here. Any other list is in Results, and Columns is then
	// nil too.
	Columns []Name
	// Results holds the result columns, in the order of the text, where they are more than * alone or
	// columns alone without an alias, as [Select.Results] does. None is or has a subquery. An aggregate
	// may stand beside any other result column, since SQLite gives an error for each aggregate.
	Results []ResultColumn
	// Qualified reports whether a column names its table.
	Qualified bool
}

// Present reports whether the statement has a RETURNING clause.
func (r Returning) Present() bool {
	return r.Span != Span{}
}

// parameters is the number of the parameters of the result columns.
func (r Returning) parameters() int {
	n := 0
	for _, c := range r.Results {
		n += parametersOf(c.Value, nil)
	}
	return n
}

// Term of a row, of an [Assignment], of a [Condition], or of a [ResultColumn]: the literal Value, the
// argument of a parameter if Parameter is not 0, the value of a scalar subquery if Subquery is not 0,
// or the value of an expression if Expression is present.
//
// A Term without an Expression is a plain value, as it was before expressions: a literal, with at
// most one - before a number, a parameter, or a subquery. Only the value of an [Assignment], the value
// of a comparison of a [Condition], and the value of a [ResultColumn] can be an expression.
type Term struct {
	// Value of the literal, and nil for a parameter or a subquery. The literal NULL has the value
	// [Null], never nil.
	Value Value
	// Parameter is the number of the parameter that gives the value, from 1 as SQLite counts them, or
	// 0 if the value is a literal or a subquery. SQLite numbers a plain ? one more than the one before it, in
	// the order of the text, also inside a subquery, and gives a name that it has met its number again.
	Parameter int
	// Subquery is the number of the scalar subquery that gives the value, from 1, in the Subqueries
	// of the statement, or 0 if the value is a literal or a parameter. Only the value of a condition
	// of the WHERE of a [Select], an [Update], or a [Delete], and the value of an assignment of an
	// [Update], is one, never the value of a condition of a subquery itself. The value of a condition of
	// [OpExists] names its subquery so too. A result column has an [ExprSubquery].
	Subquery int
	// Expression that gives the value, or the zero Expression for a plain value; see
	// [Expression.Present]. With one, Value is nil, Parameter 0, and Subquery 0. It is an operator or
	// a call, or, as the value of an [Assignment] or of a [Condition] that tests a column alone, a column
	// alone, as in `set a = b` and `where a = b`.
	Expression Expression
	// Spelling of a literal in the select list, as [Expression.Spelling] has it.
	Spelling string
	// Span of the value in the text, its sign included, or of the parameter, or of the subquery from
	// its opening parenthesis to the end of its closing one, or of the expression with the parentheses
	// around it.
	Span Span
}

// parametersOf the term t of a statement whose subqueries are subqueries: 1 for a parameter, those of
// its select for a subquery, those of its expression, those of the select of an [ExprExists] and of an
// [ExprSubquery], and 0 for a literal and for the zero Term.
func parametersOf(t Term, subqueries []Select) int {
	switch {
	case t.Parameter > 0:
		return 1
	case t.Subquery > 0:
		return subqueries[t.Subquery-1].Parameters()
	case t.Expression.Kind == ExprExists, t.Expression.Kind == ExprSubquery:
		return subqueries[t.Expression.Subquery-1].Parameters()
	}
	return t.Expression.parameters()
}

// Expression of arithmetic or of text: a literal, a parameter, a column, or an operator or a call of
// a function with its operands, each an Expression. It holds its operands by value, in a slice, so
// that a statement holds no pointer and is compared and printed by value.
//
// The tree has SQLite's precedence and associativity: || binds more tightly than * and /, and those
// more tightly than + and -, each groups to the left, and the - of a negation binds most tightly.
// Parentheses are not nodes: they group, and the Span of the parent holds them.
//
// Arithmetic and text do not meet where the text alone shows it: an operand of +, -, *, /, or a
// negation is never an [ExprConcat] or an [ExprCall], which give text, and an operand of || or the
// argument of a function is never a number, an operator of arithmetic, or a negation.
//
// A comparison, [ExprCompare], a test for NULL, [ExprIsNull], IN or NOT IN of a list, [ExprIn], LIKE or
// NOT LIKE, [ExprLike], and [ExprExists] give the integer 1 or 0, or NULL, and are never an operand of
// arithmetic, text, or another such condition, so that no operator computes with the value of a
// condition. An operand of a comparison, of a test for NULL, of IN, or of LIKE is any other expression,
// and may be the literal NULL, which is no operand elsewhere.
//
// A CASE, [ExprCase] and [ExprMatch], and a call of [FuncCoalesce], [FuncIfnull], [FuncNullif],
// [FuncIif], or [FuncIf] choose one of their operands, and stand wherever each value that they may give
// may stand; see [Expression.Choices]. Such a value may be the literal NULL, also where NULL is no
// operand otherwise. Their conditions are those of a WHERE: a comparison, a test for NULL, IN or NOT IN
// of a list, or [ExprAnd] of several, and none of them is a subquery or EXISTS.
//
// A - directly before a number is part of the literal, as SQLite codes it, so `-5` is the value -5
// and never the negation of 5, and `-9223372036854775808` is the smallest integer of 64 bits. Every
// other - before an operand is [ExprNegate].
type Expression struct {
	// Group is the one-based index of a matching computed GROUP BY term
	// outside an aggregate, or zero. A match leaves the expression intact.
	Group int
	// Grouped reports whether the condition of HAVING is grouped as [Condition.Grouped] says.
	Grouped bool
	// FromBody reports whether it is the value of a column of a body that [Select.Merge] wrote in place of the
	// name, which SQLite marks, so that it is not the expression that the text around the body writes alike.
	FromBody bool
	// Spelling is what SQLite compares of the text of a node beside its value, or "": that of a literal that is no
	// small integer, the type of a CAST, and that of a time in strftime. Only a select that has a [Select.Body] or is
	// one has it.
	Spelling string
	// Kind of the node, or 0 for no expression.
	Kind ExpressionKind
	// Value of the literal of [ExprValue]: an [Integer] or a [Real], with its sign, as an operand of
	// arithmetic; a [Text] as an operand of || or the argument of a function; a [Blob] as the
	// argument of [FuncHex]; or any of them or [Null] as an operand of [ExprCompare], [ExprIsNull],
	// [ExprIn], [ExprLike], or [ExprAggregate], or as a value that a CASE or a function chooses. [Null] nowhere
	// else. Nil for every other kind.
	Value Value
	// Parameter of [ExprParameter]: its number, from 1, numbered with every other parameter of the
	// statement in the order of the text. 0 for every other kind.
	Parameter int
	// Column of [ExprColumn] and of [ExprExcluded]: its name, bare or in double quotes. Whether the
	// table has it is not decided here. The zero Name for every other kind.
	Column Name
	// Table of [ExprExcluded]: the name excluded before the dot, as the text writes it, bare or in
	// double quotes and in any case of its letters. The zero Name for every other kind.
	Table Name
	// Function of [ExprCall], and 0 for every other kind.
	Function Function
	// Aggregate of [ExprAggregate], and 0 for every other kind.
	Aggregate Aggregate
	// Name of the aggregate function of [ExprAggregate], as the text writes it, bare or in double
	// quotes, which SQLite prints in `misuse of aggregate function` and `misuse of aggregate`; or the
	// operator of a call of [FuncJSON] or [FuncJSONValue]. The zero Name for every other kind.
	Name Name
	// Operator of [ExprCompare], one of [OpEqual] to [OpGreaterOrEqual], as it compares the left
	// operand with the right one, of [ExprIsNull], [OpIsNull] or [OpIsNotNull], of [ExprIn],
	// [OpIn] or [OpNotIn], and of [ExprLike], [OpLike] or [OpNotLike]. 0 for every other kind.
	Operator Operator
	// Subquery of [ExprExists], of [ExprSubquery], and of [ExprIn] of a subquery in a [Select.Having]: the
	// number, from 1, of its select in the Subqueries of the statement. 0 for every other kind.
	Subquery int
	// Operands of an operator or a call, in the order of the text: one for [ExprNegate] and
	// [ExprIsNull], two, the left and the right, for [ExprAdd], [ExprSubtract], [ExprMultiply],
	// [ExprDivide], [ExprConcat], and [ExprCompare], the one argument for [ExprCall] and for
	// [ExprAggregate] of one argument, and after it the terms of the ORDER BY in its call, as Descending says, two or
	// more for a count(distinct x, y), which SQLite refuses only
	// after a name that it does not find, and for [ExprIn] the operand before IN and then the elements of
	// its list, one or more, or none for IN of a subquery. For [ExprLike] the operand before LIKE, the pattern,
	// and the escape character if it has one. Two or more for [ExprOr] and [ExprAnd], and for a
	// call of [FuncCoalesce], two for one of [FuncIfnull] and [FuncNullif]. For [ExprCase], [FuncIif],
	// and [FuncIf], a condition and its value for each WHEN, and then the value of ELSE if their number
	// is odd; for [ExprMatch], the operand of CASE before these, with a value to compare it with in place
	// of each condition. Nil for a literal, a parameter, a column, excluded.c, [ExprExists],
	// [ExprSubquery], [AggCountStar], and a call of a function of [Function.Current]. For [ExprWindow], the terms of its
	// window, as [Window] says.
	Operands []Expression
	// Window of [ExprWindow], and the zero Window for every other kind.
	Window Window
	// Descending reports for each term of an ORDER BY whether it says DESC. The terms are those of
	// [Expression.CallOrder] for an aggregate that [Aggregate.Adds], as in sum(x order by y desc), and those of
	// [Expression.OrderBy] for [ExprWindow]. Nil without an ORDER BY, and for every other kind. One field serves both,
	// since every node of a statement pays for the size of an Expression.
	Descending []bool
	// Span of the node in the text, from its first token to the end of its last, without parentheses
	// around the node itself and with those around its operands. That of a literal holds its sign.
	Span Span
}

// ExpressionKind of a node of an [Expression]. The zero value is no expression.
type ExpressionKind int

// The kinds of a node of an [Expression].
const (
	// ExprValue is a literal: an integer or a real, or a string or a blob in text.
	ExprValue ExpressionKind = iota + 1
	// ExprParameter is a parameter of any kind.
	ExprParameter
	// ExprColumn is the value of a column of the row.
	ExprColumn
	// ExprNegate is - before its one operand, which is no literal.
	ExprNegate
	// ExprAdd is +.
	ExprAdd
	// ExprSubtract is -.
	ExprSubtract
	// ExprMultiply is *.
	ExprMultiply
	// ExprDivide is /. Its right operand is never the literal 0 or 0.0, with or without a sign.
	ExprDivide
	// ExprConcat is ||, the concatenation of text.
	ExprConcat
	// ExprCall is a call of its Function with its arguments: none for a function of [Function.Current],
	// two or more for one of [Function.Chooses], but for [FuncIfnull] and [FuncNullif], which take two,
	// as many as [Function.Arguments] says for one of [Function.Computes], and one for every other.
	ExprCall
	// ExprExcluded is excluded.c, the value of the column c of the row that an insert proposes, in
	// the DO UPDATE of its [Conflict].
	ExprExcluded
	// ExprCompare is a comparison of its two operands by its Operator: 1 where it holds, 0 where it
	// does not, and NULL where an operand is NULL.
	ExprCompare
	// ExprIsNull is IS NULL or IS NOT NULL of its one operand, by its Operator: 1 or 0, never NULL.
	ExprIsNull
	// ExprExists is EXISTS and a select in parentheses, its Subquery: 1 where the select gives a row,
	// and 0 where it gives none.
	ExprExists
	// ExprIn is IN or NOT IN, by its Operator, of its first operand and the list of the others: for IN,
	// 1 where the first equals one of the others, else NULL where it or one of the others is NULL,
	// else 0; NOT IN gives 0 for 1, 1 for 0, and NULL for NULL.
	ExprIn
	// ExprAggregate is an aggregate function call, of its Aggregate, as in count(*), count(x),
	// count(distinct x), min(x), max(x), sum(x), or avg(x).
	ExprAggregate
	// ExprOr is OR of its operands, two or more, and ExprAnd AND of them, each a condition: ExprOr in a
	// [Select.Having] only, and ExprAnd there and as a condition of [ExprCase], [FuncIif], or [FuncIf].
	// ExprOr is true where an operand is, else NULL where one is, and else false; ExprAnd is that of its
	// first operand that is not true, NULL or false, and else true, and no operand after that one is
	// computed. An operand of an ExprOr is none itself, and neither is one of an ExprAnd an ExprAnd.
	ExprOr
	ExprAnd
	// ExprCase is CASE WHEN c THEN x ... ELSE y END: the value after the first condition that is true,
	// or else that of ELSE, or NULL without one. Nothing after the first true condition is computed but
	// its value.
	ExprCase
	// ExprMatch is CASE v WHEN w THEN x ... ELSE y END: [ExprCase] with the conditions v = w, but that v
	// is computed once.
	ExprMatch
	// ExprLike is LIKE or NOT LIKE, by its Operator, of its first operand and the pattern, its second,
	// with the escape character that its third gives, if it has one: for LIKE, 1 where the text of the
	// first matches the pattern, 0 where it does not, and NULL where an operand is NULL; NOT LIKE gives 0
	// for 1, 1 for 0, and NULL for NULL.
	ExprLike
	// ExprSubquery is a scalar subquery, its Subquery, as the whole Value of a [ResultColumn]: the value of
	// its one column, or NULL where it gives no row.
	ExprSubquery
	// ExprWindow is a function over a window, its Window: an integer, and the whole value of a
	// [ResultColumn], never an operand.
	ExprWindow
)

// String of the kind: the operator as SQL writes it, such as + or - for both a negation and a
// subtraction, or "value", "parameter", "column", "call", "excluded", "comparison", "IS NULL",
// "EXISTS", "IN", "LIKE", "aggregate", "OR", "AND", "CASE" for both forms of it, or "subquery", or "" for no
// kind.
func (k ExpressionKind) String() string {
	switch k {
	case ExprWindow:
		return "window function"
	case ExprCase, ExprMatch:
		return "CASE"
	case ExprOr:
		return "OR"
	case ExprAnd:
		return "AND"
	case ExprAggregate:
		return "aggregate"
	case ExprIn:
		return "IN"
	case ExprLike:
		return "LIKE"
	case ExprCompare:
		return "comparison"
	case ExprIsNull:
		return "IS NULL"
	case ExprExists:
		return "EXISTS"
	case ExprSubquery:
		return "subquery"
	case ExprExcluded:
		return "excluded"
	case ExprConcat:
		return "||"
	case ExprCall:
		return "call"
	case ExprValue:
		return "value"
	case ExprParameter:
		return "parameter"
	case ExprColumn:
		return "column"
	case ExprNegate, ExprSubtract:
		return "-"
	case ExprAdd:
		return "+"
	case ExprMultiply:
		return "*"
	case ExprDivide:
		return "/"
	}
	return ""
}

// Function of an [ExprCall]. The zero value is no function.
type Function int

// The functions of an [ExprCall].
const (
	// FuncLower is lower(x), x with the ASCII letters in lower case. Its argument is never a number,
	// a blob, or NULL where the text shows its type, as for a literal.
	FuncLower Function = iota + 1
	// FuncHex is hex(x), the bytes of x in upper-case hexadecimal digits. Its argument is never a
	// number or NULL where the text shows its type, as for a literal.
	FuncHex
	// FuncStrftime is strftime(format) of the current time, which SQL also writes strftime(format,
	// 'now'): the format with each of its specifiers replaced by a part of the time of the statement in
	// UTC, as SQLite writes it. Its argument, the format, takes what the argument of [FuncLower] takes.
	FuncStrftime
	// FuncRandomblob is randomblob(n), a blob of n random bytes, which are new at each call, for each
	// row. Its argument, the length, is arithmetic, a column, or a parameter, never text, a blob,
	// NULL, a real, or an integer below 1 where the text shows it, as for a literal.
	FuncRandomblob
	// FuncDate is the date of the time of the statement in UTC as text, such as 2026-12-23, which SQL
	// writes date(), date('now'), and CURRENT_DATE. It has no argument here.
	FuncDate
	// FuncTime is the time of day of the statement in UTC as text, such as 13:14:15, which SQL writes
	// time(), time('now'), and CURRENT_TIME. It has no argument here.
	FuncTime
	// FuncDatetime is the date and the time of day of the statement in UTC as text, such as
	// 2026-12-23 13:14:15, which SQL writes datetime(), datetime('now'), and CURRENT_TIMESTAMP. It has
	// no argument here.
	FuncDatetime
	// FuncUnixepoch is the time of the statement as an integer, the whole seconds since 1970-01-01
	// 00:00:00 UTC, which SQL writes unixepoch() and unixepoch('now'). It has no argument here.
	FuncUnixepoch
	// FuncJulianday is the time of the statement as a real, its Julian day number, which SQL writes
	// julianday() and julianday('now'). It has no argument here.
	FuncJulianday
	// FuncCoalesce is coalesce(x, y, ...), the first of its arguments, two or more, that is not NULL, or
	// NULL. The arguments after it are not computed.
	FuncCoalesce
	// FuncIfnull is ifnull(x, y), coalesce of two arguments.
	FuncIfnull
	// FuncNullif is nullif(x, y): NULL where x = y, and x otherwise, also where either is NULL.
	FuncNullif
	// FuncIif is iif(c, x, ...), which is CASE WHEN c THEN x ... END with an ELSE where the number of its
	// arguments, two or more, is odd.
	FuncIif
	// FuncIf is if(c, x, ...), [FuncIif] by another name, which SQLite does not take for the same
	// expression as iif where it compares a result column with a term of GROUP BY.
	FuncIf
	// FuncLength is length(x), the number of the characters of a text, or of the bytes of a blob.
	FuncLength
	// FuncUpper is upper(x), x with the ASCII letters in upper case.
	FuncUpper
	// FuncSubstr is substr(x, start) or substr(x, start, length), a part of the text or the blob x, whose
	// characters or bytes count from 1, and from the end for a start below 0.
	FuncSubstr
	// FuncSubstring is [FuncSubstr] by another name, which SQLite does not take for the same expression.
	FuncSubstring
	// FuncReplace is replace(x, pattern, y), the text x with y for each pattern in it.
	FuncReplace
	// FuncTrim is trim(x) or trim(x, set), the text x without the spaces, or without the characters of
	// set, at both of its ends.
	FuncTrim
	// FuncLtrim is [FuncTrim] at the start of the text.
	FuncLtrim
	// FuncRtrim is [FuncTrim] at the end of the text.
	FuncRtrim
	// FuncInstr is instr(x, y), the place from 1 of the first y in x, or 0, in characters where both are
	// text and in bytes where both are blobs.
	FuncInstr
	// FuncAbs is abs(x), the absolute value of a number.
	FuncAbs
	// FuncRound is round(x) or round(x, digits), a real.
	FuncRound
	// FuncUnicode is unicode(x), the code point of the first character of a text, or NULL for the empty
	// text.
	FuncUnicode
	// FuncChar is char(x, ...), the text of the characters of the code points.
	FuncChar
	// FuncTypeof is typeof(x), the name of the type of x.
	FuncTypeof
	// FuncOctetLength is octet_length(x), the number of the bytes of a text or a blob.
	FuncOctetLength
	// FuncCastInteger is CAST(x AS INTEGER), which SQL also writes CAST(x AS INT).
	FuncCastInteger
	// FuncCastReal is CAST(x AS REAL).
	FuncCastReal
	// FuncCastText is CAST(x AS TEXT).
	FuncCastText
	// FuncCastBlob is CAST(x AS BLOB).
	FuncCastBlob
	// FuncJSON is x -> path, the JSON text of the value at the path, a literal [Text] that
	// [jsondoc.ParsePath] takes, in the document x, or NULL where x has none.
	FuncJSON
	// FuncJSONValue is x ->> path, that value itself, or NULL where x has none or a JSON null. It has no type
	// of its own, and is only the operand of a [FuncCastInteger], [FuncCastReal], or [FuncCastText], which the
	// value must have the type of, and of a test for NULL.
	FuncJSONValue
	// FuncMin is min(x, y, ...), the least of its arguments, two or more, of one type, or NULL where one
	// is NULL. All are computed. min of one argument is an aggregate, [AggMin].
	FuncMin
	// FuncMax is max(x, y, ...), the greatest of them.
	FuncMax
)

// Current reports whether f gives the time of the statement and takes no argument: date, time,
// datetime, unixepoch, and julianday. strftime gives it too, by its format.
func (f Function) Current() bool {
	return f >= FuncDate && f <= FuncJulianday
}

// Chooses reports whether the function gives one of its arguments, or NULL: [FuncCoalesce],
// [FuncIfnull], [FuncNullif], [FuncIif], [FuncIf], [FuncMin], or [FuncMax].
func (f Function) Chooses() bool {
	return f >= FuncCoalesce && f <= FuncIf || f == FuncMin || f == FuncMax
}

// String of the function: its name as SQL writes it, such as lower, which is cast for every
// [Function.Cast], or "" for no function.
func (f Function) String() string {
	switch f {
	case FuncLower:
		return "lower"
	case FuncHex:
		return "hex"
	case FuncStrftime:
		return "strftime"
	case FuncRandomblob:
		return "randomblob"
	case FuncDate:
		return "date"
	case FuncTime:
		return "time"
	case FuncDatetime:
		return "datetime"
	case FuncUnixepoch:
		return "unixepoch"
	case FuncJulianday:
		return "julianday"
	case FuncCoalesce:
		return "coalesce"
	case FuncIfnull:
		return "ifnull"
	case FuncNullif:
		return "nullif"
	case FuncIif:
		return "iif"
	case FuncIf:
		return "if"
	case FuncLength:
		return "length"
	case FuncUpper:
		return "upper"
	case FuncSubstr:
		return "substr"
	case FuncSubstring:
		return "substring"
	case FuncReplace:
		return "replace"
	case FuncTrim:
		return "trim"
	case FuncLtrim:
		return "ltrim"
	case FuncRtrim:
		return "rtrim"
	case FuncInstr:
		return "instr"
	case FuncAbs:
		return "abs"
	case FuncRound:
		return "round"
	case FuncUnicode:
		return "unicode"
	case FuncChar:
		return "char"
	case FuncTypeof:
		return "typeof"
	case FuncOctetLength:
		return "octet_length"
	case FuncCastInteger, FuncCastReal, FuncCastText, FuncCastBlob:
		return "cast"
	case FuncJSON:
		return "->"
	case FuncJSONValue:
		return "->>"
	case FuncMin:
		return "min"
	case FuncMax:
		return "max"
	}
	return ""
}

// CallOrder gives the terms of the ORDER BY in the call of the [ExprAggregate] e, each a deterministic expression
// with a column, or none.
func (e Expression) CallOrder() []Expression {
	if e.Kind != ExprAggregate || e.Descending == nil {
		return nil
	}
	return e.Operands[1:]
}

// Aggregate of an [ExprAggregate]. The zero value is no aggregate.
type Aggregate int

// The aggregates of an [ExprAggregate].
const (
	// AggCountStar is count(*), the number of rows.
	AggCountStar Aggregate = iota + 1
	// AggCount is count(x), the number of rows where x is not NULL.
	AggCount
	// AggMin is min(x), the smallest non-NULL value of x, or NULL if none.
	AggMin
	// AggMax is max(x), the largest non-NULL value of x, or NULL if none.
	AggMax
	// AggSum is sum(x), the sum of non-NULL numbers, or NULL if none.
	AggSum
	// AggAvg is avg(x), the real average of non-NULL numbers, or NULL if none.
	AggAvg
	// AggCountDistinct is count(distinct x), the number of different non-NULL values of x.
	AggCountDistinct
	// AggTotal is total(x), the sum of non-NULL numbers as a real, or 0.0 if none.
	AggTotal
)

// Call of the aggregate with the text arg of its argument as SQL writes it, such as count(distinct a).
// count(*) takes none.
func (a Aggregate) Call(arg string) string {
	switch a {
	case AggCountStar:
		return a.String()
	case AggCountDistinct:
		return a.String() + "(distinct " + arg + ")"
	}
	return a.String() + "(" + arg + ")"
}

// String of the aggregate as SQL writes it, such as count(*) or min, or "" for no aggregate. That of
// count(distinct x) is count.
func (a Aggregate) String() string {
	switch a {
	case AggCountStar:
		return "count(*)"
	case AggCount, AggCountDistinct:
		return "count"
	case AggMin:
		return "min"
	case AggMax:
		return "max"
	case AggSum:
		return "sum"
	case AggAvg:
		return "avg"
	case AggTotal:
		return "total"
	}
	return ""
}

// Adds reports whether a adds numbers up: whether it is a sum, an avg, or a total.
func (a Aggregate) Adds() bool {
	return a == AggSum || a == AggAvg || a == AggTotal
}

// Chooses reports whether e gives the value of one of its operands, or NULL: whether it is a CASE or a
// call of a function that [Function.Chooses] says. [Expression.Choices] has the operands.
func (e Expression) Chooses() bool {
	return e.Kind == ExprCase || e.Kind == ExprMatch || e.Kind == ExprCall && e.Function.Chooses()
}

// Choices of e, which [Expression.Chooses]: the places in its Operands of those whose value it may give,
// in the order of the text. The others are its conditions, the operand of CASE and the values that it is
// compared with, and the second argument of nullif.
func (e Expression) Choices() []int {
	n := len(e.Operands)
	first := 1
	switch {
	case e.Function == FuncNullif:
		return []int{0}
	case e.Function == FuncCoalesce || e.Function == FuncIfnull || e.Function == FuncMin || e.Function == FuncMax:
		choices := make([]int, n)
		for i := range choices {
			choices[i] = i
		}
		return choices
	case e.Kind == ExprMatch:
		first = 2
	}
	var choices []int
	for i := first; i < n; i += 2 {
		choices = append(choices, i)
	}
	if (n-first)%2 == 0 {
		choices = append(choices, n-1)
	}
	return choices
}

// Always gives how many operands of e, from the first, are computed whenever e is: every one, or for
// an e that [Expression.Chooses], and for AND, the first alone, and all of nullif, min, and max. Of
// CASE v WHEN w, v and the first w always are.
func (e Expression) Always() int {
	switch {
	case e.Function == FuncNullif:
		return 2
	case e.Function == FuncMin || e.Function == FuncMax:
		return len(e.Operands)
	case e.Kind == ExprMatch:
		return 2
	case e.Chooses(), e.Kind == ExprAnd:
		return 1
	}
	return len(e.Operands)
}

// Present reports whether e is an expression, and not the zero Expression.
func (e Expression) Present() bool {
	return e.Kind != 0
}

// HasColumn reports whether a node of e is a column, of the row of the table or, as excluded.c, of
// the row that an insert proposes. An expression without a column and without a call of randomblob,
// as [Expression.Random] says, has one value for each run of its statement, which its literals and
// its arguments decide, whatever the row.
func (e Expression) HasColumn() bool {
	if e.Kind == ExprColumn || e.Kind == ExprExcluded {
		return true
	}
	for _, o := range e.Operands {
		if o.HasColumn() {
			return true
		}
	}
	return false
}

// Random reports whether a node of e is a call of randomblob, whose bytes are new at each call: such
// an expression is never a value of one run of its statement, also without a column.
func (e Expression) Random() bool {
	if e.Kind == ExprCall && e.Function == FuncRandomblob {
		return true
	}
	for _, o := range e.Operands {
		if o.Random() {
			return true
		}
	}
	return false
}

// PerRow reports whether e is computed for each row and each call, and not once for a run of its
// statement: whether it has a column, calls randomblob, or is a function over a window.
func (e Expression) PerRow() bool {
	return e.Kind == ExprWindow || e.HasColumn() || e.Random()
}

// Calls reports whether a node of e calls a function, or is a date or a time by its name, or LIKE or NOT
// LIKE, which SQLite reads as a call of its function like. A CAST is no call.
func (e Expression) Calls() bool {
	return e.Kind == ExprCall && e.Function.Cast() == 0 || e.Kind == ExprLike || slices.ContainsFunc(e.Operands, Expression.Calls)
}

// HasAggregate reports whether a node of e is an aggregate, [ExprAggregate].
func (e Expression) HasAggregate() bool {
	if e.Kind == ExprAggregate {
		return true
	}
	for _, o := range e.Operands {
		if o.HasAggregate() {
			return true
		}
	}
	return false
}

// HasSet reports whether a node of e is IN of a subquery, an [ExprIn] with a Subquery.
func (e Expression) HasSet() bool {
	return e.Kind == ExprIn && e.Subquery > 0 || slices.ContainsFunc(e.Operands, Expression.HasSet)
}

// Equal reports whether e and other have the same structure, operators, functions, aggregates,
// folded column names, parameter numbers, subqueries, and parsed literal values, ignoring spans
// and name casing. For real literals, equality compares IEEE 754 bit patterns so -0.0 and +0.0
// stay distinct.
func (e Expression) Equal(other Expression) bool {
	if e.Kind != other.Kind || e.Parameter != other.Parameter || e.Function != other.Function ||
		e.Aggregate != other.Aggregate || e.Operator != other.Operator || e.Subquery != other.Subquery ||
		len(e.Operands) != len(other.Operands) || e.Window != other.Window || !slices.Equal(e.Descending, other.Descending) {
		return false
	}
	switch e.Kind {
	case ExprValue:
		return sameValue(e.Value, other.Value)
	case ExprColumn, ExprExcluded:
		return e.Column.Fold() == other.Column.Fold()
	}
	for i := range e.Operands {
		if !e.Operands[i].Equal(other.Operands[i]) {
			return false
		}
	}
	return true
}

// Same reports whether SQLite takes e and other for one expression, as it does where it computes an aggregate or a
// window once for two calls: they are [Expression.Equal], with one [Expression.Spelling] and [Expression.FromBody] in
// each node. Only the expressions of a select with a [Select.Body], or of one, have a Spelling.
func (e Expression) Same(other Expression) bool {
	return e.Equal(other) && e.marked(other)
}

func (e Expression) marked(other Expression) bool {
	// SQLite takes no two expressions with a subquery for one.
	return e.Subquery == 0 && e.Spelling == other.Spelling && e.FromBody == other.FromBody && slices.EqualFunc(e.Operands, other.Operands, Expression.marked)
}

// sameValue reports whether two literal values are identical, including the sign bit of -0.0.
func sameValue(a, b Value) bool {
	switch a := a.(type) {
	case Integer:
		v, ok := b.(Integer)
		return ok && a == v
	case Real:
		v, ok := b.(Real)
		return ok && math.Float64bits(float64(a)) == math.Float64bits(float64(v))
	case Text:
		v, ok := b.(Text)
		return ok && a == v
	case Blob:
		v, ok := b.(Blob)
		return ok && bytes.Equal(a, v)
	case Null:
		_, ok := b.(Null)
		return ok
	}
	return false
}

// parameters of e: how many of its nodes are a parameter.
func (e Expression) parameters() int {
	n := 0
	if e.Kind == ExprParameter {
		n++
	}
	for _, o := range e.Operands {
		n += o.parameters()
	}
	return n
}

// setParameters of e: how many parameters the subqueries of its [ExprIn] have.
func (e Expression) setParameters(subqueries []Select) int {
	n := 0
	if e.Kind == ExprIn && e.Subquery > 0 {
		n = subqueries[e.Subquery-1].Parameters()
	}
	for _, o := range e.Operands {
		n += o.setParameters(subqueries)
	}
	return n
}

// Select of the rows of one or more tables that meet the conditions of its WHERE clause, or of every row, with
// the columns that it names, or every column, in the order of its ORDER BY clause, and at most as
// many as its LIMIT clause says. A select without FROM has no table, and gives one row.
type Select struct {
	parameterNames

	Alias Name
	// Joins holds the tables after the first, in the order of the text.
	Joins []Join
	// Stars holds the offset of the * of each star in the select list of a join, in the order of the text.
	// Only a star of a join can give a column whose name is ambiguous, and SQLite places the error there.
	Stars     []int
	Qualified bool // A column or star names its table.
	// Distinct reports whether the select says DISTINCT, whose offset is DistinctAt: of the rows whose
	// values are equal in every result column, it gives one. It has neither aggregates nor GROUP BY
	// then, and each term of its ORDER BY is the name of a column, an alias, or an expression that the
	// select list repeats. Whether the list holds a column that ORDER BY names is not decided here,
	// since a * may give it. A select that says ALL is one that says neither.
	Distinct   bool
	DistinctAt int

	// Set reports whether the select is the subquery of IN or NOT IN.
	Set  bool
	Span Span
	// Table of the FROM clause, or the zero Name for a select without FROM, as [Select.HasTable]
	// reports. A select without FROM has no later clauses and no subqueries but
	// those of EXISTS in its select list, and is never a subquery. Its select list names no table, so
	// SQLite gives `no tables specified` for a * in it, and `no such column` for a name, which the pass
	// does not decide.
	Table Name
	// Body that the select reads in place of a table, or nil. Table is then the name of the common
	// table expression, or the zero Name for a subquery in FROM, and Alias the name after either. A
	// select with a body is no subquery of a condition or of EXISTS.
	Body *Body
	// Compound reports whether the select stands for a compound, UNION or UNION ALL, whose selects are the
	// arms of its Body. The text has no select list and no FROM for it: it gives every column of the body,
	// one row of each set of equal ones if it is Distinct, with the name that the first arm has for it.
	// A name in its OrderBy is that of a result column of the first arm that has it, or of a column that
	// one of them gives.
	Compound bool
	// Unread holds the numbers of the parameters in the common table expressions that nothing reads,
	// which are else no part of the statement, or of all of them where [Select.WithError] gives an error.
	// Only the select that is the statement has them.
	Unread []int
	// Columns that the select list names, in the order of the text, each as often as the list names
	// it, or nil for *, which is every column in the order of the table. This holds for a select list
	// of * alone or of columns alone, none with an alias, without GROUP BY or HAVING. Any other list is in Results, and
	// Columns is then nil too.
	Columns []Name
	// Results holds the select list, in the order of the text, when it is more than * alone or columns
	// alone without an alias: when it has a literal, a parameter, an expression, an alias, or * beside
	// another result column. It also holds every list with GROUP BY or HAVING.
	// A scalar subquery uses Results for a single grouped or aggregate result. The select list of EXISTS
	// has neither aggregates nor aliases.
	Results []ResultColumn
	// Where holds the conditions of the WHERE clause, in the order of the text, which are joined by
	// AND, so that a row is read only if it meets every one, or nil if the statement has no WHERE.
	// Two of them may test one column.
	Where []Condition
	// Always reports whether the WHERE clause is WHERE TRUE, which only a select of an [Insert] has, not a body or a
	// subquery of it. Where is then nil. SQLite reads TRUE as the column of that name of a table that has one,
	// or as the result column with that alias, which is not decided here.
	Always bool
	// GroupBy holds the distinct grouping expressions, in text order. A term that is the position of a
	// result column holds the column or the expression of that result column, and so does one that is an
	// alias, once [Select.ResolveGroups] has told it from a column of the table. A position that no
	// result column has is an [ExprValue] of an [Integer]. That, and a term with an aggregate, are for
	// SQLite's errors only.
	GroupBy []Expression
	// GroupOffsets are the offsets of the terms of GroupBy in the text, where the span of a term that
	// stands for a result column is that of the result column.
	GroupOffsets []int
	// GroupResults are the numbers, from 1, of the result columns whose positions the terms of GroupBy
	// are, each 0 for a term that is no position.
	GroupResults []int
	// GroupReads are what each term of GroupBy read of the body that [Select.Merge] merged, and nil in every other
	// select.
	GroupReads []GroupRead
	// GroupRepeated is the number of the later terms of each term of GroupBy that [Select.Merge] left out, since each has
	// the value of this one, and nil in every other select.
	GroupRepeated []int
	// GroupPlaces is the place, from 0, of each term of GroupBy among all terms, with those that [Select.Merge] left out, and nil in
	// every other select.
	GroupPlaces []int
	// aliased says how to finish a select whose GROUP BY names an alias of its select list, or is nil.
	aliased *aliasedGroups
	// GroupExtremum selects the representative input for expressions
	// computed again on a group. It is zero without a min or max.
	GroupExtremum Expression
	// Having holds conditions joined by AND, evaluated on each finished group.
	Having []Expression
	// OrderBy holds the terms of the ORDER BY clause, in the order of the text, one or more, or nil
	// if the statement has no ORDER BY. The rows come in the order of the first column, those that
	// tie there in the order of the second, and so on, each column ordered as SQLite orders its
	// values: NULL before every other value in ascending order, and after every other in descending
	// order. Whether rows can tie on every column is not decided here. A name of the ORDER BY may
	// be the alias of a result column, as [OrderColumn.Result] says, which orders by the value of that
	// result column. No two of the columns order by one column of the table or one result column: not
	// by one name, as [Name.Fold] compares names, and not by an alias of a column alone and the name
	// of that column. A column need not be one that the select list names. Whether the table has them
	// is not decided here.
	OrderBy []OrderColumn
	// Random reports whether the ORDER BY of the select is random() alone, for its rows in a random order. OrderBy is then
	// nil. Only a select that is the statement has it, and no compound.
	Random bool
	// Limit of the LIMIT clause: the most rows that the select gives, as a literal [Integer] from 0
	// to the largest of 64 bits, or as a parameter, whose argument is taken after those of the
	// conditions. It is the zero Term, which is neither, if the statement has no LIMIT; see
	// [Select.Limited].
	Limit Term
	// Subqueries holds the subqueries of the statement, in the order of the text, or nil if it has
	// none: those of the select list, which an [ExprExists] or an [ExprSubquery] names by its Subquery, and
	// then the scalar subqueries and those of EXISTS of the WHERE clause, which the values of its conditions
	// name by their [Term.Subquery].
	//
	// The value of a condition whose Term.Subquery is k is the value that the k-th subquery gives:
	// the value of its one column in the first row that it gives, or NULL if it gives no row. If it gives
	// more than one row, the statement fails. A condition of [OpExists] holds
	// where its subquery gives a row. A subquery that names a column of the statement has a value for
	// each row of it.
	//
	// A subquery is a Select of one table, with the WHERE, ORDER BY, and LIMIT of a select. A scalar
	// subquery has one result column: an aggregate expression, the name of a column, or *,
	// which SQLite takes only for a table of one column. The subquery of EXISTS has a select list
	// as [Select.Results] says, which SQLite does not compute. The conditions of a subquery
	// hold no subquery of their own, so its Subqueries is nil. Its
	// parameters are numbered with those of the statement, in the order of the text: those before the
	// subquery come before its own, and those after it after them. Its Span is the bytes from its
	// SELECT to the end of its last token, without the parentheses, which the Span of the Term holds.
	//
	// Whether a name of a subquery is one of its own table, or one of the table of the statement,
	// which SQLite takes it for when its own table does not have it, depends on the tables, so it is
	// not decided here. [Select.WithArguments] writes a parameter for each of the latter.
	Subqueries []Select
	// Carried are the values that the select computes for every row that its window functions see, or for
	// every group, before it computes them: see [Select.Merge], which alone gives them.
	Carried []Carried
	// withError is what [Select.WithError] gives.
	withError *sqlerr.Error
}

// Carried is the value of a column of a body that a select with a window function names in its select list,
// its ORDER BY, or the terms of a window other than the innermost. Result is the number, from 1, of the result
// column that it is alone, or 0 where it is only an operand.
//
// LengthOnly reports whether only its bytes count, which SQLite's row has for each column: the select names an
// earlier column of the body with the same value too, or it is a constant, which only a result column can be.
type Carried struct {
	Expression Expression
	Result     int
	LengthOnly bool
}

// HasTable reports whether the select has a FROM clause, and so a table or a [Select.Body].
func (s *Select) HasTable() bool {
	return s.Table.Raw != "" || s.Body != nil
}

// Limited reports whether the statement has a LIMIT clause.
func (s *Select) Limited() bool {
	return s.Limit.Value != nil || s.Limit.Parameter > 0
}

// HasAggregate reports whether the select list of the statement has an aggregate.
func (s *Select) HasAggregate() bool {
	for _, r := range s.Results {
		if r.Value.Expression.HasAggregate() {
			return true
		}
	}
	return false
}

// HasWindow reports whether the select list of the statement has a window function.
func (s *Select) HasWindow() bool {
	return slices.ContainsFunc(s.Results, func(r ResultColumn) bool { return r.Value.Expression.Kind == ExprWindow })
}

// ResultColumn of the select list of a [Select] whose list is in [Select.Results]: *, a column alone,
// or a value, each but * with an optional alias. Exactly one of Star, Column, and Value is set.
type ResultColumn struct {
	StarTable Name
	// Star reports whether the result column is *, every column of the table in the order of the
	// table, which has no alias.
	Star bool
	// Column alone that the result column gives, bare or in double quotes, or the zero Name. Whether
	// the table has it is not decided here. SQLite names the result column as the table names the
	// column, unless it has an alias, and gives it the declared type of the column, also with one.
	Column Name
	// Value of a result column that is neither * nor a column alone: a literal, a parameter, or an
	// expression, as the value of an assignment is, or a comparison, a test for NULL, IN or NOT IN of a
	// list, LIKE or NOT LIKE, or EXISTS, as an [Expression] of [ExprCompare], [ExprIsNull], [ExprIn],
	// [ExprLike], or [ExprExists]; or a scalar subquery alone, as an [ExprSubquery]; or the zero Term.
	// SQLite gives it no declared type, but to a scalar subquery that of its column.
	Value Term
	// Alias after AS, bare or in double quotes, and never empty, which SQLite names the result column
	// by; or the zero Name. Two result columns may have one alias, and an alias may be the name of a
	// column of the table.
	Alias Name
	// Text that SQLite names a Value without an alias by, as sqlite3_column_name gives it: the text
	// from the first token of the value up to the next token, the comma or FROM after it, without the
	// spaces at its end, so with every space and comment inside it, and with a comment after it. It is
	// "" for * and a column, and for a value with an alias.
	Text string
}

// OrderColumn of an ORDER BY gives a column, a result alias, or an expression and its direction.
type OrderColumn struct {
	// Group is the one-based index of a grouping term ordered directly or by alias.
	Group int
	// Expression is a computed sort key. Name is then zero.
	Expression Expression
	// Name of the column, or the alias of a result column.
	Name Name
	// Result is the number, from 1, of the last matching expression in [Select.Results], or zero
	// if none matches. For a name it is the number of the result column whose alias is Name, as
	// [Name.Fold] compares names, and the first such if several are; or 0 where Name is a column of the
	// table, because no result column has it as an alias. SQLite takes a name of ORDER BY for an alias
	// before it looks for it in the table.
	// Where a * comes before the result column, a column of the * of that name wins over the alias,
	// which only the table tells. The position of a result column gives its Result too, or its Name if
	// the select list is in [Select.Columns].
	Result int
	// Position is that of a result column, from 1, where only the table tells which one it is, after a
	// *, or whether there is one; or -1 for a position below 1, which no result column has. It is 0
	// for every other term, and Name and Result are then as above.
	Position int
	// Descending reports whether the column says DESC. A column that says ASC, or neither, is in
	// ascending order.
	Descending bool
	// Repeated is the number of the later terms that [Select.Merge] left out, since each has the value of this one.
	// SQLite's sort has them all.
	Repeated int
}

// Condition of a WHERE clause of a select, an update, a delete, or the DO UPDATE of a [Conflict]: a
// column, or an expression with a column or an [ExprAggregate], compared with a value, which may be
// a scalar subquery or an expression, or a column, excluded.c, or [ExprAggregate] tested for NULL.
// In DO UPDATE, a column of the row that the insert proposes, [ExprExcluded], is a column too, which
// the condition tests as an Expression.
//
// A condition always reads as Column, Operator, Value, whichever side of the operator the text
// writes the column on: `5 < a` is the condition `a > 5`, with ValueFirst set. SQLite gives the two
// the same rows, for every operator and every type, NULL included, so code that runs a condition can
// read every condition one way and never needs ValueFirst. The text's own order is kept for messages
// and spans: in ValueFirst, and in the offsets of Column and of Value.
//
// The side that the condition tests is the side with a column, or, where neither side has one, the
// side with an aggregate. Where both sides have a column, it is the side that is a column alone, or
// the left side if neither is, so that Expression is present only where neither side is a column
// alone. Where both sides are a column alone, the condition tests the left one, and its Value is the
// right one, an [Expression] of [ExprColumn]. Where neither side has a column or an aggregate, as in
// `? = 1` and `(select count(*) from u) > 0`, the condition tests the left one, as Tested, and
// ValueFirst is not set: both sides have one value for the whole statement, unless one calls
// randomblob.
//
// A condition of [OpExists] is EXISTS and a subquery, which its Value names by its Subquery, with no
// Column, no Expression, and no Tested; it holds where the subquery gives a row. It stands in the WHERE of a
// select, an update, or a delete, and not in a subquery or in DO UPDATE.
//
// A condition of [OpIn] or [OpNotIn] is IN or NOT IN of a list: it tests Column, Expression,
// or Tested, the operand before IN, against the elements of List; its Value is
// the zero Term and ValueFirst is not set. IN holds where the tested side equals an element; NOT IN
// holds where it equals none and neither it nor an element is NULL. For IN of a subquery List is nil,
// and Value names the subquery, whose rows are the elements. It can have none, and then NOT IN holds
// for NULL too.
//
// A condition of [OpLike] or [OpNotLike] is LIKE or NOT LIKE: it tests Column, Expression, or Tested,
// the operand before LIKE, against the pattern, the first element of List, with the escape character
// that the second gives, if List has one. LIKE holds where the text of the tested side matches the
// pattern, NOT LIKE where it does not, and neither where one of them is NULL.
//
// A condition of [OpOr] is conditions joined by OR, its Sides, and tests nothing of its own. It is true
// where a side is, else NULL where a side is, and else false. A side is conditions joined by AND.
type Condition struct {
	// Column that the condition tests, or the zero Name if Expression or Tested is present. Whether the table
	// has it is not decided here.
	Column Name
	// Expression that the condition tests in place of Column: an operator or a call with a column or
	// an aggregate, as in `a + 1 = 5`, `lower(a) = 'x'`, and `count(*) + 1 = 2`, an [ExprAggregate]
	// alone (also tested for NULL, as in `count(*) is null`), or in DO UPDATE excluded.c alone, as in
	// `excluded.a = 5` and `excluded.a is null`; or the zero Expression if the condition tests
	// Column or Tested; see [Expression.Present].
	Expression Expression
	// Tested is the value that the condition tests in place of Column, without a column or an
	// aggregate: a literal, a parameter, a scalar subquery, or an expression, compared with a Value
	// that has none either, or with the elements of List, which may have one; or a parameter or a
	// scalar subquery tested for NULL. It is the zero Term, whose Span is empty, if the condition tests
	// Column or Expression, or is EXISTS; see [Condition.TestsValue].
	Tested Term
	// Operator of the condition, as it compares Column with Value. When ValueFirst is set, the text
	// writes [Operator.Swapped] of it.
	Operator Operator
	// Not reports whether the condition of [OpExists] is NOT EXISTS, which holds where the subquery gives
	// no row. It is false for every other operator.
	Not bool
	// Value that the column is compared with, a literal or a parameter, as a value of an insert is,
	// or a scalar subquery, or an expression, with a column or without one, on either side
	// of the column. For [OpIn] and [OpNotIn] of a subquery it names the subquery. For [OpIsNull],
	// [OpIsNotNull], IN of a list, [OpLike], and [OpNotLike] it is the zero Term, which is none of them.
	Value Term
	// List holds the elements of the list of [OpIn] and [OpNotIn], in the order of the text, one or
	// more, each a literal, a parameter, or an expression, with a column or without one, as a Value of
	// a comparison may be, but never a subquery; or the pattern of [OpLike] and [OpNotLike], and then
	// the escape character if the text has ESCAPE, each such a term too. Nil for IN of a
	// subquery and for every other operator.
	List []Term
	// Sides of [OpOr], in the order of the text, two or more, each one condition or more. A side of one
	// condition is never itself of [OpOr], whose sides are then those of the outer one. Nil for every
	// other operator.
	Sides [][]Condition
	// ValueFirst reports whether the text writes the value on the left of the operator and the column
	// on the right, as in `5 < a`. It is never set for [OpIsNull] and [OpIsNotNull], whose column is
	// always on the left.
	ValueFirst bool
	// Grouped reports whether the condition is the first of several that AND or OR joins in
	// parentheses on the right of another condition, as b is in `a AND (b AND c)`. The rows are those
	// of the text without the parentheses. SQLite looks the names up in another way: it stops at the
	// operator in the parentheses if a name before it is missing.
	Grouped bool
}

// TestsValue reports whether the condition tests a value without a column or an aggregate, its
// Tested.
func (c Condition) TestsValue() bool {
	return c.Tested.Span != Span{}
}

// Operator of a [Condition]. The zero value is no operator.
type Operator int

// The operators of a condition. SQLite reads = and == as one operator, and != and <> as one.
const (
	OpEqual Operator = iota + 1
	OpNotEqual
	OpLess
	OpLessOrEqual
	OpGreater
	OpGreaterOrEqual
	OpIsNull
	OpIsNotNull
	// OpExists is EXISTS of the subquery of the value of a condition.
	OpExists
	// OpIn is IN of a list or of a subquery, and OpNotIn NOT IN of one.
	OpIn
	OpNotIn
	// OpOr is OR of the Sides of a condition.
	OpOr
	// OpLike is LIKE of a pattern, and OpNotLike NOT LIKE of one.
	OpLike
	OpNotLike
)

// String of the operator as SQL writes it, such as = or IS NOT NULL, or "" for no operator.
func (o Operator) String() string {
	switch o {
	case OpEqual:
		return "="
	case OpNotEqual:
		return "!="
	case OpLess:
		return "<"
	case OpLessOrEqual:
		return "<="
	case OpGreater:
		return ">"
	case OpGreaterOrEqual:
		return ">="
	case OpIsNull:
		return "IS NULL"
	case OpIsNotNull:
		return "IS NOT NULL"
	case OpExists:
		return "EXISTS"
	case OpIn:
		return "IN"
	case OpNotIn:
		return "NOT IN"
	case OpOr:
		return "OR"
	case OpLike:
		return "LIKE"
	case OpNotLike:
		return "NOT LIKE"
	}
	return ""
}

// Swapped gives the operator that compares as o does with its two sides swapped: > for <, >= for
// <=, and = and != themselves. A test for NULL, EXISTS, IN, and LIKE have no two sides to swap, and give no
// operator, as no operator gives.
func (o Operator) Swapped() Operator {
	switch o {
	case OpEqual, OpNotEqual:
		return o
	case OpLess:
		return OpGreater
	case OpLessOrEqual:
		return OpGreaterOrEqual
	case OpGreater:
		return OpLess
	case OpGreaterOrEqual:
		return OpLessOrEqual
	}
	return 0
}

// Update of the rows of one table that meet the conditions of its WHERE clause, or of every row: each
// gets the values of the assignments of its SET clause.
type Update struct {
	parameterNames

	Span  Span
	Table Name
	// Set holds the assignments of the SET clause, in the order of the text, one or more. No two of
	// them have one column, as [Name.Fold] compares names. Whether the table has the columns is not
	// decided here.
	Set []Assignment
	// Where holds the conditions of the WHERE clause, in the order of the text, as for a [Select], or
	// nil if the statement has no WHERE.
	Where []Condition
	// Returning of the RETURNING clause, after the WHERE, which gives each row that the statement
	// updates, with the values of the row after the update, or the zero Returning if the statement has
	// none.
	Returning Returning
	// Subqueries holds the scalar subqueries that are the whole value of an assignment, and then the
	// subqueries of the WHERE clause, as for a [Select], or nil if it has none.
	Subqueries []Select
}

// Assignment of a SET clause: a column and the value that it gets.
type Assignment struct {
	// Column that gets the value.
	Column Name
	// Value of the column, a literal or a parameter, as a value of an insert is, or an
	// expression, which may be a column alone and may name the columns of the row before the update, or,
	// in an [Update], a scalar subquery.
	Value Term
}

// Delete of the rows of one table that meet the conditions of its WHERE clause, or of every row.
type Delete struct {
	parameterNames

	Span  Span
	Table Name
	// Where holds the conditions of the WHERE clause, in the order of the text, as for a [Select], or
	// nil if the statement has no WHERE.
	Where []Condition
	// Returning of the RETURNING clause, after the WHERE, which gives each row that the statement
	// deletes, with the values that the row had, or the zero Returning if the statement has none.
	Returning Returning
	// Subqueries holds the subqueries of the WHERE clause, scalar or of EXISTS, as for a [Select], or
	// nil if it has none.
	Subqueries []Select
}

// DropTable of one table.
type DropTable struct {
	parameterNames

	Span Span
	// IfExists reports whether the statement says IF EXISTS. With it, SQLite does nothing and gives
	// no error when no table of the name exists, also when an index has the name.
	IfExists bool
	Table    Name
}

// CreateIndex of one index on one table, by one or more of its columns.
type CreateIndex struct {
	parameterNames

	Span Span
	// Unique reports whether the statement says UNIQUE: no two rows of the table have the same values in
	// the columns, unless one of the values is NULL.
	Unique bool
	// IfNotExists reports whether the statement says IF NOT EXISTS. With it, SQLite does nothing and
	// gives no error when an index of the name exists, on any table, whatever its columns are: not
	// `no such column` either. The errors that come before SQLite looks for the index stay: `no such
	// table` and `there is already a table named i`.
	IfNotExists bool
	// Index is the name of the index.
	Index Name
	// Table is the name of the table, after ON.
	Table Name
	// Columns of the index, in the order of the text, one or more and at most as many as SQLite
	// allows in an index. No two of them have one name, as [Name.Fold] compares names. Whether the
	// table has them is not decided here.
	Columns []IndexColumn
	// SQL is the text that SQLite keeps for the index in sqlite_schema: "CREATE INDEX " or
	// "CREATE UNIQUE INDEX ", and the text from the name of the index up to the semicolon of the statement, or to the end of the
	// text if it has none (dropping one final ';' byte when no semicolon token ends the statement),
	// with its spaces and comments. It never holds IF NOT EXISTS, which comes before the name.
	SQL string
}

// IndexColumn of a [CreateIndex]: a column of the table and its order in the index.
type IndexColumn struct {
	// Name of the column.
	Name Name
	// Descending reports whether the column says DESC. A column that says ASC, or neither, is in
	// ascending order.
	Descending bool
}

// DropIndex of one index.
type DropIndex struct {
	parameterNames

	Span Span
	// IfExists reports whether the statement says IF EXISTS. With it, SQLite does nothing and gives
	// no error when no index of the name exists, also when a table has the name.
	IfExists bool
	Index    Name
}

// AddColumn is ALTER TABLE ADD COLUMN: it adds one column to a table, after its last one. Every row
// that the table has then holds the default of the column there, or NULL if it has none.
type AddColumn struct {
	parameterNames

	Span  Span
	Table Name
	// Column to add. It may be one that SQLite refuses, with the error of [AddColumn.ColumnError]
	// or of [AddColumn.RowsError].
	Column Column
	// ForeignKeys holds the constraints REFERENCES of the column, in the order of the text, or nil if it has
	// none.
	ForeignKeys []ForeignKey
	// SQL is the text of the column, from its name to the end of the statement without the spaces and
	// semicolons there, which SQLite writes into the text that it keeps for the table.
	SQL string
}

// DropColumn is ALTER TABLE DROP COLUMN: it drops one column of a table, with its value in every row.
type DropColumn struct {
	parameterNames

	Span  Span
	Table Name
	// Column to drop. Whether the table has it, and nothing holds it, is not decided here.
	Column Name
}

// ColumnError of the statement on the table of the given name, as it was created, with the columns of
// the given names: the error that SQLite gives for its column when it prepares the statement, once it
// has found the table, or nil. SQLite refuses, in this order, a column after the 2000th, a column whose
// name another has, as [Name.Fold] compares names, a default that is not constant, as
// [Default.NotConstant] says, or a REFERENCES with more than one parent column, whichever is first in the
// text, and PRIMARY KEY. Each has the offset -1, but for that of the REFERENCES, which has that of the parent.
func (s *AddColumn) ColumnError(table string, columns []string) *sqlerr.Error {
	name := s.Column.Name.Value
	switch {
	case len(columns) >= maxColumns:
		// SQLite adds the column to a copy of the table, which has this name in front of that of the table.
		return addError("too many columns on sqlite_altertab_" + table)
	case slices.ContainsFunc(columns, func(c string) bool { return Name{Value: c}.Fold() == s.Column.Name.Fold() }):
		return addError("duplicate column name: " + name)
	}
	if e := s.textError(); e != nil {
		return e
	}
	if s.Column.PrimaryKey {
		return addError("Cannot add a PRIMARY KEY column")
	}
	return nil
}

// textError is [Column.textError] of the column of the statement.
func (s *AddColumn) textError() *sqlerr.Error {
	return s.Column.textError(s.ForeignKeys, &CreateTable{Columns: []Column{s.Column}})
}

// textError is the error that SQLite gives for a constraint of the column c, the last of the table s so far,
// while it reads it, or nil: that of a default that is not constant, or of one of its foreign keys, keys,
// whichever comes first in the text.
func (c Column) textError(keys []ForeignKey, s *CreateTable) *sqlerr.Error {
	for _, k := range keys {
		if c.Default.NotConstant && c.Default.Span.Start < k.Offset {
			break
		}
		if e := k.columnsError(s); e != nil {
			return e
		}
	}
	if c.Default.NotConstant {
		return addError("default value of column [" + c.Name.Value + "] is not constant")
	}
	return nil
}

// RowsError of the statement: the error that SQLite gives for its column when it runs the statement
// on a table that has a row, or nil. The default is a literal there, or one of [Default.CastOfLiteral],
// since SQLite computes no other for the rows that are there, a column with a REFERENCES has no default
// other than NULL, and one that is NOT NULL needs a default other than NULL. Each has the offset -1.
func (s *AddColumn) RowsError() *sqlerr.Error {
	c := s.Column
	switch {
	case c.Default.Expression.Present() && !c.Default.CastOfLiteral():
		return addError("Cannot add a column with non-constant default")
	case len(s.ForeignKeys) > 0 && !c.Default.null():
		return addError("Cannot add a REFERENCES column with non-NULL default value")
	case c.NotNull && c.Default.null():
		return addError("Cannot add a NOT NULL column with default value NULL")
	}
	return nil
}

// RenameColumn is ALTER TABLE RENAME COLUMN: it gives one column of a table another name. No row changes, and
// whatever names the column follows: the constraints and the indexes of the table, and the foreign keys
// that reference the column.
type RenameColumn struct {
	parameterNames

	Span  Span
	Table Name
	// Column to rename, and New, its new name, which can be that of the column in another case, or the same.
	Column, New Name
}

// ColumnError of the statement on a table with the columns of the given names: the error that SQLite gives,
// when it prepares the statement and has found the table, for a column that the table does not have, or nil.
// It holds the name as the text writes it, in one more pair of double quotes, and its offset.
func (s *RenameColumn) ColumnError(columns []string) *sqlerr.Error {
	if s.position(columns) < 0 {
		e := addError(`no such column: "` + s.Column.Raw + `"`)
		e.Offset = s.Column.Offset
		return e
	}
	return nil
}

// NameError of the statement on the table of the given name, as it was created, with the columns of the
// given names, of which [RenameColumn.ColumnError] gives none: the error that SQLite gives when it runs the
// statement for a new name that another column has, as [Name.Fold] compares names, or nil. It names the
// table by its new form, whose second column of the name, in the order of the table, is the one that SQLite
// refuses. The offset is -1.
func (s *RenameColumn) NameError(table string, columns []string) *sqlerr.Error {
	position := s.position(columns)
	for i, c := range columns {
		if i == position || (Name{Value: c}).Fold() != s.New.Fold() {
			continue
		}
		if i < position {
			c = s.New.Value
		}
		return addError("error in table " + table + " after rename: duplicate column name: " + c)
	}
	return nil
}

// position of the column to rename among the columns of the given names, or -1.
func (s *RenameColumn) position(columns []string) int {
	return slices.IndexFunc(columns, func(c string) bool { return Name{Value: c}.Fold() == s.Column.Fold() })
}

// Bounds of the statement in the text.
func (s *RenameColumn) Bounds() Span { return s.Span }

// Parameters of the statement, which has none.
func (s *RenameColumn) Parameters() int { return 0 }

// RenameTable is ALTER TABLE RENAME TO: it gives a table another name. Its rows, columns, constraints, and
// indexes stay, and the foreign keys that reference it follow.
type RenameTable struct {
	parameterNames

	Span Span
	// Table to rename, and New, its new name.
	Table, New Name
}

// TakenError of the statement: the error that SQLite gives, when it prepares the statement and has found the
// table, for a new name that a table or an index has, as [Name.Fold] compares names. The table itself is
// one of them, so SQLite renames no table to another case of its name, nor to the name that it has. The
// offset is -1.
func (s *RenameTable) TakenError() *sqlerr.Error {
	return addError("there is already another table or index with this name: " + s.New.Value)
}

// Bounds of the statement in the text.
func (s *RenameTable) Bounds() Span { return s.Span }

// Parameters of the statement, which has none.
func (s *RenameTable) Parameters() int { return 0 }

func addError(message string) *sqlerr.Error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: -1}
}

// Bounds of the statement in the text.
func (s *AddColumn) Bounds() Span { return s.Span }

// Bounds of the statement.
func (s *DropColumn) Bounds() Span { return s.Span }

// Parameters of the statement: those of its default that is not constant, as [Default.Parameters]
// counts them. A statement with one always fails, with an error of [AddColumn.ColumnError].
func (s *AddColumn) Parameters() int {
	if s.names != nil {
		return s.number
	}
	return s.Column.Default.Parameters
}

// Bounds of the statement in the text.
func (s *CreateTable) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *Insert) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *Select) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *Update) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *Delete) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *DropTable) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *CreateIndex) Bounds() Span { return s.Span }

// Bounds of the statement in the text.
func (s *DropIndex) Bounds() Span { return s.Span }

// Parameters of the statement: those of its defaults that are not constant, as
// [Default.Parameters] counts them. A statement with one fails with the error of
// [CreateTable.ColumnsError], unless it says IF NOT EXISTS and a table of the name exists: SQLite then
// does nothing, and the statement still takes its arguments.
func (s *CreateTable) Parameters() int {
	if s.names != nil {
		return s.number
	}
	n := 0
	for _, c := range s.Columns {
		n += c.Default.Parameters
	}
	return n
}

// Rows of the insert, one or more, each with its values in the order of the text, or nil for an insert of the
// rows of a [Insert.Select].
func (s *Insert) Rows() [][]Term {
	if s.Select != nil {
		return nil
	}
	return append([][]Term{s.Values}, s.More...)
}

// RowsError of the statement: that of the numbers of values of its rows which SQLite gives before it
// looks for the table, as [RowsError] gives it. For the rows of a [Insert.Select], it is the error of a compound or of
// two common table expressions of one name, which SQLite gives there too.
func (s *Insert) RowsError() *sqlerr.Error {
	if s.failed {
		return s.Select.withError
	}
	return RowsError(s.shapes())
}

// shapes of the rows of the statement.
func (s *Insert) shapes() []RowShape {
	shapes := make([]RowShape, 0, 1+len(s.More))
	for _, row := range s.Rows() {
		shapes = append(shapes, ShapeOf(row, func(v Term) Expression { return v.Expression }))
	}
	return shapes
}

// RowShape is what the order of SQLite's errors for the rows of an insert depends on.
type RowShape struct {
	// Width is the number of values of the row.
	Width int
	// PerRow reports whether a value of the row is one of [Expression.PerRow], a column among them,
	// which SQLite does not take for a constant.
	PerRow bool
	// Cast reports whether a value of the row is a CAST, and not an expression with a CAST in it. SQLite
	// joins no row to a part that begins with such a row.
	Cast bool
}

// ShapeOf the row, whose values have the expressions that expression gives, or none.
func ShapeOf[V any](row []V, expression func(v V) Expression) RowShape {
	shape := RowShape{Width: len(row)}
	for _, v := range row {
		e := expression(v)
		shape.PerRow = shape.PerRow || e.PerRow()
		shape.Cast = shape.Cast || e.Kind == ExprCall && e.Function.Cast() != 0
	}
	return shape
}

// part of the rows of an insert, as SQLite reads them: the rows from first up to end, which are more
// than one only where SQLite computes them in one coroutine.
type part struct {
	first, end int
}

// partsOf the rows, as SQLite's parser reads the second row and those after it: a row without a value
// for each row joins those before it that have none either, up to the last that has one, unless the first
// of them has a CAST, and every other row is a select of its own in a compound of them all.
func partsOf(rows []RowShape) []part {
	var parts []part
	for i, row := range rows {
		if n := len(parts) - 1; n >= 0 && !row.PerRow && !rows[parts[n].first].PerRow && !rows[parts[n].first].Cast {
			parts[n].end = i + 1
			continue
		}
		parts = append(parts, part{i, i + 1})
	}
	return parts
}

// tooManyValues and otherWidth are the errors of a row of more than [maxColumns] values and of rows of
// different numbers of values, both at the offset -1.
func tooManyValues() *sqlerr.Error { return rowsError("too many columns in result set") }
func otherWidth() *sqlerr.Error {
	return rowsError("all VALUES must have the same number of terms")
}

func rowsError(message string) *sqlerr.Error {
	return &sqlerr.Error{Code: sqlerr.CodeError, ExtendedCode: sqlerr.CodeError, Message: message, Offset: -1}
}

// RowsError of an insert of the rows: the error that SQLite gives for them while it parses, before it
// looks for the table, or nil. SQLite checks each part of two rows or more there, as [partsOf] splits
// them: it refuses a first row of more than 2,000 values with `too many columns in result set`, and
// then a row of another number of values than the first with `all VALUES must have the same number of
// terms`. For an insert of one row it gives neither. The other rows come later, in [NamesError].
func RowsError(rows []RowShape) *sqlerr.Error {
	for _, p := range partsOf(rows) {
		if p.end-p.first < 2 {
			continue
		}
		if rows[p.first].Width > maxColumns {
			return tooManyValues()
		}
		for _, row := range rows[p.first:p.end] {
			if row.Width != rows[p.first].Width {
				return otherWidth()
			}
		}
	}
	return nil
}

// NamesError of an insert of the rows, for which [RowsError] gives nil: the error that SQLite gives
// for them once it has found the table and the columns of its list, or nil. names gives the error of
// the names in the values of a row. SQLite reads a compound of rows from its last to its first: first
// it refuses one of more than 2,000 values, and then, for each row, a name that it does not find and
// another number of values than the row after it.
func NamesError(rows []RowShape, names func(row int) error) error {
	parts := partsOf(rows)
	if len(parts) > 1 {
		for _, p := range parts {
			if rows[p.first].Width > maxColumns {
				return tooManyValues()
			}
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		first := parts[i].first
		if rows[first].PerRow {
			if err := names(first); err != nil {
				return err
			}
		}
		if i+1 < len(parts) && rows[first].Width != rows[parts[i+1].first].Width {
			return otherWidth()
		}
	}
	return nil
}

// Parameters of the statement: the number of those of its values, or of its select, and of the parameters of the
// assignments and the conditions of its ON CONFLICT, which come after them in the text.
func (s *Insert) Parameters() int {
	if s.names != nil {
		return s.number
	}
	n := 0
	if s.Select != nil {
		n = s.Select.Parameters()
	}
	for _, row := range s.Rows() {
		for _, v := range row {
			n += parametersOf(v, nil)
		}
	}
	for _, a := range s.Conflict.Set {
		n += parametersOf(a.Value, nil)
	}
	return n + conditionParameters(s.Conflict.Where, nil) + s.Returning.parameters()
}

// Parameters of the statement: the number of the parameters of its select list, with those of the
// subqueries of its EXISTS, then of the values of its conditions that are a parameter, with those of
// its subqueries, then of GROUP BY, HAVING, and ORDER BY, and one more if its LIMIT is a parameter; and
// those of its [Select.Bodies], once for one that is read more than once, and of the common table expressions that
// nothing reads.
func (s *Select) Parameters() int {
	if s.names != nil {
		return s.number
	}
	return s.parameters(map[*Body]bool{})
}

// parameters of the select but for those of the bodies in counted, to which it adds its own.
func (s *Select) parameters(counted map[*Body]bool) int {
	n := conditionParameters(s.Where, s.Subqueries) + conditionParameters(s.On(), s.Subqueries)
	for _, c := range s.OrderBy {
		if c.Expression.Present() {
			n += c.Expression.parameters()
		}
	}
	for i, e := range s.GroupBy {
		if s.GroupOffsets != nil && e.Span.Start < s.GroupOffsets[i] {
			// The term is a position or an alias, and its expression stands in the select list.
			continue
		}
		n += e.parameters()
	}
	for _, e := range s.Having {
		n += e.parameters() + e.setParameters(s.Subqueries)
	}
	for _, r := range s.Results {
		n += parametersOf(r.Value, s.Subqueries)
	}
	if s.Limit.Parameter > 0 {
		n++
	}
	n += len(s.Unread)
	for _, b := range s.Bodies() {
		if b == nil || counted[b] {
			continue
		}
		counted[b] = true
		n += b.Select.parameters(counted)
		for _, a := range b.Arms {
			n += a.Select.parameters(counted)
		}
	}
	return n
}

// Parameters of the statement: the number of the values of its assignments and of its conditions
// that are a parameter, with those of its subqueries and its expressions. Those of the assignments
// come first, as SQLite numbers them in the order of the text.
func (s *Update) Parameters() int {
	if s.names != nil {
		return s.number
	}
	n := 0
	for _, a := range s.Set {
		n += parametersOf(a.Value, s.Subqueries)
	}
	return n + conditionParameters(s.Where, s.Subqueries) + s.Returning.parameters()
}

// Parameters of the statement: the number of the values of its conditions that are a parameter, with
// those of its subqueries.
func (s *Delete) Parameters() int {
	if s.names != nil {
		return s.number
	}
	return conditionParameters(s.Where, s.Subqueries) + s.Returning.parameters()
}

// conditionParameters of the conditions where, whose subqueries are subqueries: the number of their
// values and elements of a list that are a parameter, and of the parameters of the subqueries and the
// expressions of them.
func conditionParameters(where []Condition, subqueries []Select) int {
	n := 0
	for _, c := range where {
		n += c.Expression.parameters() + parametersOf(c.Tested, subqueries) + parametersOf(c.Value, subqueries)
		for _, t := range c.List {
			n += parametersOf(t, subqueries)
		}
		for _, side := range c.Sides {
			n += conditionParameters(side, subqueries)
		}
	}
	return n
}

// Parameters of the statement, which has none.
func (s *DropTable) Parameters() int { return 0 }

// Parameters of the statement, which has none.
func (s *CreateIndex) Parameters() int { return 0 }

// Parameters of the statement, which has none.
func (s *DropIndex) Parameters() int { return 0 }

// Parameters of the statement, which has none.
func (s *DropColumn) Parameters() int { return 0 }

func (s *CreateTable) setSpan(sp Span)  { s.Span = sp }
func (s *Insert) setSpan(sp Span)       { s.Span = sp }
func (s *Select) setSpan(sp Span)       { s.Span = sp }
func (s *Update) setSpan(sp Span)       { s.Span = sp }
func (s *Delete) setSpan(sp Span)       { s.Span = sp }
func (s *DropTable) setSpan(sp Span)    { s.Span = sp }
func (s *CreateIndex) setSpan(sp Span)  { s.Span = sp }
func (s *DropIndex) setSpan(sp Span)    { s.Span = sp }
func (s *AddColumn) setSpan(sp Span)    { s.Span = sp }
func (s *RenameColumn) setSpan(sp Span) { s.Span = sp }
func (s *RenameTable) setSpan(sp Span)  { s.Span = sp }
func (s *DropColumn) setSpan(sp Span)   { s.Span = sp }
