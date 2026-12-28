package engine

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// Plan of a statement: what to do, as plain data, which [Format] prints. A plan holds the names as
// the statement writes them, and nothing of the catalogue: the operators look the names up in the
// transaction that runs the plan, which is where SQLite's errors about names come from.
//
// A plan is a [*CreateTable], a [*DropTable], a [*CreateIndex], a [*DropIndex], an [*AddColumn], a [*RenameColumn], a [*RenameTable],
// an [*Insert], an [*Update], a [*Delete], or a [*Query]. An insert, an update, a delete, and a query read their
// rows from a tree of [Node]s.
type Plan interface {
	plan()
}

// Node of a plan that gives rows: a [*Scan], a [*Filter], an [*Aggregate], an [*Order], a [*Limit],
// a [*Values], or a [*Project].
type Node interface {
	node()
}

// Expr is an expression that gives a value: an [*Integer], a [*Real], a [*Text], a [*Blob], a
// [*Null], a [*Parameter], as the value of a condition, a [*Subquery], as the value of a condition
// or of a result column, an [*Exists], or, as the value of an assignment, of a condition, or of a
// result column, an [*Arithmetic].
type Expr interface {
	expr()
}

// CreateTable creates a table, which no table of its name may exist for, or, if IfNotExists, does
// nothing where a table of its name exists.
type CreateTable struct {
	Table       stmt.Name
	IfNotExists bool
	Columns     []ColumnDef
	// PrimaryKey holds the positions in Columns of the columns of the primary key, in key order, without
	// those of Key that Columns does not have. Key holds the names of the table constraint PRIMARY KEY,
	// or nil where a column says PRIMARY KEY itself.
	PrimaryKey []int
	Key        []stmt.Name
	// Unique holds the constraints of uniqueness, in the order of the text.
	Unique []stmt.Unique
	// ForeignKeys holds the foreign keys of the columns and of the table, in the order of the text.
	ForeignKeys []stmt.ForeignKey
	// SQL is the text that SQLite keeps for the table, as [stmt.CreateTable] gives it, which
	// decides whether SQLite refuses the statement as too big. [Format] does not print it.
	SQL string
}

// ColumnDef is a column of a [CreateTable]. A column is NOT NULL unless it is Nullable, which a
// column of the primary key never is. Default is the literal of its DEFAULT, a [*Null] for DEFAULT
// NULL, an [*Arithmetic] for a DEFAULT that is an expression, which has no column and no parameter,
// or nil if it says none. NotConstant reports whether its DEFAULT is one that SQLite refuses as not
// constant, as [stmt.Default.NotConstant] says, which has no Default, and DefaultStart is where that one
// starts in the text.
type ColumnDef struct {
	Name        stmt.Name
	Type        s4qlpb.Type
	Nullable    bool
	Default     Expr
	NotConstant bool

	DefaultStart int
}

// DropTable drops a table, which must exist, or, if IfExists, does nothing where no table of its
// name exists.
type DropTable struct {
	Table    stmt.Name
	IfExists bool
}

// CreateIndex creates an index on columns of a table, which must exist, and if Unique one that no two
// rows of the table have the same values in, which the rows that it has must hold to already. No
// table and no index of its name may exist, but, if IfNotExists, it does nothing where an index of
// its name exists.
type CreateIndex struct {
	Unique      bool
	Index       stmt.Name
	IfNotExists bool
	Table       stmt.Name
	// Columns of the index, in the order of the index.
	Columns []stmt.IndexColumn
	// SQL is the text that SQLite keeps for the index, as [stmt.CreateIndex] gives it, which decides
	// whether SQLite refuses the statement as too big. [Format] does not print it.
	SQL string
}

// DropIndex drops an index, which must exist, or, if IfExists, does nothing where no index of its
// name exists.
type DropIndex struct {
	Index    stmt.Name
	IfExists bool
}

// AddColumn adds a column to a table, which must exist and have no column of its name, after its last
// column. SQLite refuses a column that is its PrimaryKey, once it has checked everything else that
// it checks before the rows of the table. WithRows is the error that SQLite gives for the column on
// a table that has a row, as [stmt.AddColumn.RowsError] gives it, or s4ql's refusal of a default that
// SQLite computes there, or nil; [Format] does not print it.
type AddColumn struct {
	Table      stmt.Name
	Column     ColumnDef
	PrimaryKey bool
	WithRows   error
	// ForeignKeys holds the foreign keys of the column, in the order of the text.
	ForeignKeys []stmt.ForeignKey
	// SQL is the text of the column, as [stmt.AddColumn] gives it, which decides whether SQLite takes
	// the statement under the length limit. [Format] does not print it.
	SQL string
}

// DropColumn drops a column of a table, which must exist and have it. SQLite refuses one of the primary
// key, and s4ql one that a constraint or an index of the table holds.
type DropColumn struct {
	Table, Column stmt.Name
}

// RenameColumn gives a column of a table, which must have it, the name New, which no other column of the
// table can have.
type RenameColumn struct {
	Table, Column, New stmt.Name
}

// RenameTable gives a table, which must exist, the name New, which no table and no index can have.
type RenameTable struct {
	Table, New stmt.Name
}

// Insert inserts the rows of Source into a table, each as a new row. Source gives a value for each
// of Columns, in their order, or, if Columns is nil, for each column of the table, in the order of
// the table. It gives each row that it inserts, as the table stores it, if Returning is not nil. An
// upsert has its ON CONFLICT clause as Conflict, which says what it does in place of the insert of a
// row whose key the table has; for any other insert, Conflict is nil.
type Insert struct {
	Table     stmt.Name
	Columns   []stmt.Name
	Source    Node
	Conflict  *Conflict
	Returning *Returning
	// Unread holds the numbers below the largest that no parameter has, whose arguments SQLite binds as any
	// other.
	Unread []int
	// Query gives the rows in place of Source, which is nil then, or is nil. ParseError is the error of the select
	// that SQLite gives before it looks for the table, or nil.
	Query      *Query
	ParseError *sqlerr.Error
}

// Conflict is the ON CONFLICT clause of an upsert, an [Insert]: the columns of its Target, as the
// statement writes them, which must be those of the primary key, of a constraint of uniqueness, or of a
// unique index of the table, and its Action. With [stmt.DoNothing], the upsert changes nothing where
// the table has a row with the values of the target of the row that it proposes, or without a Target
// one with the values of any of them. With [stmt.DoUpdate], it sets the columns of Set in that row, if every one of Where is
// true of it, as an [Update] sets the columns of a row that its [Filter] gives. A value of Set and a
// side of a condition of Where name the columns of the row that the table holds as an update does,
// and those of the row that the insert proposes as excluded.c, [stmt.ExprExcluded], whose columns
// are those of the table.
type Conflict struct {
	Target []stmt.Name
	Action stmt.ConflictAction
	Set    []Assignment
	Where  []Condition
	// Offset of ON CONFLICT in the text.
	Offset int
}

// Update sets the columns of Set in each row of Source, a [*Scan] of the table, or a [*Filter] of
// one if the statement has a WHERE. It gives each row that it updates, with the values after the
// update, if Returning is not nil. Subqueries holds the subqueries of its WHERE, scalar or of
// EXISTS, as for a [Query].
type Update struct {
	Table      stmt.Name
	Set        []Assignment
	Source     Node
	Returning  *Returning
	Subqueries []*Query
	// Unread is that of an [Insert].
	Unread []int
}

