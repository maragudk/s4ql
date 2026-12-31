// Package stmttest is a generator of random statements of slices 1, 2, and 4 to 14, for tests:
// each statement is a text with the typed form of [maragu.dev/s4ql/internal/sql/stmt] that it holds,
// with names from pools, keywords and types in any case, values of every type with weight on their
// edges, and spaces and comments in every gap. The statements of slice 5, of several columns, come
// only when a test asks for them, with [Generator.Columns], those of slice 6, with NULL, with
// [Generator.Nulls], those of slice 7, with WHERE, with [Generator.Conditions] or [Generator.Where],
// the UPDATE and DELETE of slice 8 with [Generator.Changes] or a kind of their own, the CREATE
// INDEX and DROP INDEX of slice 9 with [Generator.Indexes] or a kind of their own, the IF NOT
// EXISTS and IF EXISTS of slice 10 with [Generator.Exists], the DEFAULT of slice 11 with
// [Generator.Defaults], the value on the left of a comparison of slice 12 with [Generator.ValueFirst],
// the ORDER BY and LIMIT of a select of slice 13 with [Generator.OrderBy] or [Generator.Order], and
// the RETURNING of an insert, an update, and a delete of slice 14 with [Generator.Returning].
//
// The generator draws its random numbers from a [Rand] that the test gives it, so that a test
// chooses its seed and its generator of numbers.
package stmttest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"maragu.dev/s4ql/internal/sql/oracle"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite"
)

// Rand is the source of the generator's random numbers, such as a *rand.Rand of math/rand/v2.
type Rand interface {
	// IntN is a number in [0, n).
	IntN(n int) int
	// Uint64 is any number.
	Uint64() uint64
}

// Position of a name in the statements of slices 1, 5, 8, and 9, and of ALTER TABLE. The column of a condition of WHERE,
// in a select, an update, or a delete, is from the pool of SelectColumn.
type Position int

const (
	CreateTable Position = iota
	CreateColumn
	InsertTable
	InsertColumn
	SelectTable
	DropTable
	SelectColumn
	UpdateTable
	UpdateColumn
	DeleteTable
	IndexName
	IndexTable
	IndexColumn
	DropIndex
	AlterTable
	AddedColumn
	RenameTable
	TableTo
	RenameColumn
	ColumnTo
)

// PositionTexts give, for each position, a statement with %v in that position.
var PositionTexts = []string{
	CreateTable:  "create table %v (v int primary key) strict, without rowid",
	CreateColumn: "create table t (%v int primary key) strict, without rowid",
	InsertTable:  "insert into %v (v) values (1)",
	InsertColumn: "insert into t (%v) values (1)",
	SelectTable:  "select * from %v",
	DropTable:    "drop table %v",
	SelectColumn: "select %v from t",
	UpdateTable:  "update %v set v = 1",
	UpdateColumn: "update t set %v = 1",
	DeleteTable:  "delete from %v",
	IndexName:    "create index %v on t (v)",
	IndexTable:   "create index i on %v (v)",
	IndexColumn:  "create index i on t (%v)",
	DropIndex:    "drop index %v",
	AlterTable:   "alter table %v add v int",
	AddedColumn:  "alter table t add column %v int",
	RenameTable:  "alter table %v rename to s4",
	TableTo:      "alter table t rename to %v",
	RenameColumn: "alter table t rename column %v to s4",
	ColumnTo:     "alter table t rename column v to %v",
}

// BasePool of names: plain names, names in double quotes with odd content, names that differ only in
// case, and names close to the reserved ones. SQLite reads each as a name in every position, and the
// pass supports each.
var BasePool = []string{
	"t1", "T1", "a", "A", "_x", "x1$", "été", "ÉTÉ", "Ω", "😀", "x_", "a1b2", "rowid", "oid", "main", "temp",
	"sqlite", "sqlitex", "s4ql", "s4qlx", "pragma_x", "json", "json_eachx", "xsqlite_", "pragma_table_listx",
	`"t1"`, `"T1"`, `"a b"`, `"a""b"`, `""""`, `"select"`, `"from"`, `"x.y"`, `"1"`, `"  "`,
	`"ÆØÅ"`, `"æøå"`, `"t1 "`, `"-- not a comment"`, `"/* x */"`, `"'"`, `"[x]"`, "\"`x`\"", `"a\tb"`,
	`"a;b"`, `"sqlite"`, `"s4ql"`, `"Ｔ１"`, `"` + strings.Repeat("x", 200) + `"`, strings.Repeat("y", 100),
}

// Keywords of SQLite, in lower case.
func Keywords() []string {
	var kws []string
	for _, kw := range sqlite.Keywords() {
		kws = append(kws, strings.ToLower(kw))
	}
	return kws
}

// NamePools gives, for each position, the names of [BasePool] and the keywords of SQLite that SQLite
// reads as a name there. It fails if SQLite does not read a name of BasePool as a name somewhere.
//
// In the select list and in the columns of an index, where SQLite reads some keywords as a value,
// such as NULL and CURRENT_TIME, a keyword is in the pool if SQLite reads it as the name of a column:
// on a table without a column of the name, SQLite gives `no such column` for it.
var NamePools = sync.OnceValues(func() ([][]string, error) {
	c, err := sqlite.Open(":memory:")
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	if err := c.Exec("create table t (x int)"); err != nil {
		return nil, err
	}
	pools := make([][]string, len(PositionTexts))
	for p, text := range PositionTexts {
		pools[p] = BasePool
		for _, n := range BasePool {
			if v := oracle.Judge(fmt.Sprintf(text, n)); v.Kind != oracle.Parses {
				return nil, fmt.Errorf("SQLite does not read %v as a name in %q: %+v", n, text, v)
			}
		}
		for _, kw := range Keywords() {
			if oracle.Judge(fmt.Sprintf(text, kw)).Kind != oracle.Parses {
				continue
			}
			if Position(p) == SelectColumn || Position(p) == IndexColumn {
				s, err := c.Prepare(fmt.Sprintf(text, kw))
				if err == nil {
					_ = s.Finalize()
				}
				var e *sqlite.Error
				if !errors.As(err, &e) || e.Message != "no such column: "+kw {
					continue
				}
			}
			pools[p] = append(slices.Clip(pools[p]), kw)
		}
	}
	return pools, nil
})

