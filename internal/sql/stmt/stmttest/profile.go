package stmttest

import (
	"fmt"
	"hash/fnv"
	"math/bits"
	"os"
	"slices"
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// Profile of a [Sequence]: how often it writes each kind of statement, and the odds of each area
// of its generator, 0 for an area that is off. A profile weights one area over the statements that
// the area needs to mean something, and [Mixed] has every area on, since faults live where areas
// meet. A sequence has the profile of its seed, as [ProfileOf] gives it.
//
// An area that is off in a profile draws no random number in a sequence of the profile, so a change
// of its generator does not change such a sequence: the stream of such an area panics at a draw.
type Profile struct {
	Name string
	// slot of the profile among the [Slots] of the seeds.
	slot uint64
	// Weights of the kinds of statement, by [Kind]: a statement is of a kind as often as its weight
	// is of their sum.
	Weights [KindDropIndex + 1]int
	// Aim is the number of statements in four that are aimed at the tables as the sequence left them,
	// as [Sequence.aim] says, so that they meet a table that is there; 0 for a sequence that names its
	// tables at random, most of whose statements meet none.
	Aim int
	// Faults are the areas whose statements have their faults as often as the generator says for
	// each: a column that the table does not have, a value more or less, a value of another type, a
	// contradiction, and so on. The statements of the other areas have each of their faults a quarter
	// as often, as [Sequence.fault] says, so that the statements that a profile weighs meet tables
	// with rows.
	Faults []string
	// Columns is the least number of columns of the shape of a table, or 0 for any number from one.
	// With 2, each table has a column beside its key, for an index that does not hold the key first.
	Columns int
	// Others, if not 0, makes one text in Others one of [Others], in place of a statement.
	Others int
	// Where is the number of selects in four that have a WHERE.
	Where int
	// Indexes is 0 for a sequence without indexes, whose weights of a create index and a drop index
	// are 0; 1 for one or two names of indexes, and one WHERE in two of a table with an index that
	// pins leading columns of the index; and 2 for two or three names, three such WHERE in four, more
	// create indexes of every column but the key, and more WHERE that pin every column of an index,
	// and the key after them.
	Indexes int
	// Exists is [Generator.Exists]: one create and drop in Exists says IF NOT EXISTS or IF EXISTS.
	Exists int
	// Defaults is 0 for shapes without a DEFAULT; 1 for shapes of which a third have none, a third one
	// on every column, and a third one on each column one time in two; and 2 for shapes that all have
	// one, on every column or on each one time in two.
	Defaults int
	// ValueFirst is [Generator.ValueFirst]: one comparison in ValueFirst has its value on the left.
	ValueFirst int
	// Parameters is [Generator.Parameters]: one value in Parameters is a plain ?.
	Parameters int
	// Around makes one call in Around[0] of a statement with a parameter, and one in Around[1] of a
	// statement without one, have arguments around those that s4ql supports, as [Sequence.Next] says;
	// 0 for none.
	Around [2]int
	// Mistyped, if not 0, makes one insert in Mistyped give an integer of a column of INT or INTEGER,
	// if it has one, as the real of the same value, which s4ql refuses, as it refuses every value of
	// another type than its column. SQLite converts the real back to the integer where a real holds
	// the integer exactly, as it does for the small integers that a sequence mostly gives; for an
	// integer beyond 2^53 the real is a neighbour of it, and SQLite refuses ±2^63, the real of the
	// limits of 64 bits. The values that the conditions of a WHERE draw from keep the integer.
	Mistyped int
	// Transactions is the odds of a transaction, which a sequence does not write itself: what runs
	// the calls of a sequence in transactions begins one at one call in Transactions of those outside
	// a transaction.
	Transactions int
	// Order is the number of selects in four that have an ORDER BY of slice 13, as
	// [Sequence.order] draws it, and Limit, if not 0, makes one select in Limit have a LIMIT; the
	// area of the ORDER BY and the LIMIT is off with both 0.
	Order, Limit int
	// Keys, if not 0, makes one insert in Keys give the key a value of its statement, as [keyOfStep]
	// gives it, so that the tables of the sequence hold more rows; with 1, every insert does, and an
	// insert meets a key that exists only where another value of the sequence is the same.
	Keys int
	// Shared, if not 0, makes one create index in Shared of a table of which the sequence keeps an
	// index hold the first column of such an index and then another column, so that two indexes of
	// a table begin alike, as goqite's two do.
	Shared int
	// Aimed, if not 0, makes one select in Aimed of a table of which the sequence keeps an index have
	// a WHERE and an ORDER BY that are drawn together for the key of one of its indexes, as
	// [Sequence.aimedWhere] draws them: goqite's receive, or a pin of one column of the key and an
	// ORDER BY of the rest.
	Aimed int
	// Ties, if not 0, makes one value in Ties of an insert, for a column that is not the key and gets
	// no NULL, one of two values of its type, as [tieValue] gives them, so that rows tie on a column
	// of an index and differ in the next, where the order of a key and of an ORDER BY can part.
	Ties int
	// Returning, if not 0, makes one insert, update, or delete in Returning end with the RETURNING of
	// slice 14, as [Sequence.returning] draws it; the area of the RETURNING is off with 0.
	Returning int
	// Star, if not 0, makes all but one in Star of the clauses of Returning a *, whose rows show every column, where
	// two in three name columns otherwise. Two changes in three by a value of the key are then by a range from it,
	// where one in three is otherwise, and two deletes in five have no WHERE, where one in five has none otherwise.
	Star int
	// ByKey, if not 0, makes one update in ByKey change the row of a key: a WHERE of the key alone,
	// equal to a value that an insert gave it, and a SET of columns outside the key only, as goqite's
	// receive by id does.
	ByKey int
	// KeyLeftOut, if not 0, makes one insert in KeyLeftOut with a list leave out a key that has a
	// default, so that the row gets the default as its key, as goqite's send does.
	KeyLeftOut int
	// NewKey, if not 0, makes one update in NewKey move the row of a key to a new key: a WHERE of the
	// key alone, equal to a value that an insert gave it, and a SET of the key first, to a value that
	// no insert gives, as [keyOfStep] gives it, so that the update gives the row under a key that it
	// did not have.
	NewKey int
	// EveryRow, if not 0, makes one update in EveryRow change every row of its table: no WHERE, and a
	// SET of columns outside the key only, so that an update of a table of several rows gives them all
	// by a RETURNING.
	EveryRow int
	// DefaultFirst, if not 0 and with Defaults, gives one table in DefaultFirst of two columns or more
	// a default on its first column and none on its last, and one on each other column one time in
	// two, so that a column with a default comes before one without, where * of a RETURNING shows
	// the order of the columns of the table.
	DefaultFirst int
	// Subquery, if not 0, makes one select, update, or delete in Subquery have the scalar subqueries
	// of slice 15 in its WHERE, as [Sequence.subqueries] draws them; the area of the subqueries is off
	// with 0.
	Subquery int
	// Again, if not 0 and with Subquery, makes one call in Again the text of the last select, update,
	// or delete with a subquery again, as a prepared statement runs it, with each argument the same one
	// time in two and otherwise another value of its Go type, as [Sequence.Like] gives it, but for a
	// LIMIT, whose other argument is an integer from 0 to 4.
	Again int
	// Receive, if not 0 and with Subquery, makes one update in Receive of those with subqueries goqite's
	// receive, as [Sequence.receive] draws it.
	Receive int
	// SubqueryLimit, if not 0 and with Subquery, gives one select in SubqueryLimit with subqueries and
	// without a LIMIT one, of 1 one time in two and else from 2 to 4, so that a select whose LIMIT lets
	// rows through computes its subqueries, as [Sequence.order] says; and one select with subqueries
	// in two a first subquery that gives rows, as [Sequence.giving] says.
	SubqueryLimit int
	// TableNames is the least number of names of tables of the sequence, or 0 for one or two, so that
	// a subquery reads another table than its statement as often as its own.
	TableNames int
	// Arithmetic, if not 0, makes one comparison in Arithmetic of a WHERE, of a select, an update, a
	// delete, and a subquery, and one assignment in Arithmetic of the SET of an update, have the
	// arithmetic of the piece of work arithmetic, as [Sequence.arithmeticWhere] and
	// [Sequence.arithmeticSet] draw it, and one call in 8*Arithmetic a text of [ArithmeticRefused],
	// which the statement pass refuses for its arithmetic; the area of the arithmetic is off with 0.
	Arithmetic int
	// Several, if not 0, makes one call in Several a text of several statements, as
	// [Sequence.several] writes it; the area of several statements is off with 0.
	Several int
	// TextFunctions, if not 0, makes one comparison in TextFunctions of a WHERE, of a select, an
	// update, a delete, and a subquery, and one assignment in TextFunctions of the SET of an update,
	// have the text of the piece of work text functions, ||, lower, and hex, as [Sequence.textWhere]
	// and [Sequence.textSet] draw it, one select in 3*TextFunctions a WHERE of its key equal to or
	// between texts without a column, as [Sequence.textKeyWhere] draws it, and one call in
	// 8*TextFunctions a text of [TextRefused], which the statement pass refuses for its text; the area
	// of the text functions is off with 0.
	TextFunctions int
	// TextAgain, if not 0 and with TextFunctions, makes one call in TextAgain the text of the last
	// select, update, or delete with text again, as a prepared statement runs it, with each argument
	// the same one time in two and otherwise another, as [Sequence.textLike] gives it.
	TextAgain int
	// TextShapes, if not 0, gives one table in TextShapes a key of type TEXT and each other column of
	// type TEXT one time in two, so that text meets the key, the indexes, and a column beside it.
	TextShapes int
	// Upserts, if not 0, makes one insert in Upserts an upsert, with the ON CONFLICT clause that
	// [Sequence.conflict] draws, and a key that [Sequence.upsertKey] aims at a row of the table or
	// away from every row; the area of the upserts is off with 0.
	Upserts int
	// SelectList, if not 0, makes SelectList selects in four have the select list of the piece of
	// work the select list, as [Sequence.results] draws it, with ORDER BY an alias, as
	// [Sequence.aliasOrder] draws it, and SelectList selects, updates, and deletes in four one or two
	// conditions of EXISTS, as [Sequence.existsWhere] draws them, and one call in 8*SelectList a text of
	// [SelectListRefused]; the area of the select list is off with 0.
	SelectList int
	// DefaultExpressions, if not 0 and with Defaults, makes one default in DefaultExpressions an
	// expression in parentheses, as [Sequence.defaultExpression] draws it: arithmetic, ||, lower, hex,
	// strftime, and randomblob, which an insert that leaves its column out computes.
	DefaultExpressions int
	// MetDefaults, if not 0 and with Upserts and DefaultExpressions, aims one insert in MetDefaults of those with a list at a
	// row that exists and at the defaults that are expressions, as [Sequence.meetDefaults] does: it leaves out every column
	// with one, and an upsert sets such a column to its excluded.c, and a plain insert gives its key a value that the table can
	// have, so that the error of the default and that of the key meet.
	MetDefaults int
	// Random, if not 0, makes one comparison in Random of the WHERE of a select, an update, and a
	// delete, and one assignment in Random of the SET of an update, call randomblob, as
	// [Sequence.randomWhere] and [Sequence.randomSet] draw it, and one call in 8*Random a text of
	// [RandomRefused], which the statement pass refuses for its randomblob; the area of randomblob is
	// off with 0.
	Random int
	// Aggregates, if not 0, makes Aggregates selects in four aggregate selects of count(*), count(x),
	// min(x), max(x), sum(x), and avg(x) (alone, repeated, in expressions, and beside values), adds aggregate scalar
	// subqueries to SELECT, UPDATE, and DELETE WHERE clauses, and makes one call in 8*Aggregates a
	// text of [AggregateRefused], which the statement pass refuses for its aggregate; the area of the
	// aggregates is off with 0.
	Aggregates int
	// Joins makes every call one of [joinSequence]: a join of two tables, or a write to them. The
	// area of the joins is off without it.
	Joins bool
	// Distinct makes every call one of [distinctSequence]: a SELECT DISTINCT, or a write to its
	// tables. The area of DISTINCT is off without it.
	Distinct bool
	// CountDistinct makes every call one of [countDistinctSequence]: a select with a count(distinct x),
	// or a write to its tables. The area of count(distinct x) is off without it.
	CountDistinct bool
	// Time makes every call one of [timeSequence]: a statement that reads the time of the statement, at
	// the time [Call.At]. The area of the time is off without it.
	Time bool
	// Union makes every call one of [unionSequence]: a compound of selects with UNION ALL and UNION, alone and in
	// a common table expression or a subquery in FROM, and what stands around it.
	Union bool
	// BodyJoins makes every call one of [bodyJoinSequence]: a join of common table expressions and subqueries in FROM, or a
	// write to its tables.
	BodyJoins bool
	// CTE makes every call one of [cteSequence]: a select over a common table expression or a subquery in
	// FROM, or a write to its tables. The area of the two is off without it.
	CTE bool
	// Rows, if not 0, makes one insert in Rows have several rows, as [Sequence.moreRows] draws those
	// after the first, and one call in 16*Rows a text of [InsertRefused]; the area of several rows is
	// off with 0.
	Rows int
	// Ors makes every call one of [orSequence]: a statement with an OR, or a write to its tables. The
	// area of OR is off without it.
	Ors bool
	// Chains makes every call one of the [joinSequence] of three tables: a join of three tables or more,
	// or a write to one of them. The area of the chains is off without it.
	Chains bool
	// Conditional makes every call one of [conditionalSequence]: a statement with CASE or a function that
	// gives one of its arguments, or a write to its tables. The area of these is off without it.
	Conditional bool
	// KeyColumns makes every call one of [keySequence]: a statement on a table whose primary key holds
	// several columns.
	KeyColumns bool
	// Sets makes every call one of [setSequence]: a statement with IN of a subquery, or a write to its
	// tables. The area of IN of a subquery is off without it.
	Sets bool
	// Crosses makes every call one of [crossedSequence]: a statement whose conditions and list cross the
	// operators that fail with every form of a select, which no model holds.
	Crosses bool
	// Orders makes every call one of [orderedSequence]: a statement whose rows come in an order that s4ql
	// promises, or whose error comes after rows.
	Orders bool
	// Correlated makes every call one of [correlatedSequence]: a statement with a subquery that names a
	// column of the statement, or a write to its tables. The area of correlated subqueries is off without it.
	Correlated bool
	// Lookups makes every call one of [keySequence.lookup]: a statement whose WHERE has an IN of a list on a
	// column of a key or of an index.
	Lookups bool
	// Accesses makes every call one of [keySequence.access]: a statement that the end of a key, the ranges of an OR, or an
	// index alone answers.
	Accesses bool
	// Uniques makes every call one of [uniqueSequence]: a statement on a table with constraints of
	// uniqueness and unique indexes beside its primary key.
	Uniques bool
	// Nested makes every call one of [nestedSequence]: a statement whose subquery, RETURNING, or DISTINCT has names
	// that SQLite finds in several tables, in the statement around, or nowhere, or a write.
	Nested bool
	// ForeignKeys makes every call one of [foreignSequence]: a statement on tables whose foreign keys
	// reference each other.
	ForeignKeys bool
	// Snapshots makes every call one of [snapshotSequence]: a statement on tables of every form that a
	// snapshot of a database has to say.
	Snapshots bool
	// KeyUpdates makes every call one of [foreignSequence], as ForeignKeys does, where most keys cascade an
	// update and many statements change a value that a key references.
	KeyUpdates bool
	// ReturningExprs makes every call one of [returningSequence]: a write whose RETURNING computes a
	// value, or a statement on its tables, at the time [Call.At]. The area of the expressions in
	// RETURNING is off without it.
	ReturningExprs bool
	// Params makes every call one of [paramSequence]: a statement whose parameters are numbers or names.
	Params bool
	// ValuesExprs makes every call one of [valuesSequence]: an insert with expressions in VALUES, or a
	// statement on its tables. The area of VALUES is off without it.
	ValuesExprs bool
	// InsertErrors makes every call one of [insertErrorSequence]: an insert whose text has errors, or a
	// statement on its tables. The area of these is off without it.
	InsertErrors bool
	// Likes makes every call one of [likeSequence]: a statement with a LIKE, or a write to its tables. The
	// area of LIKE is off without it.
	Likes bool
	// TextFns makes every call one of [textFnsSequence]: a statement with a function of
	// [stmt.Function.Computes], or a write to its tables. The area of these is off without it.
	TextFns bool
	// JSON makes every call one of [jsonSequence]: a statement with -> or ->>, or a write to its tables. The area
	// of these is off without it.
	JSON bool
	// BodyAnswers makes every call one of [answerSequence]: a select whose window functions or aggregates read
	// the computed columns of a body, or a write to its table. The area of these is off without it.
	BodyAnswers bool
	// UnionOrders makes every call one of [orderSequence]: a select that shows the order of the rows of a UNION and a
	// UNION ALL, of a join with a UNION ALL, or of groups, or a write to its tables. The area of these is off without it.
	UnionOrders bool
	// InsertOrders makes every call one of [insertOrderSequence]: an insert with ON CONFLICT of rows that meet, a select that
	// shows the order of the rows of a body, or a write to its tables. The area of these is off without it.
	InsertOrders bool
	// BodyChains makes every call one of [bodyChainSequence]: a select, or an insert of one, over a chain of bodies whose order shows, or
	// a write to its tables. The area of these is off without it.
	BodyChains bool
	// OrderedSums makes every call one of [orderedSumSequence]: a select, or an insert of one, with a sum, an avg, or a total whose
	// order shows, or a write to its tables. The area of these is off without it.
	OrderedSums bool
	// RowOrders makes every call one of [rowOrderSequence]: a select whose ORDER BY leaves no two of its rows tied, for one of the
	// reasons of s4ql's rule, or that lacks a part of it.
	RowOrders bool
	// AddColumns makes every call one of [addSequence]: an ALTER TABLE ADD COLUMN, or a statement on its
	// tables. The area of the columns that are added is off without it.
	AddColumns bool
	// Schema makes every call one of [schemaSequence]: a read of [SchemaTable], a change of the schema, or a
	// write to the tables that the reads join. The area of the schema is off without it.
	Schema bool
	// DropColumns makes every call one of [dropSequence]: an ALTER TABLE DROP COLUMN, or a statement on its
	// tables. The area of the columns that are dropped is off without it.
	DropColumns bool
	// Renames makes every call one of [renameSequence]: an ALTER TABLE RENAME COLUMN or RENAME TO, or a
	// statement on its tables. The area of the renames is off without it.
	Renames bool
	// Windows makes every call one of [windowSequence]: a select with a window function, or a write to its
	// tables. The area of the window functions is off without it.
	Windows bool
	// UniqueOrders makes every call one of [uniqueOrderSequence]: a statement whose order must tie no two rows, on
	// tables with unique sets of columns, or a write to them. Its area is off without it.
	UniqueOrders bool
	// LimitTexts makes every call one of [limitTextSequence]: a statement with a LIMIT that its conditions and its list
	// decide or not, or a write to its tables. Its area is off without it.
	LimitTexts bool
	// InsertSelects makes every call one of [selectedSequence]: an insert of the rows of a select, or a write to
	// its tables. The area of these inserts is off without it.
	InsertSelects bool
	// Forward makes every call one of [forwardSequence]: a select whose answer depends on the order of the
	// rows that it reads, or a write to its tables. The area is off without it.
	Forward bool
}

// Slots is the number of seeds after which the profiles repeat: the profile of a seed is the one
// at the slot of the seed modulo Slots, but for the seeds that laterSeeds names, which are of the
// profiles at the slots from Slots up. A profile that is added takes a slot of its own, so the seeds of the
// others keep their profiles. A seed of a slot that no profile has is of [Mixed], until a profile takes
// the slot.
const Slots = 32

// laterSeeds is the first of 1<<40 seeds that are those of the slots from Slots to twice that, and the 1<<40 after them
// are those of the slots from there to three times it, so that a profile in one of these leaves the seeds of the others
// where they are.
const laterSeeds = 1 << 62

// The profiles. See [Profiles].
var (
	// Mixed has every area on, with the odds of each as a statement of several features meets them.
	Mixed = &Profile{Name: "mixed", Faults: allFaults, Weights: weights(4, 10, 5, 1, 3, 2, 3, 1), Others: 12, Where: 2, Indexes: 1, Exists: 3, Defaults: 1,
		ValueFirst: 3, Parameters: 3, Around: [2]int{4, 20}, Transactions: 4, Order: 1, Limit: 4, Returning: 5, Subquery: 8, Arithmetic: 8, Several: 32,
		TextFunctions: 8, TextAgain: 40, Upserts: 6, DefaultExpressions: 4, Random: 12}
	// Tables weighs the tables themselves, of slices 1, 4, 5, and 6: their columns, types, and keys,
	// the columns that take NULL, the lists and the faults of an insert, whole reals for a column of
	// integers, and a select of all rows.
	Tables = &Profile{Name: "tables", Faults: []string{areaTables, areaInserts}, Aim: 3, Weights: weights(2, 14, 6, 1, 0, 0, 0, 0), Parameters: 3, Mistyped: 8, Transactions: 4}
	// Where weighs the select with WHERE of slice 7, on keys and other columns.
	Where = &Profile{Name: "where", Faults: []string{areaSelects}, Aim: 3, Weights: weights(2, 9, 12, 1, 0, 0, 0, 0), Where: 3, Parameters: 3, Transactions: 4}
	// Changes weighs the update and the delete of slice 8.
	Changes = &Profile{Name: "changes", Faults: []string{areaChanges}, Aim: 3, Weights: weights(2, 12, 3, 1, 9, 3, 0, 0), Where: 2, Parameters: 3, Transactions: 4}
	// Indexes weighs the create index and the drop index of slice 9, and the WHERE that an index
	// serves.
	Indexes = &Profile{Name: "indexes", Faults: []string{areaIndexes}, Aim: 3, Weights: weights(2, 8, 8, 1, 3, 2, 4, 2), Where: 3, Indexes: 2, Columns: 2, Parameters: 3, Transactions: 4}
	// Exists weighs the IF NOT EXISTS and IF EXISTS of slice 10, on tables and indexes that are there
	// and that are not.
	Exists = &Profile{Name: "exists", Faults: []string{areaTables, areaIndexes}, Aim: 2, Weights: weights(6, 5, 2, 3, 1, 1, 7, 3), Where: 2, Indexes: 1, Exists: 2, Parameters: 3, Transactions: 4}
	// Defaults weighs the DEFAULT of slice 11, and the inserts that leave a column out.
	Defaults = &Profile{Name: "defaults", Aim: 3, Weights: weights(4, 15, 6, 1, 1, 0, 0, 0), Where: 1, Defaults: 2, Parameters: 3, Transactions: 4}
	// ValueFirst weighs the value on the left of a comparison of slice 12, in the WHERE of a select,
	// an update, and a delete, on keys and on indexes.
	ValueFirst = &Profile{Name: "valuefirst", Faults: []string{areaSelects, areaChanges}, Aim: 3, Weights: weights(2, 8, 8, 1, 7, 3, 3, 1), Where: 4, Indexes: 2, Columns: 2, ValueFirst: 2, Parameters: 3, Around: [2]int{3, 12}, Transactions: 4}
	// Transactions weighs the statements that write and those that read what was written, on a
	// sequence whose test begins transactions more often.
	Transactions = &Profile{Name: "transactions", Aim: 3, Weights: weights(2, 10, 6, 1, 4, 3, 1, 1), Where: 2, Indexes: 1, Parameters: 3, Transactions: 2}
	// Arguments weighs the parameters of slice 2, the arguments around those that s4ql supports, and
	// the texts of [Others]: the errors and the refusals.
	Arguments = &Profile{Name: "arguments", Faults: allFaults, Aim: 3, Weights: weights(2, 10, 6, 1, 3, 2, 0, 0), Others: 4, Where: 3, Parameters: 1, Around: [2]int{2, 6}, Transactions: 4}
	// Order weighs the ORDER BY and the LIMIT of slice 13: of every type of column, ascending and
	// descending, with NULL and with rows that tie, with WHERE and without, by an index that delivers
	// the order and beside one that only narrows a range, and the LIMIT as a literal and as a ?, also
	// with an argument that s4ql refuses.
	Order = &Profile{Name: "order", Faults: []string{areaOrder}, Aim: 3, Weights: weights(2, 14, 14, 1, 1, 1, 6, 1), Where: 2, Indexes: 2, Columns: 3,
		Parameters: 3, Transactions: 4, Order: 3, Limit: 2, Keys: 1, Shared: 2, Aimed: 3, Ties: 2}
	// Returning weighs the RETURNING of slice 14 on an insert, an update, and a delete: of named
	// columns and of *, of a column twice and of one that the table does not have, of every type, with
	// NULL and defaults, on statements that change no row, one row, and many rows, that change the key
	// and the columns of an index, and that fail on a constraint, also part-way through their rows,
	// and in transactions, which its test begins more often.
	Returning = &Profile{Name: "returning", Faults: []string{areaReturning}, Aim: 3, Weights: weights(2, 12, 4, 1, 14, 12, 3, 1), Where: 2, Indexes: 1,
		Columns: 2, Defaults: 1, Parameters: 3, Transactions: 2, Keys: 2, Returning: 2, Star: 8, ByKey: 2, KeyLeftOut: 3, NewKey: 2, EveryRow: 2, DefaultFirst: 2}
	// Subquery weighs the scalar subquery of slice 15 in the WHERE of a select, an update, and a
	// delete: of no row, one row, and several rows, whose ORDER BY decides the first or leaves rows
	// that tie, or of no ORDER BY, with NULL first, of the table of the statement and of another, by an
	// index that serves it and by none, on either side of a column with each operator, with RETURNING,
	// with parameters around it and in it, two in one WHERE, in statements that compute none, and the
	// shapes that s4ql refuses: a correlated name, a column of another type, * of several columns, and
	// an argument of its LIMIT that is not an integer from 0. Also goqite's receive: an update of the
	// row whose key a subquery of its own table gives, by goqite's index and with RETURNING.
	Subquery = &Profile{Name: "subquery", Faults: []string{areaSubquery}, Aim: 3, Weights: weights(5, 14, 8, 1, 12, 7, 4, 1), Where: 2, Indexes: 2, Columns: 3,
		Parameters: 3, Transactions: 3, Limit: 6, Keys: 2, Shared: 2, Ties: 1, Returning: 2, ByKey: 3, Subquery: 1, SubqueryLimit: 1, Receive: 2, Again: 5, TableNames: 2}
	// Arithmetic weighs the arithmetic of the piece of work arithmetic: +, -, *, /, and the negation of
	// integers and reals, nested and in parentheses, with literals, parameters, and NULL, in the SET of
	// an update, with a column and without one, also the column that it sets, as `n = n + 1`, and its
	// key, and on either side of a comparison of a WHERE of a select, an update, and a delete: a value
	// without a column that serves the key or an index as a ? does, an expression of a column that
	// serves nothing, a column compared with a column, two expressions of columns, and an expression
	// of a column compared with a literal, a ?, or a scalar subquery. One select, update, or delete in
	// six has scalar subqueries, whose WHERE has arithmetic too. Its values reach each error of the
	// evaluation, an integer overflow, a division by zero, and a real result that is not finite, for
	// every row, for some rows, and for none, with a LIMIT whose direction decides which, and its
	// faults the refusals of the types: an expression of another type than its column, also an integer
	// expression in SET for a REAL column and one of the type of NULL for a TEXT or BLOB column, a
	// plain value or a subquery of another type than the expression that it is compared with, a TEXT or
	// BLOB column in arithmetic, and an argument that is text or a blob. Its texts of
	// [ArithmeticRefused] are those that the statement pass refuses. Its test begins transactions more
	// often, where a statement that fails leaves the transaction usable.
	Arithmetic = &Profile{Name: "arithmetic", Faults: []string{areaArithmetic}, Aim: 3, Weights: weights(3, 12, 12, 1, 11, 4, 4, 1), Where: 3, Indexes: 2, Columns: 3,
		Parameters: 3, Transactions: 3, Order: 1, Limit: 2, Keys: 2, Returning: 4, ByKey: 4, NewKey: 6, EveryRow: 3, Subquery: 5, Arithmetic: 2}
	// Several weighs the texts of several statements in one Exec: two to five statements of every kind
	// that a sequence writes, also selects, with their arguments in order, and with too few and too
	// many; a statement in the middle that fails when it runs, on a constraint or with an evaluation
	// error of arithmetic, that SQLite does not prepare, for a syntax error or a table that is not
	// there, or that s4ql does not support; empty statements, comments, and spaces before, between,
	// and after the statements; a last statement with RETURNING; a text that ends in an empty
	// statement or a comment; and the spaces that Go's TrimSpace removes and SQLite reads as part of a
	// token, which s4ql refuses. Some run through Query, QueryRow, and Prepare, which s4ql refuses for
	// a second statement. Its test begins transactions more often, in which a statement that fails
	// leaves those before it.
	Several = &Profile{Name: "several", Faults: []string{areaSeveral}, Aim: 4, Weights: weights(3, 12, 6, 1, 5, 3, 2, 1),
		Where: 2, Indexes: 1, Exists: 3, Parameters: 3, Around: [2]int{8, 16}, Transactions: 3, Returning: 4, Arithmetic: 3, Several: 2}
	// TextFunctions weighs the text of the piece of work text functions: ||, lower, and hex, nested,
	// over literals, parameters, and columns, with NULL in every place, empty text, text that is not
	// ASCII, and blobs in hex. It is in the SET of an update, also of the column that it sets, and on
	// either side of a comparison of a WHERE of a select, an update, a delete, and a scalar subquery:
	// a text without a column that serves the key or an index as a ? does, an expression of a column
	// that serves nothing, a column compared with a text of another column, and goqite's id, 'm_' ||
	// lower(hex(?)). Its tables have keys and columns of type TEXT, which its indexes hold. Its values
	// make texts of the length limit, one byte shorter, and one byte longer, of a constant and of a
	// row. Its faults are the refusals of the types: a number in a concatenation, in lower, and in hex,
	// a blob in a concatenation and in lower, as a column and as an argument, text compared with or
	// set for a column of a number or a blob, and a plain value or a subquery of another type than
	// the text that it is compared with. Also arithmetic in the same statements, its texts run again
	// with other arguments, as a prepared statement runs them, and the texts of [TextRefused], which
	// the statement pass refuses. Its test begins transactions more often.
	TextFunctions = &Profile{Name: "textfunctions", Faults: []string{areaTextFunctions}, Aim: 3, Weights: weights(3, 12, 12, 1, 11, 4, 4, 1), Where: 3, Indexes: 2,
		Columns: 3, Parameters: 3, Transactions: 3, Order: 1, Limit: 3, Keys: 2, Returning: 4, ByKey: 4, EveryRow: 3, Subquery: 5, Arithmetic: 6,
		TextFunctions: 2, TextAgain: 10, TextShapes: 2}
	// Upserts weighs the upserts: `insert ... on conflict (k) do nothing` and `insert ... on conflict
	// (k) do update set ...`, with and without a WHERE on DO UPDATE, with and without RETURNING, with
	// parameters, and with a key that is one that an earlier insert gave five times in eight, and that
	// no row has two times in eight, so that a real share of the upserts meets a row of the table and a
	// real share does not. Its DO UPDATE sets columns to excluded.c of the column, of another column,
	// a column of the row, a value, arithmetic and text over both rows, and parts without a column,
	// and its WHERE compares both rows with each other and with values. Its faults reach the refusals
	// of the types of SET and WHERE, a NOT NULL that the proposed row or SET breaks, a text longer
	// than the length limit, an integer overflow, a division by zero, and a conflict target that is
	// not the key. Its tables have indexes, defaults, and columns of type TEXT, and it begins
	// transactions more often.
	Upserts = &Profile{Name: "upserts", Faults: []string{areaUpserts}, Aim: 3, Weights: weights(2, 16, 6, 1, 3, 2, 2, 1), Where: 2, Indexes: 1, Columns: 2,
		Defaults: 1, Parameters: 3, Transactions: 3, Returning: 3, TextShapes: 3, Upserts: 2}
	// SelectList weighs the select list: result columns of *, columns, literals, parameters,
	// arithmetic, text, comparisons and tests for NULL of every type and of NULL, and EXISTS, mixed and
	// twice, with aliases and without, also two of one name, an ORDER BY of an alias of a column and of
	// a value, ascending and descending, with and without LIMIT, and a select without FROM; and EXISTS in
	// the WHERE of a select, an update, and a delete, alone, beside other conditions and a scalar
	// subquery, twice, of an empty table and of none, with a WHERE that no row passes and one that fails
	// for some rows, with parameters, ORDER BY, and LIMIT. Its values fail for some rows and for all,
	// with an integer overflow, a division by zero, a real that is not finite, and text at the length
	// limit and a byte either side, in a result column and in a sort key; and groups that write one column
	// with its table and without. Its faults are the refusals of the types, a name longer than the length
	// limit, a column that the table lacks, an alias in WHERE, a LIMIT without the key, and the texts of
	// [SelectListRefused].
	SelectList = &Profile{Name: "selectlist", Faults: []string{areaSelectList}, Aim: 3, Weights: weights(2, 12, 14, 1, 5, 3, 2, 1), Where: 2, Indexes: 1,
		Columns: 3, Parameters: 3, Transactions: 3, Order: 2, Limit: 2, Keys: 2, Subquery: 4, SelectList: 2}
	// Computed weighs the values that a statement computes as it runs, of the clock and of random bytes
	// among them: the DEFAULT of an expression, of arithmetic, ||, lower, hex, strftime, and
	// randomblob, on the key and on every other column, which an insert, also the row that an upsert
	// proposes, computes for each column that it leaves out, and whose values fail with an evaluation
	// error, give NULL for a column that does not take NULL, and meet keys that exist; and randomblob
	// in the WHERE of a select, an update, and a delete and in the SET of an update, also of every row
	// of a table, with lengths that fail and lengths beyond the length limit. Its faults are the
	// refusals of the types of randomblob and the texts of [RandomRefused]. Its tables have indexes,
	// and its test begins transactions more often.
	Computed = &Profile{Name: "computed", Faults: []string{areaRandom}, Aim: 3, Weights: weights(4, 16, 8, 1, 8, 3, 2, 1), Where: 3, Indexes: 1, Columns: 2,
		Defaults: 2, DefaultExpressions: 2, Parameters: 3, Transactions: 3, Returning: 4, KeyLeftOut: 3, EveryRow: 3, Upserts: 4, MetDefaults: 2, Random: 2}
	// Aggregates weighs count(*), count(x), min(x), max(x), sum(x), and avg(x): over columns of every class and over
	// generated expressions, constants, and parameters; repeated aggregates, expressions over
	// aggregates, and values (including EXISTS) beside them; aggregate scalar subqueries in the WHERE
	// of SELECT, UPDATE, and DELETE; rich values for min and max (NULL, ties, negative numbers,
	// extreme 64-bit integers, integers beyond 2^53 beside reals, 0.0, empty text and blobs, and text
	// differing only in case or after a common prefix); groups whose clauses write one column with its
	// table and without; over empty and populated tables, without WHERE
	// and with every generated WHERE form (IN and NOT IN are not generated yet, as
	// docs/todo/in-list.md records); in and out of transactions; with nested and misused aggregates,
	// bind-time refusals, and the refused forms of [AggregateRefused].
	Aggregates = &Profile{Name: "aggregates", Faults: []string{areaAggregates}, Aim: 3, Weights: weights(2, 18, 18, 1, 5, 3, 4, 1), Where: 3, Indexes: 2,
		Columns: 3, ValueFirst: 3, Parameters: 3, Around: [2]int{8, 32}, Transactions: 2, Keys: 2, Subquery: 6, Arithmetic: 4, TextFunctions: 6, Random: 8,
		TableNames: 2, Aggregates: 3}
	// Joins writes inner and left joins of two tables of its own, and of each with itself: lookups by the primary key
	// and by an index, with a value of the outer row, a constant, or a subquery; conditions in ON and in WHERE on
	// either table, on both, and between values; every ORDER BY that the loops deliver and others, with and without
	// LIMIT; aggregates and groups, also with a column that one clause writes with its table and another without; and
	// the forms that s4ql refuses, each followed by a statement that it runs.
	Joins = &Profile{Name: "joins", Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Joins: true}
	// Distinct writes SELECT DISTINCT of two tables of its own, over one of them and over their joins, whose lists
	// repeat rows, side by side in a key and apart, with NULL and with zeros of both signs; with every ORDER BY of
	// terms of the list, with and without LIMIT; with a DISTINCT in a scalar subquery that alone leaves it one row,
	// and in EXISTS; and the forms that s4ql refuses, each followed by a statement that it runs.
	Distinct = &Profile{Name: "distinct", Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Distinct: true}
	// CountDistinct writes count(distinct x) over a table of its own and over its joins with another, alone and beside
	// other aggregates and other count(distinct x), in the select list, in HAVING, and in ORDER BY, over the whole
	// input and over groups, whose values repeat side by side and apart, are NULL, and are zeros of both signs; in
	// scalar subqueries of selects and of writes; and the forms with DISTINCT that s4ql refuses, each followed by a
	// statement that it runs.
	CountDistinct = &Profile{Name: "countdistinct", Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, CountDistinct: true}
	// Time writes the forms that read the time of the statement, current_timestamp, current_date, current_time, date,
	// time, datetime, unixepoch, and julianday, on two tables of its own: in DEFAULT, on the key too, in SET and DO
	// UPDATE, in the select list, WHERE, ON, HAVING, aggregates, and subqueries, and the forms that s4ql refuses, each
	// followed by a statement that it runs. Each call has a time of its own, which is often the last millisecond of a
	// second, a minute, an hour, a day, or a year, and in years before 0 too. Every ORDER BY gives the rows one order
	// alone.
	Time = &Profile{Name: "time", Weights: weights(1, 6, 10, 0, 5, 1, 0, 0), Transactions: 4, Parameters: 1, Time: true}
	// Inserts weighs the inserts of several rows: of two to six rows and now and then of 31, with a list
	// and without, with literals and parameters, with defaults that each row computes, and with
	// RETURNING and both actions of ON CONFLICT, in and out of transactions. A row has a new key, that
	// of an earlier row of its statement, or that of a row of the table, so that rows meet each other
	// and the table. The faults are those of a row after the first: NULL where the column does not take
	// it, a value of another type, a text that is too long, and another number of values.
	Inserts = &Profile{Name: "inserts", Faults: []string{areaRows}, Aim: 3, Weights: weights(3, 22, 4, 1, 2, 2, 2, 1), Where: 1, Indexes: 1, Columns: 2,
		Defaults: 1, DefaultExpressions: 3, Parameters: 3, Transactions: 3, Keys: 1, Returning: 3, KeyLeftOut: 8, Upserts: 2, Rows: 1}
	// Or writes OR in WHERE of a select, an update, and a delete, in ON of an inner and of a left join, in HAVING, and
	// in WHERE of a subquery, with sides of every kind of condition, joined by AND and nested, beside conditions that
	// serve each access; sides that fail, before and after one that guards them; and the forms that s4ql refuses, each
	// followed by a statement that it runs. Its tables are those of Joins.
	Or = &Profile{Name: "or", Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Ors: true}
	// Joins3 writes chains of joins, of three to five tables of its own: inner and left joins in every order, each
	// found by a column of any earlier table; conditions on any tables in each ON and in WHERE, also two on one table
	// in two places, of which one guards an error of the other; orders that the loops deliver and others; aggregates
	// and groups, as in Joins; and the forms that s4ql refuses, each followed by a statement that it runs.
	Joins3 = &Profile{Name: "joins3", Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Chains: true}
	// Conditional writes CASE, coalesce, ifnull, nullif, and iif on two tables of its own and on a join of two others:
	// in the select list, WHERE, ON, GROUP BY, HAVING, ORDER BY, the arguments of aggregates, SET, an upsert, and a
	// default; with operators that fail in a branch that is taken for some rows; and the forms that s4ql refuses, each
	// followed by a statement that it runs.
	Conditional = &Profile{Name: "conditional", Weights: weights(2, 5, 16, 1, 4, 1, 0, 0), Transactions: 4, Parameters: 1, Conditional: true}
	// CTE writes selects over a common table expression or a subquery in FROM, one to three of them in each other, of
	// two tables of its own and now and then of their joins: bodies that are plain and those with LIMIT, an aggregate,
	// GROUP BY, or DISTINCT, also over each other, each with conditions, errors, and values of its own; under a select
	// of every such form; with lists of names, and names that are those of a table; and the forms that s4ql refuses,
	// each followed by a statement that it runs.
	CTE = &Profile{Name: "cte", slot: 28, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, CTE: true}
	// InSubquery writes IN and NOT IN of a subquery in WHERE of a select, an update, and a delete, in ON of an inner
	// and of a left join, and in HAVING, alone, beside other conditions, and in the sides of an OR. The subquery reads
	// the table of the statement or another one, or joins two, with conditions, aggregates, GROUP BY, HAVING,
	// DISTINCT, ORDER BY, and LIMIT, and gives NULL, duplicates, no row, and errors; and it writes the forms that s4ql
	// refuses, each followed by a statement that it runs. Its tables are those of Joins.
	InSubquery = &Profile{Name: "insubquery", slot: Slots, Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Sets: true}
	// ReturningExprs computes values in RETURNING of an insert of one row and of several, with and without ON
	// CONFLICT, of an update, and of a delete, over the row as it is written or was: arithmetic, text, conditions,
	// LIKE, whole numbers of a REAL column in a CASE and in a function, the time of the statement, and random bytes,
	// beside columns and *, with aliases and with parameters; values that fail for some rows, for all, or before the
	// first; and the forms that s4ql refuses, each followed by statements that it runs.
	ReturningExprs = &Profile{Name: "returningexprs", slot: 30, Weights: weights(1, 13, 1, 0, 8, 5, 0, 0), Transactions: 4, Parameters: 1, ReturningExprs: true}
	// ValuesExprs writes inserts of one to four rows with expressions of every kind in VALUES, also of the key and
	// with NULL, with a default beside them that reads the time or draws bytes, with both actions of ON CONFLICT, and
	// with RETURNING; expressions that fail, of the first row and of a later one; names and numbers of values that
	// SQLite refuses; and the forms that s4ql refuses, each followed by a statement that it runs. Each call has a time
	// of its own, as in Time.
	ValuesExprs = &Profile{Name: "valuesexprs", slot: 29, Weights: weights(1, 18, 3, 0, 1, 2, 0, 0), Transactions: 4, Parameters: 1, ValuesExprs: true}
	// Keys writes every statement on two tables with a primary key of several columns, and on their joins with each
	// other and with a table whose key is one column: inserts of one row and several, upserts on the key in any order
	// of its columns and on other columns, updates of a part of the key, deletes, and queries by every column of the
	// key, by a leading part of it, and by such a part and a range, in every order; with NULL for a column of the key;
	// and the forms that s4ql refuses, each followed by a statement that it runs.
	Keys = &Profile{Name: "keys", slot: 33, Weights: weights(1, 7, 14, 0, 5, 2, 0, 0), Transactions: 4, Parameters: 1, KeyColumns: true}
	// Like writes LIKE and NOT LIKE, with ESCAPE and without, in WHERE of a select, an update, and a delete, in ON of
	// an inner and of a left join, in HAVING, in GROUP BY, in the select list, and in WHERE of a subquery, alone,
	// joined by AND, and in an OR, beside conditions that serve each access. The operands are columns of every type,
	// literals, arguments, and computed texts, and the texts differ in the case of ASCII and of other letters and hold
	// wildcards; an escape fails, before and after a condition that guards it; and the forms that s4ql refuses are
	// each followed by a statement that it runs. Its two tables are its own.
	Like = &Profile{Name: "like", slot: 31, Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Likes: true}
	// TextFns writes length, upper, substr, replace, trim, instr, abs, round, unicode, char, typeof, octet_length, min
	// and max of several arguments, and CAST on a table of every type and on a join of two others: in the select list,
	// WHERE, ON, GROUP BY, HAVING, ORDER BY, the arguments of aggregates, SET, an upsert, and a default; with bytes
	// that are no text, texts near the length limit, and the forms that s4ql refuses, each followed by a statement
	// that it runs.
	TextFns = &Profile{Name: "textfns", slot: 34, Weights: weights(2, 5, 16, 1, 4, 1, 0, 0), Transactions: 4, Parameters: 1, TextFns: true}

	// AddColumns writes ALTER TABLE ADD COLUMN on two tables of its own, of every class of column, with each form of a
	// default and with NOT NULL, on tables with rows, without, and whose rows the transaction deleted, with a name
	// that the table has, as a key, and with a default that is not constant; beside them every kind of statement on
	// the columns that were added, whose older rows hold the default, on tables with indexes, also of such a column;
	// and the other forms of ALTER TABLE, which s4ql refuses. Its test begins transactions more often.
	AddColumns = &Profile{Name: "addcolumn", slot: 36, Weights: weights(2, 8, 8, 1, 5, 3, 0, 0), Transactions: 2, Parameters: 1, AddColumns: true}
	// Unique writes every statement on two tables with one to three unique sets of columns beside the key, of
	// constraints and of unique indexes, which it also creates, over rows that break them too, and drops: inserts,
	// updates, and upserts whose rows meet others, of their own statement too, on the key, on a unique set, and on
	// any; NULL in a unique column; shifts and exchanges of unique values; and queries by the unique indexes; with the
	// forms that s4ql refuses, each followed by a statement that it runs.
	Unique = &Profile{Name: "unique", slot: 37, Weights: weights(1, 12, 9, 0, 11, 2, 2, 1), Indexes: 1, Transactions: 3, Parameters: 1, Uniques: true}
	// Union writes selects joined by UNION ALL and UNION, two to four of them, of two tables of its own: each plain,
	// with DISTINCT, an aggregate, or GROUP BY, of a join, over a body, without FROM, or a compound of its own, with
	// NULL, duplicates, and errors; as a statement, as a common table expression, also one that two arms read, and as
	// a subquery in FROM, under a select of every form; with an ORDER BY of names and positions and a LIMIT; the
	// errors of the numbers of columns and of the ORDER BY; and the forms that s4ql refuses, each followed by a
	// statement that it runs.
	Union = &Profile{Name: "union", slot: 40, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Union: true}
	// Windows writes count(*) over () and row_number() over (...) on a table of its own and on its joins with another,
	// each with a key of one column or of two, and count(*) over () on their groups: windows by columns and
	// expressions, ascending and descending, with NULL and with ties before the key that ends them, with and without
	// PARTITION BY, one or several in a list, of which some are equal; with the ORDER BY of the window, another, one
	// of the alias of a number, n1, and none; with a LIMIT that leaves rows out of the list and not of the count; over
	// no row; expressions that fail in WHERE, in a window, and in the list; and the forms that s4ql refuses, each
	// followed by a statement that it runs.
	Windows = &Profile{Name: "windows", slot: 35, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Windows: true}
	// CorrelatedSubqueries writes EXISTS, NOT EXISTS, IN, NOT IN, and scalar subqueries that name columns of the row
	// around them, in WHERE of a select, an update, and a delete, in ON of an inner and of a left join, in the select
	// list, and in SET, alone, beside other conditions, and in the sides of an OR, of one table, of a join of two and
	// three, and over a body in FROM. The subqueries read the table of the statement, also one whose name hides it, or
	// another one, by every access, with a value that is NULL, with aggregates, GROUP BY, ORDER BY, and LIMIT 1, and
	// with errors; and it writes the forms that s4ql refuses, each followed by a statement that it runs. Its tables
	// are those of Joins.
	CorrelatedSubqueries = &Profile{Name: "correlated", slot: 39, Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Correlated: true}
	// ForeignKeys writes every statement on three tables whose foreign keys reference each other, themselves, and in a
	// circle, by one column and by several, to the primary key and to other unique columns, with each action of ON
	// DELETE: inserts, updates, upserts, and deletes that break a key and that do not; chains of rows, whose rows come
	// in any order in one statement, and their deletes; the texts that move children from a row to another; drops of
	// parents and of their unique indexes, and keys that no parent serves, which s4ql refuses; joins of a child and
	// its parent; and the forms of a key that s4ql refuses, each followed by a statement that it runs.
	ForeignKeys = &Profile{Name: "foreignkeys", slot: 41, Weights: weights(2, 10, 8, 1, 7, 8, 1, 1), Indexes: 1, Transactions: 3, Parameters: 1, ForeignKeys: true}
	// Schema writes creations and drops of four tables and four indexes, with every form and place of a constraint of
	// uniqueness, names in quotes, and names in another case, and reads sqlite_master between them in each form in
	// which an application does: by a type, a name, and a table; in EXISTS, in IN, in a scalar subquery, and in a
	// body; joined with itself and with a table of names; with GROUP BY, DISTINCT, ORDER BY, and LIMIT; the errors of
	// its names; and the forms that s4ql refuses, each followed by a statement that it runs.
	Schema = &Profile{Name: "schema", slot: 48, Weights: weights(8, 3, 20, 3, 1, 1, 5, 3), Indexes: 1, Transactions: 3, Parameters: 1, Schema: true}
	// Params writes every kind of statement on two tables of its own with parameters as numbers and as names, by
	// position and by name: a parameter in several places, in the clauses, the subqueries that read the row around
	// them, the bodies, and the arms of a compound, numbers in any order and with one that no parameter has, names
	// that differ only in their case, terms that are the same because their parameter is one, texts of several
	// statements, errors of SQLite and of the evaluation, arguments that are not one for each parameter, and the
	// parameters that s4ql refuses, each followed by a statement that it runs.
	Params = &Profile{Name: "params", slot: 46, Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Params: true}
	// InsertSelect writes inserts of the rows of a select, into the table that the select reads and into another: of a
	// table, a join, a body before the insert and before the select, groups, DISTINCT, a compound, a window function,
	// and the rows that the table lacks, with the columns in another order and some left out, with ON CONFLICT for
	// rows that meet each other and rows of the table, with RETURNING, with an ORDER BY of every row, of some, and
	// none, and with errors of the select and of a constraint; and the forms that s4ql refuses, each followed by a
	// statement that it runs.
	InsertSelect = &Profile{Name: "insertselect", slot: 47, Weights: weights(1, 16, 0, 0, 1, 3, 0, 0), Transactions: 4, Parameters: 1, InsertSelects: true}
	// BodyJoins writes joins of two to four common table expressions, subqueries in FROM, and tables, of two tables of
	// its own: inner, left, and cross joins, with a body on either side and one that is read twice; bodies that are
	// plain and those with values, GROUP BY, an aggregate, DISTINCT, LIMIT, UNION and UNION ALL, a window function, no
	// table, and a body of their own, with names that are those of a table and lists of names; under rows and groups,
	// with conditions, errors, orders and a LIMIT; and the forms that s4ql refuses, each followed by a statement that
	// it runs.
	BodyJoins = &Profile{Name: "bodyjoins", slot: 42, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, BodyJoins: true}
	// JSON writes -> and ->> with a CAST or a test for NULL on two tables of documents: in the select list, WHERE, ON,
	// GROUP BY, HAVING, ORDER BY, the arguments of aggregates and functions, SET, VALUES, an upsert, RETURNING,
	// subqueries, CTEs, compounds, and windows, over documents of a column, a literal, a parameter, and a string
	// within another. The documents of two sequences in five are strict, with fields of one type each; those of the
	// others have now and then what SQLite takes and s4ql refuses, and a value of another type. It also reads texts
	// that are no JSON, and writes the forms that s4ql refuses, each followed by a statement that it runs.
	JSON = &Profile{Name: "json", slot: 49, Weights: weights(2, 5, 16, 1, 4, 1, 0, 0), Transactions: 4, Parameters: 1, JSON: true}
	// DropColumns writes ALTER TABLE DROP COLUMN on two tables of its own, of a column at every position, also the
	// last one besides the key, of one that the key, a constraint, or an index holds, and of one with a foreign key to
	// a third table; ALTER TABLE ADD COLUMN after it, mostly with the name of a column that was dropped and with
	// another type and default; and beside them every kind of statement on the columns that are left, in the same
	// transaction and in others. What s4ql refuses is followed by statements that it runs.
	DropColumns = &Profile{Name: "alterdrop", slot: 57, Weights: weights(1, 8, 10, 1, 5, 4, 1, 1), Indexes: 1, Transactions: 2, Parameters: 1, DropColumns: true}
	// InsertErrors writes inserts whose text has none, one, or several of the errors that SQLite finds before it runs
	// an insert: rows of other numbers of values, a table or a column of the list that is not there, a name in VALUES,
	// another number of values than columns, a wrong conflict target, and a wrong name in DO UPDATE and in RETURNING.
	// A value is often a CAST, alone or in an expression, since one that stands alone decides whether an error comes
	// from [stmt.RowsError] or from [stmt.NamesError]. Each INSERT OR and REPLACE beside an ON CONFLICT, which s4ql
	// refuses, is followed by an insert that it runs.
	InsertErrors = &Profile{Name: "inserterrors", slot: 59, Weights: weights(1, 18, 2, 1, 0, 3, 0, 0), Transactions: 4, Parameters: 1, InsertErrors: true}
	// Snapshots writes every statement on tables that hold together every form of a schema and every kind of
	// value: keys of several columns, constraints of uniqueness before and after the key, indexes whose order
	// is not that of their names, defaults that are constants and that are computed, columns that are added to
	// tables with rows, foreign keys on a column and after the columns, tables without rows, a table with many,
	// and drops of all these.
	Snapshots = &Profile{Name: "snapshots", slot: 62, Weights: weights(2, 12, 8, 1, 4, 4, 2, 1), Indexes: 1, Transactions: 3, Parameters: 1, Snapshots: true}
	// UniqueOrder writes statements whose order must tie no two rows, on a table with unique constraints and unique
	// indexes of columns that take NULL and of others, and on its joins with another and with itself: selects, scalar
	// subqueries and subqueries of IN, also of an update and a delete, common table expressions and subqueries in FROM
	// that show some of the columns, row_number() over (...), SELECT DISTINCT, and the arms of a UNION, each with an
	// order that has a whole unique set, a part of one, the key, or neither, beside other columns; with the unique
	// indexes dropped, made again, and made without UNIQUE; and with the orders that s4ql refuses, each followed by a
	// statement that it runs.
	UniqueOrder = &Profile{Name: "uniqueorder", slot: 43, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, UniqueOrders: true}
	// InLookups writes selects, joins, updates, and deletes with an IN of a list in WHERE, on the tables of
	// Keys: on a column of the key or of an index, with = before it and with = or a range after it, beside
	// another IN, NOT IN, and other conditions; of one value and of many, in any order, twice, NULL, and that
	// no row has, as literals, arguments, and constants that are computed; in every order, with LIMIT, groups,
	// DISTINCT, and errors; and updates that move a row to another value of the list.
	InLookups = &Profile{Name: "inlookup", slot: 53, Weights: weights(1, 4, 16, 0, 6, 2, 0, 0), Transactions: 4, Parameters: 1, Lookups: true}
	// AlterRename writes ALTER TABLE RENAME COLUMN and RENAME TO on three tables whose foreign keys reference
	// each other and themselves: of columns in every role, in the key, in a unique constraint and a unique
	// index, in an index, with a default, and in a foreign key of the table and of another; to names of their
	// own, to another case, to the name that they have, to one that is taken, and back; exchanges of the names
	// of two columns and of two tables; and a new table under the name that another had. Beside them stands
	// every kind of statement, which reads and writes by the new names and by the old, and other changes of
	// the schema. It has more transactions than most profiles.
	AlterRename = &Profile{Name: "alterrename", slot: 56, Weights: weights(2, 8, 13, 1, 5, 4, 1, 1), Indexes: 1, Transactions: 2, Parameters: 1, Renames: true}
	// KeyUpdates writes every statement on tables like those of ForeignKeys, most of whose foreign keys say ON UPDATE
	// CASCADE: updates and upserts that change values which rows reference, of one row and of several, to values that
	// meet others, to NULL, and to the same; cascades into the primary key of a child and its unique sets, along
	// chains of rows and of tables, into the table itself, and in a circle; and the forms of ON UPDATE that s4ql
	// refuses, each followed by a statement that it runs.
	KeyUpdates = &Profile{Name: "fkupdate", slot: 55, Weights: weights(2, 6, 8, 1, 18, 3, 1, 1), Indexes: 1, Transactions: 3, Parameters: 1, KeyUpdates: true}
	// Forward writes selects whose answer depends on the order of the rows that they read, of two tables of its
	// own: aggregates, alone, by group, with HAVING, and with ORDER BY of an aggregate, over bodies that are
	// streamed, which are a DISTINCT, a UNION, a UNION ALL, groups, a window function, a LIMIT, a join, and
	// one of these in another; a DISTINCT, a UNION, and a row_number() of values that are 0.0 and -0.0; a
	// LIMIT that leaves out rows whose values fail; and aggregates over joins and in correlated subqueries.
	// Its reals add up to another sum in another order, by the last bits or by an infinity, and its integers
	// overflow in one order alone.
	Forward = &Profile{Name: "forward", slot: 51, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Forward: true}
	// Nested writes the statements whose names SQLite looks up in several places: IN and NOT IN of a subquery over a
	// join, of a select, an update, and a delete, with a name in each clause of the subquery that both its tables
	// have, one, only the statement around, or none; names after a missing one in a test for NULL; GROUP BY with ORDER
	// BY in a subquery used as a value, also without a table around it; values that no row computes in RETURNING;
	// DISTINCT over two tables with one alias, and of one expression in two spellings; and the forms of these that
	// s4ql refuses, each followed by a statement that it runs where one has the same rows. SQLite judges each of its
	// statements itself, and no model does. Its tables are those of Joins and one more.
	Nested = &Profile{Name: "nested", slot: 60, Weights: weights(1, 4, 14, 0, 4, 2, 0, 0), Transactions: 4, Parameters: 1, Nested: true}
	// BodyAnswers writes selects with a window function over a CTE or a subquery in FROM whose columns fail for
	// some rows of one table: a column inside an expression that does not read it for the row that fails, alone in
	// the list, in the ORDER BY alone, or not named; for each row, or for the row that stands for a group; under a
	// WHERE, a HAVING, and a LIMIT that leave the row out; and the same without a window function. It also writes
	// two aggregates of randomblob over the columns of a body, which SQLite computes once where the two have one
	// value and writes the body into the select, and twice elsewhere.
	BodyAnswers = &Profile{Name: "bodyanswers", slot: 63, Weights: weights(2, 4, 20, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, BodyAnswers: true}
	// UnionOrder writes selects over the rows of a compound that has a UNION ALL after a UNION, which SQLite sorts in a
	// body, and over those of a join with a UNION ALL, which SQLite writes once for each arm: the order shows in the sign
	// of the zero of a DISTINCT, a group, a MIN, or a MAX, and in a sum of integers that overflows. It also groups by a
	// long text with several names, whose record is over the length limit after other groups. The tables of the compounds
	// have no index, and a check judges each statement by its text.
	UnionOrder = &Profile{Name: "unionorder", slot: 65, Weights: weights(2, 2, 24, 0, 2, 1, 0, 0), Transactions: 4, UnionOrders: true}
	// InsertOrder writes inserts with ON CONFLICT of the rows of a select, in which the order decides which of two rows that
	// meet stays: of a UNION, which SQLite gives ascending, of a UNION ALL, of a table with an ORDER BY, and of selects that
	// decide nothing, which s4ql refuses; and selects over a body with a row_number, a DISTINCT, or a GROUP BY, whose order
	// shows in the sign of a zero and in a sum. A check judges each statement by its text.
	InsertOrder = &Profile{Name: "insertorder", slot: 66, Weights: weights(2, 14, 10, 0, 2, 1, 0, 0), Transactions: 4, InsertOrders: true}
	// LimitText writes statements with a LIMIT, or a row_number, over rows that can tie by the columns of the order alone: a
	// condition pins a column of a key or of a unique set of which the order has the rest, by a literal, a parameter, an
	// expression, a subquery, or a column of the statement around it, in WHERE or in ON; or the list shows only what the
	// order and the pins decide. They are selects, joins, and left joins, scalar subqueries, those of IN, correlated ones,
	// and EXISTS, also of an update and a delete, bodies, window functions, and DISTINCT, over tables with sets that take
	// NULL and with zeros of both signs in a REAL. Of each form it writes those that can tie too, with an OR, IN, IS NULL, a
	// range, another column, the ON of a left join, a term too few, or a column too many, which s4ql refuses.
	LimitText = &Profile{Name: "limittext", slot: 67, Weights: weights(1, 4, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, LimitTexts: true}
	// BodyChain writes selects over chains of mostly two to five bodies, and inserts of them: a body reads the rows of one with an ORDER BY and
	// a LIMIT, a DISTINCT, groups, a window function, an arm of a compound, or a join, in the order in which SQLite gives them, which
	// shows in the sign of a zero and in a sum. The text of each says what it must give.
	BodyChain = &Profile{Name: "bodychains", slot: 68, Weights: weights(2, 5, 20, 0, 2, 1, 0, 0), Transactions: 4, BodyChains: true}
	// OrderedSums writes selects with a sum, an avg, or a total in each place that has one, and inserts of them: over a table, a join,
	// and a body, in a subquery, beside a window function, in HAVING, and in ORDER BY. Most have an ORDER BY in the call that makes the
	// order of the rows total, and the others are refused if they can add a real. Most orders of the reals give another sum. A check
	// judges each statement by its text.
	OrderedSums = &Profile{Name: "orderedsums", slot: 69, Weights: weights(2, 5, 20, 0, 2, 1, 0, 0), Transactions: 4, OrderedSums: true}
	// RowOrder writes selects of each form whose rows come in one order for each reason of s4ql's rule, and beside each the select that
	// lacks a part of the reason, which s4ql refuses: over a table, a join, groups, a DISTINCT, a compound, and a body, with a LIMIT and
	// without, and in a random order. The rows tie wherever the reason is not there. A check judges each statement by its text.
	RowOrder = &Profile{Name: "roworder", slot: 70, Weights: weights(2, 5, 20, 0, 2, 1, 0, 0), Transactions: 4, RowOrders: true}
	// Accesses writes statements on the tables of InLookups that the rules of access read in a way of their own: a min or a max
	// of a column of a key after = on those before it, with and without other conditions, in a subquery, and beside what
	// keeps it from that; an OR of ranges of one key, which overlap, are empty, or hold NULL, in every order and in writes;
	// and columns that an index has, or lacks one of, in every place of a statement.
	Accesses = &Profile{Name: "access", slot: 71, Weights: weights(1, 4, 16, 0, 6, 2, 0, 0), Transactions: 4, Parameters: 1, Accesses: true}
	// Crossed writes the operators that fail, in arithmetic, a long text, a LIKE, a CASE, and an IN of a list,
	// beside conditions that are true, false, and NULL, in and out of an OR and of a subquery, over the row around
	// it and not, in the WHERE of a select of one table, of a join and its ON, of a body, of DISTINCT, of a window,
	// of groups and an aggregate, and of an update and a delete; and, one time in fourteen, beside a comparison
	// that the exact types refuse. No profile of one form crosses it with those of the others, and where no
	// model holds a statement a check judges it by its text. Its tables have columns of every type.
	Crossed = &Profile{Name: "crossed", slot: 50, Weights: weights(1, 3, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Crosses: true}
	// Ordered writes statements whose rows come in an order that s4ql promises, over several rows: an insert, an
	// upsert, an update, and a delete with RETURNING, under an OR, a LIKE, an IN of a subquery, a correlated
	// subquery, and a value; selects that fail at a later row; groups whose result column fails for a later group,
	// with and without an ORDER BY and a LIMIT; and joins and correlated subqueries over columns of REAL and BLOB.
	Ordered = &Profile{Name: "ordered", slot: 58, Weights: weights(1, 3, 16, 0, 2, 1, 0, 0), Transactions: 4, Parameters: 1, Orders: true}
)

// OfJoins reports whether every query of the profile is a join: of [Joins] and [Joins3].
func (p *Profile) OfJoins() bool { return p.Joins || p.Chains }

// DrawsJoins reports whether p draws joins that [JoinModel] judges against SQLite.
func (p *Profile) DrawsJoins() bool {
	return p.OfJoins() || p.Ors || p.Likes || p.Conditional || p.KeyColumns || p.Uniques || p.Sets || p.Correlated || p.OfForeignKeys() || p.Renames || p.TextFns || p.UniqueOrders || p.LimitTexts || p.Lookups || p.Accesses
}

// HasForeignKeys reports whether p draws tables with foreign keys, whose writes need SQLite to enforce them:
// those of [Profile.OfForeignKeys], [Snapshots], [AlterRename], and [BodyChain].
func (p *Profile) HasForeignKeys() bool {
	return p.OfForeignKeys() || p.Snapshots || p.Renames || p.BodyChains
}

// OfForeignKeys reports whether the calls of the profile come from [foreignSequence]: of [ForeignKeys] and
// [KeyUpdates].
func (p *Profile) OfForeignKeys() bool { return p.ForeignKeys || p.KeyUpdates }

// RefusalKind is the start of the kinds of what the refusals of p reach, as
// [Call.JudgeRefusal] counts them.
func (p *Profile) RefusalKind() string {
	switch {
	case p.Conditional:
		return "case: "
	case p.KeyColumns:
		return "keys: "
	case p.TextFns:
		return "functions: "
	case p.JSON:
		return "json: "
	case p.Uniques:
		return "unique: "
	case p.Params:
		return "params: "
	case p.ForeignKeys:
		return "foreign keys: "
	case p.Schema:
		return "schema: "
	case p.UniqueOrders:
		return "uniqueorder: "
	case p.LimitTexts:
		return "limittext: "
	case p.Lookups:
		return "inlookup: "
	case p.Accesses:
		return "access: "
	case p.Renames:
		return "renames: "
	case p.KeyUpdates:
		return "key updates: "
	case p.BodyAnswers:
		return "answers: "
	}
	return "joins: "
}

// JudgedByText reports whether no model holds the statements of p, so that a check judges each by its text.
func (p *Profile) JudgedByText() bool {
	return p.Crosses || p.UnionOrders || p.InsertOrders || p.BodyChains || p.OrderedSums || p.RowOrders
}

// TextForm names the form of the statement s that a check of p judges by its text, or is "" for one that it does not.
func (p *Profile) TextForm(s stmt.Statement) string {
	switch {
	case p.Crosses:
		return CrossedForm(s)
	case p.UnionOrders:
		return OrderForm(s)
	case p.InsertOrders:
		return InsertOrderForm(s)
	case p.BodyChains:
		return BodyChainForm(s)
	case p.OrderedSums:
		return OrderedSumForm(s)
	case p.RowOrders:
		return RowOrderForm(s)
	}
	return ""
}

// KeyKind is the start of the kinds of what the foreign keys of p reach.
func (p *Profile) KeyKind() string {
	switch {
	case p.DropColumns:
		return "alterdrop: "
	case p.Renames, p.KeyUpdates:
		return p.RefusalKind()
	}
	return p.KeyExcuseKind()
}

// KeyRefusalKind is the start of the kinds of the statements of p that the rules of foreign keys refuse.
func (p *Profile) KeyRefusalKind() string {
	if p.DropColumns {
		return p.KeyKind()
	}
	return p.KeyExcuseKind()
}

// KeyExcuseKind is the start of the kinds of where SQLite's answer to a statement of p on tables with foreign keys
// is not the one to compare with.
func (p *Profile) KeyExcuseKind() string {
	if p.KeyUpdates {
		return p.RefusalKind()
	}
	return ForeignKeys.RefusalKind()
}

// FormsOf gives what counts the forms of expressions that the profile whose [Profile.RefusalKind] is kind
// weighs, each in the place that it stands in, [CountChoices], [CountFunctions], or [CountJSON], or nil for another profile.
func FormsOf(kind string) func(s stmt.Statement, at int, count func(kind string)) {
	switch kind {
	case Conditional.RefusalKind():
		return CountChoices
	case TextFns.RefusalKind():
		return CountFunctions
	case JSON.RefusalKind():
		return CountJSON
	}
	return nil
}

// allFaults are the areas whose statements have faults, for [Profile.Faults].
var allFaults = []string{areaTables, areaInserts, areaSelects, areaChanges, areaIndexes, areaOrder, areaReturning, areaSubquery, areaArithmetic, areaSeveral, areaTextFunctions, areaUpserts, areaSelectList, areaRandom, areaAggregates, areaRows}

// Profiles, in the order of their slots: each at the slot of its place in the list, or at the later one
// that it names, which leaves the slots before it to profiles to come:
// slots 38, 44, 45, 52, 54, and 61 are reserved. A profile is added at the end or at a slot that none has, and none is taken out or moved, since the seeds
// of each profile are those of its slot: see [Profile.Seed].
var Profiles = func() []*Profile {
	ps := []*Profile{Mixed, Tables, Where, Changes, Indexes, Exists, Defaults, ValueFirst, Transactions, Arguments, Order, Returning, Subquery, Arithmetic, Several, TextFunctions, Upserts, SelectList, Computed, Aggregates, Joins, Distinct, Time, Inserts, Or, Joins3, Conditional, CountDistinct, CTE, ValuesExprs, ReturningExprs, Like, InSubquery, Keys, TextFns, Windows, AddColumns, Unique, CorrelatedSubqueries, Union, ForeignKeys, BodyJoins, UniqueOrder, Params, InsertSelect, Schema, JSON, Crossed, Forward, InLookups, KeyUpdates, AlterRename, DropColumns, Ordered, InsertErrors, Nested, Snapshots, BodyAnswers, UnionOrder, InsertOrder, LimitText, BodyChain, OrderedSums, RowOrder, Accesses}
	next := uint64(0)
	for _, p := range ps {
		if p.slot == 0 {
			p.slot = next
		}
		if p.slot < next || p.slot >= 3*Slots {
			panic("stmttest: the slot of the profile " + p.Name)
		}
		next = p.slot + 1
	}
	return ps
}()

// ProfilesVariable is the environment variable that limits a generated test to some profiles, by their
// names joined by commas: S4QL_PROFILES=json,windows. See [Chosen].
const ProfilesVariable = "S4QL_PROFILES"

// ProfilesNamed gives the profiles that names lists, joined by commas, or every profile for "". A name that no
// profile has is an error, so that a typo cannot leave a profile out.
func ProfilesNamed(names string) ([]*Profile, error) {
	if names == "" {
		return Profiles, nil
	}
	var ps []*Profile
	for name := range strings.SplitSeq(names, ",") {
		i := slices.IndexFunc(Profiles, func(p *Profile) bool { return p.Name == name })
		if i == -1 {
			return nil, fmt.Errorf("no profile has the name %q", name)
		}
		ps = append(ps, Profiles[i])
	}
	return ps, nil
}

// Chosen gives those of the profiles that [ProfilesVariable] names, or all if it is not set. It fails
// t for a name that no profile has, and if none is left, so that the test cannot run nothing.
func Chosen(t testing.TB, ps []*Profile) []*Profile {
	t.Helper()
	named, err := ProfilesNamed(os.Getenv(ProfilesVariable))
	if err != nil {
		t.Fatalf("%v: %v", ProfilesVariable, err)
	}
	var chosen []*Profile
	for _, p := range ps {
		if slices.Contains(named, p) {
			chosen = append(chosen, p)
		}
	}
	if len(chosen) == 0 {
		t.Fatalf("%v is %q, and none of these profiles is in this run", ProfilesVariable, os.Getenv(ProfilesVariable))
	}
	return chosen
}

// weights of the kinds of statement of a [Profile]: create table, insert, select, drop table,
// update, delete, create index, and drop index.
func weights(createTable, insert, selects, dropTable, update, del, createIndex, dropIndex int) [KindDropIndex + 1]int {
	return [KindDropIndex + 1]int{KindCreateTable: createTable, KindInsert: insert, KindSelect: selects, KindDropTable: dropTable,
		KindUpdate: update, KindDelete: del, KindCreateIndex: createIndex, KindDropIndex: dropIndex}
}

// ProfileOf the seed: the profile at the slot of the seed, which is the seed modulo [Slots], and Slots
// more for a seed of the later slots, or twice that, and [Mixed] for a slot that no profile has yet.
func ProfileOf(seed uint64) *Profile {
	slot := seed % Slots
	if seed >= laterSeeds && seed < laterSeeds+2<<40 {
		slot += Slots * (1 + (seed-laterSeeds)>>40)
	}
	for _, p := range Profiles {
		if p.slot == slot {
			return p
		}
	}
	return Mixed
}

// Seed number k, from 0, of the profile: the seeds of a profile are those of its slot, so a test
// that runs the first seeds of each profile runs the same seeds of each when a profile is added.
func (p *Profile) Seed(k uint64) uint64 {
	if p.slot >= Slots {
		return laterSeeds + (p.slot/Slots-1)<<40 + k*Slots + p.slot%Slots
	}
	return k*Slots + p.slot
}

// The areas of the generator of a [Sequence]. Each draws its random numbers from a stream of its
// own, which is seeded from the seed of the sequence, the name of the area, and what the numbers are
// for: the number of the statement in the sequence, or the name of the table whose shape they draw.
// So a draw more or less in one area, or in one statement, moves no number of another area or of
// another statement.
const (
	// areaNames draws the names of the tables and the columns of the sequence, and their spellings.
	areaNames = "names"
	// areaPlan draws which statement comes next, and the name of its table or its index.
	areaPlan = "plan"
	// areaTables draws the shape of a table, and the columns of a create table that differ from it.
	areaTables = "tables"
	// areaInserts draws the list and the values of an insert, and its faults.
	areaInserts = "inserts"
	// areaSelects draws the select list and the WHERE of a select.
	areaSelects = "selects"
	// areaChanges draws the assignments of an update, and the WHERE of an update and a delete.
	areaChanges = "changes"
	// areaIndexes draws the names of the indexes, the columns of a create index, and the WHERE that
	// an index serves, of a select, an update, and a delete.
	areaIndexes = "indexes"
	// areaExists draws whether a create or a drop says IF NOT EXISTS or IF EXISTS.
	areaExists = "exists"
	// areaDefaults draws the defaults of a shape, those of a create table that differ from it, and
	// whether an insert leaves out a column with a default.
	areaDefaults = "defaults"
	// areaValueFirst draws whether a comparison has its value on the left.
	areaValueFirst = "valuefirst"
	// areaArguments draws whether a value is a parameter, and the arguments around those of a call.
	areaArguments = "arguments"
	// areaOrder draws the ORDER BY and the LIMIT of a select, and an argument of the LIMIT that s4ql
	// refuses.
	areaOrder = "order"
	// areaReturning draws whether an insert, an update, or a delete has a RETURNING, and its columns.
	areaReturning = "returning"
	// areaSubquery draws whether a select, an update, or a delete has a scalar subquery, and its
	// select.
	areaSubquery = "subquery"
	// areaArithmetic draws whether a comparison of a WHERE or an assignment of SET has arithmetic, its
	// expressions, and the texts of [ArithmeticRefused].
	areaArithmetic = "arithmetic"
	// areaSeveral draws whether a call is a text of several statements, how many, which, and what
	// stands before, between, and after them.
	areaSeveral = "several"
	// areaTextFunctions draws whether a comparison of a WHERE or an assignment of SET has text of ||,
	// lower, and hex, its expressions, a text that runs again, and the texts of [TextRefused].
	areaTextFunctions = "textfunctions"
	// areaUpserts draws whether an insert is an upsert, the key of its row, and its ON CONFLICT clause.
	areaUpserts = "upserts"
	// areaSelectList draws the select list of a select, its ORDER BY of an alias, the conditions of
	// EXISTS, and the texts of [SelectListRefused].
	areaSelectList = "selectlist"
	// areaRandom draws whether a comparison of a WHERE or an assignment of SET calls randomblob, its
	// expressions, and the texts of [RandomRefused].
	areaRandom = "random"
	// areaAggregates draws aggregate select lists of count(*), EXISTS and misused aggregates in their
	// WHERE, and the texts of [AggregateRefused].
	areaAggregates = "aggregates"
	// areaJoins draws the calls of [joinSequence].
	areaJoins = "joins"
	// areaDistinct draws the calls of [distinctSequence].
	areaDistinct = "distinct"
	// areaCountDistinct draws the calls of [countDistinctSequence].
	areaCountDistinct = "countdistinct"
	// areaTime draws the calls of [timeSequence].
	areaTime = "time"
	// areaRows draws the rows after the first of an insert, and the texts of [InsertRefused].
	areaRows = "rows"
	// areaOrs draws the tables and the calls of [orSequence].
	areaOrs = "ors"
	// areaChains draws the calls of [joinSequence] of three tables or more.
	areaChains = "chains"
	// areaConditional draws the calls of [conditionalSequence].
	areaConditional = "conditional"
	// areaKeys draws the tables and the calls of [keySequence].
	areaKeys = "keys"
	// areaCTE draws the calls of [cteSequence].
	areaCTE = "cte"
	// areaUnion draws the tables and the calls of [unionSequence].
	areaUnion = "union"
	// areaBodyJoins draws the tables and the calls of [bodyJoinSequence].
	areaBodyJoins = "bodyjoins"
	// areaSets draws the tables and the calls of [setSequence].
	areaSets = "sets"
	// areaCrossed draws the tables and the calls of [crossedSequence].
	areaCrossed = "crossed"
	// areaOrdered draws the tables and the calls of [orderedSequence].
	areaOrdered = "ordered"
	// areaCorrelated draws the tables and the calls of [correlatedSequence].
	areaCorrelated = "correlated"
	// areaLookups draws the tables of [newLookupSequence].
	areaLookups = "lookups"
	// areaAccesses draws the tables of [newAccessSequence].
	areaAccesses = "accesses"
	// areaInsertSelect draws the tables and the calls of [selectedSequence].
	areaInsertSelect = "insertselect"
	// areaUniques draws the tables and the calls of [uniqueSequence].
	areaUniques = "uniques"
	// areaForeignKeys draws the tables and the calls of [foreignSequence].
	areaForeignKeys = "foreignkeys"
	// areaSnapshots draws the tables and the calls of [snapshotSequence].
	areaSnapshots = "snapshots"
	// areaKeyUpdates draws them for [KeyUpdates].
	areaKeyUpdates = "keyupdates"
	// areaNested draws the tables and the calls of [nestedSequence].
	areaNested = "nested"
	// areaReturningExprs draws the tables and the calls of [returningSequence].
	areaReturningExprs = "returningexprs"
	// areaParams draws the tables and the calls of [paramSequence].
	areaParams = "params"
	// areaValuesExprs draws the tables and the calls of [valuesSequence].
	areaValuesExprs = "valuesexprs"
	// areaInsertErrors draws the tables and the calls of [insertErrorSequence].
	areaInsertErrors = "inserterrors"
	// areaLikes draws the tables and the calls of [likeSequence].
	areaLikes = "likes"
	// areaTextFns draws the calls of [textFnsSequence].
	areaTextFns = "textfns"
	// areaJSON draws the calls of [jsonSequence].
	areaJSON = "json"
	// areaUnionOrders draws the tables and the calls of [orderSequence].
	areaUnionOrders = "unionorders"
	// areaInsertOrders draws the tables and the calls of [insertOrderSequence].
	areaInsertOrders = "insertorders"
	// areaBodyChains draws the tables and the calls of [bodyChainSequence].
	areaBodyChains = "bodychains"
	// areaOrderedSums draws the tables and the calls of [orderedSumSequence].
	areaOrderedSums = "orderedsums"
	// areaRowOrders draws the tables and the calls of [rowOrderSequence].
	areaRowOrders = "roworders"
	// areaBodyAnswers draws the table and the calls of [answerSequence].
	areaBodyAnswers = "bodyanswers"
	// areaAddColumns draws the tables and the calls of [addSequence].
	areaAddColumns = "addcolumn"
	// areaSchema draws the tables and the calls of [schemaSequence].
	areaSchema = "schema"
	// areaDropColumns draws the tables and the calls of [dropSequence].
	areaDropColumns = "alterdrop"
	// areaRenames draws the tables and the calls of [renameSequence].
	areaRenames = "alterrename"
	// areaWindows draws the tables and the calls of [windowSequence].
	areaWindows = "windows"
	// areaUniqueOrders draws the tables and the calls of [uniqueOrderSequence].
	areaUniqueOrders = "uniqueorders"
	// areaLimitTexts draws the tables and the calls of [limitTextSequence].
	areaLimitTexts = "limittexts"
	// areaForward draws the tables and the calls of [forwardSequence].
	areaForward = "forward"
	// areaOthers draws the texts of [Others].
	areaOthers = "others"
	// areaText draws how a statement is written: its gaps, the case of its keywords, the spelling of
	// its literals and operators, and its semicolons.
	areaText = "text"
)

// on reports whether the area is on in the profile: whether a sequence of the profile may draw
// from the streams of the area.
func (p *Profile) on(area string) bool {
	changes := p.Weights[KindUpdate]+p.Weights[KindDelete] > 0
	switch area {
	case areaSelects:
		return p.Weights[KindSelect] > 0
	case areaChanges:
		return changes
	case areaIndexes:
		return p.Indexes > 0 || p.Weights[KindCreateIndex] > 0
	case areaExists:
		return p.Exists > 0
	case areaDefaults:
		return p.Defaults > 0
	case areaValueFirst:
		return p.ValueFirst > 0
	case areaArguments:
		return p.Parameters > 0 || p.Around != [2]int{}
	case areaOthers:
		return p.Others > 0
	case areaOrder:
		return p.Order > 0 || p.Limit > 0
	case areaReturning:
		return p.Returning > 0
	case areaSubquery:
		return p.Subquery > 0
	case areaArithmetic:
		return p.Arithmetic > 0
	case areaSeveral:
		return p.Several > 0
	case areaTextFunctions:
		return p.TextFunctions > 0
	case areaUpserts:
		return p.Upserts > 0
	case areaSelectList:
		return p.SelectList > 0
	case areaRandom:
		return p.Random > 0
	case areaAggregates:
		return p.Aggregates > 0
	case areaJoins:
		return p.Joins
	case areaDistinct:
		return p.Distinct
	case areaCountDistinct:
		return p.CountDistinct
	case areaCTE:
		return p.CTE
	case areaUnion:
		return p.Union
	case areaBodyJoins:
		return p.BodyJoins
	case areaTime:
		return p.Time
	case areaRows:
		return p.Rows > 0
	case areaOrs:
		return p.Ors
	case areaChains:
		return p.Chains
	case areaConditional:
		return p.Conditional
	case areaKeys:
		return p.KeyColumns
	case areaSets:
		return p.Sets
	case areaCorrelated:
		return p.Correlated
	case areaLookups:
		return p.Lookups
	case areaAccesses:
		return p.Accesses
	case areaInsertSelect:
		return p.InsertSelects
	case areaCrossed:
		return p.Crosses
	case areaOrdered:
		return p.Orders
	case areaUniques:
		return p.Uniques
	case areaForeignKeys:
		return p.ForeignKeys
	case areaSnapshots:
		return p.Snapshots
	case areaKeyUpdates:
		return p.KeyUpdates
	case areaNested:
		return p.Nested
	case areaReturningExprs:
		return p.ReturningExprs
	case areaParams:
		return p.Params
	case areaValuesExprs:
		return p.ValuesExprs
	case areaInsertErrors:
		return p.InsertErrors
	case areaLikes:
		return p.Likes
	case areaTextFns:
		return p.TextFns
	case areaJSON:
		return p.JSON
	case areaUnionOrders:
		return p.UnionOrders
	case areaInsertOrders:
		return p.InsertOrders
	case areaBodyChains:
		return p.BodyChains
	case areaOrderedSums:
		return p.OrderedSums
	case areaRowOrders:
		return p.RowOrders
	case areaBodyAnswers:
		return p.BodyAnswers
	case areaAddColumns:
		return p.AddColumns
	case areaDropColumns:
		return p.DropColumns
	case areaRenames:
		return p.Renames
	case areaWindows:
		return p.Windows
	case areaSchema:
		return p.Schema
	case areaUniqueOrders:
		return p.UniqueOrders
	case areaLimitTexts:
		return p.LimitTexts
	case areaForward:
		return p.Forward
	}
	return true
}

// mix the bits of x, as SplitMix64 does, so that seeds that differ in a bit give streams that have
// nothing in common.
func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

// keyOf the name of an area and what its numbers are for, such as the name of a table.
func keyOf(area, what string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(area))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(what))
	return h.Sum64()
}

// pcg is a generator of random numbers whose numbers are a function of its two seeds alone: the
// PCG of math/rand/v2, with the numbers below a bound as its Rand draws them on a machine of 64
// bits, written out here so that a stream draws nothing from the machine and gives the same numbers
// wherever it runs.
type pcg struct {
	hi, lo uint64
}

func (p *pcg) Uint64() uint64 {
	// The state times a multiplier of 128 bits, plus an increment.
	hi, lo := bits.Mul64(p.lo, 4865540595714422341)
	hi += p.hi*4865540595714422341 + p.lo*2549297995355413924
	lo, carry := bits.Add64(lo, 1442695040888963407, 0)
	hi, _ = bits.Add64(hi, 6364136223846793005, carry)
	p.hi, p.lo = hi, lo
	// The output, by two xorshifts and two multiplications.
	hi ^= hi >> 32
	hi *= 0xda942042e4dd58b5
	hi ^= hi >> 48
	hi *= lo | 1
	return hi
}

// IntN is a number in [0, n), each as likely as another. It panics if n is not above 0.
func (p *pcg) IntN(n int) int {
	if n <= 0 {
		panic("stmttest: a number below a bound that is not above 0")
	}
	bound := uint64(n)
	if bound&(bound-1) == 0 {
		return int(p.Uint64() & (bound - 1))
	}
	// The high half of a number times the bound, drawn again where the low half is among the few
	// values that would make some numbers more likely than others.
	hi, lo := bits.Mul64(p.Uint64(), bound)
	if lo < bound {
		for threshold := -bound % bound; lo < threshold; {
			hi, lo = bits.Mul64(p.Uint64(), bound)
		}
	}
	return int(hi)
}

// newStream of the seed for the area and what its numbers are for: the same numbers for the same
// three, whatever else a sequence draws.
func newStream(seed uint64, area, what string) *pcg {
	return &pcg{hi: mix(seed), lo: mix(keyOf(area, what))}
}

// stepStream is the stream of an area that starts anew at each statement of a sequence: its
// numbers for the statement number step are those of the seed, the area, and step, whatever the
// statements before drew.
type stepStream struct {
	seed, key uint64
	// step is the number of the statement of the sequence, and at one more than the step that the
	// generator is seeded for, or 0 before the first number.
	step *uint64
	at   uint64
	pcg  pcg
}

func newStepStream(seed uint64, area string, step *uint64) *stepStream {
	return &stepStream{seed: mix(seed), key: keyOf(area, "statement"), step: step}
}

// sync seeds the stream for the statement of now, if it is another than that of the last number.
func (s *stepStream) sync() {
	if s.at != *s.step+1 {
		s.at = *s.step + 1
		s.pcg = pcg{hi: s.seed, lo: mix(s.key ^ mix(*s.step))}
	}
}

func (s *stepStream) IntN(n int) int {
	s.sync()
	return s.pcg.IntN(n)
}

func (s *stepStream) Uint64() uint64 {
	s.sync()
	return s.pcg.Uint64()
}

// offStream is the stream of an area that is off in the profile of a sequence: a draw from it
// panics, since such an area draws nothing.
type offStream struct {
	area, profile string
}

func (s offStream) IntN(int) int {
	panic("stmttest: a sequence of the profile " + s.profile + " draws from the area " + s.area + ", which the profile has off")
}

func (s offStream) Uint64() uint64 {
	panic("stmttest: a sequence of the profile " + s.profile + " draws from the area " + s.area + ", which the profile has off")
}