// Returning of an [Insert], an [Update], or a [Delete]: the columns of each row that the statement
// gives, Columns, in their order, each as often as it is named, or, if Star, `*`: every column, in
// the order of the table, as a [Project] gives the columns of a query. Results holds any other list,
// as [Project.Results] does, and none of its values has a subquery. Qualified reports whether a column
// names its table, as [Scan.Qualified] does.
type Returning struct {
	Star      bool
	Columns   []stmt.Name
	Results   []ResultColumn
	Qualified bool
}

// Assignment of an [Update]: the column of the name, as the statement writes it, gets Value.
type Assignment struct {
	Column stmt.Name
	Value  Expr
}

// Delete deletes each row of Source, a [*Scan] of the table, or a [*Filter] of one if the statement
// has a WHERE. It gives each row that it deletes, with the values that the row had, if Returning is
// not nil. Subqueries holds the subqueries of its WHERE, scalar or of EXISTS, as for a [Query].
type Delete struct {
	Table      stmt.Name
	Source     Node
	Returning  *Returning
	Subqueries []*Query
	// Unread is that of an [Insert].
	Unread []int
}

// Query gives the rows of Root: a [*Project], over a [*Limit] if the select has a LIMIT, over an
// [*Order] if it has an ORDER BY, over an [*Aggregate] for an aggregate query,
// over a [*Filter] if it has a WHERE, over the [*Scan] of its table.
// A select without FROM has a [*Project] over a [*Values] of one row of no values, and nothing else.
//
// Subqueries holds the subqueries of its select list and its WHERE, in the order of the text, each a
// Query of the same shape whose own Subqueries is nil: a scalar subquery, whose Project has one
// column, `*`, or one aggregate expression, and which a [*Subquery] names by number from 1,
// or a subquery of EXISTS, which an [*Exists] names. A scalar subquery gives its only value,
// NULL without a row, or an error at its second row. A subquery reads the state that
// the statement reads, once, before the statement gives or changes any row.
//
// Set reports whether the query is the subquery of IN, whose rows are the elements. It is a query of any
// shape of its own but with no subquery.
type Query struct {
	Set        bool
	Joins      int // How many tables the query joins to the first.
	Root       Node
	Subqueries []*Query
	// aliased is the select of a query whose GROUP BY names an alias of its select list, which
	// [Query.resolved] resolves before the query is built, or nil.
	aliased *stmt.Select

	// Body is what the scan of the query reads in place of a table, or nil. The query of a body, a
	// query with one, and a subquery have the Select that they are planned from.
	Body *Body
	// Items are what a query that joins a body reads for each item of its FROM, in the order of the text: a body, or
	// nil for a table. It is nil for any other query, and Body is nil for one with it.
	Items  []*Body
	Select *stmt.Select
	// Unread holds the numbers of the parameters of the common table expressions that nothing reads and those
	// below the largest that no parameter has, whose arguments SQLite binds as any other,
	// and WithError is SQLite's error for the names of those of the statement, or nil.
	Unread    []int
	WithError *sqlerr.Error
}

// Scan reads one table and, with Inner, looks up the next table for each row.
// Left is set on the inner scan of a left join, and On then holds the conditions
// of its ON, which decide which rows match. ON of an inner join filters as WHERE
// does, so its conditions are in the [Filter] above, after those of WHERE.
// Each scan reads its table forward or backward in the order of its primary key, or of the
// index that the engine reads it by for the conditions of a [Filter] and the columns of an [Order]
// above it.
type Scan struct {
	Table, Alias stmt.Name
	Qualified    bool
	Inner        *Scan
	Left         bool
	On           []Condition
}

// Order gives the rows of Source in the order of Columns, of the ORDER BY of a select: by the first,
// and among rows that are equal in it by the next. The order of rows that are equal in all of them
// is not specified, and varies. It says what the order is, and not how the rows get into it: the
// engine reads them in that order by the primary key or by an index where one holds them so, and
// has them sorted otherwise.
type Order struct {
	Source  Node
	Columns []OrderColumn
	// width is the number of result columns once [resolvedOrder] has set it, for the error of a
	// position.
	width int
}

// OrderColumn is a name or an expression of an [Order], ascending with
// NULL before every value, or, if Descending, descending, with NULL after every value. Result is the
// number, from 1, of the result column of the [Project] above whose alias or position the name is, which it
// orders by in place of a column of the table, or 0 for a column of the table. Position is that of a
// result column that only the table tells, as [stmt.OrderColumn] has it, or 0. [resolvedOrder]
// resolves it.
type OrderColumn struct {
	Group      int
	Expression stmt.Expression
	Column     stmt.Name
	Result     int
	Position   int
	Descending bool
	Repeated   int
}

// Limit gives the first rows of Source, at most as many as Count says, of the LIMIT of a select:
// an [*Integer] from 0, or a [*Parameter], whose argument must be an integer from 0. Its Source must
// give its rows in an order that ties no two of them, as [build.totalOrder] says. Offset is that of Count
// in the text, which [Format] does not print.
type Limit struct {
	Source Node
	Count  Expr
	Offset int
}

// Filter gives the rows of Source for which every one of Conditions is true, in the order of Source.
// A comparison with NULL on either side is neither true nor false, as in SQLite, so a row for which
// one is NULL is left out.
type Filter struct {
	Source     Node
	Conditions []Condition
}

// Aggregate computes Aggregates for each group of Source and emits the
// groups that pass Having. Without GroupBy it has one group even over
// empty input. Each row holds the aggregates followed by the grouping key.
type Aggregate struct {
	Source     Node
	Aggregates []AggregateTerm
	GroupBy    []stmt.Expression
	// GroupOffsets are those of the terms of GroupBy, as [stmt.Select.GroupOffsets] says.
	GroupOffsets []int
	// GroupResults are the result columns of the terms of GroupBy, as [stmt.Select.GroupResults] says.
	GroupResults []int
	// GroupReads are what the terms of GroupBy read of a body, as [stmt.Select.GroupReads] says.
	GroupReads []stmt.GroupRead
	// GroupRepeated and GroupPlaces are the [stmt.Select.GroupRepeated] and the [stmt.Select.GroupPlaces] of the terms.
	GroupRepeated, GroupPlaces []int
	Extremum                   int // one-based aggregate selecting the representative row
	Having                     []stmt.Expression
	// InvalidHaving records HAVING on a non-aggregate query for name resolution.
	InvalidHaving bool
	// Refused is what is not supported in the grouping terms, of which one is an alias, or nil. It comes
	// after SQLite's errors of the names, as every refusal does that depends on the table.
	Refused *stmt.NotSupportedError
}

// AggregateTerm is one distinct aggregate computed by an [Aggregate] node: count(*), count(x), count(distinct x),
// min(x), max(x), sum(x), avg(x), or total(x), with Argument holding x for the 1-argument forms and the zero
// [stmt.Expression] for [stmt.AggCountStar]. Span covers the term's first
// occurrence in the statement text and is ignored when comparing terms for equality.
type AggregateTerm struct {
	Aggregate stmt.Aggregate
	Argument  stmt.Expression
	Span      stmt.Span
	// Order holds the terms of the ORDER BY in the call, and Descending whether each says DESC, or both are nil.
	Order      []stmt.Expression
	Descending []bool
	// Windowed is set for the place of count(*) over (), which counts the groups.
	Windowed bool
}

// String of the aggregate term as [Format] prints it: count(*), count(x), count(distinct x), min(x), max(x), sum(x), avg(x), or total(x).
func (a AggregateTerm) String() string {
	switch {
	case a.Windowed:
		return stmt.WindowCount.String()
	case a.Aggregate == stmt.AggCountStar:
		return "count(*)"
	}
	return a.Aggregate.Call(formatArithmetic(a.Argument) + formatCallOrder(a.Order, a.Descending))
}