// Quote the value of a name as a name in double quotes.
func Quote(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

// Kind of a statement of the slices.
type Kind int

const (
	KindCreateTable Kind = iota
	KindInsert
	KindSelect
	KindDropTable
	KindUpdate
	KindDelete
	KindCreateIndex
	KindDropIndex
	KindAddColumn
)

// Generator of random statements of slices 1, 2, and 4 to 15.
type Generator struct {
	r Rand
	// plan draws the name of the table or the index of a statement, clause whether a create or a drop
	// has the clause of [Generator.Exists], params whether a value is a parameter, and turned whether
	// a comparison has its value on the left. Each is r, unless a [Sequence] gives its generator a
	// stream of its own for it.
	plan, clause, params, turned Rand
	// pools of names, for each [Position].
	pools [][]string
	// Type gives the type of the column of a create table of the table, or is nil for a type at
	// random.
	Type func(table stmt.Name) stmt.Type
	// Value gives the value of an insert into the table, or is nil for a value of a type at random,
	// with weight on the edges of each type.
	Value func(table stmt.Name) stmt.Value
	// Parameters, if not 0, makes one value of an insert in Parameters a plain ? in place of its
	// literal, with the value as its argument, as [Argument] gives it.
	Parameters int
	// Columns, if not 0, makes the generator write the forms of slice 5, with up to Columns columns:
	// a create table of from 1 to Columns columns, with the primary key at any position; an insert of
	// from 1 to Columns values, with a list of as many columns or without a list; and a select of *
	// or of from 1 to Columns+1 names of columns. With 0 it writes only the forms of slices 1, 2, and
	// 4, of one column, each with a list of its one column.
	Columns int
	// Create, if not nil, gives the columns of a create table of the table with [Generator.Columns], in
	// place of columns at random: the raw text of the name of each, its type, and whether it is the
	// primary key, which exactly one of them is, and for a column that is not the key whether it is
	// NOT NULL. The generator writes NOT NULL after such a column if its NotNull says so, and for the
	// key as for columns at random.
	Create func(table stmt.Name) []stmt.Column
	// Insert, if not nil, gives the list of columns of an insert into the table with
	// [Generator.Columns], as the raw text of each name, or nil for an insert without a list, and its
	// values, in place of a list and values at random. A list that it gives is not empty.
	Insert func(table stmt.Name) (list []string, values []stmt.Value)
	// MoreRows, if not nil and with Insert, gives the values of each row after the first of an insert
	// into the table, whose list and first values Insert gave, or nil for an insert of one row. A row is
	// not empty.
	MoreRows func(table stmt.Name, list []string, first []stmt.Value) [][]stmt.Value
	// Conflict, if not nil, gives the ON CONFLICT clause of an insert into the table, after its values
	// and before its RETURNING, and whether it has one: the raw text of the name of each column of its
	// Target, its Action, and for DO UPDATE its assignments and the conditions of its WHERE, as
	// [Generator.Update] gives them, whose trees may hold a column of the row that the insert proposes,
	// an [stmt.ExprExcluded] with the raw text of excluded as its Table and of the name of its column as
	// its Column. The generator writes = or == in each assignment, and a value as a ? now and then, as
	// for an update, the ? of the assignments before those of the conditions.
	Conflict func(table stmt.Name) (stmt.Conflict, bool)
	// Select, if not nil, gives the select list of a select of the table with [Generator.Columns], as
	// the raw text of each name, or nil for *, in place of a select list at random.
	Select func(table stmt.Name) []string
	// Results, if not nil, gives the select list of a select of the table in place of
	// [Generator.Select], or nil to leave it to Select: each result column as *, a column by the raw
	// text of its name, or a value, as Value.Value or as a tree in Value.Expression, which
	// [Generator.given] writes and which may hold at its root a comparison, a test for NULL, or EXISTS
	// of the select that [Generator.Inner] gives by the number of its Subquery; each with the raw text
	// of an alias, which the generator writes after AS, or none. It also reports whether the select
	// has no FROM, and then no WHERE, ORDER BY, or LIMIT either.
	Results func(table stmt.Name) (results []stmt.ResultColumn, without bool)
	// Nulls, if not 0, makes the generator write the forms of slice 6: one column in Nulls of a create
	// table with [Generator.Columns] that is not the primary key, and that [Generator.Create] does not
	// give, is without NOT NULL, and takes NULL, and one value in Nulls of an insert that does not come from [Generator.Insert] is NULL, as a
	// literal or, with [Generator.Parameters], as a ? with a nil argument. With 0 the generator draws as
	// it did before slice 6.
	Nulls int
	// Conditions, if not 0, makes the generator write the WHERE of slice 7: one select in two has a
	// WHERE of from 1 to Conditions conditions joined by AND, unless [Generator.Where] gives them. Each
	// is a column from the pool of [SelectColumn], one time in three that of an earlier condition or
	// of the select list, with one of the spellings of the operators and a value, NULL one time in
	// [Generator.Nulls] and otherwise of a type at random, or with IS NULL or IS NOT NULL. With 0 and
	// Where nil, the generator draws as it did before slice 7.
	Conditions int
	// Where, if not nil, gives the conditions of the WHERE of a select of the table, in place of
	// conditions at random, or nil for a select without WHERE: the raw text of the name of the column
	// of each, its operator, and, for a comparison, its value as Value.Value. The generator writes an
	// operator in any of its spellings, and with [Generator.Parameters] a value as a ? now and then,
	// with the value as its argument, as for an insert. A condition may test an arithmetic expression,
	// its Expression, in place of its column, and its value may be one, Value.Expression, each a tree
	// of columns by the raw text of their names, values, negations, and binary operators, which the
	// generator writes as [Generator.given] says; a comparison whose two sides have a column keeps them
	// on their sides, where neither is a column alone, or the column alone on the left.
	Where func(table stmt.Name) []stmt.Condition
	// Changes, if not 0, makes the generator write the UPDATE and DELETE of slice 8 among the
	// statements of a kind at random: one in Changes is an update or a delete, each one time in two.
	// An update has from 1 to Columns assignments, or 1 without [Generator.Columns], each to another
	// column from the pool of [UpdateColumn], with = or == and a value as a condition has one, unless
	// [Generator.Update] gives them. An update or a delete has a WHERE as a select without
	// [Generator.Where] has one, with [Generator.Conditions], unless its hook gives its conditions. With
	// 0 the generator draws as it did before slice 8; [Generator.StatementOf] and [Generator.CallOf]
	// write an update or a delete whatever Changes is.
	Changes int
	// Update, if not nil, gives the assignments of an update of the table, in place of assignments at
	// random, one or more, each with the raw text of the name of its column and its value as
	// Value.Value or an arithmetic expression as Value.Expression, as [Generator.Where] takes one, and
	// the conditions of its WHERE, as [Generator.Where] gives them, or nil for an
	// update without WHERE. The generator writes = or == in each assignment, and with
	// [Generator.Parameters] a value as a ? now and then, with the value as its argument, as for an
	// insert, the ? of the assignments before those of the conditions.
	Update func(table stmt.Name) ([]stmt.Assignment, []stmt.Condition)
	// Delete, if not nil, gives the conditions of the WHERE of a delete from the table, as
	// [Generator.Where] gives them, or nil for a delete without WHERE, in place of conditions at random.
	Delete func(table stmt.Name) []stmt.Condition
	// Indexes, if not 0, makes the generator write the CREATE INDEX and DROP INDEX of slice 9 among
	// the statements of a kind at random: one in Indexes is a create index or a drop index, each one
	// time in two, after [Generator.Changes] has drawn. A create index has a name from the pool of
	// [IndexName], a table from that of [IndexTable], and from 1 to Columns columns, or 1 without
	// [Generator.Columns], each another column from the pool of [IndexColumn], with ASC, DESC, or
	// neither, unless [Generator.CreateIndex] gives them. A drop index has a name from the pool of
	// [DropIndex]. With 0 the generator draws as it did before slice 9; [Generator.StatementOf] and
	// [Generator.CallOf] write a create index or a drop index whatever Indexes is.
	Indexes int
	// CreateIndex, if not nil, gives the columns of a create index of the name index on the table, in
	// place of columns at random, one or more: the raw text of the name of each, and whether it is
	// Descending. The generator writes ASC or nothing for a column that is not descending.
	CreateIndex func(index, table stmt.Name) []stmt.IndexColumn
	// Adds, if not 0, makes one statement in Adds of a kind at random an ALTER TABLE ADD COLUMN, after
	// [Generator.Indexes] has drawn: of a table from the pool of [AlterTable], and a column from that of
	// [AddedColumn] that [Generator.Added] does not give, of a type at random, with NOT NULL one time
	// in two, a DEFAULT as [Generator.Defaults] says, and PRIMARY KEY one time in eight. With 0 the
	// generator draws nothing for it.
	Adds int
	// Added, if not nil, gives the column of an add column of the table, in place of one at random:
	// the raw text of its name, its type, and its constraints, as [Generator.Create] gives one.
	Added func(table stmt.Name) stmt.Column
	// Exists, if not 0, makes the generator write the IF NOT EXISTS and IF EXISTS of slice 10: one
	// create table or create index in Exists says IF NOT EXISTS, and one drop table or drop index in
	// Exists says IF EXISTS, each with its keywords in any case and gaps between them. With 0 the
	// generator draws as it did before slice 10.
	Exists int
	// Defaults, if not 0, makes the generator write the DEFAULT of slice 11: one column in Defaults of
	// a create table that [Generator.Create] does not give says DEFAULT, with a literal of the type of
	// the column, or NULL one time in [Generator.Nulls] and one time in eight without Nulls, also on
	// the key and on a column that is NOT NULL, before, between, or after its other constraints. A
	// column that Create gives says DEFAULT if its Default has a Value, whatever Defaults is. With 0
	// and no such column the generator draws as it did before slice 11.
	Defaults int
	// ValueFirst, if not 0, makes the generator write the value on the left of a comparison of slice
	// 12: one comparison of a WHERE in ValueFirst, of a select, an update, or a delete, at random or
	// from a hook, is written with its value first, the operator swapped in any of its spellings, and
	// its column on the right, with ValueFirst set in the condition that it gives, which reads as the
	// comparison does with the column first. A comparison that a hook gives with ValueFirst set is
	// written so whatever ValueFirst is. A test for NULL keeps its column on the left. With 0 and no
	// such comparison the generator draws as it did before slice 12.
	ValueFirst int
	// OrderBy, if not 0, makes the generator write the ORDER BY and LIMIT of slice 13 on a select: one
	// select in OrderBy has an ORDER BY of from 1 to Columns+1 columns, or 1 or 2 without
	// [Generator.Columns], each another name from the pool of [SelectColumn], or one time in three
	// that of a column of the select list or of a condition, with ASC, DESC, or neither; and, drawn
	// apart from it, one select in OrderBy has a LIMIT of an integer from 0 to the largest of 64 bits,
	// small ones more often, with leading zeros now and then, or with [Generator.Parameters] a ? now
	// and then, with the integer as its argument, after those of the conditions. [Generator.Order]
	// gives them instead if it is not nil, whatever OrderBy is. With 0 and Order nil, the generator
	// draws as it did before slice 13.
	OrderBy int
	// Order, if not nil, gives the ORDER BY and the LIMIT of a select of the table, in place of ones
	// at random: the columns of ORDER BY, each with the raw text of its name and whether it is
	// Descending, or nil for a select without ORDER BY; and the LIMIT, with its integer as Value.Value,
	// or the zero Term for a select without LIMIT. No two of the columns may be one name. The
	// generator writes ASC or nothing for a column that is not descending.
	Order func(table stmt.Name) ([]stmt.OrderColumn, stmt.Term)
	// Returning, if not 0, makes the generator write the RETURNING of slice 14: one insert, update, or
	// delete in Returning ends with RETURNING and, one time in three, *, and otherwise from 1 to
	// Columns+1 columns, or 1 without [Generator.Columns]. A column is one time in four after the first
	// an earlier column of the clause, as it is written there; otherwise one time in two a column that
	// the statement names before, in the list of an insert, in SET, or in WHERE, where SQLite reads it
	// as a column of a select list; and otherwise a name from the pool of [SelectColumn]. With 0 the
	// generator draws as it did before slice 14. [Generator.Return] gives the RETURNING instead if it
	// is not nil, whatever Returning is.
	Returning int
	// Return, if not nil, gives the RETURNING of an insert, an update, or a delete of the table, in
	// place of one at random: whether the statement has one, and the raw text of the name of each of
	// its columns, in their order and each as often as the clause names it, or nil for *.
	Return func(table stmt.Name) (present bool, columns []string)
	// Subquery, if not 0, makes the generator write the scalar subquery of slice 15: the value of one
	// comparison in Subquery of a WHERE at random, of a select, an update, or a delete, on either side
	// of its column, is a subquery in its place, with its parameters numbered in the order of the
	// text. Its select is of a table that is one time in two that of the statement, where the pool of
	// [SelectTable] has its name, and otherwise from that pool, of a column from the pool of
	// [SelectColumn], or one time in eight *, with a WHERE, an ORDER BY, and a LIMIT as a select at
	// random has them, and no subquery of its own. With 0 the generator draws as it did before slice
	// 15.
	Subquery int
	// Inner, if not nil, gives the select of a subquery of slice 15 that a hook of a WHERE gives as the
	// value of a comparison, by its Term.Subquery, which is a number of the hook's own and not that of
	// the subquery in the text: the raw text of the name of its table and of its one column, or nil
	// Columns for *, its conditions as [Generator.Where] gives them, and its ORDER BY and its LIMIT as
	// [Generator.Order] gives them. The generator writes it in parentheses in place of the value, and
	// numbers it among the subqueries of the statement in the order of the text.
	Inner func(n int) stmt.Select
	// Expression, if not 0, makes the generator write the arithmetic expressions of the piece of work
	// arithmetic, of +, -, *, /, and a negation, on columns from the pool of [SelectColumn], integer
	// and real literals, and, with [Generator.Parameters], parameters, up to three levels of operators
	// deep, with parentheses where SQLite needs them and now and then where it does not. One value of
	// an assignment at random of an update in Expression is an expression, or one time in four a
	// column alone. One comparison of a WHERE at random in Expression tests an expression of its
	// column, compared with a value without a column, and, drawn apart from that, the value of one
	// comparison at random in Expression is an expression, with a column or without one where the
	// comparison tests a column alone. With 0 the generator draws as it did before arithmetic.
	Expression int
	// subqueries of the statement that the generator writes, in the order of the text, and inner
	// reports whether it writes the select of one.
	subqueries []stmt.Select
	inner      bool
	// last is the start of the last value of the select list that [Generator.results] wrote, where it
	// has no alias and SQLite names it by its text, or -1.
	last int
	// open reports whether the last token of an expression is an opening parenthesis.
	open bool
	// literals reports whether the generator writes the expression of a DEFAULT, whose values are all
	// literals, as [Generator.withDefaultExpression] says.
	literals bool
	b        strings.Builder
}

// NewGenerator with the random numbers of r and a pool of names for each [Position]. Each name of a
// pool must be one that SQLite reads as a name in its position, and that the pass supports.
func NewGenerator(r Rand, pools [][]string) *Generator {
	return &Generator{r: r, plan: r, clause: r, params: r, turned: r, pools: pools}
}

// gaps between tokens. None starts with "-", so that a gap after a minus sign does not make it a
// comment.
var gaps = []string{" ", "  ", "\n", "\t", "\r\n", "\f", "/* c */", "/**/", "/* a\nb */", " /*-*/ ", " -- c\n", "\n--\n"}

// gap writes the text between two tokens: required if the tokens would run together without it.
func (g *Generator) gap(required bool) {
	if !required && g.r.IntN(3) == 0 {
		return
	}
	for {
		g.b.WriteString(gaps[g.r.IntN(len(gaps))])
		if g.r.IntN(4) != 0 {
			return
		}
	}
}

// keyword written in a random case.
func (g *Generator) keyword(w string) {
	switch g.r.IntN(3) {
	case 0:
		g.b.WriteString(w)
	case 1:
		g.b.WriteString(strings.ToUpper(w))
	default:
		for _, c := range w {
			if g.r.IntN(2) == 0 {
				c = []rune(strings.ToUpper(string(c)))[0]
			}
			g.b.WriteRune(c)
		}
	}
}

// punct writes a token that is not a word.
func (g *Generator) punct(p string) {
	g.b.WriteString(p)
}

// name written for the position p, with its value, as [Generator.pick] picks it.
func (g *Generator) name(p Position) stmt.Name {
	return g.write(g.pick(p))
}

// pick a name for the position p: its raw text. A bare name is in upper case one time in three, which
// is another name for a name with letters outside ASCII.
func (g *Generator) pick(p Position) string {
	pool := g.pools[p]
	raw := pool[g.plan.IntN(len(pool))]
	if raw[0] != '"' && g.plan.IntN(3) == 0 {
		raw = strings.ToUpper(raw)
	}
	return raw
}

// pickOther picks a name for the position p, as [Generator.pick] does, that SQLite does not take for
// any name of seen, by their folds. It gives "" if it finds none after a hundred tries.
func (g *Generator) pickOther(p Position, seen map[string]bool) string {
	for range 100 {
		raw := g.pick(p)
		if n := nameOf(raw, 0); !seen[n.Fold()] {
			return raw
		}
	}
	return ""
}

// write the name raw, and give it with its value and offset.
func (g *Generator) write(raw string) stmt.Name {
	n := nameOf(raw, g.b.Len())
	g.b.WriteString(raw)
	return n
}

// nameOf the raw text of a name at the offset: its value is the text without its double quotes, with
// "" read as ".
func nameOf(raw string, offset int) stmt.Name {
	value := raw
	if raw[0] == '"' {
		value = strings.ReplaceAll(raw[1:len(raw)-1], `""`, `"`)
	}
	return stmt.Name{Raw: raw, Value: value, Offset: offset}
}

// value of an insert into the table: NULL one time in [Generator.Nulls], and otherwise from
// [Generator.Value], or of a type at random.
func (g *Generator) value(table stmt.Name) stmt.Value {
	if g.Nulls > 0 && g.r.IntN(g.Nulls) == 0 {
		return stmt.Null{}
	}
	if g.Value != nil {
		return g.Value(table)
	}
	return ValueOf(g.r, Types[1+g.r.IntN(len(Types)-1)])
}

// columnType of a create table of the table: from [Generator.Type], or at random.
func (g *Generator) columnType(table stmt.Name) stmt.Type {
	if g.Type != nil {
		return g.Type(table)
	}
	return Types[g.r.IntN(len(Types))]
}

// columns of a create table of the table, of slice 5: from 1 to [Generator.Columns] of them, with
// the primary key at any position, which says NOT NULL too before PRIMARY KEY one time in three and
// after it one time in three, and every other column NOT NULL, but for one in [Generator.Nulls].
// Their names are from the pool of [CreateColumn], so that two of them can have one name, which
// SQLite refuses. [Generator.Create] can give the names, the types, the key, and which other columns
// are NOT NULL instead.
func (g *Generator) columns(table stmt.Name) []stmt.Column {
	var shapes []stmt.Column
	if g.Create != nil {
		shapes = g.Create(table)
	} else {
		n := 1 + g.r.IntN(g.Columns)
		key := g.r.IntN(n)
		shapes = make([]stmt.Column, n)
		for i := range shapes {
			shapes[i].PrimaryKey = i == key
		}
	}
	var columns []stmt.Column
	for i, shape := range shapes {
		if i > 0 {
			g.gap(false)
			g.punct(",")
			g.gap(false)
		}
		c := stmt.Column{PrimaryKey: shape.PrimaryKey}
		if g.Create != nil {
			c.Name = g.write(shape.Name.Raw)
		} else {
			c.Name = g.name(CreateColumn)
		}
		g.gap(true)
		if g.Create != nil {
			c.Type = shape.Type
		} else {
			c.Type = g.columnType(table)
		}
		g.keyword(strings.ToLower(c.Type.String()))
		notNull := func() {
			g.gap(true)
			g.keyword("not")
			g.gap(true)
			g.keyword("null")
			c.NotNull = true
		}
		primaryKey := func() {
			g.gap(true)
			g.keyword("primary")
			g.gap(true)
			g.keyword("key")
		}
		var constraints []func()
		switch {
		case !c.PrimaryKey && g.Create != nil && !shape.NotNull:
			// The column takes NULL, as the hook gives it.
		case !c.PrimaryKey && g.Create == nil && g.Nulls > 0 && g.r.IntN(g.Nulls) == 0:
			// The column takes NULL.
		case !c.PrimaryKey:
			constraints = []func(){notNull}
		case g.r.IntN(3) == 0:
			constraints = []func(){notNull, primaryKey}
		case g.r.IntN(2) == 0:
			constraints = []func(){primaryKey, notNull}
		default:
			constraints = []func(){primaryKey}
		}
		var given stmt.Value
		if g.Create != nil {
			given = shape.Default.Value
		}
		if g.Create != nil && shape.Default.Expression.Present() {
			constraints = g.withDefaultExpression(&c, shape.Default.Expression, constraints)
		} else {
			constraints = g.withDefault(&c, given, constraints)
		}
		for _, f := range constraints {
			f()
		}
		columns = append(columns, c)
	}
	return columns
}

// addedColumn of an add column of the table, with COLUMN before it one time in two, and always before
// a column of that name.
func (g *Generator) addedColumn(table stmt.Name) stmt.Column {
	var c, given stmt.Column
	var raw string
	if g.Added != nil {
		given = g.Added(table)
		raw = given.Name.Raw
	} else {
		raw = g.pick(AddedColumn)
		given = stmt.Column{Type: g.columnType(table), NotNull: g.r.IntN(2) == 0, PrimaryKey: g.r.IntN(8) == 0}
	}
	if strings.EqualFold(raw, "column") || g.r.IntN(2) == 0 {
		g.keyword("column")
		g.gap(true)
	}
	c.Name = g.write(raw)
	c.Type = given.Type
	g.gap(true)
	g.keyword(strings.ToLower(c.Type.String()))
	var constraints []func()
	if given.NotNull {
		constraints = append(constraints, func() {
			g.gap(true)
			g.keyword("not")
			g.gap(true)
			g.keyword("null")
			c.NotNull = true
		})
	}
	if given.PrimaryKey {
		constraints = append(constraints, func() {
			g.gap(true)
			g.keyword("primary")
			g.gap(true)
			g.keyword("key")
			c.PrimaryKey = true
		})
	}
	if given.Default.Expression.Present() {
		constraints = g.withDefaultExpression(&c, given.Default.Expression, constraints)
	} else {
		constraints = g.withDefault(&c, given.Default.Value, constraints)
	}
	for _, f := range constraints {
		f()
	}
	return c
}

// withDefault gives the constraints of the column c with its DEFAULT among them, at a place at
// random, if it has one: of the value given, or with [Generator.Defaults] one time in Defaults
// without a value given, as [Generator.Defaults] says, and the constraints as they are otherwise.
// The DEFAULT, when it is written, sets the Default of c.
func (g *Generator) withDefault(c *stmt.Column, given stmt.Value, constraints []func()) []func() {
	v := given
	if v == nil && g.Create == nil && g.Defaults > 0 && g.r.IntN(g.Defaults) == 0 {
		switch {
		case g.Nulls > 0 && g.r.IntN(g.Nulls) == 0, g.Nulls == 0 && g.r.IntN(8) == 0:
			v = stmt.Null{}
		default:
			if v = ValueOf(g.r, c.Type); v == stmt.Real(0) {
				// A DEFAULT is not negative zero.
				v = stmt.Real(0)
			}
		}
	}
	if v == nil {
		return constraints
	}
	write := func() {
		g.gap(true)
		g.keyword("default")
		g.gap(true)
		value, span := g.literal(v)
		c.Default = stmt.Default{Value: value, Span: span}
	}
	return slices.Insert(constraints, g.r.IntN(len(constraints)+1), write)
}

// withDefaultExpression gives the constraints of the column c with the DEFAULT of the expression e
// among them, at a place at random: the expression in parentheses, with gaps inside them, its values
// as literals, as [Generator.given] writes it, since a parameter there is not constant. The DEFAULT,
// when it is written, sets the Default of c, whose span is the text between the parentheses without
// the spaces at its ends, as SQLite keeps it.
func (g *Generator) withDefaultExpression(c *stmt.Column, e stmt.Expression, constraints []func()) []func() {
	write := func() {
		g.gap(true)
		g.keyword("default")
		g.gap(false)
		g.openParen()
		start := g.b.Len()
		g.gap(false)
		g.literals = true
		x, _ := g.given(e, 0, false, nil)
		g.literals = false
		g.gap(false)
		end := g.b.Len()
		g.punct(")")
		src := g.b.String()
		for start < end && isSpace(src[start]) {
			start++
		}
		for start < end && isSpace(src[end-1]) {
			end--
		}
		c.Default = stmt.Default{Expression: x, Span: stmt.Span{Start: start, End: end}}
	}
	return slices.Insert(constraints, g.r.IntN(len(constraints)+1), write)
}

// isSpace reports whether c is one of SQLite's six ASCII whitespace bytes: space, tab, line feed,
// vertical tab, form feed, or carriage return.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// columnList of an insert of slice 5, with the gaps around it, before VALUES: none one time in three,
// and otherwise n names from the pool of [InsertColumn], of which no two are one name to SQLite. If
// the pool runs out of other names, the list is shorter, and the insert has more values than columns,
// which SQLite refuses once it has found the table.
func (g *Generator) columnList(n int) []stmt.Name {
	if g.r.IntN(3) == 0 {
		g.gap(true)
		return nil
	}
	g.gap(false)
	g.punct("(")
	g.gap(false)
	seen := map[string]bool{}
	var names []stmt.Name
	for i := range n {
		raw := g.pickOther(InsertColumn, seen)
		if raw == "" {
			break
		}
		if i > 0 {
			g.gap(false)
			g.punct(",")
			g.gap(false)
		}
		name := g.write(raw)
		seen[name.Fold()] = true
		names = append(names, name)
	}
	g.gap(false)
	g.punct(")")
	g.gap(false)
	return names
}

// list of the columns of an insert of slice 5 with the names raws, as [Generator.columnList] writes
// one, or with the gap of no list if raws is nil.
func (g *Generator) list(raws []string) []stmt.Name {
	if raws == nil {
		g.gap(true)
		return nil
	}
	g.gap(false)
	g.punct("(")
	g.gap(false)
	var names []stmt.Name
	for i, raw := range raws {
		if i > 0 {
			g.gap(false)
			g.punct(",")
			g.gap(false)
		}
		names = append(names, g.write(raw))
	}
	g.gap(false)
	g.punct(")")
	g.gap(false)
	return names
}

// resultColumnsOf a select of slice 5 with the names raws, with the gaps around them, as
// [Generator.resultColumns] writes them.
func (g *Generator) resultColumnsOf(raws []string) []stmt.Name {
	var names []stmt.Name
	for i, raw := range raws {
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(true)
		names = append(names, g.write(raw))
	}
	g.gap(true)
	return names
}

// resultColumns of a select of slice 5, with the gaps around them: from 1 to [Generator.Columns]+1
// names from the pool of [SelectColumn], of which one in four after the first is the name of an
// earlier one, as it is written there.
func (g *Generator) resultColumns() []stmt.Name {
	var names []stmt.Name
	for i := range 1 + g.r.IntN(g.Columns+1) {
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(true)
		if i > 0 && g.r.IntN(4) == 0 {
			names = append(names, g.write(names[g.r.IntN(len(names))].Raw))
			continue
		}
		names = append(names, g.name(SelectColumn))
	}
	g.gap(true)
	return names
}

// literal of the value v, with its span, and the value that SQLite gives it, as [Literal] writes
// it.
func (g *Generator) literal(v stmt.Value) (stmt.Value, stmt.Span) {
	start := g.b.Len()
	text, value := Literal(g.r, v)
	g.b.WriteString(text)
	return value, stmt.Span{Start: start, End: g.b.Len()}
}

// term of the value v, after the arguments args of the parameters before it: one time in
// [Generator.Parameters] a ? with the argument of v, as [Argument] gives it, added to args, and
// otherwise the literal of v.
func (g *Generator) term(v stmt.Value, args []any) (stmt.Term, []any) {
	var term stmt.Term
	if g.Parameters > 0 && g.params.IntN(g.Parameters) == 0 {
		term.Parameter, term.Span = len(args)+1, stmt.Span{Start: g.b.Len(), End: g.b.Len() + 1}
		g.punct("?")
		return term, append(args, Argument(v))
	}
	term.Value, term.Span = g.literal(v)
	return term, args
}

// operators of a condition, and the spellings of each.
var operators = []struct {
	op        stmt.Operator
	spellings []string
}{
	{stmt.OpEqual, []string{"=", "=="}}, {stmt.OpNotEqual, []string{"!=", "<>"}}, {stmt.OpLess, []string{"<"}},
	{stmt.OpLessOrEqual, []string{"<="}}, {stmt.OpGreater, []string{">"}}, {stmt.OpGreaterOrEqual, []string{">="}},
	{stmt.OpIsNull, nil}, {stmt.OpIsNotNull, nil},
}

// spelling at random of the operator of a comparison op.
func (g *Generator) spelling(op stmt.Operator) string {
	for _, o := range operators {
		if o.op == op && o.spellings != nil {
			return o.spellings[g.r.IntN(len(o.spellings))]
		}
	}
	panic(fmt.Sprintf("stmttest: no operator %v", op))
}

// where of the select s, of slice 7, after the name of its table, after the arguments args of the
// parameters before it, and the arguments with those of its own: the conditions that [Generator.Where] gives, or with [Generator.Conditions] one time in
// two conditions at random, or none.
func (g *Generator) where(s *stmt.Select, args []any) ([]stmt.Condition, []any) {
	if g.Where != nil {
		return g.conditions(g.Where(s.Table), false, s.Table, s.Columns, args)
	}
	return g.conditions(g.randomConditions(), true, s.Table, s.Columns, args)
}

// randomConditions of a WHERE: with [Generator.Conditions] one time in two from 1 to Conditions of
// them, which are zero conditions for [Generator.conditions] to draw, and otherwise none.
func (g *Generator) randomConditions() []stmt.Condition {
	if g.Conditions > 0 && g.r.IntN(2) == 0 {
		return make([]stmt.Condition, 1+g.r.IntN(g.Conditions))
	}
	return nil
}

// conditions of a WHERE of the table, written with WHERE before them if there are any, after the
// arguments args of the parameters before them, and the arguments with those of theirs. The
// conditions are given, or, if random, drawn at random, as many as given has, with the columns of
// the statement before the WHERE, and with [Generator.Subquery] a subquery now and then as the value
// of a comparison, which the generator adds to its subqueries.
func (g *Generator) conditions(given []stmt.Condition, random bool, table stmt.Name, columns []stmt.Name, args []any) ([]stmt.Condition, []any) {
	if len(given) == 0 {
		return nil, args
	}
	g.gap(true)
	g.keyword("where")
	var conditions []stmt.Condition
	for i, c := range given {
		if i > 0 {
			g.gap(true)
			g.keyword("and")
		}
		g.gap(true)
		if !random && c.Operator == stmt.OpExists {
			// EXISTS and the select that [Generator.Inner] gives.
			q := g.Inner(c.Value.Subquery)
			start := g.b.Len()
			g.keyword("exists")
			g.gap(false)
			w := stmt.Condition{Operator: stmt.OpExists}
			w.Value, args = g.subquery(table, &q, args)
			w.Value.Span.Start = start
			conditions = append(conditions, w)
			continue
		}
		if random {
			c = g.condition(columns, conditions)
		}
		test := c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull
		// With Expression, a comparison at random tests an expression of its column, and a hook can
		// give one.
		subject := !test && random && g.Expression > 0 && g.r.IntN(g.Expression) == 0
		given := !random && c.Expression.Present()
		turn := !test && (c.ValueFirst || g.ValueFirst > 0 && g.turned.IntN(g.ValueFirst) == 0)
		if !random && c.Value.Expression.HasColumn() && (given || c.Value.Expression.Kind == stmt.ExprColumn) {
			// The pass tests the left side of two that both have a column, where neither or both are a
			// column alone, so such a comparison keeps its sides.
			turn = false
		}
		if turn {
			// The value on the left, the operator swapped, and the column on the right, which reads as
			// the condition c.
			w := stmt.Condition{Operator: c.Operator, ValueFirst: true}
			w.Value, args = g.conditionValue(random, table, c.Value, !subject, args)
			g.gap(false)
			g.punct(g.spelling(c.Operator.Swapped()))
			g.gap(false)
			switch {
			case subject:
				w.Expression, args = g.subjectOf(c.Column.Raw, args)
			case given:
				w.Expression, args = g.given(c.Expression, 0, false, args)
			default:
				w.Column = g.write(c.Column.Raw)
			}
			conditions = append(conditions, w)
			continue
		}
		w := stmt.Condition{Operator: c.Operator}
		switch {
		case subject:
			w.Expression, args = g.subjectOf(c.Column.Raw, args)
		case given:
			w.Expression, args = g.given(c.Expression, 0, false, args)
		default:
			w.Column = g.write(c.Column.Raw)
		}
		if test {
			g.gap(true)
			g.keyword("is")
			if c.Operator == stmt.OpIsNotNull {
				g.gap(true)
				g.keyword("not")
			}
			g.gap(true)
			g.keyword("null")
		} else {
			g.gap(false)
			g.punct(g.spelling(c.Operator))
			g.gap(false)
			w.Value, args = g.conditionValue(random, table, c.Value, !subject, args)
		}
		conditions = append(conditions, w)
	}
	return conditions, args
}

// conditionValue of a comparison of a WHERE of the table, after the arguments args of the
// parameters before it: if random, one time in [Generator.Subquery] a subquery, as
// [Generator.subquery] writes it, outside the select of a subquery; if not random, the subquery that
// [Generator.Inner] gives for a given term that names one, outside the select of a subquery; if
// random, one time in [Generator.Expression] an expression, with a column or without one if columns,
// and otherwise without one; and otherwise the term of the value of given, as [Generator.term] writes
// it. It gives the arguments with those of the value.
func (g *Generator) conditionValue(random bool, table stmt.Name, given stmt.Term, columns bool, args []any) (stmt.Term, []any) {
	switch {
	case random && g.Subquery > 0 && !g.inner && g.r.IntN(g.Subquery) == 0:
		return g.subquery(table, nil, args)
	case !random && given.Subquery > 0 && g.Inner != nil && !g.inner:
		q := g.Inner(given.Subquery)
		return g.subquery(table, &q, args)
	case random && g.Expression > 0 && g.r.IntN(g.Expression) == 0:
		if columns {
			return g.expressionTerm(anyColumn, false, args)
		}
		return g.expressionTerm(noColumn, false, args)
	case !random && given.Expression.Present():
		return g.givenTerm(given.Expression, args)
	}
	return g.term(given.Value, args)
}

// subquery of slice 15 in the WHERE of the table, after the arguments args of the parameters before
// it: its select in parentheses, which it adds to the subqueries of the statement, as given says, or
// at random as [Generator.Subquery] says if given is nil. It gives the term that names it, and the
// arguments with those of its select.
func (g *Generator) subquery(table stmt.Name, given *stmt.Select, args []any) (stmt.Term, []any) {
	start := g.b.Len()
	g.punct("(")
	g.gap(false)
	q := stmt.Select{Span: stmt.Span{Start: g.b.Len()}}
	g.keyword("select")
	switch {
	case given != nil && given.Results != nil:
		// The select list of the subquery of EXISTS, which has no alias.
		last := g.last
		q.Columns, q.Results, args = g.results(given.Results, args, false)
		g.last = last
	case given != nil && given.Columns == nil || given == nil && g.r.IntN(8) == 0:
		g.gap(false)
		g.punct("*")
		g.gap(false)
	default:
		g.gap(true)
		if given != nil {
			q.Columns = []stmt.Name{g.write(given.Columns[0].Raw)}
		} else {
			q.Columns = []stmt.Name{g.name(SelectColumn)}
		}
		g.gap(true)
	}
	g.keyword("from")
	g.gap(true)
	switch {
	case given != nil:
		q.Table = g.write(given.Table.Raw)
	case g.r.IntN(2) == 0 && (slices.Contains(g.pools[SelectTable], table.Raw) || slices.Contains(g.pools[SelectTable], strings.ToLower(table.Raw))):
		q.Table = g.write(table.Raw)
	default:
		q.Table = g.name(SelectTable)
	}
	g.inner = true
	// The hook of ORDER BY and LIMIT gives those of a statement, so the subquery draws its own, or
	// has those given.
	order := g.Order
	if given != nil {
		q.Where, args = g.conditions(given.Where, false, q.Table, q.Columns, args)
		g.Order = func(stmt.Name) ([]stmt.OrderColumn, stmt.Term) { return given.OrderBy, given.Limit }
	} else {
		q.Where, args = g.conditions(g.randomConditions(), true, q.Table, q.Columns, args)
		g.Order = nil
	}
	q.OrderBy, q.Limit, args = g.order(&q, args)
	g.Order = order
	g.inner = false
	q.Span.End = g.b.Len()
	g.gap(false)
	g.punct(")")
	g.subqueries = append(g.subqueries, q)
	return stmt.Term{Subquery: len(g.subqueries), Span: stmt.Span{Start: start, End: g.b.Len()}}, args
}

// condition at random of a select with the select list columns, after the conditions before: a
// column from the pool of [SelectColumn], or one time in three that of an earlier condition or of the
// select list, with an operator at random, and for a comparison a value, NULL one time in
// [Generator.Nulls] and otherwise of a type at random. Only the raw text of the name of its column
// is set.
func (g *Generator) condition(columns []stmt.Name, before []stmt.Condition) stmt.Condition {
	names := slices.Clone(columns)
	for _, c := range before {
		// A condition that tests an expression has no column of its own.
		if c.Column.Raw != "" {
			names = append(names, c.Column)
		}
	}
	var c stmt.Condition
	if len(names) > 0 && g.r.IntN(3) == 0 {
		c.Column.Raw = names[g.r.IntN(len(names))].Raw
	} else {
		c.Column.Raw = g.pick(SelectColumn)
	}
	c.Operator = operators[g.r.IntN(len(operators))].op
	if c.Operator != stmt.OpIsNull && c.Operator != stmt.OpIsNotNull {
		c.Value.Value = g.randomValue()
	}
	return c
}

// randomValue of a condition or an assignment: NULL one time in [Generator.Nulls], and otherwise of a
// type at random, as [Generator.value] draws a value without [Generator.Value], which gives values of
// an insert.
func (g *Generator) randomValue() stmt.Value {
	if g.Nulls > 0 && g.r.IntN(g.Nulls) == 0 {
		return stmt.Null{}
	}
	return ValueOf(g.r, Types[1+g.r.IntN(len(Types)-1)])
}

// update of the table, of slice 8, after SET, and the arguments of its parameters: the assignments
// and the conditions that [Generator.Update] gives, or assignments at random and conditions as for a
// select without [Generator.Where].
func (g *Generator) update(c *stmt.Update) []any {
	var given []stmt.Assignment
	var where []stmt.Condition
	if g.Update != nil {
		given, where = g.Update(c.Table)
	} else {
		given = make([]stmt.Assignment, 1+g.r.IntN(max(g.Columns, 1)))
	}
	seen := map[string]bool{}
	var args []any
	for i, a := range given {
		if g.Update == nil {
			raw := g.pickOther(UpdateColumn, seen)
			if raw == "" {
				break
			}
			a = stmt.Assignment{Column: stmt.Name{Raw: raw}, Value: stmt.Term{Value: g.randomValue()}}
		}
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(true)
		w := stmt.Assignment{Column: g.write(a.Column.Raw)}
		seen[w.Column.Fold()] = true
		g.gap(false)
		if g.r.IntN(4) == 0 {
			g.punct("==")
		} else {
			g.punct("=")
		}
		g.gap(false)
		switch {
		case g.Update == nil && g.Expression > 0 && g.r.IntN(g.Expression) == 0:
			w.Value, args = g.expressionTerm(anyColumn, true, args)
		case a.Value.Expression.Present():
			w.Value, args = g.givenTerm(a.Value.Expression, args)
		default:
			w.Value, args = g.term(a.Value.Value, args)
		}
		c.Set = append(c.Set, w)
	}
	// A condition at random can test a column of the assignments that SQLite reads as a column in
	// WHERE too: some keywords, such as CURRENT_DATE, are names after SET and values in WHERE.
	var columns []stmt.Name
	for _, a := range c.Set {
		if raw := a.Column.Raw; slices.Contains(g.pools[SelectColumn], raw) || slices.Contains(g.pools[SelectColumn], strings.ToLower(raw)) {
			columns = append(columns, a.Column)
		}
	}
	if g.Update != nil {
		c.Where, args = g.conditions(where, false, c.Table, columns, args)
	} else {
		c.Where, args = g.conditions(g.randomConditions(), true, c.Table, columns, args)
	}
	c.Subqueries = g.subqueries
	return args
}

// conflict clause of an insert into the table, after its values and the arguments args of their
// parameters, as [Generator.Conflict] gives it in given: ON CONFLICT, the columns of the target in
// parentheses, and DO NOTHING, or DO UPDATE SET with the assignments and the WHERE of given. It gives
// the typed form of the clause and the arguments with those of its parameters.
func (g *Generator) conflict(table stmt.Name, given stmt.Conflict, args []any) (stmt.Conflict, []any) {
	g.gap(true)
	c := stmt.Conflict{Span: stmt.Span{Start: g.b.Len()}, Action: given.Action}
	g.keyword("on")
	g.gap(true)
	g.keyword("conflict")
	g.gap(false)
	g.punct("(")
	for i, n := range given.Target {
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(false)
		c.Target = append(c.Target, g.write(n.Raw))
	}
	g.gap(false)
	g.punct(")")
	g.gap(false)
	g.keyword("do")
	g.gap(true)
	if given.Action == stmt.DoNothing {
		g.keyword("nothing")
		c.Span.End = g.b.Len()
		return c, args
	}
	g.keyword("update")
	g.gap(true)
	g.keyword("set")
	for i, a := range given.Set {
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(true)
		w := stmt.Assignment{Column: g.write(a.Column.Raw)}
		g.gap(false)
		if g.r.IntN(4) == 0 {
			g.punct("==")
		} else {
			g.punct("=")
		}
		g.gap(false)
		if a.Value.Expression.Present() {
			w.Value, args = g.givenTerm(a.Value.Expression, args)
		} else {
			w.Value, args = g.term(a.Value.Value, args)
		}
		c.Set = append(c.Set, w)
	}
	c.Where, args = g.conditions(given.Where, false, table, nil, args)
	c.Span.End = g.b.Len()
	return c, args
}

// order of the select s, of slice 13, after its WHERE, after the arguments args of the parameters
// before it, and the arguments with that of its LIMIT: the ORDER BY and the LIMIT that
// [Generator.Order] gives, or with [Generator.OrderBy] ones at random, or none, without a draw.
func (g *Generator) order(s *stmt.Select, args []any) ([]stmt.OrderColumn, stmt.Term, []any) {
	var given []stmt.OrderColumn
	var limit stmt.Term
	random := g.Order == nil
	switch {
	case g.Order != nil:
		given, limit = g.Order(s.Table)
	case g.OrderBy > 0:
		if g.r.IntN(g.OrderBy) == 0 {
			given = make([]stmt.OrderColumn, 1+g.r.IntN(max(g.Columns, 1)+1))
		}
		if g.r.IntN(g.OrderBy) == 0 {
			limit.Value = g.limitValue()
		}
	default:
		return nil, stmt.Term{}, args
	}
	// A column at random is one time in three a column of the select list or of a condition.
	var named []stmt.Name
	named = append(named, s.Columns...)
	for _, c := range s.Where {
		if c.Column.Raw != "" {
			named = append(named, c.Column)
		}
	}
	var columns []stmt.OrderColumn
	seen := map[string]bool{}
	for i, c := range given {
		if random {
			var others []string
			for _, n := range named {
				if !seen[n.Fold()] {
					others = append(others, n.Raw)
				}
			}
			raw := ""
			if len(others) > 0 && g.r.IntN(3) == 0 {
				raw = others[g.r.IntN(len(others))]
			} else if raw = g.pickOther(SelectColumn, seen); raw == "" {
				break
			}
			c = stmt.OrderColumn{Name: stmt.Name{Raw: raw}, Descending: g.r.IntN(3) == 0}
		}
		if i == 0 {
			g.gap(true)
			g.keyword("order")
			g.gap(true)
			g.keyword("by")
			g.gap(true)
		} else {
			g.gap(false)
			g.punct(",")
			g.gap(false)
		}
		w := stmt.OrderColumn{Name: g.write(c.Name.Raw), Descending: c.Descending}
		seen[w.Name.Fold()] = true
		// SQLite takes a name for the first alias of the select list that it is before a column.
		w.Result = 1 + slices.IndexFunc(s.Results, func(r stmt.ResultColumn) bool { return r.Alias.Raw != "" && r.Alias.Fold() == w.Name.Fold() })
		switch {
		case w.Descending:
			g.gap(true)
			g.keyword("desc")
		case g.r.IntN(2) == 0:
			g.gap(true)
			g.keyword("asc")
		}
		columns = append(columns, w)
	}
	if limit.Value == nil {
		return columns, stmt.Term{}, args
	}
	g.gap(true)
	g.keyword("limit")
	g.gap(true)
	if g.Parameters > 0 && g.params.IntN(g.Parameters) == 0 {
		v := limit.Value
		limit = stmt.Term{Parameter: len(args) + 1, Span: stmt.Span{Start: g.b.Len(), End: g.b.Len() + 1}}
		g.punct("?")
		return columns, limit, append(args, Argument(v))
	}
	digits := fmt.Sprint(limit.Value)
	if g.r.IntN(4) == 0 {
		digits = strings.Repeat("0", 1+g.r.IntN(30)) + digits
	}
	limit.Span = stmt.Span{Start: g.b.Len(), End: g.b.Len() + len(digits)}
	g.b.WriteString(digits)
	return columns, limit, args
}

// limitValue at random of a LIMIT: an integer from 0 to the largest of 64 bits, from 0 to 5 one time
// in two, and otherwise one of [Integer] with its bits turned over if it is negative.
func (g *Generator) limitValue() stmt.Value {
	if g.r.IntN(2) == 0 {
		return stmt.Integer(g.r.IntN(6))
	}
	i := Integer(g.r)
	if i < 0 {
		i = ^i
	}
	return stmt.Integer(i)
}

// returning writes the RETURNING of an insert, an update, or a delete of table, of slice 14, after
// the rest of the statement, which names the columns named: the one that [Generator.Return] gives,
// or one time in [Generator.Returning] one at random; and gives it, or the zero Returning, without a
// draw if Return is nil and Returning is 0.
func (g *Generator) returning(table stmt.Name, named []stmt.Name) stmt.Returning {
	if g.Return != nil {
		present, given := g.Return(table)
		if !present {
			return stmt.Returning{}
		}
		g.gap(true)
		r := stmt.Returning{Span: stmt.Span{Start: g.b.Len()}}
		g.keyword("returning")
		if given == nil {
			g.gap(false)
			g.punct("*")
		}
		for i, raw := range given {
			if i > 0 {
				g.gap(false)
				g.punct(",")
			}
			g.gap(true)
			r.Columns = append(r.Columns, g.write(raw))
		}
		r.Span.End = g.b.Len()
		return r
	}
	if g.Returning == 0 || g.r.IntN(g.Returning) != 0 {
		return stmt.Returning{}
	}
	// A column that the statement names before is one of the select list only where SQLite reads it
	// as a column there: some keywords, such as CURRENT_DATE, are names after SET and values in a
	// select list.
	var columns []string
	for _, n := range named {
		if slices.Contains(g.pools[SelectColumn], n.Raw) || slices.Contains(g.pools[SelectColumn], strings.ToLower(n.Raw)) {
			columns = append(columns, n.Raw)
		}
	}
	g.gap(true)
	r := stmt.Returning{Span: stmt.Span{Start: g.b.Len()}}
	g.keyword("returning")
	if g.r.IntN(3) == 0 {
		g.gap(false)
		g.punct("*")
		r.Span.End = g.b.Len()
		return r
	}
	for i := range 1 + g.r.IntN(g.Columns+1) {
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(true)
		switch {
		case i > 0 && g.r.IntN(4) == 0:
			r.Columns = append(r.Columns, g.write(r.Columns[g.r.IntN(len(r.Columns))].Raw))
		case len(columns) > 0 && g.r.IntN(2) == 0:
			r.Columns = append(r.Columns, g.write(columns[g.r.IntN(len(columns))]))
		default:
			r.Columns = append(r.Columns, g.name(SelectColumn))
		}
	}
	r.Span.End = g.b.Len()
	return r
}

// indexColumns of a create index of the name index on the table, of slice 9, between its
// parentheses: those that [Generator.CreateIndex] gives, or from 1 to [Generator.Columns] at random,
// or 1 without Columns, each another name from the pool of [IndexColumn]. Each is descending one time
// in three, and otherwise ascending, with ASC one time in two.
func (g *Generator) indexColumns(index, table stmt.Name) []stmt.IndexColumn {
	var given []stmt.IndexColumn
	if g.CreateIndex != nil {
		given = g.CreateIndex(index, table)
	} else {
		given = make([]stmt.IndexColumn, 1+g.r.IntN(max(g.Columns, 1)))
	}
	seen := map[string]bool{}
	var columns []stmt.IndexColumn
	for i, c := range given {
		if g.CreateIndex == nil {
			raw := g.pickOther(IndexColumn, seen)
			if raw == "" {
				break
			}
			c = stmt.IndexColumn{Name: stmt.Name{Raw: raw}, Descending: g.r.IntN(3) == 0}
		}
		if i > 0 {
			g.gap(false)
			g.punct(",")
		}
		g.gap(false)
		w := stmt.IndexColumn{Name: g.write(c.Name.Raw), Descending: c.Descending}
		seen[w.Name.Fold()] = true
		switch {
		case w.Descending:
			g.gap(true)
			g.keyword("desc")
		case g.r.IntN(2) == 0:
			g.gap(true)
			g.keyword("asc")
		}
		columns = append(columns, w)
	}
	return columns
}

// exists writes IF NOT EXISTS, or IF EXISTS if not is false, and a gap after it, one time in
// [Generator.Exists], and reports whether it wrote it. With Exists 0 it draws nothing.
func (g *Generator) exists(not bool) bool {
	if g.Exists == 0 || g.clause.IntN(g.Exists) != 0 {
		return false
	}
	g.keyword("if")
	g.gap(true)
	if not {
		g.keyword("not")
		g.gap(true)
	}
	g.keyword("exists")
	g.gap(true)
	return true
}

// Statement at random: its text and the statement that it holds. A statement with a
// parameter, which [Generator.Parameters] asks for, is written without its argument.
func (g *Generator) Statement() (string, stmt.Statement) {
	src, s, _ := g.statement(-1)
	return src, s
}

// StatementOf the kind: its text and the statement that it holds, as [Generator.Statement] gives it.
func (g *Generator) StatementOf(k Kind) (string, stmt.Statement) {
	src, s, _ := g.statement(k)
	return src, s
}

// CallOf the kind: its text, the statement that it holds, and an argument for each of its
// parameters, as [Argument] gives it.
func (g *Generator) CallOf(k Kind) (string, stmt.Statement, []any) {
	return g.statement(k)
}

// statement of the kind k, or of a kind at random if k is negative, with an argument for each of its
// parameters.
func (g *Generator) statement(k Kind) (string, stmt.Statement, []any) {
	g.b.Reset()
	g.subqueries, g.last = nil, -1
	switch g.r.IntN(4) {
	case 1:
		g.b.WriteString(";")
	case 2:
		g.gap(true)
		g.b.WriteString("; ;")
		g.gap(false)
	}
	g.gap(false)
	start := g.b.Len()
	if k < 0 {
		k = Kind(g.r.IntN(4))
		if g.Changes > 0 && g.r.IntN(g.Changes) == 0 {
			k = KindUpdate + Kind(g.r.IntN(2))
		}
		if g.Indexes > 0 && g.r.IntN(g.Indexes) == 0 {
			k = KindCreateIndex + Kind(g.r.IntN(2))
		}
		if g.Adds > 0 && g.r.IntN(g.Adds) == 0 {
			k = KindAddColumn
		}
	}
	var s stmt.Statement
	var span *stmt.Span
	var args []any
	switch k {
	case KindCreateTable:
		c := &stmt.CreateTable{}
		g.keyword("create")
		g.gap(true)
		g.keyword("table")
		g.gap(true)
		c.IfNotExists = g.exists(true)
		c.Table = g.name(CreateTable)
		g.gap(false)
		g.punct("(")
		g.gap(false)
		if g.Columns == 0 {
			column := stmt.Column{Name: g.name(CreateColumn), PrimaryKey: true}
			g.gap(true)
			column.Type = g.columnType(c.Table)
			g.keyword(strings.ToLower(column.Type.String()))
			primaryKey := func() {
				g.gap(true)
				g.keyword("primary")
				g.gap(true)
				g.keyword("key")
			}
			for _, f := range g.withDefault(&column, nil, []func(){primaryKey}) {
				f()
			}
			c.Columns = []stmt.Column{column}
		} else {
			c.Columns = g.columns(c.Table)
		}
		g.gap(false)
		g.punct(")")
		options := []func(){
			func() { g.keyword("strict") },
			func() { g.keyword("without"); g.gap(true); g.keyword("rowid") },
		}
		if g.r.IntN(2) == 0 {
			options[0], options[1] = options[1], options[0]
		}
		g.gap(false)
		options[0]()
		g.gap(false)
		g.punct(",")
		g.gap(false)
		options[1]()
		s, span = c, &c.Span
	case KindInsert:
		c := &stmt.Insert{}
		g.keyword("insert")
		g.gap(true)
		g.keyword("into")
		g.gap(true)
		c.Table = g.name(InsertTable)
		values := 1
		var given []stmt.Value
		var more [][]stmt.Value
		switch {
		case g.Columns > 0 && g.Insert != nil:
			var list []string
			list, given = g.Insert(c.Table)
			if g.MoreRows != nil {
				more = g.MoreRows(c.Table, list, given)
			}
			values = len(given)
			c.Columns = g.list(list)
		case g.Columns == 0:
			g.gap(false)
			g.punct("(")
			g.gap(false)
			c.Columns = []stmt.Name{g.name(InsertColumn)}
			g.gap(false)
			g.punct(")")
			g.gap(false)
		default:
			values = 1 + g.r.IntN(g.Columns)
			c.Columns = g.columnList(values)
		}
		g.keyword("values")
		g.gap(false)
		g.punct("(")
		g.gap(false)
		for i := range values {
			if i > 0 {
				g.gap(false)
				g.punct(",")
				g.gap(false)
			}
			var v stmt.Value
			if given != nil {
				v = given[i]
			} else {
				v = g.value(c.Table)
			}
			var term stmt.Term
			term, args = g.term(v, args)
			c.Values = append(c.Values, term)
		}
		g.gap(false)
		g.punct(")")
		for _, values := range more {
			g.gap(false)
			g.punct(",")
			g.gap(false)
			g.punct("(")
			g.gap(false)
			var row []stmt.Term
			for i, v := range values {
				if i > 0 {
					g.gap(false)
					g.punct(",")
					g.gap(false)
				}
				var term stmt.Term
				term, args = g.term(v, args)
				row = append(row, term)
			}
			g.gap(false)
			g.punct(")")
			c.More = append(c.More, row)
		}
		if g.Conflict != nil {
			if conflict, ok := g.Conflict(c.Table); ok {
				c.Conflict, args = g.conflict(c.Table, conflict, args)
			}
		}
		c.Returning = g.returning(c.Table, c.Columns)
		s, span = c, &c.Span
	case KindSelect:
		c := &stmt.Select{}
		g.keyword("select")
		// table is the raw text of the name of the table when it is picked before the select list, for
		// [Generator.Select], or "".
		var table string
		var results []stmt.ResultColumn
		without := false
		if g.Columns > 0 && g.Results != nil {
			table = g.pick(SelectTable)
			results, without = g.Results(nameOf(table, 0))
		}
		if results != nil && without {
			// A select without FROM, whose last value [Generator.statement] names by the text up to the
			// end of the statement.
			c.Columns, c.Results, args = g.results(results, args, true)
			c.Subqueries = g.subqueries
			s, span = c, &c.Span
			break
		}
		switch {
		case results != nil:
			c.Columns, c.Results, args = g.results(results, args, false)
		case g.Columns > 0 && g.Select != nil:
			if table == "" {
				table = g.pick(SelectTable)
			}
			if names := g.Select(nameOf(table, 0)); names != nil {
				c.Columns = g.resultColumnsOf(names)
				break
			}
			g.gap(false)
			g.punct("*")
			g.gap(false)
		case g.Columns == 0 || g.r.IntN(2) == 0:
			g.gap(false)
			g.punct("*")
			g.gap(false)
		default:
			c.Columns = g.resultColumns()
		}
		g.keyword("from")
		g.gap(true)
		if table != "" {
			c.Table = g.write(table)
		} else {
			c.Table = g.name(SelectTable)
		}
		c.Where, args = g.where(c, args)
		c.Subqueries = g.subqueries
		c.OrderBy, c.Limit, args = g.order(c, args)
		s, span = c, &c.Span
	case KindUpdate:
		c := &stmt.Update{}
		g.keyword("update")
		g.gap(true)
		c.Table = g.name(UpdateTable)
		g.gap(true)
		g.keyword("set")
		args = g.update(c)
		var named []stmt.Name
		for _, a := range c.Set {
			named = append(named, a.Column)
		}
		for _, w := range c.Where {
			// A condition that tests an expression has no column of its own.
			if w.Column.Raw != "" {
				named = append(named, w.Column)
			}
		}
		c.Returning = g.returning(c.Table, named)
		s, span = c, &c.Span
	case KindDelete:
		c := &stmt.Delete{}
		g.keyword("delete")
		g.gap(true)
		g.keyword("from")
		g.gap(true)
		c.Table = g.name(DeleteTable)
		if g.Delete != nil {
			c.Where, args = g.conditions(g.Delete(c.Table), false, c.Table, nil, nil)
		} else {
			c.Where, args = g.conditions(g.randomConditions(), true, c.Table, nil, nil)
		}
		c.Subqueries = g.subqueries
		var named []stmt.Name
		for _, w := range c.Where {
			// A condition that tests an expression has no column of its own.
			if w.Column.Raw != "" {
				named = append(named, w.Column)
			}
		}
		c.Returning = g.returning(c.Table, named)
		s, span = c, &c.Span
	case KindCreateIndex:
		c := &stmt.CreateIndex{}
		g.keyword("create")
		g.gap(true)
		g.keyword("index")
		g.gap(true)
		c.IfNotExists = g.exists(true)
		c.Index = g.name(IndexName)
		g.gap(true)
		g.keyword("on")
		g.gap(true)
		c.Table = g.name(IndexTable)
		g.gap(false)
		g.punct("(")
		c.Columns = g.indexColumns(c.Index, c.Table)
		g.gap(false)
		g.punct(")")
		s, span = c, &c.Span
	case KindDropIndex:
		c := &stmt.DropIndex{}
		g.keyword("drop")
		g.gap(true)
		g.keyword("index")
		g.gap(true)
		c.IfExists = g.exists(false)
		c.Index = g.name(DropIndex)
		s, span = c, &c.Span
	case KindAddColumn:
		c := &stmt.AddColumn{}
		g.keyword("alter")
		g.gap(true)
		g.keyword("table")
		g.gap(true)
		c.Table = g.name(AlterTable)
		g.gap(true)
		g.keyword("add")
		g.gap(true)
		c.Column = g.addedColumn(c.Table)
		s, span = c, &c.Span
	default:
		c := &stmt.DropTable{}
		g.keyword("drop")
		g.gap(true)
		g.keyword("table")
		g.gap(true)
		c.IfExists = g.exists(false)
		c.Table = g.name(DropTable)
		s, span = c, &c.Span
	}
	*span = stmt.Span{Start: start, End: g.b.Len()}
	gap := g.gap
	if k == KindAddColumn {
		// A comment that is open where the text of the column ends is not supported.
		gap = func(bool) { g.b.WriteString([]string{" ", "\n\t", "/* a\nb */", " -- c\n/**/ "}[g.r.IntN(4)]) }
	}
	// kept is where the text that SQLite keeps for a table, an index, or an added column ends: at the
	// semicolon, or at the end of the text. That of a column ends before the spaces there.
	kept := -1
	if g.r.IntN(2) == 0 {
		gap(false)
		kept = g.b.Len()
		g.punct(";")
		span.End = g.b.Len()
		switch g.r.IntN(3) {
		case 0:
			g.gap(false)
			g.b.WriteString(";")
		case 1:
			g.b.WriteString(" -- end")
		}
	} else if g.r.IntN(2) == 0 {
		gap(true)
	}
	src := g.b.String()
	if c, ok := s.(*stmt.Select); ok && !c.HasTable() && g.last >= 0 {
		// SQLite names the last value of a select without FROM by the text up to the semicolon, or to
		// the end of the text without one.
		if kept < 0 {
			kept = len(src)
		}
		c.Results[len(c.Results)-1].Text = strings.TrimRight(src[g.last:kept], " \t\n\v\f\r")
	}
	if c, ok := s.(*stmt.CreateTable); ok {
		if kept < 0 {
			kept = len(src)
		}
		c.SQL = "CREATE TABLE " + src[c.Table.Offset:kept]
	}
	if c, ok := s.(*stmt.CreateIndex); ok {
		if kept < 0 {
			kept = len(src)
		}
		c.SQL = "CREATE INDEX " + src[c.Index.Offset:kept]
	}
	if c, ok := s.(*stmt.AddColumn); ok {
		if kept < 0 {
			kept = len(src)
		}
		c.SQL = strings.TrimRight(src[c.Column.Name.Offset:kept], " \t\n\v\f\r")
	}
	return src, s, args
}