// formatCallOrder prints the ORDER BY in the call of an aggregate, with the space before it, or nothing without one.
func formatCallOrder(terms []stmt.Expression, descending []bool) string {
	if len(terms) == 0 {
		return ""
	}
	return " order by " + formatTerms(terms, descending)
}

// formatTerms prints the terms of an ORDER BY.
func formatTerms(terms []stmt.Expression, descending []bool) string {
	var all []string
	for i, e := range terms {
		term := formatArithmetic(e)
		if descending[i] {
			term += " desc"
		}
		all = append(all, term)
	}
	return strings.Join(all, ", ")
}

// Condition of a [Filter]: the column of the name, as the statement writes it, or the arithmetic of
// Expression in its place, compared with Value by Operator, or tested for NULL, with a Value of nil. ValueFirst reports whether the statement
// writes the value on the left of the operator and the column on the right, as in `5 < a`, of slice
// 12. Operator is then the operator turned round, as [stmt.Condition] has it, so that `5 < a` is the
// condition `a > 5`, and the engine reads every condition one way, whichever side its column is on.
// ValueFirst is there for the planted bug unturnedBound, for tests, and for SQLite's error of a
// subquery of `*` of more than one column, which depends on the side that the subquery is on
// ([subqueries.widths], [build.walk]): the statement pass has turned the operator round already, and
// nothing may turn Operator round again from ValueFirst.
type Condition struct {
	Column stmt.Name
	// Expression is what the condition tests in place of Column, an operator or call with a column,
	// as in `a + 1 = 5`, or excluded.c in DO UPDATE; Column is then the zero Name (and for
	// [stmt.OpExists], both Column and Expression are zero). Otherwise Expression is the zero
	// Expression and the condition tests Column.
	Expression stmt.Expression
	// Tested is the value that the condition tests in place of Column: a literal, a [*Parameter], a
	// [*Subquery], or an [*Arithmetic] without a column and without randomblob, as in `? = 1`; or nil
	// if it tests Column or Expression, or is [stmt.OpExists]. One that calls randomblob is an
	// Expression, since each row has a value of its own. ValueFirst is never set with it.
	Tested   Expr
	Operator stmt.Operator
	Value    Expr
	// List holds the elements of [stmt.OpIn] and [stmt.OpNotIn], in the order of the text, or the
	// pattern of [stmt.OpLike] and [stmt.OpNotLike] and then the escape character, if there is one, each
	// a literal, a [*Parameter], or an [*Arithmetic], and Value is nil then. It is nil for IN of a
	// subquery, which Value names, and for every other operator.
	List       []Expr
	ValueFirst bool
	// On reports whether the condition is one of ON, for the messages that name its clause, and Join is
	// the number of its join then, from 1.
	On   bool
	Join int
	// Sides of [stmt.OpOr], in the order of the text, each the conditions that AND joins there. The
	// condition has nothing else then but On and Join, which its sides have too. Nil for every other operator.
	Sides [][]Condition
	// Grouped reports whether the condition is the first of several in parentheses, as
	// [stmt.Condition.Grouped] says, or of an ON after a WHERE or another ON, where SQLite ends the walk over the
	// names at the operator that joins them if a name before it is missing.
	Grouped bool
	// Not reports whether the condition is NOT EXISTS, for [stmt.OpExists] alone.
	Not bool
}

// leaves of the conditions, in the order of the text: each condition that is not [stmt.OpOr], and in
// the place of one that is, the leaves of its sides.
func leaves(conditions []Condition) []Condition {
	if !slices.ContainsFunc(conditions, func(c Condition) bool { return c.Sides != nil }) {
		return conditions
	}
	var ls []Condition
	for _, c := range conditions {
		if c.Sides == nil {
			ls = append(ls, c)
			continue
		}
		for _, side := range c.Sides {
			ls = append(ls, leaves(side)...)
		}
	}
	return ls
}

// setOn marks the conditions, and those of their sides, as conditions of the ON of the join of the number.
func setOn(conditions []Condition, join int) {
	for i := range conditions {
		conditions[i].On, conditions[i].Join = true, join
		for _, side := range conditions[i].Sides {
			setOn(side, join)
		}
	}
}

// subqueries that the condition itself has, in the order of the text, which those of its sides are
// not.
func (c Condition) subqueries() []*Subquery {
	var subs []*Subquery
	for _, e := range []Expr{c.Tested, c.Value} {
		if sub, ok := e.(*Subquery); ok {
			subs = append(subs, sub)
		}
	}
	return subs
}

// Values gives one row for each of Rows, which hold one expression for each value.
type Values struct {
	Rows [][]Expr
}

// Project gives the columns of each row of Source that a query names: Columns, in their order, each
// as often as it is named, or, if Star, `*`: every column, in the order of the table. A select list
// of another form is Results, one for each result column, in their order, and Star and Columns are
// then false and nil.
//
// Distinct drops each row that is equal to one before it in every column, for the DISTINCT at
// DistinctAt in the text, which [Format] does not print.
type Project struct {
	Source  Node
	Star    bool
	Columns []stmt.Name
	Results []ResultColumn
	// Stars holds the offsets of the stars of a join, as [stmt.Select] has them.
	Stars      []int
	Distinct   bool
	DistinctAt int
	// Carried are the values that a select with a window function computes for every row, as [stmt.Select] has them.
	Carried []stmt.Carried
}

// ResultColumn of a [Project]: `*`, if Star; the column of the name Column, if Value is nil; or else
// Value, a literal, a [*Parameter], an [*Exists], or an [*Arithmetic]. Alias is the name after AS, or
// the zero Name for a result column without one, and Text is the name that SQLite gives an
// unaliased Value, as [stmt.ResultColumn] has it. FromStar reports whether [expandStars] wrote the
// Column for a `*`.
type ResultColumn struct {
	StarTable stmt.Name
	Star      bool
	FromStar  bool
	Column    stmt.Name
	Value     Expr
	Alias     stmt.Name
	Text      string
}

// Integer is an integer literal.
type Integer struct {
	Value int64
}

// Real is a real literal: a finite number, which can be -0.0.
type Real struct {
	Value float64
}

// Text is a string literal: valid UTF-8 without the character NUL.
type Text struct {
	Value string
}

// Blob is a blob literal. Its value is not nil, also when it is empty.
type Blob struct {
	Value []byte
}

// Null is the literal NULL.
type Null struct{}

// Parameter is the argument that the statement is run with for its parameter of the number Number,
// which counts from 1.
type Parameter struct {
	Number int
	// column names, in a message, the column of the statement whose value the parameter of a [lateral]
	// is, or is empty.
	column string
}

// Arithmetic is the value of an arithmetic expression of the statement pass: an operator with its
// operands, or, as the value of an assignment, a column alone, as in `set a = b`. An expression
// without a column and without a call of randomblob, as [stmt.Expression.PerRow] says, has one value
// for each run of the statement; one with a column has one for each row, and its columns are those
// of the row as it was before the statement; and one with a call of randomblob has new bytes at each
// call, for each row.
type Arithmetic struct {
	Expression stmt.Expression
}

// Subquery is the value of the scalar subquery of the number Number, which counts from 1, in the
// Subqueries of the statement, whose opening parenthesis is at Offset in the text. [Format] does not
// print the offset. It is the value of a condition, of an assignment, or of a result column.
type Subquery struct {
	Number int
	Offset int
}

// Exists is EXISTS of the subquery of the number Number, which counts from 1, in the Subqueries of
// the statement, whose EXISTS is at Offset in the text: the integer 1 if the subquery gives a row, and
// 0 if it gives none. It is a result column, or a condition of a [Filter] of the Operator
// [stmt.OpExists], without a Column and an Expression, which holds where it is 1. It reads the state
// that the statement reads, once, before the statement gives or changes any row, and does not compute
// the select list of its subquery. [Format] does not print the offset.
type Exists struct {
	Number int
	Offset int
}

func (*CreateTable) plan()  {}
func (*DropTable) plan()    {}
func (*CreateIndex) plan()  {}
func (*DropIndex) plan()    {}
func (*AddColumn) plan()    {}
func (*RenameColumn) plan() {}
func (*RenameTable) plan()  {}
func (*DropColumn) plan()   {}
func (*Insert) plan()       {}
func (*Update) plan()       {}
func (*Delete) plan()       {}
func (*Query) plan()        {}
func (*Scan) node()         {}
func (*Filter) node()       {}
func (*Aggregate) node()    {}
func (*Order) node()        {}
func (*Limit) node()        {}
func (*Values) node()       {}
func (*Project) node()      {}
func (*Integer) expr()      {}
func (*Real) expr()         {}
func (*Text) expr()         {}
func (*Blob) expr()         {}
func (*Null) expr()         {}
func (*Parameter) expr()    {}
func (*Subquery) expr()     {}
func (*Exists) expr()       {}
func (*Arithmetic) expr()   {}

// NewPlan of the statement s, which [stmt.Check] gives. It panics for a statement of another type. A
// column that is not the primary key and does not say NOT NULL is Nullable. The primary key is NOT
// NULL also when it does not say so, as in SQLite's WITHOUT ROWID tables, so a key with NOT NULL and
// one without have the same plan. A column with DEFAULT has the literal or the expression of its DEFAULT as its
// Default. A select, an update, and a delete with WHERE read their rows through a [*Filter] of the
// conditions, in the order of the text. A select with ORDER BY has an [*Order] of its columns over
// that, and one with LIMIT a [*Limit] over that, as [Query] says. An insert, an update, and a delete
// with RETURNING have its [*Returning], and an upsert its [*Conflict]. A select, an update, and a delete with scalar subqueries in
// their WHERE have the [*Query] of each in their Subqueries, and a [*Subquery] as the value of the
// condition that compares a column with it. An arithmetic expression of a value is an
// [*Arithmetic], and one that a condition tests is its Expression. A select list of
// [stmt.Select.Results] is the Results of its [*Project], which a select without FROM projects from a
// [*Values] of one row. EXISTS is an [*Exists], as a result column and as the value of a condition,
// and its subquery is in Subqueries beside the scalar ones, in the order of the text.
func NewPlan(s stmt.Statement) Plan {
	switch s := s.(type) {
	case *stmt.CreateTable:
		p := &CreateTable{Table: s.Table, IfNotExists: s.IfNotExists, PrimaryKey: s.Key(), Key: s.PrimaryKey, Unique: s.Unique, ForeignKeys: s.ForeignKeys, SQL: s.SQL}
		for _, c := range s.Columns {
			p.Columns = append(p.Columns, columnDef(c))
		}
		return p
	case *stmt.DropTable:
		return &DropTable{Table: s.Table, IfExists: s.IfExists}
	case *stmt.CreateIndex:
		return &CreateIndex{Unique: s.Unique, Index: s.Index, IfNotExists: s.IfNotExists, Table: s.Table, Columns: s.Columns, SQL: s.SQL}
	case *stmt.DropIndex:
		return &DropIndex{Index: s.Index, IfExists: s.IfExists}
	case *stmt.AddColumn:
		p := &AddColumn{Table: s.Table, Column: columnDef(s.Column), PrimaryKey: s.Column.PrimaryKey, ForeignKeys: s.ForeignKeys, SQL: s.SQL}
		if err := s.RowsError(); err != nil {
			p.WithRows = err
		} else if s.Column.Default.CastOfLiteral() {
			p.WithRows = columnOfCast(s.Table.Value, s.Column.Name.Value)
		}
		return p
	case *stmt.DropColumn:
		return &DropColumn{Table: s.Table, Column: s.Column}
	case *stmt.RenameColumn:
		return &RenameColumn{Table: s.Table, Column: s.Column, New: s.New}
	case *stmt.RenameTable:
		return &RenameTable{Table: s.Table, New: s.New}
	case *stmt.Insert:
		p := &Insert{Table: s.Table, Columns: s.Columns, Returning: returningOf(s.Returning), Unread: gaps(s.ParameterNames())}
		if c := s.Conflict; c.Present() {
			p.Conflict = &Conflict{Target: c.Target, Action: c.Action, Set: assignmentsOf(c.Set), Where: conditionsOf(c.Where), Offset: c.Span.Start}
		}
		if s.Select != nil {
			p.Query, p.ParseError = selectedOf(s.Select), s.RowsError()
			return p
		}
		v := &Values{}
		for _, terms := range s.Rows() {
			row := make([]Expr, len(terms))
			for i, t := range terms {
				row[i] = term(t)
			}
			v.Rows = append(v.Rows, row)
		}
		p.Source = v
		return p
	case *stmt.Update:
		return &Update{Table: s.Table, Set: assignmentsOf(s.Set), Source: rowsOf(s.Table, s.Where), Returning: returningOf(s.Returning), Subqueries: subqueriesOf(s.Subqueries), Unread: gaps(s.ParameterNames())}
	case *stmt.Delete:
		return &Delete{Table: s.Table, Source: rowsOf(s.Table, s.Where), Returning: returningOf(s.Returning), Subqueries: subqueriesOf(s.Subqueries), Unread: gaps(s.ParameterNames())}
	case *stmt.Select:
		q := selectOf(s)
		q.Unread, q.WithError = append(gaps(s.ParameterNames()), s.Unread...), s.WithError()
		return q
	}
	panic(fmt.Sprintf("engine: a statement of type %T", s))
}

// selectOf is the plan of the select s, with its subqueries and its body.
func selectOf(s *stmt.Select) *Query {
	q := queryOf(s)
	q.Joins = len(s.Joins)
	q.Subqueries = subqueriesOf(s.Subqueries)
	switch {
	case s.JoinsBody():
		q.Items, q.Select = itemsOf(s), s
	case s.Body != nil:
		q.Body, q.Select = bodyOf(s), s
	}
	return q
}

// bodies of the query, in the order of the text: that which its scan reads, or those that it joins.
func (q *Query) bodies() []*Body {
	if q.Body != nil {
		return []*Body{q.Body}
	}
	return slices.DeleteFunc(slices.Clone(q.Items), func(b *Body) bool { return b == nil })
}

// queryOf the select s, without its subqueries. A select without FROM projects one row of no values,
// a [*Values], and has no clause after its select list, which would change its rows; its subqueries
// are those of EXISTS in its select list.
func queryOf(s *stmt.Select) *Query {
	q := &Query{Root: rootOf(s)}
	if s.AliasedGroups() {
		q.aliased = s
	}
	return q
}

// rootOf the plan of the select s, as [queryOf] says.
func rootOf(s *stmt.Select) Node {
	var source Node = &Values{Rows: [][]Expr{{}}}
	switch {
	case s.HasTable():
		scan := &Scan{Table: s.Table, Alias: s.Alias, Qualified: s.Qualified}
		source = scan
		conditions := conditionsOf(s.Where)
		last := scan
		for n, j := range s.Joins {
			last.Inner = &Scan{Table: j.Table, Alias: j.Alias}
			last = last.Inner
			on := conditionsOf(j.On)
			setOn(on, n+1)
			if len(on) > 1 && (s.Where != nil || n > 0) {
				on[0].Grouped = true
			}
			if j.Left {
				last.Left, last.On = true, on
			} else {
				// SQLite appends inner-join constraints to WHERE.
				conditions = append(conditions, on...)
			}
		}
		if conditions != nil {
			source = &Filter{Source: scan, Conditions: conditions}
		}
	case s.Where != nil || s.OrderBy != nil || s.Limited():
		panic("engine: a select without FROM with a clause after its select list")
	}
	if s.HasAggregate() || s.GroupBy != nil || s.Having != nil {
		terms := collectAggregates(s.Results, s.Having, s.OrderBy)
		extremum := aggregateTermIndex(terms, aggregateTermOf(s.GroupExtremum)) + 1
		if i := slices.IndexFunc(s.Results, isWindow); i >= 0 {
			terms = append(terms, AggregateTerm{Aggregate: stmt.AggCountStar, Span: s.Results[i].Value.Span, Windowed: true})
		}
		source = &Aggregate{Source: source, Aggregates: terms, Extremum: extremum, GroupBy: s.GroupBy, GroupOffsets: s.GroupOffsets, GroupResults: s.GroupResults, GroupReads: s.GroupReads, GroupRepeated: s.GroupRepeated, GroupPlaces: s.GroupPlaces, Having: s.Having, InvalidHaving: s.GroupBy == nil && !s.HasAggregate()}
	}
	if s.OrderBy != nil {
		o := &Order{Source: source}
		for _, c := range s.OrderBy {
			o.Columns = append(o.Columns, OrderColumn{Group: c.Group, Expression: c.Expression, Column: c.Name, Result: c.Result, Position: c.Position, Descending: c.Descending, Repeated: c.Repeated})
		}
		source = o
	}
	if s.Limited() {
		source = &Limit{Source: source, Count: term(s.Limit), Offset: s.Limit.Span.Start}
	}
	if s.Results != nil {
		return &Project{Source: source, Stars: s.Stars, Results: resultColumnsOf(s.Results), Distinct: s.Distinct, DistinctAt: s.DistinctAt, Carried: s.Carried}
	}
	return &Project{Source: source, Star: s.Columns == nil, Columns: s.Columns, Stars: s.Stars, Distinct: s.Distinct, DistinctAt: s.DistinctAt}
}

// isWindow reports whether the result column c is a window function.
func isWindow(c stmt.ResultColumn) bool {
	return c.Value.Expression.Kind == stmt.ExprWindow
}

// windowed reports whether the select list of p has a window function.
func (p *Project) windowed() bool {
	return slices.ContainsFunc(p.Results, func(c ResultColumn) bool {
		a, ok := c.Value.(*Arithmetic)
		return ok && a.Expression.Kind == stmt.ExprWindow
	})
}

// aggregate of the query, or nil for a plain select, and the number
// of grouping terms explicitly ordered, including by alias.
func (q *Query) aggregate() (*Aggregate, int) {
	p, ok := q.Root.(*Project)
	if !ok {
		return nil, 0
	}
	n := p.Source
	if l, ok := n.(*Limit); ok {
		n = l.Source
	}
	var ordered int
	if o, ok := n.(*Order); ok {
		for _, c := range o.Columns {
			if c.Group > 0 {
				ordered++
			}
		}
		n = o.Source
	}
	a, _ := n.(*Aggregate)
	return a, ordered
}

// collectAggregates gathers the distinct outermost [stmt.ExprAggregate] terms of results in the
// order of their first appearance in the text.
func collectAggregates(results []stmt.ResultColumn, having []stmt.Expression, order []stmt.OrderColumn) []AggregateTerm {
	var terms []AggregateTerm
	var walk func(stmt.Expression)
	walk = func(e stmt.Expression) {
		if e.Kind == stmt.ExprAggregate {
			t := aggregateTermOf(e)
			if aggregateTermIndex(terms, t) < 0 {
				terms = append(terms, t)
			}
			return
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, r := range results {
		if r.Value.Expression.Present() {
			walk(r.Value.Expression)
		}
	}
	for _, e := range having {
		walk(e)
	}
	for _, c := range order {
		if c.Expression.Present() {
			walk(c.Expression)
		}
	}
	return terms
}

// aggregateTermOf an [stmt.ExprAggregate] expression e.
func aggregateTermOf(e stmt.Expression) AggregateTerm {
	t := AggregateTerm{Aggregate: e.Aggregate, Span: e.Span}
	if len(e.Operands) > 0 {
		// A count(distinct x, y) fails before its plan runs.
		t.Argument = e.Operands[0]
	}
	if order := e.CallOrder(); order != nil {
		t.Order, t.Descending = order, e.Descending
	}
	return t
}

// aggregateTermIndex reports the index of t in terms, or -1 if terms has no matching term.
func aggregateTermIndex(terms []AggregateTerm, t AggregateTerm) int {
	for i, prev := range terms {
		if sameAggregateTerm(prev, t) {
			return i
		}
	}
	return -1
}

// sameAggregateTerm reports whether a and b compute the same aggregate.
func sameAggregateTerm(a, b AggregateTerm) bool {
	if a.Aggregate != b.Aggregate || a.Windowed != b.Windowed {
		return false
	}
	if a.Aggregate == stmt.AggCountStar {
		return true
	}
	return a.Argument.Equal(b.Argument) && slices.EqualFunc(a.Order, b.Order, stmt.Expression.Equal) && slices.Equal(a.Descending, b.Descending)
}

// subqueriesOf a statement whose subqueries are ss: the [*Query] of each, in their order, or nil if
// it has none.
func subqueriesOf(ss []stmt.Select) []*Query {
	var qs []*Query
	for i := range ss {
		if ss[i].Subqueries != nil {
			panic("engine: a subquery with subqueries")
		}
		q := queryOf(&ss[i])
		q.Set, q.Select = ss[i].Set, &ss[i]
		qs = append(qs, q)
	}
	return qs
}

// returningOf the RETURNING clause r: its [*Returning], or nil for a statement without one.
func returningOf(r stmt.Returning) *Returning {
	if !r.Present() {
		return nil
	}
	return &Returning{Star: r.Columns == nil && r.Results == nil, Columns: r.Columns, Results: resultColumnsOf(r.Results), Qualified: r.Qualified}
}

// resultColumnsOf the result columns of a select list or of a RETURNING, in their order, or nil for none.
func resultColumnsOf(results []stmt.ResultColumn) []ResultColumn {
	var columns []ResultColumn
	for _, r := range results {
		c := ResultColumn{Star: r.Star, StarTable: r.StarTable, Column: r.Column, Alias: r.Alias, Text: r.Text}
		if !r.Star && r.Column == (stmt.Name{}) {
			c.Value = term(r.Value)
		}
		columns = append(columns, c)
	}
	return columns
}

// rowsOf the table that the conditions of a WHERE hold for: a [*Scan] of the table, or a [*Filter]
// of the conditions over it, if where is not nil.
func rowsOf(table stmt.Name, where []stmt.Condition) Node {
	var source Node = &Scan{Table: table}
	if where == nil {
		return source
	}
	return &Filter{Source: source, Conditions: conditionsOf(where)}
}

// conditionsOf a WHERE: the [Condition] of each, in their order, or nil for none.
func conditionsOf(where []stmt.Condition) []Condition {
	var conditions []Condition
	for _, c := range where {
		condition := Condition{Column: c.Column, Expression: c.Expression, Operator: c.Operator, ValueFirst: c.ValueFirst, Grouped: c.Grouped, Not: c.Not}
		switch {
		case !c.TestsValue():
		case c.Tested.Expression.Random():
			condition.Expression = c.Tested.Expression
		default:
			condition.Tested = term(c.Tested)
		}
		switch c.Operator {
		case stmt.OpIsNull, stmt.OpIsNotNull:
		case stmt.OpOr:
			for _, side := range c.Sides {
				condition.Sides = append(condition.Sides, conditionsOf(side))
			}
		case stmt.OpExists:
			condition.Value = &Exists{Number: c.Value.Subquery, Offset: c.Value.Span.Start}
		case stmt.OpIn, stmt.OpNotIn, stmt.OpLike, stmt.OpNotLike:
			if c.Value.Subquery > 0 {
				condition.Value = term(c.Value)
			}
			for _, e := range c.List {
				condition.List = append(condition.List, term(e))
			}
		default:
			condition.Value = term(c.Value)
		}
		conditions = append(conditions, condition)
	}
	return conditions
}

// assignmentsOf a SET: the [Assignment] of each, in their order.
func assignmentsOf(set []stmt.Assignment) []Assignment {
	var assignments []Assignment
	for _, a := range set {
		assignments = append(assignments, Assignment{Column: a.Column, Value: term(a.Value)})
	}
	return assignments
}

// term of a row of an insert, of an assignment, of a condition, of a LIMIT, or of a result column, as
// an expression: its literal, NULL among them, its parameter, its subquery, its EXISTS, or its
// arithmetic, a comparison and a test for NULL among them.
func term(t stmt.Term) Expr {
	if t.Expression.Kind == stmt.ExprExists {
		return &Exists{Number: t.Expression.Subquery, Offset: t.Expression.Span.Start}
	}
	if t.Expression.Kind == stmt.ExprSubquery {
		return &Subquery{Number: t.Expression.Subquery, Offset: t.Expression.Span.Start}
	}
	if t.Expression.Present() {
		return &Arithmetic{Expression: t.Expression}
	}
	if t.Subquery > 0 {
		return &Subquery{Number: t.Subquery, Offset: t.Span.Start}
	}
	switch v := t.Value.(type) {
	case stmt.Integer:
		return &Integer{Value: int64(v)}
	case stmt.Real:
		return &Real{Value: float64(v)}
	case stmt.Text:
		return &Text{Value: string(v)}
	case stmt.Blob:
		return &Blob{Value: []byte(v)}
	case stmt.Null:
		return &Null{}
	case nil:
		return &Parameter{Number: t.Parameter}
	}
	panic(fmt.Sprintf("engine: a value of type %T", t.Value))
}

// columnDef of the column c of a statement.
func columnDef(c stmt.Column) ColumnDef {
	column := ColumnDef{Name: c.Name, Type: columnType(c.Type), Nullable: !c.PrimaryKey && !c.NotNull, NotConstant: c.Default.NotConstant, DefaultStart: c.Default.Span.Start}
	if c.Default.Value != nil || c.Default.Expression.Present() {
		column.Default = term(stmt.Term{Value: c.Default.Value, Expression: c.Default.Expression})
	}
	return column
}

// formatColumn writes the column c of a [CreateTable] or an [AddColumn], as [Format] prints it.
func formatColumn(b *strings.Builder, c ColumnDef) {
	fmt.Fprint(b, c.Name.Raw, " ", typeName(c.Type))
	if c.Nullable {
		b.WriteString(" NULL")
	}
	if c.Default != nil {
		fmt.Fprint(b, " DEFAULT ", formatExpr(c.Default))
	}
	if c.NotConstant {
		b.WriteString(" DEFAULT not constant")
	}
}

// formatReferences writes what the foreign key k references and its actions, that of an update where it has one, as [Format] prints it.
func formatReferences(k stmt.ForeignKey) string {
	text := fmt.Sprint(" references ", k.Parent.Raw, " (", names(k.ParentColumns), ") on delete ", strings.ToLower(k.OnDelete.String()))
	if k.OnUpdate != stmt.UpdateNoAction {
		text += " on update " + strings.ToLower(k.OnUpdate.String())
	}
	return text
}

// Format the plan p as text: a line for each statement and node, with the nodes that a node reads
// from indented under it, and every name as the statement writes it. A column of a table that takes
// NULL has NULL after its type, and every other column is NOT NULL; a column with a default has
// DEFAULT and its literal or its expression after that, or DEFAULT not constant. The constraints of
// uniqueness come after the columns, before the primary key or after it as SQLite makes their indexes, and
// the foreign keys after those, each with its actions. An upsert has its ON CONFLICT clause after its columns, with its
// WHERE as a filter prints its conditions.
func Format(p Plan) string {
	var b strings.Builder
	switch p := p.(type) {
	case *CreateTable:
		fmt.Fprint(&b, "create table ", ifClause(p.IfNotExists, "if not exists "), p.Table.Raw, " (")
		for i, c := range p.Columns {
			if i > 0 {
				b.WriteString(", ")
			}
			formatColumn(&b, c)
		}
		unique := func(before bool) {
			for _, u := range p.Unique {
				if u.BeforePrimaryKey == before {
					fmt.Fprint(&b, ", unique (", names(u.Columns), ")")
				}
			}
		}
		unique(true)
		b.WriteString(", primary key (")
		for i, position := range p.PrimaryKey {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(p.Columns[position].Name.Raw)
		}
		b.WriteString(")")
		unique(false)
		for _, k := range p.ForeignKeys {
			fmt.Fprint(&b, ", foreign key (", names(k.Columns), ")", formatReferences(k))
		}
		b.WriteString(")\n")
	case *DropTable:
		fmt.Fprint(&b, "drop table ", ifClause(p.IfExists, "if exists "), p.Table.Raw, "\n")
	case *CreateIndex:
		fmt.Fprint(&b, "create ", ifClause(p.Unique, "unique "), "index ", ifClause(p.IfNotExists, "if not exists "), p.Index.Raw, " on ", p.Table.Raw, " (")
		for i, c := range p.Columns {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.Name.Raw)
			if c.Descending {
				b.WriteString(" desc")
			}
		}
		b.WriteString(")\n")
	case *DropIndex:
		fmt.Fprint(&b, "drop index ", ifClause(p.IfExists, "if exists "), p.Index.Raw, "\n")
	case *AddColumn:
		fmt.Fprint(&b, "alter table ", p.Table.Raw, " add column ")
		formatColumn(&b, p.Column)
		b.WriteString(ifClause(p.PrimaryKey, " primary key"))
		for _, k := range p.ForeignKeys {
			b.WriteString(formatReferences(k))
		}
		b.WriteString("\n")
	case *DropColumn:
		fmt.Fprint(&b, "alter table ", p.Table.Raw, " drop column ", p.Column.Raw, "\n")
	case *RenameColumn:
		fmt.Fprint(&b, "alter table ", p.Table.Raw, " rename column ", p.Column.Raw, " to ", p.New.Raw, "\n")
	case *RenameTable:
		fmt.Fprint(&b, "alter table ", p.Table.Raw, " rename to ", p.New.Raw, "\n")
	case *Insert:
		fmt.Fprint(&b, "insert into ", p.Table.Raw)
		if p.Columns != nil {
			fmt.Fprint(&b, " (", names(p.Columns), ")")
		}
		if c := p.Conflict; c != nil {
			b.WriteString(" on conflict ")
			if c.Target != nil {
				fmt.Fprint(&b, "(", names(c.Target), ") ")
			}
			b.WriteString(strings.ToLower(c.Action.String()))
			if c.Action == stmt.DoUpdate {
				fmt.Fprint(&b, " set ", formatSet(c.Set))
			}
			if c.Where != nil {
				fmt.Fprint(&b, " where ", formatConditions(c.Where))
			}
		}
		fmt.Fprint(&b, formatReturning(p.Returning), "\n")
		if p.Query != nil {
			b.WriteString(Format(p.Query))
			break
		}
		formatNode(&b, p.Source, 1)
	case *Update:
		fmt.Fprint(&b, "update ", p.Table.Raw, " set ", formatSet(p.Set), formatReturning(p.Returning), "\n")
		formatNode(&b, p.Source, 1)
		formatSubqueries(&b, p.Subqueries)
	case *Delete:
		fmt.Fprint(&b, "delete from ", p.Table.Raw, formatReturning(p.Returning), "\n")
		formatNode(&b, p.Source, 1)
		formatSubqueries(&b, p.Subqueries)
	case *Query:
		b.WriteString("query\n")
		formatNode(&b, p.Root, 1)
		formatSubqueries(&b, p.Subqueries)
		formatBody(&b, p.Body, "")
	default:
		panic(fmt.Sprintf("engine: a plan of type %T", p))
	}
	return b.String()
}

// formatBody writes the body in and those inside it, each arm of a compound with a number after that of the
// compound that it is in, which is arms.
func formatBody(b *strings.Builder, in *Body, arms string) {
	for ; in != nil; in = in.Query.Body {
		if in.Arms != nil {
			for i, a := range slices.Concat([]Arm{{Query: in.Query}}, in.Arms) {
				number := arms + fmt.Sprint(i+1)
				fmt.Fprint(b, ifClause(i > 0, strings.ToLower(a.Operator)+" "), "arm ", number, "\n")
				formatNode(b, a.Query.Root, 1)
				formatSubqueries(b, a.Query.Subqueries)
				formatBody(b, a.Query.Body, number+".")
			}
			return
		}
		b.WriteString(ifClause(in.Merged, "merged ") + ifClause(!in.Merged, "streamed ") + "body")
		if in.Name.Raw != "" {
			fmt.Fprint(b, " ", in.Name.Raw)
		}
		if in.Columns != nil {
			fmt.Fprint(b, " (", names(in.Columns), ")")
		}
		b.WriteString("\n")
		formatNode(b, in.Query.Root, 1)
		formatSubqueries(b, in.Query.Subqueries)
	}
}

func formatNode(b *strings.Builder, n Node, depth int) {
	b.WriteString(strings.Repeat("  ", depth))
	switch n := n.(type) {
	case *Scan:
		fmt.Fprint(b, "scan ", ifClause(n.Table.Raw == "", "body"), n.Table.Raw)
		if n.Alias.Raw != "" {
			fmt.Fprint(b, " as ", n.Alias.Raw)
		}
		if n.Left {
			fmt.Fprint(b, " left join on ", formatConditions(n.On))
		}
		b.WriteString("\n")
		if n.Inner != nil {
			formatNode(b, n.Inner, depth+1)
		}
	case *Values:
		b.WriteString("values")
		for i, row := range n.Rows {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(" (")
			for j, e := range row {
				if j > 0 {
					b.WriteString(", ")
				}
				b.WriteString(formatExpr(e))
			}
			b.WriteString(")")
		}
		b.WriteString("\n")
	case *Filter:
		fmt.Fprint(b, "filter ", formatConditions(n.Conditions), "\n")
		formatNode(b, n.Source, depth+1)
	case *Aggregate:
		b.WriteString("aggregate")
		for i, a := range n.Aggregates {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprint(b, " ", a)
		}
		for i, c := range n.GroupBy {
			if i == 0 {
				b.WriteString(" group by ")
			} else {
				b.WriteString(", ")
			}
			b.WriteString(formatArithmetic(c))
		}
		for i, e := range n.Having {
			if i == 0 {
				b.WriteString(" having ")
			} else {
				b.WriteString(" and ")
			}
			b.WriteString(formatArithmetic(e))
		}
		b.WriteString("\n")
		formatNode(b, n.Source, depth+1)
	case *Order:
		b.WriteString("order by")
		for i, c := range n.Columns {
			if i > 0 {
				b.WriteString(",")
			}
			if c.Expression.Present() {
				fmt.Fprint(b, " ", formatArithmetic(c.Expression))
			} else {
				fmt.Fprint(b, " ", c.Column.Raw)
			}
			switch {
			case c.Result > 0:
				fmt.Fprint(b, " (result ", c.Result, ")")
			case c.Position != 0:
				b.WriteString(" (position)")
			}
			if c.Descending {
				b.WriteString(" desc")
			}
		}
		b.WriteString("\n")
		formatNode(b, n.Source, depth+1)
	case *Limit:
		fmt.Fprint(b, "limit ", formatExpr(n.Count), "\n")
		formatNode(b, n.Source, depth+1)
	case *Project:
		b.WriteString("project")
		if n.Distinct {
			b.WriteString(" distinct")
		}
		switch {
		case n.Star:
			b.WriteString(" *")
		case len(n.Columns) > 0:
			b.WriteString(" " + names(n.Columns))
		case n.Results != nil:
			b.WriteString(" " + formatResults(n.Results))
		}
		b.WriteString("\n")
		formatNode(b, n.Source, depth+1)
	default:
		panic(fmt.Sprintf("engine: a node of type %T", n))
	}
}

// formatSet of the assignments set: each column, as the statement writes it, and its value, with a
// comma between two.
func formatSet(set []Assignment) string {
	var b strings.Builder
	for i, a := range set {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprint(&b, a.Column.Raw, " = ", formatExpr(a.Value))
	}
	return b.String()
}

// formatConditions of a filter or of DO UPDATE: each the side that it tests, its operator, and its
// value, if it has one, or the elements of IN in parentheses, with "and" between two, and an OR as
// its sides in parentheses, with "or" between two.
func formatConditions(conditions []Condition) string {
	var b strings.Builder
	for i, c := range conditions {
		if i > 0 {
			b.WriteString(" and ")
		}
		switch c.Operator {
		case stmt.OpExists:
			b.WriteString(ifClause(c.Not, "not ") + formatExpr(c.Value))
			continue
		case stmt.OpOr:
			sides := make([]string, len(c.Sides))
			for i, side := range c.Sides {
				sides[i] = formatConditions(side)
			}
			fmt.Fprint(&b, "(", strings.Join(sides, " or "), ")")
			continue
		}
		tested := c.Column.Raw
		if c.Expression.Present() {
			tested = formatArithmetic(c.Expression)
		}
		if c.Tested != nil {
			tested = formatExpr(c.Tested)
		}
		fmt.Fprint(&b, tested, " ", c.Operator)
		if c.Value != nil {
			fmt.Fprint(&b, " ", formatExpr(c.Value))
		}
		if isLike(c.Operator) {
			b.WriteString(" " + formatExpr(c.List[0]))
			if len(c.List) > 1 {
				b.WriteString(" escape " + formatExpr(c.List[1]))
			}
		} else if c.List != nil {
			b.WriteString(" (")
			for i, e := range c.List {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(formatExpr(e))
			}
			b.WriteString(")")
		}
	}
	return b.String()
}

// formatSubqueries of a statement: a line "subquery" and its number for each, in their order, with
// the nodes of its query indented under it.
func formatSubqueries(b *strings.Builder, qs []*Query) {
	for i, q := range qs {
		fmt.Fprint(b, "  subquery ", i+1, "\n")
		formatNode(b, q.Root, 2)
	}
}

// formatResults of a select list or of a RETURNING: each result column with its alias, and a comma
// between two.
func formatResults(results []ResultColumn) string {
	var b strings.Builder
	for i, r := range results {
		if i > 0 {
			b.WriteString(", ")
		}
		switch {
		case r.Star:
			if r.StarTable.Raw != "" {
				b.WriteString(r.StarTable.Raw + ".")
			}
			b.WriteString("*")
		case r.Value == nil:
			b.WriteString(r.Column.Raw)
		default:
			b.WriteString(formatExpr(r.Value))
		}
		if r.Alias != (stmt.Name{}) {
			b.WriteString(" as " + r.Alias.Raw)
		}
	}
	return b.String()
}

// formatReturning of an insert, an update, or a delete: " returning" and its columns, or "" for a
// statement without RETURNING.
func formatReturning(r *Returning) string {
	switch {
	case r == nil:
		return ""
	case r.Star:
		return " returning *"
	case r.Results != nil:
		return " returning " + formatResults(r.Results)
	}
	return " returning " + names(r.Columns)
}

// names ns as the statement writes them, with a comma between two.
func names(ns []stmt.Name) string {
	raw := make([]string, len(ns))
	for i, n := range ns {
		raw[i] = n.Raw
	}
	return strings.Join(raw, ", ")
}

// ifClause of a statement that says it, which [Format] prints, or "".
func ifClause(says bool, clause string) string {
	if says {
		return clause
	}
	return ""
}

func formatExpr(e Expr) string {
	switch e := e.(type) {
	case *Integer:
		return fmt.Sprint(e.Value)
	case *Real:
		// The shortest digits that give the value, with a point or an exponent, so that the text
		// reads as a real: 1.0, -0.0, 1.5, 1e+300.
		text := strconv.FormatFloat(e.Value, 'g', -1, 64)
		if !strings.ContainsAny(text, ".e") {
			text += ".0"
		}
		return text
	case *Text:
		return "'" + strings.ReplaceAll(e.Value, "'", "''") + "'"
	case *Blob:
		return "x'" + hex.EncodeToString(e.Value) + "'"
	case *Null:
		return "null"
	case *Parameter:
		return fmt.Sprint("?", e.Number)
	case *Subquery:
		return fmt.Sprint("(subquery ", e.Number, ")")
	case *Exists:
		return fmt.Sprint("exists (subquery ", e.Number, ")")
	case *Arithmetic:
		return formatArithmetic(e.Expression)
	}
	panic(fmt.Sprintf("engine: an expression of type %T", e))
}

// formatArithmetic of the expression e: a literal as [formatExpr] prints it, a parameter by its
// number, a column as the statement writes it, excluded.c as it writes its two names, a negation
// with a - before its operand, a call with its arguments, a CASE as a statement writes it, and every
// binary operator and comparison in parentheses, so that the text shows the tree, and a test for NULL
// after its operand. OR and AND have all their operands in one pair of parentheses.
func formatArithmetic(e stmt.Expression) string {
	texts := func(es []stmt.Expression) []string {
		texts := make([]string, len(es))
		for i, o := range es {
			texts[i] = formatArithmetic(o)
		}
		return texts
	}
	list := func(es []stmt.Expression, separator string) string { return strings.Join(texts(es), separator) }
	switch e.Kind {
	case stmt.ExprValue:
		return formatExpr(term(stmt.Term{Value: e.Value}))
	case stmt.ExprParameter:
		return fmt.Sprint("?", e.Parameter)
	case stmt.ExprColumn:
		return e.Column.Raw
	case stmt.ExprExcluded:
		return e.Table.Raw + "." + e.Column.Raw
	case stmt.ExprNegate:
		return "-" + formatArithmetic(e.Operands[0])
	case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprConcat:
		return fmt.Sprint("(", formatArithmetic(e.Operands[0]), " ", e.Kind, " ", formatArithmetic(e.Operands[1]), ")")
	case stmt.ExprCall:
		return e.Function.Call(texts(e.Operands)...)
	case stmt.ExprCase, stmt.ExprMatch:
		var b strings.Builder
		b.WriteString("case ")
		operands := e.Operands
		if e.Kind == stmt.ExprMatch {
			b.WriteString(formatArithmetic(operands[0]) + " ")
			operands = operands[1:]
		}
		for ; len(operands) > 1; operands = operands[2:] {
			b.WriteString("when " + formatArithmetic(operands[0]) + " then " + formatArithmetic(operands[1]) + " ")
		}
		if len(operands) > 0 {
			b.WriteString("else " + formatArithmetic(operands[0]) + " ")
		}
		return b.String() + "end"
	case stmt.ExprAggregate:
		if e.Aggregate == stmt.AggCountStar {
			return e.Name.Raw + "(*)"
		}
		if e.Aggregate == stmt.AggCountDistinct {
			var args []string
			for _, o := range e.Operands {
				args = append(args, formatArithmetic(o))
			}
			return fmt.Sprint(e.Name.Raw, "(distinct ", strings.Join(args, ", "), ")")
		}
		return fmt.Sprint(e.Name.Raw, "(", formatArithmetic(e.Operands[0]), formatCallOrder(e.CallOrder(), e.Descending), ")")
	case stmt.ExprWindow:
		if e.Window.Function == stmt.WindowCount {
			return e.Window.Function.String()
		}
		over := "order by "
		if by := e.PartitionBy(); len(by) > 0 {
			over = "partition by " + list(by, ", ") + " " + over
		}
		return fmt.Sprint(e.Window.Function, "() over (", over+formatTerms(e.OrderBy(), e.Window.Descending), ")")
	case stmt.ExprCompare:
		return fmt.Sprint("(", formatArithmetic(e.Operands[0]), " ", e.Operator, " ", formatArithmetic(e.Operands[1]), ")")
	case stmt.ExprIsNull:
		return fmt.Sprint(formatArithmetic(e.Operands[0]), " ", e.Operator)
	case stmt.ExprOr, stmt.ExprAnd:
		return fmt.Sprint("(", list(e.Operands, " "+strings.ToLower(e.Kind.String())+" "), ")")
	case stmt.ExprLike:
		escape := ""
		if len(e.Operands) > 2 {
			escape = " escape " + formatArithmetic(e.Operands[2])
		}
		return fmt.Sprint("(", formatArithmetic(e.Operands[0]), " ", e.Operator, " ", formatArithmetic(e.Operands[1]), escape, ")")
	case stmt.ExprIn:
		if e.Subquery > 0 {
			return fmt.Sprint("(", formatArithmetic(e.Operands[0]), " ", e.Operator, " (subquery ", e.Subquery, "))")
		}
		return fmt.Sprint("(", formatArithmetic(e.Operands[0]), " ", e.Operator, " (", list(e.Operands[1:], ", "), "))")
	}
	panic(fmt.Sprintf("engine: an expression of kind %v", int(e.Kind)))
}

// typeName of a column's type, as SQLite gives it for the declared type of a column of a strict
// table.
func typeName(t s4qlpb.Type) string {
	switch t {
	case s4qlpb.Type_TYPE_INT:
		return "INT"
	case s4qlpb.Type_TYPE_INTEGER:
		return "INTEGER"
	case s4qlpb.Type_TYPE_REAL:
		return "REAL"
	case s4qlpb.Type_TYPE_TEXT:
		return "TEXT"
	case s4qlpb.Type_TYPE_BLOB:
		return "BLOB"
	case expr.ColumnNumber, expr.ColumnMixed:
		// Only a column of a body has one, which a message names.
		return columnClass(t).String()
	}
	panic(fmt.Sprintf("engine: a column of type %v", t))
}

// columnType of the commit format for the type t of a column as the statement declares it. INT and
// INTEGER stay apart, so that replay declares the column as it was declared.
func columnType(t stmt.Type) s4qlpb.Type {
	switch t {
	case stmt.TypeInt:
		return s4qlpb.Type_TYPE_INT
	case stmt.TypeInteger:
		return s4qlpb.Type_TYPE_INTEGER
	case stmt.TypeReal:
		return s4qlpb.Type_TYPE_REAL
	case stmt.TypeText:
		return s4qlpb.Type_TYPE_TEXT
	case stmt.TypeBlob:
		return s4qlpb.Type_TYPE_BLOB
	}
	panic(fmt.Sprintf("engine: a column of type %v", t))
}
