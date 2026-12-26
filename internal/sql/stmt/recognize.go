package stmt

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/token"
)

// recognizer of a supported statement in a syntax tree. It walks the tree in the order of the text
// and takes the tokens that the supported form expects, one after the other: each token it takes
// must be the next token of the statement. It builds the statement only from the tokens it took. A
// token that it does not take stops it, and so does a token in a field that it never reads, because
// that token is then the next one when the recognizer takes a later token, or is left over at the
// end.
//
// A check of a token's content, such as whether a name is reserved, runs when the token is the next
// one, so that a reject names the token at the offset it gives.
type recognizer struct {
	src  string
	tree *ast.Statement
	// tokens of the statement, every one that the parser read for it, in the order of the text, from
	// the tokenizer. By the ownership rule of the tree they are the tokens of [ast.AllTokens]; since
	// they come from the text, a token that no node holds, or that a node holds but the text does not
	// have, is never taken.
	tokens []ast.Token
	// next is the index in tokens of the next token to take.
	next int
	// accepted nodes, which the recognizer has read as part of a supported form, besides the root.
	// The name of a token that stops it comes from them; see [recognizer.describe].
	accepted []ast.Node
	// parameters is the largest number of a parameter that the recognizer has taken so far, by the numbering
	// of the statement. The recognizer takes the tokens in the order of the text, inside a subquery too.
	parameters int
	numbering  numbering
	// bodies of the common table expressions that the statement reads, and withError, as
	// [recognizer.resolveBodies] finds them, unreadParameters of those that it does not read, and the
	// scope of the select that the recognizer reads.
	bodies map[*ast.CTE]*Body
	// joinsBody is whether a select of the statement joins a body.
	joinsBody        bool
	withError        *sqlerr.Error
	unreadParameters []int
	scope            *scope
	// parentheses of an expression that the recognizer reads, which are open at the next token.
	parentheses int
	// choosing is how many CASEs and functions that give one of their arguments the recognizer reads, in
	// which a subquery is not supported.
	choosing int
	// doUpdate reports whether the recognizer reads the DO UPDATE of an ON CONFLICT clause, where a
	// subquery is not supported, and excluded whether excluded.c names a column of the row that the
	// insert proposes there, which it does unless the table of the insert is named excluded.
	doUpdate, excluded bool
	// inDefault reports whether the recognizer reads the expression of a DEFAULT, which calls only the
	// functions of [defaultFunctions].
	inDefault bool
	// inAdd reports whether the recognizer reads the column of an ALTER TABLE ADD COLUMN.
	inAdd bool
	// aggregates is the number of aggregates recognized in the statement so far, counted as they
	// stand in the text.
	aggregates int
	// selectEnd is the token after the select of an insert, or the absent token, and always holds the WHERE
	// clauses of its selects, which can be WHERE TRUE: see [recognizer.alwaysTrue].
	selectEnd ast.Token
	always    []*ast.Where
	reading
}

// reading is what the recognizer holds of the statement that it reads, or of the select of a [Body],
// which is read like a statement of its own.
type reading struct {
	// qualified reports whether the select has a FROM, so that a name can have that of a table before
	// it, and hasQualifier whether one has.
	qualified, hasQualifier bool
	// bodyEnd is the closing parenthesis of the body, or the absent token in the statement itself. In an
	// arm of a compound it is the token after the arm, and arm reports whether the select is one.
	bodyEnd ast.Token
	arm     bool
	// subqueries of the statement that the recognizer has read so far, of EXISTS in its select list
	// and of its WHERE, in the order of the text, and the height of the select of each, as
	// [recognizer.selectOf] gives it.
	subqueries []Select
	heights    []int
	// whereHeight is the height of the WHERE of the select read last once SQLite has made ON a part of it.
	whereHeight int
	// inner is the closing parenthesis of the subquery whose select the recognizer reads, or the
	// absent token outside a subquery.
	inner ast.Token
	// inBody reports whether the recognizer reads the subquery of IN, which is a select as a statement
	// has it, and inner is absent there.
	inBody bool
	// exists reports whether the select that the recognizer is about to read is the subquery of
	// EXISTS, whose select list is any that a select takes, and inResult whether it reads a result
	// column of a select list, where a condition gives a value, as [recognizer.result] says.
	exists, inResult bool
	// existsCondition reports whether the subquery of EXISTS that the recognizer is about to read is a condition.
	existsCondition bool
	// existsList is the select of EXISTS whose list the recognizer reads, or nil.
	existsList *ast.SimpleSelect
	// existsOf is the whole select of the last EXISTS.
	existsOf *ast.Select
	// inReturning reports whether it reads a result column of a RETURNING.
	inReturning bool
	// inGroupBy and inHaving report whether it reads a term of GROUP BY or a condition of HAVING, as the
	// value of a result column.
	inGroupBy, inHaving bool
	// core is that of the select that it reads, the inner one in a subquery, or nil outside a select.
	core *ast.SimpleSelect
	// tables are the names of the tables in the FROM of core, in ASCII lower case.
	tables []string
	// inCompound reports whether it is one of the selects of a compound.
	inCompound bool
	// inSort reports whether it reads a term of GROUP BY or ORDER BY.
	inSort bool
	// scalarAggregate permits aggregates and a result alias in this scalar subquery only.
	scalarAggregate bool
	// inAggWhere reports whether the recognizer reads the WHERE or the ON of an aggregate SELECT,
	// whereAggSeen whether an outermost aggregate has already been seen there, and inAgg whether
	// it is inside the argument of an aggregate.
	inAggWhere, whereAggSeen, inAgg bool
	// hasOn reports whether the statement is a join, whose ON counts as its WHERE there.
	hasOn bool
	// inSum reports whether that aggregate is sum in a select list, of a condition or a negated value.
	inSum bool
	// perValue says what to write in place of a condition in the value of an assignment or of VALUES,
	// which the recognizer reads, or is "", and inValues reports whether it is a value of VALUES.
	perValue string
	inValues bool
	// keys of the GROUP BY of the select whose HAVING the recognizer reads.
	keys []Expression
	// own is the fold of the name of the table in which SQLite looks a column without a table up first, of
	// the subquery, the update, the delete, or the ON CONFLICT clause that the recognizer reads, or "".
	own string
	// inLeft is set in the conditions of the ON of a LEFT JOIN, which decide which rows have a match and drop none.
	inLeft bool
}

// stop is the panic with which the recognizer unwinds when the statement is not supported.
type stop struct {
	err *NotSupportedError
}

// recognize the statement of tree, which the parser read from src, or say why it is not supported.
func recognize(src string, tree *ast.Statement) (s Statement, err *NotSupportedError) {
	return recognizeMixed(src, tree, unmixed)
}

// recognizeMixed is [recognize] with the planted bug of [PlantMix] that mixed says, or none.
func recognizeMixed(src string, tree *ast.Statement, mixed mixing) (s Statement, err *NotSupportedError) {
	r := &recognizer{src: src, tree: tree, tokens: parser.Tokens(src, tree), numbering: numbering{mixed: mixed}}
	defer func() {
		if v := recover(); v != nil {
			st, ok := v.(stop)
			if !ok {
				panic(v)
			}
			s, err = nil, inKind(st.err, variables(r.tokens))
		}
	}()
	s = r.statement()
	// The check that holds for any kind of statement and any node: a token that the recognizer did
	// not take makes the statement not supported. A command of a kind that the recognizer does not
	// know is rejected here too, since none of its tokens was taken.
	if r.next != len(r.tokens) {
		r.unexpected()
	}
	s.setSpan(Span{Start: r.tokens[0].Offset, End: r.tokens[len(r.tokens)-1].End()})
	if r.numbering.names != nil {
		s.setParameterNames(r.numbering.names, r.parameters)
	}
	return s, nil
}

// accept the node n as part of a supported form.
func (r *recognizer) accept(n ast.Node) {
	r.accepted = append(r.accepted, n)
}

// isNext reports whether t is the next token of the statement. An absent token never is.
func (r *recognizer) isNext(t ast.Token) bool {
	return r.next < len(r.tokens) && r.tokens[r.next] == t
}

// take the token t, which must be the next token of the statement; otherwise the statement is not
// supported, for the token that is next.
func (r *recognizer) take(t ast.Token) ast.Token {
	if !r.isNext(t) {
		r.unexpected()
	}
	r.next++
	return t
}

// at gives the offset of the next token of the statement, or of the end of the statement if every
// token is taken.
func (r *recognizer) at() int {
	if r.next < len(r.tokens) {
		return r.tokens[r.next].Offset
	}
	return r.tree.Bounds().End
}

// reject the statement as not supported, with what, at the next token.
func (r *recognizer) reject(what string) {
	panic(stop{&NotSupportedError{What: what, Offset: r.at()}})
}

// rejectAt rejects the statement as not supported, with what, at the offset of another token than the
// next.
func (r *recognizer) rejectAt(what string, offset int) {
	panic(stop{&NotSupportedError{What: what, Offset: offset}})
}

// unexpected next token: the statement is not supported, for what that token is part of.
func (r *recognizer) unexpected() {
	if r.next == len(r.tokens) {
		r.reject("statement")
	}
	r.reject(r.describe(r.tokens[r.next]))
}

// statement of the tree, or nil for a command of another kind.
func (r *recognizer) statement() Statement {
	if r.tree.Query.Present() {
		// EXPLAIN QUERY PLAN, whose EXPLAIN is the first token of the statement. EXPLAIN alone is named
		// by its field.
		r.reject("EXPLAIN QUERY PLAN")
	}
	var s Statement
	switch c := r.tree.Cmd.(type) {
	case *ast.CreateTable:
		s = r.createTable(c)
	case *ast.Insert:
		s = r.insert(c)
	case *ast.SelectCmd:
		s = r.selectCmd(c)
	case *ast.Update:
		s = r.update(c)
	case *ast.Delete:
		s = r.delete(c)
	case *ast.Drop:
		s = r.drop(c)
	case *ast.CreateIndex:
		s = r.createIndex(c)
	case *ast.AlterTable:
		s = r.alterTable(c)
	case *ast.Pragma:
		r.pragma(c)
	}
	if r.tree.Semi.Present() {
		r.take(r.tree.Semi)
	}
	return s
}

// createTable: CREATE TABLE, an optional IF NOT EXISTS, name (columns) and the options STRICT and
// WITHOUT ROWID, in either order, separated by a comma. The columns are one or more, separated by
// commas, and either exactly one says PRIMARY KEY, or none does and the table constraint PRIMARY KEY
// (columns) comes after them.
func (r *recognizer) createTable(c *ast.CreateTable) *CreateTable {
	r.accept(c)
	r.take(c.Create)
	r.take(c.Table)
	ifNotExists := r.ifExists(c.IfNotExists)
	if ifNotExists {
		r.notIf(c.Name)
	}
	table := r.tableName(c.Name)
	r.take(c.LParen)
	s := &CreateTable{IfNotExists: ifNotExists, Table: table}
	key := false
	for i, d := range c.Columns {
		if i > 0 {
			// The commas between the columns come first, before those of the table constraints.
			r.take(c.Commas[i-1])
		}
		column := r.column(d, key, s)
		key = key || column.PrimaryKey
		s.Columns = append(s.Columns, column)
	}
	// A table constraint follows a comma after the last column. This reject and that of a table
	// without a key are for the token at the end of the columns: one that the recognizer did not take
	// before it is named by the take of the parenthesis.
	commas := c.Commas[len(c.Columns)-1:]
	for i, k := range c.Constraints {
		comma := len(commas) > 0 && r.isNext(commas[0])
		if pk, ok := k.(*ast.TablePrimaryKey); ok {
			if comma {
				r.take(commas[0])
				commas = commas[1:]
			}
			start := r.at()
			s.PrimaryKey = r.tablePrimaryKey(pk, key)
			r.notUnique(s, s.PrimaryKey, start)
			key = true
			for _, n := range s.PrimaryKey {
				if i := s.column(n); i >= 0 {
					s.Columns[i].PrimaryKey = true
				}
			}
			continue
		}
		if u, ok := k.(*ast.TableUnique); ok {
			if comma {
				r.take(commas[0])
				commas = commas[1:]
			}
			r.tableUnique(u, key, s)
			continue
		}
		if f, ok := k.(*ast.TableForeignKey); ok {
			if comma {
				r.take(commas[0])
				commas = commas[1:]
			}
			r.tableForeignKey(f, s)
			continue
		}
		if !comma && r.at() != k.Bounds().Start {
			break
		}
		if _, ok := k.(*ast.ConstraintName); ok && i+1 < len(c.Constraints) {
			switch c.Constraints[i+1].(type) {
			case *ast.TablePrimaryKey:
				r.reject("CONSTRAINT name of a PRIMARY KEY; leave it out, since a name changes nothing")
			case *ast.TableUnique:
				r.reject("CONSTRAINT name of a UNIQUE; leave it out, since a name changes nothing")
			case *ast.TableForeignKey:
				r.reject(foreignKeyName)
			}
		}
		r.reject("table constraint")
	}
	if !key && r.isNext(c.RParen) {
		r.reject("table without PRIMARY KEY")
	}
	r.take(c.RParen)
	r.foreignKeyActions(s)
	// A key of several columns can have one alone that the table has.
	if key := s.Key(); len(key) == 1 && len(s.PrimaryKey) < 2 && s.Columns[key[0]].Type == TypeInteger {
		for i := range s.Unique {
			s.Unique[i].BeforePrimaryKey = true
		}
	}
	r.tableOptions(c)
	// SQLite keeps the text up to its last token when the table has no options; with them, which
	// it always has here, up to the token that ends the statement: the semicolon, or the end of the
	// text.
	end := len(r.src)
	if r.tree.Semi.Present() {
		end = r.tree.Semi.Offset
	}
	s.SQL = "CREATE TABLE " + r.src[table.Offset:end]
	return s
}

// secondPrimaryKey is the name of a reject for a table with more than one PRIMARY KEY, for which SQLite
// gives `table "t" has more than one primary key` while it parses.
const secondPrimaryKey = "second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b)"

// tablePrimaryKey: PRIMARY KEY (columns) as a constraint of a table, of which key reports whether an
// earlier column or constraint is its primary key.
func (r *recognizer) tablePrimaryKey(k *ast.TablePrimaryKey, key bool) []Name {
	if key && r.isNext(k.Primary) {
		r.reject(secondPrimaryKey)
	}
	r.accept(k)
	r.take(k.Primary)
	r.take(k.Key)
	r.take(k.LParen)
	names := r.keyColumns(k.Columns, k.Commas, "PRIMARY KEY")
	r.take(k.RParen)
	if k.Conflict != nil && r.isNext(k.Conflict.On) {
		switch asciiLower(k.Conflict.Resolution.Text) {
		case "abort":
			r.reject("ON CONFLICT ABORT in a PRIMARY KEY; leave it out, since it changes nothing")
		case "ignore":
			r.reject("ON CONFLICT IGNORE in a PRIMARY KEY; leave it out, and write ON CONFLICT (key) DO NOTHING in the INSERT")
		case "replace":
			r.reject("ON CONFLICT REPLACE in a PRIMARY KEY; leave it out, and in the INSERT write ON CONFLICT (key) DO UPDATE SET, and set every column of the table other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL")
		case "fail":
			r.reject("ON CONFLICT FAIL in a PRIMARY KEY; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the key, which keeps the rows before it, and roll back for any other error")
		}
		r.reject("ON CONFLICT ROLLBACK in a PRIMARY KEY; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the key")
	}
	return names
}

// tableUnique: UNIQUE (columns) as a constraint of the table s, which it adds to [CreateTable.Unique].
// key reports whether an earlier column or constraint is the primary key of the table.
func (r *recognizer) tableUnique(k *ast.TableUnique, key bool, s *CreateTable) {
	r.accept(k)
	start := r.at()
	r.take(k.Unique)
	r.take(k.LParen)
	names := r.keyColumns(k.Columns, k.Commas, "UNIQUE")
	r.take(k.RParen)
	r.uniqueConflict(k.Conflict)
	r.unique(s, names, key, start)
}

// uniqueConflict rejects the ON CONFLICT c of a constraint UNIQUE, if it has one.
func (r *recognizer) uniqueConflict(c *ast.OnConflict) {
	if c == nil || !r.isNext(c.On) {
		return
	}
	switch asciiLower(c.Resolution.Text) {
	case "abort":
		r.reject("ON CONFLICT ABORT in a UNIQUE; leave it out, since it changes nothing")
	case "ignore":
		r.reject("ON CONFLICT IGNORE in a UNIQUE; leave it out, and write ON CONFLICT DO NOTHING in the INSERT, with the columns of the UNIQUE as its target")
	case "replace":
		r.reject("ON CONFLICT REPLACE in a UNIQUE; leave it out, and before the INSERT, for one row at a time and in the same transaction, delete the row with another key that has the values, unless it has other unique values of the new row too")
	case "fail":
		r.reject("ON CONFLICT FAIL in a UNIQUE; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the UNIQUE, which keeps the rows before it, and roll back for any other error")
	}
	r.reject("ON CONFLICT ROLLBACK in a UNIQUE; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the constraint")
}

// unique adds a constraint UNIQUE of the columns with the given names, whose text starts at start, to the
// table s, of which key reports whether an earlier column or constraint is its primary key. It rejects
// one of the same columns in the same order as the key or as an earlier constraint, for which SQLite
// makes no index, since that constraint does the same.
func (r *recognizer) unique(s *CreateTable, names []Name, key bool, start int) {
	if key {
		primary := s.PrimaryKey
		if primary == nil {
			for _, c := range s.Columns {
				if c.PrimaryKey {
					primary = []Name{c.Name}
				}
			}
		}
		if sameNames(primary, names) {
			r.rejectAt("UNIQUE on the columns of the PRIMARY KEY; leave it out, since the key is unique", start)
		}
	}
	if slices.ContainsFunc(s.Unique, func(u Unique) bool { return sameNames(u.Columns, names) }) {
		r.rejectAt("second UNIQUE on the same columns; leave it out, since it changes nothing", start)
	}
	s.Unique = append(s.Unique, Unique{Columns: names, BeforePrimaryKey: !key})
}

// notUnique rejects a PRIMARY KEY of the columns with the given names, whose text starts at start, if the
// table s has a constraint UNIQUE of the same columns in the same order.
func (r *recognizer) notUnique(s *CreateTable, names []Name, start int) {
	if slices.ContainsFunc(s.Unique, func(u Unique) bool { return sameNames(u.Columns, names) }) {
		r.rejectAt("PRIMARY KEY on the columns of a UNIQUE; leave the UNIQUE out, since the key is unique", start)
	}
}

// sameNames reports whether a and b hold the same names in the same order, as [Name.Fold] compares names.
func sameNames(a, b []Name) bool {
	return slices.EqualFunc(a, b, func(a, b Name) bool { return a.Fold() == b.Fold() })
}

// keyColumns of a table constraint PRIMARY KEY or UNIQUE, whose name what is: one or more bare names, or names in double quotes, of
// which no two are of one column, and at most 250. SQLite takes more, but it limits the depth of an
// expression to 1,000, and a condition on the whole key has a term for each column. SQLite also takes a
// string in single quotes as a name, parentheses and a collation around a name, and a column that the
// list has already, which it leaves out; the pass supports none of them.
func (r *recognizer) keyColumns(terms []*ast.OrderingTerm, commas []ast.Token, what string) []Name {
	var names []Name
	seen := map[string]bool{}
	for i, o := range terms {
		if i > 0 {
			r.take(commas[i-1])
		}
		if i == 250 {
			r.reject("more than 250 columns in a " + what)
		}
		r.accept(o)
		x, ok := o.X.(*ast.ColumnRef)
		if !ok && namesColumn(o.X) {
			switch x := o.X.(type) {
			case *ast.Collate:
				switch asciiLower(strings.Trim(x.Name.Text, "\"'`[]")) {
				case "binary":
					r.reject("COLLATE BINARY in a " + what + "; leave it out, since it changes nothing")
				case "nocase":
					r.reject("COLLATE NOCASE in a " + what + "; leave it out, and write lower(?) for every value of the column, with the text as written in another column if you need it")
				}
				r.reject("COLLATE in a " + what)
			case *ast.Paren:
				r.reject("parentheses around a column of a " + what + "; write the name without them")
			}
			r.reject("single-quoted name in a " + what + "; write it bare or in double quotes")
		}
		if !ok {
			// SQLite gives `expressions prohibited in PRIMARY KEY and UNIQUE constraints`.
			r.reject("expression in a " + what)
		}
		switch {
		case x.Table.Present():
			// SQLite gives `the "." operator prohibited in index expressions`.
			r.reject("column with the name of a table")
		case isTrueOrFalse(x):
			r.reject("TRUE or FALSE in a " + what + "; write a column of that name in double quotes")
		case r.isNext(x.Column) && quotingName(x.Column) == "" && seen[asciiLower(dequote(x.Column))]:
			r.reject("column named twice in a " + what + "; name it once")
		}
		r.accept(x)
		n := r.name(x.Column)
		if r.isNext(o.Order) {
			if o.Order.Kind == token.Desc {
				if what == "UNIQUE" {
					r.reject("DESC in a UNIQUE; leave it out, since the same values are unique, and write CREATE UNIQUE INDEX for an index in that order")
				}
				r.reject("DESC in a " + what + "; leave it out, since ORDER BY with DESC on every column reads the key backward, and create an index for an order of mixed directions")
			}
			r.reject("ASC in a " + what + "; leave it out, since it changes nothing")
		}
		names, seen[n.Fold()] = append(names, n), true
	}
	return names
}

// namesColumn reports whether SQLite takes the expression e in a key for the name of a column: a name, or
// a string, also in parentheses or with a collation.
func namesColumn(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.ColumnRef:
			return true
		case *ast.Literal:
			return x.Value.Kind == token.String
		case *ast.Collate:
			e = x.X
		case *ast.Paren:
			e = x.X
		default:
			return false
		}
	}
}

// columnTypes are the types of a column, by their bare word in lower case.
var columnTypes = map[string]Type{"int": TypeInt, "integer": TypeInteger, "real": TypeReal, "text": TypeText, "blob": TypeBlob}

// otherType is the name of a reject for a column type that is not one of [columnTypes].
const otherType = "column type other than INT, INTEGER, REAL, TEXT, or BLOB"

// uniqueAdded is the name of a reject for a UNIQUE on the column of an ALTER TABLE ADD COLUMN, for which
// SQLite gives `Cannot add a UNIQUE column`. Without a default the rows of the table hold NULL there, and
// NULLs are never equal, so the index can be made on any table.
const uniqueAdded = "UNIQUE on an added column; add the column without it, without NOT NULL, and without a default, and then write CREATE UNIQUE INDEX on it"

// column: name type and its constraints, where the type is one bare word of [columnTypes], in any
// case, and the constraints are PRIMARY KEY, UNIQUE, NOT NULL, and DEFAULT, each at most once, and any
// number of REFERENCES, in any order, or none. key reports whether an earlier column of the table is its primary key, so that this
// one must not be. A UNIQUE goes to [CreateTable.Unique] of the table s, and a REFERENCES to
// [CreateTable.ForeignKeys].
func (r *recognizer) column(d *ast.ColumnDef, key bool, s *CreateTable) Column {
	r.accept(d)
	c := Column{Name: r.name(d.Name)}
	if d.Type == nil {
		r.reject("column without a type")
	}
	// A word in quotes has its quotes in its text, so it is none of the types.
	typ, ok := columnTypes[asciiLower(d.Type.Names[0].Text)]
	if !ok {
		r.reject(otherType)
	}
	r.take(d.Type.Names[0])
	if len(d.Type.Names) > 1 || d.Type.LParen.Present() {
		r.reject(otherType)
	}
	c.Type = typ
	for i, k := range d.Constraints {
		switch k := k.(type) {
		case *ast.ConstraintName:
			if i+1 < len(d.Constraints) && r.isNext(k.Constraint) {
				if _, ok := d.Constraints[i+1].(*ast.UniqueConstraint); ok {
					if r.inAdd {
						r.reject(uniqueAdded)
					}
					r.reject("CONSTRAINT name of a UNIQUE; leave it out, since a name changes nothing")
				}
				if _, ok := d.Constraints[i+1].(*ast.ReferencesConstraint); ok {
					r.reject(foreignKeyName)
				}
			}
			r.unexpected()
		case *ast.UniqueConstraint:
			start := r.at()
			if r.inAdd && r.isNext(k.Unique) {
				r.reject(uniqueAdded)
			}
			if c.PrimaryKey && r.isNext(k.Unique) {
				r.reject("UNIQUE on the columns of the PRIMARY KEY; leave it out, since the key is unique")
			}
			r.accept(k)
			r.take(k.Unique)
			r.uniqueConflict(k.Conflict)
			r.unique(s, []Name{c.Name}, key, start)
		case *ast.PrimaryKeyConstraint:
			if (key || c.PrimaryKey) && r.isNext(k.Primary) {
				r.reject(secondPrimaryKey)
			}
			if r.isNext(k.Primary) {
				r.notUnique(s, []Name{c.Name}, r.at())
			}
			r.accept(k)
			r.take(k.Primary)
			r.take(k.Key)
			c.PrimaryKey = true
		case *ast.NullConstraint:
			if !k.Not.Present() && r.isNext(k.Null) {
				// SQLite reads a NULL constraint as none: the column takes NULL without it.
				r.reject("NULL constraint")
			}
			if c.NotNull || !k.Not.Present() {
				r.unexpected()
			}
			r.accept(k)
			r.take(k.Not)
			r.take(k.Null)
			c.NotNull = true
		case *ast.DefaultConstraint:
			if c.Default.Present() && r.isNext(k.Default) {
				// SQLite keeps the last DEFAULT of the column, and the text of the others.
				r.reject("second DEFAULT")
			}
			r.accept(k)
			r.take(k.Default)
			c.Default = r.defaultValue(k, c.Type)
		case *ast.ReferencesConstraint:
			r.columnReferences(k, c.Name, s)
		case *ast.DeferConstraint:
			r.deferrable(k.Defer)
		default:
			r.unexpected()
		}
	}
	return c
}

// defaultValue of the DEFAULT d of a column of the type typ, after the keyword DEFAULT: a literal, as
// a value of an insert is, of the type of the column or NULL. SQLite takes a literal of any type
// there, and converts it or refuses it when an insert stores it; by the exact types of an insert,
// s4ql could never store a literal of another type than its column, so the declaration is not
// supported. CURRENT_DATE, CURRENT_TIME, and CURRENT_TIMESTAMP stand there without parentheses too, and
// are the [Default.Expression] that they are in parentheses. SQLite reads a name after DEFAULT, also one in quotes, as a string, and TRUE and FALSE
// as 1 and 0; a DEFAULT in parentheses is an expression, as [recognizer.defaultExpression] reads it.
func (r *recognizer) defaultValue(d *ast.DefaultConstraint, typ Type) Default {
	start := r.at()
	// A name is the token after DEFAULT, which the caller has taken, and an absent one has no text.
	if isWord(d.Name, "true") || isWord(d.Name, "false") {
		r.reject("TRUE or FALSE")
	}
	if d.LParen.Present() {
		return r.defaultExpression(d, typ)
	}
	if l, ok := d.X.(*ast.Literal); ok && l.Value.Kind == token.CTimeKw && !d.Sign.Present() {
		e := r.currentKeyword(l, anywhere)
		if !holds(typ, TypeOf(e)) {
			panic(stop{&NotSupportedError{What: "DEFAULT of another type than its column", Offset: start}})
		}
		return Default{Expression: e, Span: e.Span}
	}
	// Any other name is no literal, and value names it, the next token.
	negative := false
	if d.Sign.Present() {
		r.sign(d.Sign, d.X)
		negative = true
	}
	v, span := r.value(d.X, negative, start)
	if !takes(typ, v) {
		panic(stop{&NotSupportedError{What: "DEFAULT of another type than its column", Offset: start}})
	}
	return Default{Value: v, Span: span}
}

// defaultFunctions are the functions that the expression of a DEFAULT may call. A function that
// expressions have elsewhere is not supported in a DEFAULT until it is here: a default is kept with
// its table, and what a function of a default gives must never change, which is decided for each
// function on its own.
var defaultFunctions = map[Function]bool{
	FuncLower: true, FuncHex: true, FuncStrftime: true, FuncRandomblob: true,
	FuncDate: true, FuncTime: true, FuncDatetime: true, FuncUnixepoch: true, FuncJulianday: true,
	FuncCoalesce: true, FuncIfnull: true, FuncNullif: true, FuncIif: true, FuncIf: true,
	FuncLength: true, FuncUpper: true, FuncSubstr: true, FuncSubstring: true, FuncReplace: true,
	FuncTrim: true, FuncLtrim: true, FuncRtrim: true, FuncInstr: true, FuncAbs: true, FuncRound: true,
	FuncUnicode: true, FuncChar: true, FuncTypeof: true, FuncOctetLength: true,
	FuncCastInteger: true, FuncCastReal: true, FuncCastText: true, FuncCastBlob: true, FuncMin: true, FuncMax: true,
}

// InDefault reports whether the expression of a DEFAULT may call the function f, as
// [Default.Expression] does only for such functions.
func (f Function) InDefault() bool {
	return defaultFunctions[f]
}

// defaultExpression of the DEFAULT d of a column of the type typ, whose expression is in parentheses,
// which count to [maxParentheses], at the opening one. What they hold is one of three things:
//
//   - A literal, with at most one - before a number, which is the default that the literal alone is,
//     as [recognizer.defaultValue] reads it: SQLite keeps `default ('x')` as `'x'`.
//   - An expression without a column and without a parameter, as [recognizer.expression] reads it
//     for the value of an assignment, which is the [Default.Expression]. Its type, as [TypeOf] gives
//     it, is that of the column, or the declaration is not supported, as for a literal; it calls no
//     function outside [defaultFunctions], and has no randomblob of a real and no comparison of values
//     of several types, as [defaultTypes] refuses them, before the type; and it has at most [MaxDefaultNodes] nodes. It is at
//     most [MaxDefaultDepth] nodes deep, since an expression deeper than SQLite's limit is not
//     supported, as `expression deeper than SQLite's limit`.
//   - A parameter, an expression with a column or a parameter, a subquery, or EXISTS, each as the pass
//     reads it elsewhere. SQLite refuses each while it parses, once it has added the column, so the
//     default is [Default.NotConstant], and the statement is supported: SQLite's error for it is what
//     [CreateTable.ColumnsError] gives.
//
// A comparison, IS, AND, OR, and NOT, which SQLite takes in a DEFAULT, are no value of an assignment
// either, and are not supported, each by the name that it has there, but for those that a condition of a
// CASE or of iif takes.
func (r *recognizer) defaultExpression(d *ast.DefaultConstraint, typ Type) Default {
	start := r.at()
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(d.LParen)
	r.parentheses++
	r.inDefault = true
	r.rejectJSONInDefault(d.X)
	before := len(r.numbering.taken)
	var def Default
	switch x := d.X.(type) {
	case *ast.Subquery:
		r.subquery(x, "expression deeper than SQLite's limit")
		def.NotConstant = true
	case *ast.Exists:
		r.existsSubquery(x, "expression deeper than SQLite's limit")
		def.NotConstant = true
	default:
		if plainValue(d.X) {
			t := r.term(d.X)
			def.Value, def.NotConstant = t.Value, t.Parameter > 0
			break
		}
		e, _ := r.expression(d.X, "expression deeper than SQLite's limit", anywhere)
		if e.HasColumn() || e.parameters() > 0 {
			def.NotConstant = true
			break
		}
		def.Expression = e
	}
	r.inDefault = false
	r.parentheses--
	if def.NotConstant {
		def.Parameters = len(r.numbering.taken) - before
	}
	// SQLite keeps the text between the parentheses, without the spaces at its ends, and with its
	// comments.
	def.Span = Span{Start: d.LParen.End(), End: d.RParen.Offset}
	for def.Span.Start < def.Span.End && isSpace(r.src[def.Span.Start]) {
		def.Span.Start++
	}
	for def.Span.Start < def.Span.End && isSpace(r.src[def.Span.End-1]) {
		def.Span.End--
	}
	if def.Expression.Present() {
		defaultTypes(def.Expression)
	}
	switch {
	case def.Expression.Present() && !def.Expression.types().one():
		panic(stop{&NotSupportedError{What: "DEFAULT of values of several types; write every one with the type of the column, such as 0.0 instead of 0 for a REAL column", Offset: start}})
	case def.Value != nil && !takes(typ, def.Value), def.Expression.Present() && !holds(typ, TypeOf(def.Expression)):
		panic(stop{&NotSupportedError{What: "DEFAULT of another type than its column", Offset: start}})
	case def.Expression.Present() && def.Expression.nodes() > MaxDefaultNodes:
		panic(stop{&NotSupportedError{What: "DEFAULT of more than 10,000 literals, operators, and calls", Offset: start}})
	}
	r.take(d.RParen)
	return def
}

// defaultTypes refuses the first node of e, in the order of the text, whose operands are of types that it
// does not take, by what the text shows of them, so that a DEFAULT is refused when its table is created:
// a call of randomblob whose length is arithmetic of a real, or a CASE or a function that may give one,
// as "real as the length of randomblob", at the length, where SQLite takes the integer part of the real;
// such a real as an integer argument of a function that [Function.Computes], and a text and a blob in
// one call of instr, which SQLite converts; and a comparison, IN, a CASE with an operand, nullif, min,
// or max of values of several types, at its start, where SQLite compares them.
func defaultTypes(e Expression) {
	for _, o := range e.Operands {
		defaultTypes(o)
	}
	var compared types
	switch {
	case e.Function == FuncRandomblob && e.Operands[0].types()&hasReal != 0:
		panic(stop{&NotSupportedError{What: "real as the length of randomblob", Offset: e.Operands[0].Span.Start}})
	case e.Function.Computes():
		for i, o := range e.Operands {
			if e.Function.Argument(i) == ArgInteger && o.types()&hasReal != 0 {
				panic(stop{&NotSupportedError{What: argumentRefusal(e.Function, ArgInteger, "real"), Offset: o.Span.Start}})
			}
		}
		if e.Function == FuncInstr && (e.Operands[0].types()|e.Operands[1].types())&(hasText|hasBlob) == hasText|hasBlob {
			panic(stop{&NotSupportedError{What: "text and a blob in a call of instr; write CAST(... AS TEXT) for the blob", Offset: e.Span.Start}})
		}
	case e.Kind == ExprCompare, e.Kind == ExprIn, e.Function == FuncNullif, e.Function == FuncMin, e.Function == FuncMax:
		for _, o := range e.Operands {
			compared |= o.types()
		}
	case e.Kind == ExprMatch:
		compared = e.Operands[0].types()
		for i := 1; i+1 < len(e.Operands); i += 2 {
			compared |= e.Operands[i].types()
		}
	}
	if !compared.one() {
		panic(stop{&NotSupportedError{What: "comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real", Offset: e.Span.Start}})
	}
}

// holds reports whether a column of the type typ holds the values of an expression of the type of,
// as [TypeOf] gives it: integers for INT and INTEGER, and else its own type.
func holds(typ, of Type) bool {
	if typ == TypeInt {
		typ = TypeInteger
	}
	return typ == of
}

// isSpace reports whether c is one of SQLite's six ASCII whitespace bytes: space, tab, line feed,
// vertical tab, form feed, or carriage return.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// takes reports whether a column of the type typ takes the value v by the exact types of an insert:
// an integer for INT and INTEGER, a real for REAL, a text for TEXT, a blob for BLOB, and NULL for
// every type.
func takes(typ Type, v Value) bool {
	switch v.(type) {
	case Integer:
		return typ == TypeInt || typ == TypeInteger
	case Real:
		return typ == TypeReal
	case Text:
		return typ == TypeText
	case Blob:
		return typ == TypeBlob
	}
	return true
}

// tableOptions: STRICT and WITHOUT ROWID, each once, in either order, with a comma between them.
func (r *recognizer) tableOptions(c *ast.CreateTable) {
	var strict, withoutRowid bool
	for i, o := range c.Options {
		if i == 2 {
			r.reject("table option")
		}
		if i == 1 {
			// A comma before the first option would have stopped the take of that option, so the
			// first comma is the one between the two.
			r.take(c.OptionCommas[0])
		}
		if o.Without.Present() {
			if withoutRowid {
				r.reject("table option")
			}
			r.take(o.Without)
			if !isWord(o.Name, "rowid") {
				r.reject("table option")
			}
			r.take(o.Name)
			withoutRowid = true
			continue
		}
		if r.isNext(o.Name) && (strict || !isWord(o.Name, "strict")) {
			r.reject("table option")
		}
		r.take(o.Name)
		strict = true
	}
	switch {
	case !strict && !withoutRowid:
		r.reject("table without STRICT and WITHOUT ROWID")
	case !strict:
		r.reject("table without STRICT")
	case !withoutRowid:
		r.reject("table without WITHOUT ROWID")
	}
}

// isWord reports whether t is the bare word w, in any case of its letters. A word in quotes has its
// quotes in its text, and no keyword is spelled as one of the words that slice 1 takes.
func isWord(t ast.Token, w string) bool {
	return asciiLower(t.Text) == w
}

// insert: INSERT INTO table, an optional list of columns, VALUES with one or more rows of values,
// where each value is a literal, a parameter, or an expression, an optional ON CONFLICT, and an
// optional RETURNING.
//
// In place of VALUES, a select as [recognizer.wholeSelect] reads one that is a statement. A WITH stands
// before the INSERT or before the SELECT, or both, and the select sees the common table expressions of both,
// the inner ones first.
func (r *recognizer) insert(c *ast.Insert) *Insert {
	if s := r.failedInsert(c); s != nil {
		return s
	}
	r.accept(c)
	sel := selectOfInsert(c)
	if c.With != nil {
		if sel == nil {
			// VALUES reads no table.
			r.unexpected()
		}
		r.scope = &scope{with: c.With}
		r.resolveBodies(sel, c)
		r.with(c.With)
	} else if sel != nil {
		r.resolveBodies(sel, c)
	}
	// The row that an ON CONFLICT clause proposes has the default of each column that the statement
	// leaves out, so setting every column from excluded gives the row that REPLACE gives.
	const replace = "REPLACE; write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL"
	// others is where a statement with ON CONFLICT differs from one without REPLACE or OR IGNORE: SQLite takes
	// ON CONFLICT for the conflicts of its target, or for all without one, and the other for the rest.
	others, then := "no row has NULL in a NOT NULL column", "gives the column its default"
	if c.Upserts != nil && c.Upserts[0].LParen.Present() {
		others = "no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column"
		then = "deletes the other row, or gives the column its default"
	}
	if r.isNext(c.Insert) && c.Insert.Kind == token.Replace {
		if c.Upserts != nil {
			r.reject("REPLACE with ON CONFLICT; write INSERT if " + others + ", since REPLACE then " + then)
		}
		r.reject(replace)
	}
	r.take(c.Insert)
	if r.isNext(c.Or) {
		word := strings.ToUpper(c.Resolution.Text)
		switch {
		case word == "ABORT":
			r.reject("INSERT OR ABORT; leave OR ABORT out, which is what INSERT does")
		case word == "FAIL":
			if slices.ContainsFunc(c.Upserts, func(u *ast.Upsert) bool { return !u.Nothing.Present() }) {
				r.reject("INSERT OR FAIL with ON CONFLICT DO UPDATE; leave OR FAIL out, which gives the same rows but where a row breaks a NOT NULL or a UNIQUE constraint that ON CONFLICT does not decide for, since OR FAIL then keeps the rows before it")
			}
			r.reject("INSERT OR FAIL; if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit for a NOT NULL or a UNIQUE constraint, which keeps the rows before it, and roll back for any other error, such as that of a FOREIGN KEY, for which INSERT OR FAIL keeps no row either")
		case word == "IGNORE" && c.Upserts != nil && len(c.Upserts) == 1 && c.Upserts[0].Nothing.Present():
			r.reject("INSERT OR IGNORE with ON CONFLICT; write ON CONFLICT DO NOTHING without columns and without OR IGNORE, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column")
		case word == "IGNORE" && c.Upserts != nil:
			r.reject("INSERT OR IGNORE with ON CONFLICT; leave OR IGNORE out if no row has unique values that another row has in other columns than those of ON CONFLICT, nor NULL in a NOT NULL column, since OR IGNORE then skips the row")
		case word == "IGNORE":
			r.reject("INSERT OR IGNORE; write ON CONFLICT DO NOTHING, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column")
		case word == "ROLLBACK":
			r.reject("INSERT OR ROLLBACK; leave OR ROLLBACK out and roll the transaction back when INSERT fails")
		case c.Upserts != nil:
			r.reject("INSERT OR REPLACE with ON CONFLICT; leave OR REPLACE out if " + others + ", since OR REPLACE then " + then)
		default:
			r.reject("INSERT OR " + replace)
		}
	}
	r.take(c.Into)
	r.accept(c.Table)
	s := &Insert{Table: r.tableName(c.Table.Name)}
	if c.Columns != nil {
		r.take(c.LParen)
		r.accept(c.Columns)
		seen := map[string]bool{}
		for i, t := range c.Columns.Names {
			if i > 0 {
				r.take(c.Columns.Commas[i-1])
			}
			if r.isNext(t) && quotingName(t) == "" && seen[asciiLower(dequote(t))] {
				// SQLite takes the first value for the column and leaves the others unused.
				r.reject("column named twice")
			}
			n := r.name(t)
			seen[n.Fold()] = true
			s.Columns = append(s.Columns, n)
		}
		r.take(c.RParen)
	}
	if c.Select == nil {
		if r.isNext(c.Default) {
			r.reject("DEFAULT VALUES; name one column and give its default in VALUES, and leave the others out")
		}
		r.unexpected()
	}
	if sel != nil {
		s.Select = r.selectToInsert(c)
		// SQLite gives this error while it parses, before it looks for the table.
		s.failed = s.Select.withError != nil && duplicateName(c) != nil
	} else {
		r.values(c.Select, s)
	}
	if c.Upserts != nil {
		s.Conflict = r.conflict(s.Table, c.Upserts)
	}
	s.Returning = r.returning(c.Returning)
	return s
}

// values of the insert s: VALUES with one or more rows.
func (r *recognizer) values(sel *ast.Select, s *Insert) {
	r.accept(sel)
	values := sel.First.(*ast.Values)
	r.accept(values)
	r.take(values.Values)
	for i, row := range values.Rows {
		if i > 0 {
			r.take(values.Commas[i-1])
		}
		terms := r.row(row)
		if i == 0 {
			s.Values = terms
			continue
		}
		if s.More == nil {
			s.More = make([][]Term, 0, len(values.Rows)-1)
		}
		s.More = append(s.More, terms)
	}
	if len(sel.Compounds) > 0 && r.isNext(sel.Compounds[0].Op) {
		r.reject(valuesInCompound)
	}
}

// row of VALUES: one or more values in parentheses, each as [recognizer.setValue] reads the value of
// an assignment. A refusal that does not say what to write instead gets what [insteadInValues] says.
func (r *recognizer) row(row *ast.ValuesRow) []Term {
	r.accept(row)
	r.take(row.LParen)
	r.inValues = true
	defer func() {
		r.inValues = false
		v := recover()
		if v == nil {
			return
		}
		if st, ok := v.(stop); ok && !strings.Contains(st.err.What, "; ") {
			v = stop{&NotSupportedError{What: st.err.What + r.insteadInValues(st.err.What, st.err.Offset), Offset: st.err.Offset}}
		}
		panic(v)
	}()
	terms := make([]Term, 0, len(row.Exprs))
	for i, e := range row.Exprs {
		if i > 0 {
			r.take(row.Commas[i-1])
		}
		terms = append(terms, r.setValue(e))
	}
	r.take(row.RParen)
	return terms
}

// insteadInValues says what to write in place of a value of VALUES that is refused as what at the offset
// of the text, or is "" for a name that s4ql does not read, since SQLite finds no name there, for a
// parameter that is not a token of the text, and for an infinity, which s4ql does not store.
func (r *recognizer) insteadInValues(what string, offset int) string {
	switch what {
	case "name in brackets", "name in backticks", "single-quoted name", "empty name", "schema name", "column with the name of a table", "parameter", "infinite real number":
		return ""
	case "parameter beyond SQLite's limit":
		return "; insert the rows in several statements, in one transaction"
	case "parentheses":
		if instead, literal := r.insteadOfParentheses(offset); !literal {
			return instead
		}
	case "+ sign":
		return "; leave it out, which gives the same value"
	case "TRUE or FALSE":
		return "; write 1 or 0"
	case "EXISTS":
		return "; run it as the result column of a SELECT of its own, in the same transaction, and pass the value as a ?"
	case "subquery":
		return "; run its SELECT as a statement of its own, in the same transaction, and pass the value as a ?"
	}
	return "; compute the value in the application and pass it as a ?"
}

// insteadOfParentheses says what to write in place of parentheses at the offset that hold nothing of their
// own, and reports whether a sign before them would read what is inside them in another way without them.
func (r *recognizer) insteadOfParentheses(offset int) (string, bool) {
	at := slices.IndexFunc(r.tokens, func(t ast.Token) bool { return t.Offset == offset })
	held := at
	for held < len(r.tokens)-1 && r.tokens[held].Kind == token.LP {
		held++
	}
	if first := r.tokens[held]; r.tokens[at-1].Kind == token.Minus {
		switch {
		case first.Kind == token.Minus && !r.isOneValue(held+1, held-at):
			if held-at == 1 {
				return "; compute the value in the application and pass it as a ?", true
			}
		case first.Kind == token.Minus && r.tokens[held+1].Text == "9223372036854775808":
			if r.inDefault {
				return "; write the value that it gives", true
			}
			if r.startsValue(at - 2) {
				return "; write 9223372036854775808.0 in place of the two signs and the value", true
			}
			return "; pass -9223372036854775808 as a ?", true
		case first.Kind == token.Minus:
			return "; write + for the two signs between two values, and no sign elsewhere", true
		case strings.Contains(r.src[offset:first.Offset], "-"), strings.TrimLeft(first.Text, "0") == "9223372036854775808":
			// A comment takes the sign before it, and the smallest integer is a literal of its own.
			return "; write the sign and then the value, without a comment between them", true
		}
	}
	if held-at > 1 {
		return "; keep one pair around an operator that is not a condition or the whole argument of a function, and none around anything else, which gives the same value", false
	}
	return leaveOut, false
}

// isOneValue reports whether the tokens from the number at to the end of the outermost of the pairs of
// parentheses around them hold no operator but a sign before them.
func (r *recognizer) isOneValue(at, pairs int) bool {
	for _, t := range r.tokens[at:] {
		switch {
		case t.Kind == token.LP:
			pairs++
		case t.Kind == token.RP:
			pairs--
		case isOperator(t):
			return false
		}
		if pairs == 0 {
			return true
		}
	}
	return false
}

// startsValue reports whether a value starts after the token of the number at, so that a - there is its sign.
func (r *recognizer) startsValue(at int) bool {
	if at > 0 && r.tokens[at-1].Kind == token.Dot {
		// A name.
		return false
	}
	switch t := r.tokens[at]; t.Kind {
	case token.LP, token.Comma, token.All, token.And, token.Or, token.Select, token.Distinct, token.Where, token.Having, token.By, token.Set, token.Returning,
		token.Case, token.When, token.Then, token.Else, token.On:
		return true
	default:
		return isOperator(t)
	}
}

const (
	leaveOut       = "; leave them out, which gives the same value"
	valueCondition = "value of a condition in parentheses"
)

// rejectParentheses refuses p, whose parentheses hold nothing of their own, with what to write instead: what
// they hold, or for a condition that is no whole value without them, its value.
// [recognizer.insteadInValues] has the advice in VALUES.
func (r *recognizer) rejectParentheses(p *ast.Paren) {
	inner := withoutParentheses(p)
	if !r.inValues && r.isNext(p.LParen) && hasTruth(inner) && (r.isOperand(p) || isBinary(inner, token.And) || isBinary(inner, token.Or)) {
		r.rejectValue(p, false)
	}
	r.rejectNeedless(p)
}

// rejectNeedless refuses p, which without its parentheses is the same.
func (r *recognizer) rejectNeedless(p *ast.Paren) {
	instead, sign := r.insteadOfParentheses(p.LParen.Offset)
	_, nested := p.X.(*ast.Paren)
	switch {
	case r.inValues || !r.isNext(p.LParen):
		instead = ""
	case !nested && !sign:
		// The parenthesis of a subquery is none around a value.
		instead = leaveOut
	}
	r.reject("parentheses" + instead)
}

// rejectValue refuses p, a condition whose value is an operand or the argument of a function, with a CASE
// that gives that value, as text if text or beside an operator of text.
func (r *recognizer) rejectValue(p *ast.Paren, text bool) {
	if !inCase(p) {
		r.reject(valueCondition + r.insteadOfValue())
	}
	before, after := r.around(p)
	for _, t := range []ast.Token{before, after} {
		text = text || t.Kind == token.Concat || t.Kind == token.LikeKw || t.Kind == token.Escape
	}
	if text {
		r.reject(valueCondition + "; write CASE WHEN it is true THEN '1' WHEN its opposite is true THEN '0' END in their place")
	}
	r.reject(valueCondition + "; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in their place")
}

// around gives the tokens before and after p, the next token, or for none after it the zero token.
func (r *recognizer) around(p *ast.Paren) (before, after ast.Token) {
	if i := slices.Index(r.tokens, p.RParen) + 1; i < len(r.tokens) {
		after = r.tokens[i]
	}
	return r.tokens[r.next-1], after
}

// isOperand reports whether the parentheses of p, the next token, stand beside an operator.
func (r *recognizer) isOperand(p *ast.Paren) bool {
	before, after := r.around(p)
	return isOperator(before) || isOperator(after)
}

// isOperator reports whether t is an operator between values, or a word of one, but for AND and OR.
func isOperator(t ast.Token) bool {
	switch t.Kind {
	case token.Plus, token.Minus, token.Star, token.Slash, token.Rem, token.Concat, token.Ptr, token.BitAnd, token.BitOr, token.LShift, token.RShift, token.Is, token.IsNull, token.NotNull, token.In, token.Not, token.LikeKw, token.Escape, token.Between:
		return true
	}
	return comparisons[t.Kind] != 0
}

// conflict: the ON CONFLICT clauses us of an insert into table, of which one is supported: ON
// CONFLICT, its target, a list of one or more columns in parentheses, and DO NOTHING, which may stand
// without a target, or DO UPDATE SET and one or more assignments, as of an update, with an optional
// WHERE, as of an update without subqueries. In DO UPDATE, excluded.c names the column c of the row that the insert proposes.
func (r *recognizer) conflict(table Name, us []*ast.Upsert) Conflict {
	u := us[0]
	r.accept(u)
	start := r.take(u.On).Offset
	r.take(u.Conflict)
	r.own = table.Fold()
	defer func() { r.own = "" }()
	c := Conflict{}
	seen := map[string]bool{}
	if u.LParen.Present() {
		r.take(u.LParen)
		for i, o := range u.Target {
			if i > 0 {
				r.take(u.TargetCommas[i-1])
			}
			n := r.targetColumn(o, seen)
			seen[n.Fold()] = true
			c.Target = append(c.Target, n)
		}
		r.take(u.RParen)
	} else if !u.Nothing.Present() {
		// SQLite takes such a clause for every constraint of uniqueness of the table, so which row it
		// changes depends on the order in which SQLite made their indexes.
		r.reject("DO UPDATE without a conflict target; name the columns of one key or constraint of uniqueness, as in ON CONFLICT (email) DO UPDATE")
	}
	if u.TargetWhere != nil && r.isNext(u.TargetWhere.Where) {
		// SQLite matches the target to a partial index of the WHERE, or to an index that is not
		// partial, such as the primary key.
		r.reject("WHERE of a conflict target")
	}
	r.take(u.Do)
	if u.Nothing.Present() {
		r.take(u.Nothing)
		c.Action = DoNothing
	} else {
		r.take(u.Update)
		r.take(u.Set)
		c.Action = DoUpdate
		// SQLite reads excluded.c as the column c of the table when the table is named excluded.
		r.doUpdate, r.excluded = true, table.Fold() != "excluded"
		c.Set = r.assignments(u.Assignments, u.Commas, seen)
		if u.Where != nil {
			c.Where, _ = r.where(u.Where)
		}
		r.doUpdate, r.excluded = false, false
	}
	c.Span = Span{Start: start, End: r.tokens[r.next-1].End()}
	if len(us) > 1 && r.isNext(us[1].On) {
		// SQLite takes the first clause whose target the row of the insert meets.
		r.reject("second ON CONFLICT clause; write one ON CONFLICT DO NOTHING if every clause does nothing and together they name the key and every other unique set of the table, and otherwise, for one row at a time and in one transaction, look for the row with the values of each clause, in their order, where one without a target stands for the key and every other unique set, the last declared first, but a key of one INTEGER column before the others of its table, and at the first that there is, run its change as an UPDATE, or nothing for DO NOTHING, and if there is none, the INSERT without a clause")
	}
	return c
}

// targetColumn o of the target of an ON CONFLICT clause, after the columns of seen, by their folds:
// the bare name of a column, or one in double quotes, that seen does not have, without ASC or DESC.
// SQLite matches the target to the columns of an index, and so does not match an expression, a
// literal, or a column with another collation than the index's; parentheses around a name and ASC or
// DESC after it change nothing, and the pass supports neither.
func (r *recognizer) targetColumn(o *ast.OrderingTerm, seen map[string]bool) Name {
	r.accept(o)
	switch x := o.X.(type) {
	case *ast.ColumnRef:
		switch {
		case x.Table.Present():
			r.reject("column with the name of a table" + r.withoutTable(x))
		case isTrueOrFalse(x):
			// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
			r.reject("TRUE or FALSE")
		case r.isNext(x.Column) && quotingName(x.Column) == "" && seen[asciiLower(dequote(x.Column))]:
			// SQLite matches no index of the column twice.
			r.reject("column named twice")
		}
		r.accept(x)
	case *ast.Collate:
		r.reject("COLLATE")
	case *ast.Paren:
		if _, ok := withoutParentheses(x).(*ast.ColumnRef); ok {
			r.rejectParentheses(x)
		}
		r.reject("conflict target other than a column")
	default:
		r.reject("conflict target other than a column")
	}
	n := r.name(o.X.(*ast.ColumnRef).Column)
	if r.isNext(o.Order) {
		r.reject("ASC or DESC")
	}
	return n
}

// isExcluded reports whether x is excluded.c in the DO UPDATE of an ON CONFLICT clause, where it
// names the column c of the row that the insert proposes: a column with the name excluded before it,
// in any case of its letters, bare or in double quotes, single quotes, brackets, or backticks, as
// SQLite reads it, and without a schema. A name in quotes that the pass does not support is refused
// when it is read, by its quotes.
func (r *recognizer) isExcluded(x ast.Expr) bool {
	ref, ok := x.(*ast.ColumnRef)
	if !ok || !r.excluded || !ref.Table.Present() || ref.Schema.Present() {
		return false
	}
	v := ref.Table.Text
	switch v[0] {
	case '[', '`', '\'':
		v = v[1 : len(v)-1]
	case '"':
		v = dequote(ref.Table)
	}
	return asciiLower(v) == "excluded"
}

// excludedColumn x, which [recognizer.isExcluded] reports is excluded.c, 2 deep as SQLite counts it:
// the dot is an operator over the two names.
func (r *recognizer) excludedColumn(x ast.Expr) (Expression, int) {
	ref := x.(*ast.ColumnRef)
	r.accept(ref)
	table := r.name(ref.Table)
	r.take(ref.Dot2)
	return Expression{Kind: ExprExcluded, Table: table, Column: r.name(ref.Column), Span: spanOf(x)}, 2
}

// returning: an optional RETURNING and its result columns, the last clause of an insert, an update, or a
// delete, each read as [recognizer.result] reads one of the select list of a select from one table, but
// for a subquery, which SQLite computes again for each row, from the table as it is between two of the
// changes of the statement, and for * with the name of a table, which is an error there. An aggregate
// is an error there too, but the clause keeps it, since SQLite first looks for a column that the table
// does not have. A clause that the parser read before a token that the recognizer has not taken, such as
// the FROM of an update, stops at that token.
func (r *recognizer) returning(ret *ast.Returning) Returning {
	if ret == nil {
		return Returning{}
	}
	r.accept(ret)
	start := r.take(ret.Returning).Offset
	r.qualified, r.inReturning = true, true
	var results []ResultColumn
	var columns []Name
	plain := true
	for i, rc := range ret.Columns {
		if i > 0 {
			r.take(ret.Commas[i-1])
		}
		res, _ := r.result(nil, false, rc)
		results = append(results, res)
		plain = plain && res.Column != (Name{}) && res.Alias == (Name{})
		columns = append(columns, res.Column)
	}
	r.qualified, r.inReturning = false, false
	s := Returning{Span: Span{Start: start, End: r.tokens[r.next-1].End()}, Qualified: r.hasQualifier}
	switch {
	case len(results) == 1 && results[0].Star:
	case plain:
		s.Columns = columns
	default:
		s.Results = results
	}
	return s
}

// subqueryInReturning refuses a subquery in a RETURNING, with what to write instead. The two agree where
// the statement changes one row, or where the subquery does not read the table that it changes.
const subqueryInReturning = "subquery in RETURNING; return each column of the changed row that it names, and run it as a SELECT of its own after the statement, in the same transaction, with those values as arguments; where it reads the table that the statement changes, change one row with each statement, since SQLite runs it after the change of each row"

// ownColumn is what to write in place of a condition that is an operand in a RETURNING, or "" elsewhere.
func (r *recognizer) ownColumn() string {
	if !r.inReturning {
		return ""
	}
	return "; return each condition as a result column of its own, and combine the values in the application"
}

// give is the verb of a message that says to write a result column of a select list or of a RETURNING.
func (r *recognizer) give() string {
	if r.inReturning {
		return "return"
	}
	return "select"
}

// term e: a parameter, or a literal.
func (r *recognizer) term(e ast.Expr) Term {
	var v Term
	if p, ok := e.(*ast.Variable); ok {
		v.Parameter, v.Span = r.parameter(p)
	} else {
		v.Value, v.Span = r.literal(e)
	}
	return v
}

// maxParameters of a statement in SQLite, SQLITE_MAX_VARIABLE_NUMBER, which the binding in
// internal/sqlite keeps at its default.
const maxParameters = 32766

// parameter v: its number, as [recognizer.number] gives it.
func (r *recognizer) parameter(v *ast.Variable) (int, Span) {
	number := 0
	if r.isNext(v.Name) {
		number = r.number(v.Name.Text)
	}
	r.accept(v)
	r.take(v.Name)
	r.numbering.taken = append(r.numbering.taken, number)
	return number, Span{Start: v.Name.Offset, End: v.Name.End()}
}

// literal value: a decimal integer literal that fits in 64 bits or a real literal, with at most one
// - before either; a string; a blob; or NULL.
func (r *recognizer) literal(e ast.Expr) (Value, Span) {
	start := r.at()
	negative := false
	if u, ok := e.(*ast.Unary); ok {
		r.accept(u)
		r.sign(u.Op, u.X)
		negative = true
		e = u.X
	}
	return r.value(e, negative, start)
}

// sign op before the expression x of a literal: a -, which it takes. SQLite reads NULL after a sign
// as NULL, and the pass supports neither that nor any other sign.
func (r *recognizer) sign(op ast.Token, x ast.Expr) {
	if op.Kind == token.Plus && isNull(x) {
		r.reject("NULL after a sign")
	}
	if op.Kind != token.Minus {
		r.reject(r.unaryRefusal(op, x))
	}
	r.take(op)
	switch x := x.(type) {
	case *ast.Unary:
		if x.Op.Kind == token.Minus || x.Op.Kind == token.Plus {
			r.reject("second sign")
		}
		r.reject(r.unaryRefusal(x.Op, x.X))
	case *ast.Variable:
		r.reject("parameter after a sign")
	case *ast.Subquery, *ast.Exists:
		if r.inReturning {
			r.reject(subqueryInReturning)
		}
	}
	if isNull(x) {
		r.reject("NULL after a sign")
	}
}

// value of the literal e, after a - if negative, which starts at start: as [recognizer.literal]
// gives it.
func (r *recognizer) value(e ast.Expr, negative bool, start int) (Value, Span) {
	if c, ok := e.(*ast.ColumnRef); ok && r.isNext(c.Column) && !c.Table.Present() &&
		(isWord(c.Column, "true") || isWord(c.Column, "false")) {
		// SQLite reads a bare TRUE or FALSE where no column of that name is, as in VALUES, as 1 or 0.
		r.reject("TRUE or FALSE")
	}
	l, ok := e.(*ast.Literal)
	if !ok {
		r.unexpected()
	}
	t := l.Value
	var v Value
	switch t.Kind {
	case token.Integer:
		if strings.HasPrefix(t.Text, "0x") || strings.HasPrefix(t.Text, "0X") {
			r.reject("hex literal")
		}
		digits := t.Text
		if negative {
			digits = "-" + digits
		}
		i, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			r.reject("integer outside 64 bits")
		}
		v = Integer(i)
	case token.Float:
		// SQLite reads the literal after the sign, and negates the result.
		f := atof(t.Text)
		if math.IsInf(f, 0) {
			r.reject("infinite real number")
		}
		if negative {
			f = -f
		}
		v = Real(f)
	case token.String:
		if negative {
			r.reject("string after a sign")
		}
		v = Text(strings.ReplaceAll(t.Text[1:len(t.Text)-1], "''", "'"))
	case token.Blob:
		if negative {
			r.reject("blob after a sign")
		}
		b, err := hex.DecodeString(t.Text[2 : len(t.Text)-1])
		if err != nil {
			// The tokenizer gives a blob only for an even number of hex digits.
			panic(fmt.Sprintf("stmt: the blob literal %q: %v", t.Text, err))
		}
		v = Blob(b)
	case token.Null:
		v = Null{}
	default:
		r.reject(literalName(t))
	}
	r.take(t)
	return v, Span{Start: start, End: t.End()}
}

// isNull reports whether e is the literal NULL.
func isNull(e ast.Expr) bool {
	l, ok := e.(*ast.Literal)
	return ok && l.Value.Kind == token.Null
}

// literalName of the value of a literal that is not supported.
func literalName(t ast.Token) string {
	switch t.Kind {
	case token.QNumber:
		return "number with a digit separator"
	case token.CTimeKw:
		// Read here only after a sign, since it is an expression elsewhere: SQLite reads its text as a
		// number.
		return "text in arithmetic"
	default:
		return "literal"
	}
}

// unaryRefusal names the unary operator op of the value x, other than -, and for NOT what to write in
// its place.
func (r *recognizer) unaryRefusal(op ast.Token, x ast.Expr) string {
	if op.Kind != token.Not {
		return unaryName(op)
	}
	const name = "NOT operator"
	inner := withoutParentheses(x)
	_, column := inner.(*ast.ColumnRef)
	_, parameter := inner.(*ast.Variable)
	bare := column || parameter
	if r.inResult {
		// NOT NOT of conditions has the value of the conditions, which has no form of its own either.
		negated := inner
		for u, ok := negated.(*ast.Unary); ok && u.Op.Kind == token.Not; u, ok = negated.(*ast.Unary) {
			negated = withoutParentheses(u.X)
		}
		b, _ := negated.(*ast.Binary)
		subquery := false
		ast.Walk(inner, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.Subquery, *ast.Exists, *ast.InSelect, *ast.InTable:
				subquery = true
			}
			return !subquery
		})
		switch {
		case r.inReturning && subquery:
			return subqueryInReturning
		case r.inAgg && !bare, r.inHaving && isCondition(inner), r.inSort && !r.inGroupBy,
			b != nil && (b.Op.Kind == token.And || b.Op.Kind == token.Or):
			return name + r.insteadOfValue()
		case r.inAgg, r.inHaving:
		case isExists(inner):
			return name + "; select EXISTS (...), which is 0 where NOT EXISTS is 1"
		default:
			return notRefusal(x)
		}
	}
	constant := true
	ast.Walk(inner, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ColumnRef, *ast.FuncCall, *ast.Subquery, *ast.Exists:
			constant = false
		}
		return constant
	})
	switch {
	case bare && !r.inDefault:
		return name + "; write 1 - v for a value v of 0 or 1"
	case constant || r.inDefault:
		return name + "; write the value that it gives, 0, 1, or NULL"
	case r.perValue != "":
		return name + r.perValue
	case isCondition(inner):
		return name + asCondition
	}
	return name + "; compare the value with 0 in a condition of its own"
}

// asCondition is what to write in place of the value of a condition that is an operand.
const asCondition = "; write it as a condition of its own, or its opposite where the comparison needs it false"

// insteadOfValue says what to write in place of the value of a condition that has none.
func (r *recognizer) insteadOfValue() string {
	switch {
	case r.inReturning:
	case r.inSum:
		return "; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row"
	case r.inAgg:
		return "; select each condition as a result column of its own, and group and aggregate the rows outside the statement"
	case r.inHaving:
		return asCondition
	case r.inGroupBy:
		return "; group by each condition as a key of its own, and combine the groups"
	case r.inSort:
		return "; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT"
	}
	return "; " + r.give() + " each condition as a result column of its own"
}

// isExists reports whether e is EXISTS and a subquery.
func isExists(e ast.Expr) bool {
	_, ok := e.(*ast.Exists)
	return ok
}

// unaryName of a unary operator other than -.
func unaryName(op ast.Token) string {
	switch op.Kind {
	case token.Plus:
		return "+ sign"
	case token.BitNot:
		return "~ operator"
	case token.Not:
		return "NOT operator"
	default:
		return "unary operator"
	}
}

// selectCmd: SELECT, a select list as [recognizer.selectList] reads it, FROM table, and an optional
// WHERE, ORDER BY, and LIMIT, in that order; or SELECT and a select list alone, as
// [recognizer.withoutFrom] reads it.
func (r *recognizer) selectCmd(c *ast.SelectCmd) *Select {
	r.accept(c)
	if s := r.failedCompound(c.Select); s != nil {
		return s
	}
	r.resolveBodies(c.Select, c.Select)
	return r.wholeSelect(c.Select)
}

// wholeSelect sel of a statement, whose bodies [recognizer.resolveBodies] has resolved: the select with
// SQLite's error for the names of its common table expressions, and with the parameters of those that nothing
// reads.
func (r *recognizer) wholeSelect(sel *ast.Select) *Select {
	s := r.statementSelect(sel)
	if r.withError != nil {
		// Its bodies can go in a circle.
		value := Term{Value: Integer(1), Span: s.Span}
		s = &Select{Results: []ResultColumn{{Value: value}}, Span: s.Span, withError: r.withError}
		s.Unread = r.numbering.taken
		return s
	}
	for _, b := range r.bodies {
		b.Shared, b.reads = r.joinsBody && len(b.reads) > 1, nil
	}
	if s.bodiesDeep() > 100 {
		// SQLite fails for about 1,000 of them.
		panic(stop{&NotSupportedError{What: "more than 100 CTEs and subqueries in FROM, each read by the next", Offset: r.tokens[0].Offset}})
	}
	s.Unread = r.unreadParameters
	return s
}

// statementSelect sel of the statement or of a [Body]: a WITH, as [recognizer.with] reads it, if
// there is one, and the select in its scope.
func (r *recognizer) statementSelect(sel *ast.Select) *Select {
	outer := r.scope
	r.scope = outer.inner(sel)
	if sel.With != nil {
		r.accept(sel)
		r.with(sel.With)
	}
	if v, ok := sel.First.(*ast.Values); ok && r.isNext(v.Values) {
		r.reject("VALUES as a statement; write SELECT with the values of one row, without FROM, once for each row, with UNION ALL between them")
	}
	defer func() { r.scope = outer }()
	if len(sel.Compounds) > 0 {
		return r.compound(sel)
	}
	s, _ := r.selectOf(sel)
	return s
}

// selectOf sel: a select as [recognizer.selectCmd] reads it, or the select of a subquery, which has
// a FROM and one result column, or, for EXISTS, a full select list. It gives the select with its span from
// its SELECT to the end of its last token, and its height as SQLite counts it for a subquery: that of
// its deepest expression, of the select list, a WHERE, or a LIMIT, which is 2, or a column, which is
// 1.
func (r *recognizer) selectOf(sel *ast.Select) (*Select, int) {
	r.accept(sel)
	core, ok := sel.First.(*ast.SimpleSelect)
	if !ok {
		r.unexpected()
	}
	r.accept(core)
	start := r.take(core.Select).Offset
	if r.inner.Present() {
		// A name of the subquery can have that of its table before it, or that of a table of the statement.
		qualified, hasQualifier := r.qualified, r.hasQualifier
		r.hasQualifier = false
		defer func() { r.qualified, r.hasQualifier = qualified, hasQualifier }()
	}
	r.qualified = core.From != nil || r.inner.Present()
	var columns []Name
	var results []ResultColumn
	height := 1
	exists, existsCondition := r.exists, r.existsCondition
	r.exists, r.existsCondition = false, false
	r.checkSchemaColumns(core, exists)
	outer := r.core
	around := r.inCompound
	tables := r.tables
	r.core, r.tables, r.inCompound = core, nil, len(sel.Compounds) > 0
	if core.From != nil {
		r.tables = tableNames(core.From)
	}
	defer func() { r.core, r.tables, r.inCompound = outer, tables, around }()
	distinct, distinctAt := r.distinct(core, exists)
	if r.inner.Present() {
		// A subquery of several columns has a refusal of its own.
		if exists || len(core.Columns) == 1 {
			r.rejectJoinIn(core, existsCondition)
		}
		// An inner SELECT has its own aggregate scope, but shares the statement's
		// counts of parameters and aggregate calls.
		outerWhere, outerSeen, own := r.inAggWhere, r.whereAggSeen, r.own
		r.inAggWhere, r.whereAggSeen, r.own = false, false, tableOf(core.From)
		defer func() {
			r.inAggWhere, r.whereAggSeen, r.own = outerWhere, outerSeen, own
			r.scalarAggregate = false
		}()
		r.scalarAggregate = !exists && !r.inDefault && len(core.Columns) == 1 && (core.GroupBy != nil || aggregateResult(core.Columns[0].Expr))
	}
	if r.inner.Present() && !exists && !r.scalarAggregate {
		for i, rc := range core.Columns {
			if i > 0 {
				r.take(core.Commas[i-1])
			}
			if i == 1 {
				// SQLite gives `row value misused` when it prepares the statement, once it has found the
				// tables.
				r.reject("subquery of more than one column")
			}
			columns = r.resultColumn(rc, sel, columns)
		}
	} else {
		if exists {
			r.existsList = core
		}
		columns, results, height = r.selectList(core, exists)
		r.existsList = nil
	}
	if core.From == nil {
		if r.inner.Present() {
			if r.isNext(r.inner) {
				r.reject("SELECT without FROM")
			}
			r.rejectCompound(sel, exists)
			r.unexpected()
		}
		s := r.withoutFrom(core, start, columns, results)
		s.Distinct, s.DistinctAt = distinct, distinctAt
		return s, height
	}
	r.accept(core.From)
	r.take(core.From.From)
	table, alias, body := r.fromTable(core, 0)
	s := &Select{Table: table, Alias: alias, Body: body, Columns: columns, Results: results, Distinct: distinct, DistinctAt: distinctAt}
	grouped := core.GroupBy != nil && results != nil && !exists
	aggregate := grouped || s.HasAggregate()
	if !r.inner.Present() {
		// The WHERE and the ON of a statement are one expression for SQLite.
		r.inAggWhere, r.whereAggSeen, r.hasOn = aggregate, false, len(core.From.Items) > 1
	}
	var onDepths []int
	s.Joins, onDepths = r.joins(core)
	r.joinsBody = r.joinsBody || s.JoinsBody()
	r.whereHeight = 0
	if len(onDepths) > 0 {
		r.whereHeight = onDepths[0]
	}
	if s.Joins != nil {
		for _, rc := range core.Columns {
			if rc.Star.Present() {
				s.Stars = append(s.Stars, rc.Star.Offset)
			}
		}
	}
	if core.Where == nil && len(onDepths) > 1 {
		r.whereHeight = r.checkOnDepth(s, onDepths[0], onDepths[1:])
	}
	if core.Where != nil && r.alwaysTrue(core.Where) {
		s.Always = true
		if len(onDepths) > 1 {
			r.whereHeight = r.checkOnDepth(s, onDepths[0], onDepths[1:])
		}
	} else if core.Where != nil {
		if r.inner.Present() {
			r.inAggWhere = aggregate
			var where int
			s.Where, where = r.where(core.Where)
			height = max(height, where)
		} else {
			var depth int
			s.Where, depth = r.where(core.Where)
			height = max(height, depth)
			if onDepths != nil {
				depth = r.checkOnDepth(s, depth, onDepths)
			}
			r.checkWhereDepth(s.Where, depth)
			r.whereHeight = depth
		}
	}
	r.inAggWhere = false
	var aliases map[int]int
	if grouped {
		var depth int
		aliases, depth = r.groupBy(core.GroupBy, s, results, core.Having != nil)
		height = max(height, depth)
	}
	if h := core.Having; h != nil && !exists && (!r.inner.Present() || aggregate) && results != nil {
		r.accept(h)
		r.take(h.Having)
		r.inAggWhere = false
		var depth int
		s.Having, depth = r.having(h.X, s.GroupBy)
		height = max(height, depth)
	}
	if w := core.Window; w != nil && r.isNext(w.Window) {
		r.reject("WINDOW clause; leave it out, and write the window in the parentheses of OVER")
	}
	check := groupsCheck{aggregate: aggregate, grouped: grouped, limited: core.Limit != nil, scalar: r.inner.Present(), set: r.inBody}
	if core.OrderBy != nil {
		check.order = core.OrderBy.Order.Offset
		if r.bodyEnd.Present() && !r.inner.Present() && core.Limit == nil && r.isNext(core.OrderBy.Order) {
			if distinct {
				r.reject("ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY, and for an ORDER BY k outside the list of the DISTINCT, write GROUP BY in place of the DISTINCT, with min(k) in the list")
			}
			r.reject("ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY")
		}
		var depth int
		r.inAggWhere = false
		if distinct && !exists && !aggregate {
			s.OrderBy, depth = r.distinctOrder(core.OrderBy, s, core.Limit != nil)
		} else {
			s.OrderBy, depth = r.orderBy(core.OrderBy, s, aggregate, r.orderAdvice(exists, core.Limit != nil))
		}
		height = max(height, depth)
	}
	if len(aliases) > 0 {
		s.aliased = &aliasedGroups{r: *r, aliases: aliases, groupsCheck: check}
	} else {
		r.checkGroups(s, check)
	}
	if core.Limit != nil {
		if !grouped && s.HasAggregate() && r.isNext(core.Limit.Limit) {
			r.reject("LIMIT with an aggregate")
		}
		// SQLite's LIMIT is an expression of its own, one deeper than its count.
		s.Limit = r.limit(core.Limit)
		height = max(height, 2)
	}
	if !r.inner.Present() {
		// Those of EXISTS in the select list too, also without a WHERE. The subquery of IN has none.
		if !r.inBody {
			s.Subqueries = r.subqueries
		}
	}
	s.Qualified = r.hasQualifier
	s.Span = Span{Start: start, End: r.tokens[r.next-1].End()}
	if s.Body != nil || r.bodyEnd.Present() || slices.ContainsFunc(s.Joins, func(j Join) bool { return j.Body != nil }) {
		for i := range s.Results {
			v := &s.Results[i].Value
			r.spell(&v.Expression)
			if v.Value != nil {
				v.Spelling = r.spelling(Expression{Kind: ExprValue, Value: v.Value, Span: v.Span})
			}
		}
		for i := range s.OrderBy {
			r.spell(&s.OrderBy[i].Expression)
		}
		for i := range s.Having {
			r.spell(&s.Having[i])
		}
	}
	return s, height
}

// groupBy takes deterministic expressions over the input columns, and the position or the alias of a
// result column of results, whose value a position then is, as the grouping terms of s. It gives the number
// of the result column of each term that is an alias, by the index of the term, as [aliasedTerms] does,
// which is checked once the table is known, and the depth of the terms. having is whether the select has
// a HAVING.
func (r *recognizer) groupBy(g *ast.GroupBy, s *Select, results []ResultColumn, having bool) (map[int]int, int) {
	r.accept(g)
	r.take(g.Group)
	r.take(g.By)
	r.inGroupBy = true
	defer func() { r.inGroupBy = false }()
	var keys []Expression
	var offsets, positions []int
	var depth int
	for i, x := range g.Exprs {
		if i > 0 {
			r.take(g.Commas[i-1])
		}
		at := r.at()
		offsets = append(offsets, at)
		if p, at, ok := r.position(x); ok {
			keys = append(keys, groupPosition(p, at, results))
			positions = append(positions, p)
			continue
		}
		if positionInDisguise(x) {
			r.reject("position in GROUP BY other than a decimal number; write the number alone")
		}
		if isConstant(x) {
			r.reject(r.groupValueRefusal(results, len(g.Exprs), having))
		}
		e, h := r.sortExpression(x)
		keys = append(keys, e)
		positions = append(positions, 0)
		depth = max(depth, h)
	}
	aliases := aliasedTerms(g, keys, results)
	if len(aliases) == 0 && !failsGroups(keys) {
		r.checkGroupTerms(keys, results, offsets, having)
	}
	s.GroupBy, s.GroupOffsets, s.GroupResults = keys, offsets, positions
	return aliases, depth
}

func (r *recognizer) sortExpression(x ast.Expr) (Expression, int) {
	exists := x
	for u, ok := exists.(*ast.Unary); ok && u.Op.Kind == token.Not; u, ok = exists.(*ast.Unary) {
		exists = withoutParentheses(u.X)
	}
	if isExists(exists) {
		r.reject("EXISTS in a sort key")
	}
	if _, ok := x.(*ast.Paren); ok {
		if _, ok := withoutParentheses(x).(*ast.ColumnRef); ok {
			clause := "ORDER"
			if r.inGroupBy {
				clause = "GROUP"
			}
			r.reject("parentheses in " + clause + " BY; leave them out")
		}
	}
	r.inResult, r.inSort = true, true
	defer func() { r.inResult, r.inSort = false, false }()
	if e, h, ok := r.conditionValue(x); ok {
		return e, h
	}
	return r.expression(x, "expression deeper than SQLite's limit", anywhere)
}

// writtenAs gives e with each column that one of e and other names with its table, and the other
// without it, as other writes it. The two are one column where SQLite finds both: a name without a table is
// that of the only table of the statement that has it. Whether the tables have both is not checked here. In a
// subquery, a name with a table that is not in its FROM is a column of the statement around it, and stays,
// unless loose is set.
func (r *recognizer) writtenAs(e, other Expression, loose bool) Expression {
	if a, b := e.Column, other.Column; (a.Qualifier == "") != (b.Qualifier == "") && asciiLower(a.Value) == asciiLower(b.Value) && (loose || !r.outside(a) && !r.outside(b)) {
		e.Column = b
	}
	e.Operands = slices.Clone(e.Operands)
	for i := range min(len(e.Operands), len(other.Operands)) {
		e.Operands[i] = r.writtenAs(e.Operands[i], other.Operands[i], loose)
	}
	return e
}

// outside reports whether the column n names a table that the subquery that the recognizer reads does not have.
func (r *recognizer) outside(n Name) bool {
	return n.Qualifier != "" && r.inSubquery() && r.core != nil && !slices.Contains(r.tables, asciiLower(n.Qualifier))
}

// allOutside reports whether every column in e is [recognizer.outside].
func (r *recognizer) allOutside(e Expression) bool {
	return (e.Kind != ExprColumn || r.outside(e.Column)) && !slices.ContainsFunc(e.Operands, func(o Expression) bool { return !r.allOutside(o) })
}

// matchGroup gives the number, from 1, of the first of keys that is e for SQLite, which compares what
// the names stand for, or 0.
func (r *recognizer) matchGroup(keys []Expression, e Expression) int {
	return slices.IndexFunc(keys, func(key Expression) bool { return r.sameKey(r.writtenAs(e, key, false), key) }) + 1
}

// spelledApart says what to write where one of keys is e but for the table of a column outside the subquery, which
// one of the two leaves out, or gives "". Where no table of the subquery has the column, the two are one term for
// SQLite, and otherwise they are two.
func (r *recognizer) spelledApart(keys []Expression, e Expression) string {
	if !slices.ContainsFunc(keys, func(key Expression) bool { return r.sameKey(r.writtenAs(e, key, true), key) }) {
		return ""
	}
	return "if the two terms name the same columns, write each in both with its table before it, as in t.c"
}

// sameKey reports whether a and b, which write each column in one way, are one expression for SQLite.
func (r *recognizer) sameKey(a, b Expression) bool {
	return a.Equal(b) && r.sameSortLiterals(a, b)
}

// having reads the conditions of e, those of the select list joined by AND and OR. The keys are those of
// GROUP BY, to name the NOT of one. It gives the conditions that AND joins at the top, and their height
// as SQLite counts it.
func (r *recognizer) having(e ast.Expr, keys []Expression) ([]Expression, int) {
	r.inResult, r.inHaving, r.keys = true, true, keys
	defer func() { r.inResult, r.inHaving = false, false }()
	having, height := r.havingConditions(e)
	r.checkHavingDepth(having, height)
	return having, height
}

// negatesKey reports whether e, or a condition that AND or OR joins in it, is a key of GROUP BY.
func (r *recognizer) negatesKey(e ast.Expr) bool {
	return slices.ContainsFunc(joinedIn(e, token.And, token.Or), func(e ast.Expr) bool {
		text := r.tokensOf(spanOf(e))
		return slices.ContainsFunc(r.keys, func(k Expression) bool { return sameTokens(text, r.tokensOf(k.Span)) })
	})
}

// joinedIn gives the expressions that the operators ops join in e, without the parentheses around them, in the
// order of the text. It calls itself for none, since a chain of them can be longer than SQLite's limit before the
// check of the depth.
func joinedIn(e ast.Expr, ops ...token.Kind) []ast.Expr {
	var joined []ast.Expr
	for left := []ast.Expr{e}; len(left) > 0; {
		e := withoutParentheses(left[len(left)-1])
		left = left[:len(left)-1]
		if b, ok := e.(*ast.Binary); ok && slices.Contains(ops, b.Op.Kind) {
			left = append(left, b.Y, b.X)
		} else {
			joined = append(joined, e)
		}
	}
	return joined
}

// sameTokens reports whether a and b, as [recognizer.tokensOf] gives them, are equal but for a column that
// one of them names with its table, and the other without.
func sameTokens(a, b []string) bool {
	qualified := func(ts []string) bool { return len(ts) > 2 && ts[1] == "." }
	for len(a) > 0 && len(b) > 0 {
		if q := qualified(a); q != qualified(b) {
			if q {
				a = a[2:]
			} else {
				b = b[2:]
			}
		}
		if a[0] != b[0] {
			return false
		}
		a, b = a[1:], b[1:]
	}
	return len(a) == len(b)
}

// tokensOf gives the tokens at s, a name and a keyword in lower case and without quotes.
func (r *recognizer) tokensOf(s Span) []string {
	var texts []string
	first, _ := slices.BinarySearchFunc(r.tokens, s.Start, func(t ast.Token, start int) int { return cmp.Compare(t.Offset, start) })
	for _, t := range r.tokens[first:] {
		switch {
		case t.End() > s.End:
			return texts
		case t.Kind == token.String:
			texts = append(texts, t.Text)
		default:
			texts = append(texts, asciiLower(dequote(t)))
		}
	}
	return texts
}

// havingConditions of e as [recognizer.conditions] reads those of a WHERE: the conditions that AND
// joins, where one of OR is an [ExprOr], whose sides that AND joins are an [ExprAnd] each.
func (r *recognizer) havingConditions(e ast.Expr) ([]Expression, int) {
	if isBinary(e, token.Or) {
		var sides []Expression
		height := r.joined(e, token.Or, "expression deeper than SQLite's limit", func(e ast.Expr) int {
			conditions, height := r.havingConditions(e)
			side := conditions[0]
			if len(conditions) > 1 {
				side = Expression{Kind: ExprAnd, Operands: conditions, Span: spanOf(withoutParentheses(e))}
			}
			if side.Kind == ExprOr {
				if len(sides) > 0 {
					side.Operands[0].Grouped = true
				}
				sides = append(sides, side.Operands...)
			} else {
				sides = append(sides, side)
			}
			return height
		})
		return []Expression{{Kind: ExprOr, Operands: sides, Span: spanOf(e)}}, height
	}
	const groupsInFrom = "write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE "
	var conditions []Expression
	height := r.joined(e, token.And, "expression deeper than SQLite's limit", func(e ast.Expr) int {
		if p, ok := e.(*ast.Paren); ok && isCondition(e) {
			var inner []Expression
			var height int
			r.grouped(p, func() { inner, height = r.havingConditions(p.X) })
			if len(conditions) > 0 && len(inner) > 1 {
				inner[0].Grouped = true
			}
			conditions = append(conditions, inner...)
			return height
		}
		if u, ok := e.(*ast.Unary); ok && u.Op.Kind == token.Not {
			switch {
			case isExists(withoutParentheses(u.X)):
				r.reject("NOT EXISTS in HAVING; " + groupsInFrom + "NOT EXISTS (...)")
			case isCondition(u.X) && r.negatesKey(u.X):
				// The opposite of a key is no key.
				r.reject(notRefusal(u.X) + "; add the opposite of a key to GROUP BY")
			}
			r.reject(notRefusal(u.X))
		}
		if _, ok := e.(*ast.Exists); ok {
			r.reject("EXISTS in HAVING; " + groupsInFrom + "EXISTS (...)")
		}
		if is, ok := e.(*ast.Is); ok && testsLiteral(is) {
			r.reject("literal before IS in HAVING; write 1 = 1 if it is true, or, if it is false, 1 = 0 in place of it and of each condition that AND joins with it")
		}
		if b, ok := e.(*ast.Binary); ok && comparisons[b.Op.Kind] != 0 && (isSubquery(b.X) || isSubquery(b.Y)) {
			r.reject("subquery in HAVING; " + groupsInFrom + "x.v = (SELECT ...)")
		}
		c, height, ok := r.conditionValue(e)
		if !ok {
			r.jsonCondition(e)
			r.reject(r.havingRefusal(e))
		}
		if height > maxDepth {
			r.reject("expression deeper than SQLite's limit")
		}
		conditions = append(conditions, c)
		return height
	})
	return conditions, height
}

// isSubquery reports whether e is a scalar subquery, in parentheses of its own alone.
func isSubquery(e ast.Expr) bool {
	_, ok := e.(*ast.Subquery)
	return ok
}

// havingRefusal names the value e in HAVING, which SQLite reads as a number that is not zero, with the condition to
// write instead where it is one that takes a comparison.
func (r *recognizer) havingRefusal(e ast.Expr) string {
	const (
		name    = "HAVING other than a condition"
		compare = "<> 0 after an integer, or <> 0.0 after a real"
	)
	x := withoutParentheses(e)
	write := "; write " + compare
	if x != e {
		write = "; leave out the parentheses, and write " + compare
	}
	switch x := x.(type) {
	case *ast.ColumnRef:
		switch {
		case !x.Table.Present() && slices.ContainsFunc(r.core.Columns, func(c *ast.ResultColumn) bool {
			return c.Alias.Present() && asciiLower(dequote(c.Alias)) == asciiLower(dequote(x.Column))
		}):
			return name + "; write a column of that name with its table before it, which GROUP BY has to have, or, where there is none, the expression that the alias names, and " + compare + ", but nothing after a condition"
		case isTrueOrFalse(x):
			return name + `; write 1 = 1 for TRUE and 1 = 0 for FALSE, or "true" <> 0 for a column of that name`
		}
		return name + write
	case *ast.FuncCall, *ast.Case, *ast.Cast:
		return name + write
	case *ast.Unary:
		if x.Op.Kind == token.Minus {
			return name + write
		}
	case *ast.Binary:
		if arithmetic[x.Op.Kind] != 0 {
			return name + write
		}
	case *ast.Literal:
		if x.Value.Kind == token.Integer || x.Value.Kind == token.Float {
			return name + write
		}
	}
	return name
}

// checkGroupColumns checks references outside calls against GROUP BY and
// extends the duplicate check for random aggregates across HAVING and ORDER BY.
func (r *recognizer) checkGroupColumns(s *Select) {
	var random, extrema []Expression
	// aliased are the results whose aliases an expression can name: none in the select list itself.
	var aliased []ResultColumn
	var walk func(*Expression)
	walk = func(e *Expression) {
		if e.Kind == ExprAggregate {
			// SQLite analyzes the select list, ORDER BY, then HAVING.
			// Only a new min or max can change which row it retains.
			if len(s.GroupBy) > 0 && (e.Aggregate == AggMin || e.Aggregate == AggMax) && r.matchGroup(extrema, *e) == 0 {
				if r.spelledApart(extrema, *e) != "" {
					// Whether it is new depends on the columns of the tables.
					panic(stop{&NotSupportedError{What: "min or max of a column written with its table and of one without, in a subquery with GROUP BY; write each column with its table before it, as in t.c", Offset: e.Span.Start}})
				}
				extrema = append(extrema, *e)
				s.GroupExtremum = *e
			}
			return
		}
		if i := r.matchGroup(s.GroupBy, *e); i > 0 {
			if e.Kind != ExprColumn {
				e.Group = i
			}
			return
		}
		if e.Kind == ExprColumn {
			if r.outside(e.Column) {
				// It has one value for all groups.
				return
			}
			panic(stop{&NotSupportedError{What: r.besideColumn("column outside GROUP BY", e.Column, aliased), Offset: e.Column.Offset}})
		}
		if e.Kind == ExprLike {
			// SQLite analyzes the pattern before the operand that LIKE tests.
			walk(&e.Operands[1])
			walk(&e.Operands[0])
			for i := range e.Operands[2:] {
				walk(&e.Operands[2+i])
			}
			return
		}
		for i := range e.Operands {
			walk(&e.Operands[i])
		}
	}
	for i := range s.Results {
		c := &s.Results[i]
		if c.Column.Raw != "" {
			walk(&Expression{Kind: ExprColumn, Column: c.Column})
		}
		walk(&c.Value.Expression)
		r.duplicateRandomAggregate(c.Value.Expression, &random)
	}
	aliased = s.Results
	for i := range s.OrderBy {
		c := &s.OrderBy[i]
		if c.Expression.Present() {
			walk(&c.Expression)
			if off, dup := r.duplicateRandomAggregate(c.Expression, &random); dup {
				panic(stop{&NotSupportedError{What: "duplicate aggregate with randomblob", Offset: off}})
			}
		}
	}
	for i := range s.Having {
		walk(&s.Having[i])
		e := s.Having[i]
		if off, dup := r.duplicateRandomAggregate(e, &random); dup {
			panic(stop{&NotSupportedError{What: "duplicate aggregate with randomblob", Offset: off}})
		}
	}
}

// aggregateResult reports whether e needs the aggregate select-list rules
// instead of the scalar subquery's ordinary column or star rules.
func aggregateResult(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		switch c := n.(type) {
		case *ast.Subquery, *ast.Exists:
			return false
		case *ast.FuncCall:
			found = found || !callsWindow(c) && isAggregateName(asciiLower(dequote(c.Name)), len(c.Args))
		}
		return !found
	})
	return found
}

// withoutFrom: the select of core without FROM, a statement and no subquery, whose select list the
// recognizer has read from start as columns and results, as [recognizer.selectList] gives them, with
// the subqueries of its EXISTS. It gives one row. SQLite takes WHERE, ORDER BY, and LIMIT after the
// select list too, which the pass does not support there; any other clause is not taken, so it is
// not supported by its own name.
func (r *recognizer) withoutFrom(core *ast.SimpleSelect, start int, columns []Name, results []ResultColumn) *Select {
	switch {
	case core.Where != nil && r.isNext(core.Where.Where):
		r.reject("WHERE without FROM")
	case core.OrderBy != nil && r.isNext(core.OrderBy.Order):
		r.reject("ORDER BY without FROM")
	case core.Limit != nil && r.isNext(core.Limit.Limit):
		r.reject("LIMIT without FROM")
	case hasAggregate(results) && (r.next == len(r.tokens) || r.isNext(r.tree.Semi) || r.isNext(r.bodyEnd) || r.isNext(r.selectEnd)):
		r.reject("aggregate without FROM")
	}
	return &Select{Columns: columns, Results: results, Subqueries: r.subqueries, Span: Span{Start: start, End: r.tokens[r.next-1].End()}}
}

// hasAggregate reports whether any result column of results holds an aggregate.
func hasAggregate(results []ResultColumn) bool {
	for _, rc := range results {
		if rc.Value.Expression.HasAggregate() {
			return true
		}
	}
	return false
}

// existsSubquery e, EXISTS and SELECT and its clauses in parentheses, as [recognizer.selectOf] reads
// them for a select list of any form, as the whole value of a result column or as a condition of the
// WHERE of a statement, and not in a subquery. It adds the select to the subqueries of the statement,
// and gives its number, its span from EXISTS to the closing parenthesis, and its height as SQLite
// counts it, one more than that of its select. deep names what is deeper than SQLite's limit there.
func (r *recognizer) existsSubquery(e *ast.Exists, deep string) (int, Span, int) {
	if r.inSubquery() {
		r.nested(nestedSubquery)
	}
	r.accept(e)
	start := r.take(e.Exists).Offset
	r.take(e.LParen)
	inResult := r.inResult
	r.inner, r.exists, r.existsOf, r.inResult = e.RParen, true, e.Select, false
	s, height := r.selectOf(e.Select)
	r.inner, r.inResult = ast.Token{}, inResult
	r.rejectCompound(e.Select, true)
	if height+1 > maxDepth && r.isNext(e.RParen) {
		// SQLite gives `Expression tree is too large (maximum depth 1000)` while it parses.
		r.reject(deep)
	}
	r.take(e.RParen)
	r.subqueries = append(r.subqueries, *s)
	r.heights = append(r.heights, height)
	return len(r.subqueries), Span{Start: start, End: e.RParen.End()}, height + 1
}

// nested refuses a subquery in a subquery, where what says what to write for one that names no column outside it.
func (r *recognizer) nested(what string) {
	r.refuseInLeftOn()
	alone, unnamed := aggregatesOutside(r.tree.Cmd, nil)
	if alone {
		r.reject(aggregateOutside)
	}
	what += ", or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments"
	if unnamed {
		what += "; before that, write each column in an aggregate with its table, since an aggregate of columns outside its subquery alone has no such rewrite"
	}
	r.reject(what)
}

// noneInLeftOn refuses a subquery in the ON of a LEFT JOIN for which the rewrite of any other place, which drops
// rows, gives other rows.
const noneInLeftOn = "subquery in the ON of a LEFT JOIN in a form that does not run there; no rewrite as one statement is known, so select the rows of each table in a statement of its own, in the same transaction, run the subquery for each pair of them with their values as arguments, and join them in the application"

// refuseInLeftOn refuses what is next by [noneInLeftOn] in the ON of a LEFT JOIN.
func (r *recognizer) refuseInLeftOn() {
	if r.inLeft {
		r.reject(noneInLeftOn)
	}
}

// nestedSubquery is what [recognizer.nested] refuses for a scalar subquery or EXISTS.
const nestedSubquery = "subquery in a subquery, where s4ql runs one level; run the inner SELECT as a statement of its own first, and write what it gives as arguments"

// aggregateOutside is what is refused for an aggregate of columns outside its subquery alone.
const aggregateOutside = "aggregate of columns outside a subquery alone, which SQLite computes over the rows of the statement around it; no rewrite as one statement is known, so select the aggregate in a statement of its own, and compute the rest in the application"

// aggregatesOutside reports whether a subquery in n has an aggregate whose columns all name a table that the
// select of the aggregate does not read, which is then one of a select around it, and whether one has an
// aggregate of columns without a table, of which the pass cannot tell. reads are the tables of the select that
// holds n, or nil outside every subquery. A select n is one of a subquery itself.
func aggregatesOutside(n ast.Node, reads []string) (alone, unnamed bool) {
	// part of n that is still to walk. A subquery is a part of its own, and no walk is in another, since a chain of
	// IN can be longer than SQLite's limit before the check of the depth.
	type part struct {
		n        ast.Node
		reads    []string
		subquery bool
	}
	_, is := n.(*ast.Select)
	parts := []part{{n, reads, is}}
	subqueries := map[*ast.Select]bool{}
	for len(parts) > 0 {
		p := parts[len(parts)-1]
		parts = parts[:len(parts)-1]
		ast.Walk(p.n, func(m ast.Node) bool {
			switch m := m.(type) {
			case *ast.Subquery:
				subqueries[m.Select] = true
			case *ast.Exists:
				subqueries[m.Select] = true
			case *ast.InSelect:
				subqueries[m.Select] = true
			case *ast.Select:
				if m != p.n {
					parts = append(parts, part{m, p.reads, p.subquery || subqueries[m]})
					return false
				}
			case *ast.SimpleSelect:
				if m != p.n {
					parts = append(parts, part{m, tableNames(m), p.subquery})
					return false
				}
			case *ast.FuncCall:
				if p.subquery && m.Over == nil && isAggregateName(asciiLower(dequote(m.Name)), len(m.Args)) {
					a, u := columnsOutside(m, p.reads)
					alone, unnamed = alone || a, unnamed || u
				}
			}
			return true
		})
	}
	return alone, unnamed
}

// columnsOutside reports whether the columns of the aggregate c all name a table that is not one of reads, and
// whether they do but for those without a table.
func columnsOutside(c *ast.FuncCall, reads []string) (alone, unnamed bool) {
	columns, outside, bare := 0, 0, 0
	ast.Walk(c, func(n ast.Node) bool {
		if ref, ok := n.(*ast.ColumnRef); ok {
			columns++
			if !ref.Table.Present() {
				bare++
			} else if !slices.Contains(reads, asciiLower(dequote(ref.Table))) {
				outside++
			}
		}
		_, inner := n.(*ast.Select)
		return !inner
	})
	return columns > 0 && outside == columns, bare > 0 && outside+bare == columns
}

// subquery sq, the value of a comparison, of a result column, or of an assignment: SELECT and its clauses
// in parentheses, as [recognizer.selectOf] reads them, in a statement and not in a subquery. It
// adds the select to the subqueries of the statement, and gives the term that names it, and its
// height as SQLite counts it, one more than that of its select. deep names what is deeper than SQLite's
// limit there.
func (r *recognizer) subquery(sq *ast.Subquery, deep string) (Term, int) {
	if r.inSubquery() {
		r.nested(nestedSubquery)
	}
	r.accept(sq)
	start := r.take(sq.LParen).Offset
	inResult := r.inResult
	r.inner, r.inResult = sq.RParen, false
	s, height := r.selectOf(sq.Select)
	r.inner, r.inResult = ast.Token{}, inResult
	r.rejectCompound(sq.Select, false)
	if height+1 > maxDepth && r.isNext(sq.RParen) {
		// SQLite gives `Expression tree is too large (maximum depth 1000)` while it parses.
		r.reject(deep)
	}
	r.take(sq.RParen)
	r.subqueries = append(r.subqueries, *s)
	r.heights = append(r.heights, height)
	return Term{Subquery: len(r.subqueries), Span: Span{Start: start, End: sq.RParen.End()}}, height + 1
}

// orderBy: ORDER BY and one or more terms, separated by commas, of which no two order by one column
// or one result column, as [resultTarget] tells them apart: the position of a result column of the select
// s, or a name, which is the alias of a result column where one has it, as [OrderColumn.Result] says.
// With aggregate a term is any expression too, and advice says what to write in place of one without.
func (r *recognizer) orderBy(o *ast.OrderBy, s *Select, aggregate bool, advice string) ([]OrderColumn, int) {
	var height int
	r.accept(o)
	r.take(o.Order)
	r.take(o.By)
	seen := map[string]bool{}
	var columns []OrderColumn
	for i, term := range o.Terms {
		if i > 0 {
			r.take(o.Commas[i-1])
		}
		if _, plain := term.X.(*ast.ColumnRef); aggregate && !plain {
			r.accept(term)
			c, ok := r.positionTerm(term, s, seen)
			if !ok {
				r.noWindowOrder(term.X)
				r.refuseConstant(term.X)
				var h int
				c.Expression, h = r.sortExpression(term.X)
				height = max(height, h)
				c.Descending = r.descending(term)
				c.Result = r.resultOf(s.Results, c.Expression)
			}
			columns = append(columns, c)
			continue
		}
		columns = append(columns, r.orderColumn(term, seen, s, advice))
	}
	return columns, height
}

// positionTerm takes the term o of the ORDER BY of the select s if it is a position, as
// [recognizer.position] says. It refuses one that orders by what seen holds.
func (r *recognizer) positionTerm(o *ast.OrderingTerm, s *Select, seen map[string]bool) (OrderColumn, bool) {
	p, at, ok := r.position(o.X)
	if !ok {
		return OrderColumn{}, false
	}
	c := orderPosition(p, at, s.Columns, s.Results)
	r.see(seen, c, s.Results)
	c.Descending = r.descending(o)
	return c, true
}

// see adds what the term c of ORDER BY orders by to seen, and refuses it if seen has it, or if it is
// count(*) over ().
func (r *recognizer) see(seen map[string]bool, c OrderColumn, results []ResultColumn) {
	if isWindowCount(results, c.Result) {
		panic(stop{&NotSupportedError{What: WindowCountInOrder, Offset: c.Name.Offset}})
	}
	target := c.target(results)
	if target == "" {
		return
	}
	if seen[target] {
		panic(stop{&NotSupportedError{What: namedTwice, Offset: c.Name.Offset}})
	}
	seen[target] = true
}

// descending takes ASC or DESC after the term o of ORDER BY, and reports whether it is DESC.
func (r *recognizer) descending(o *ast.OrderingTerm) bool {
	if o.Order.Present() {
		r.take(o.Order)
	}
	return o.Order.Kind == token.Desc
}

// resultOf gives the number, from 1, of the result column of results that the expression e of ORDER BY
// repeats, or 0. SQLite resolves an expression to the last matching result.
func (r *recognizer) resultOf(results []ResultColumn, e Expression) int {
	for j := len(results) - 1; j >= 0; j-- {
		if other := results[j].Value.Expression; r.matchGroup([]Expression{other}, e) > 0 {
			return j + 1
		}
	}
	return 0
}

// sameSortLiterals checks the spelling SQLite uses to match a sort key
// after [Expression.Equal] has matched values and structure.
func (r *recognizer) sameSortLiterals(a, b Expression) bool {
	return r.spelling(a) == r.spelling(b) && slices.EqualFunc(a.Operands, b.Operands, r.sameSortLiterals)
}

// spell gives each node of e its [Expression.Spelling].
func (r *recognizer) spell(e *Expression) {
	e.Spelling = r.spelling(*e)
	for i := range e.Operands {
		r.spell(&e.Operands[i])
	}
}

// spelling gives the [Expression.Spelling] of the node e. SQLite stores small unsigned decimal tokens as
// integers and the minus as a separate operator. Real, large integer, and blob tokens keep their exact text.
func (r *recognizer) spelling(e Expression) string {
	last := func() int {
		return sort.Search(len(r.tokens), func(i int) bool { return r.tokens[i].End() >= e.Span.End })
	}
	switch v := e.Value.(type) {
	case Integer:
		if v >= -math.MaxInt32 && v <= math.MaxInt32 {
			if r.src[e.Span.Start] == '-' {
				return "-"
			}
			return ""
		}
		return r.tokens[last()].Text
	case Real, Blob:
		// The final token excludes the sign and any intervening comments.
		return r.tokens[last()].Text
	}
	switch {
	case e.Function.Current():
		// CURRENT_DATE and date() are calls of two functions in SQLite, which compares their names in
		// any case, and date() and date('now') differ in their arguments, as below.
		i := last()
		switch {
		case r.tokens[i].Kind == token.CTimeKw:
			return "keyword"
		case r.tokens[i-1].Kind == token.String:
			return r.tokens[i-1].Text
		}
	case e.Function.Cast() != 0:
		// SQLite compares the type of a CAST with the case of its letters.
		return r.tokens[last()-1].Text
	case e.Function == FuncStrftime:
		// The typed expression omits the optional time argument. SQLite
		// compares it as a string, including the case of its letters.
		if i := last(); r.tokens[i-2].Kind == token.Comma {
			return r.tokens[i-1].Text
		}
	}
	return ""
}

// aliasOf the fold of a name of ORDER BY among the result columns results: the number, from 1, of the
// first whose alias has the fold, or 0 if none has.
func aliasOf(results []ResultColumn, fold string) int {
	for i, rc := range results {
		if rc.Alias != (Name{}) && rc.Alias.Fold() == fold {
			return i + 1
		}
	}
	return 0
}

// starBefore reports whether a result column of results before the result column of the number k,
// from 1, is *; it is false for 0.
func starBefore(results []ResultColumn, k int) bool {
	for i := range max(k-1, 0) {
		if results[i].Star {
			return true
		}
	}
	return false
}

// resultTarget of the result column of the number k, from 1, of results: what a term of ORDER BY that
// names it orders by, as a key that is the same for two terms that order by one thing. A column alone
// is that column.
func resultTarget(results []ResultColumn, k int) string {
	if c := results[k-1].Column; c != (Name{}) {
		return "column " + c.Fold()
	}
	return fmt.Sprint("result ", k)
}

// orderColumn o of the ORDER BY of the select s, after the terms that order by what seen holds, as
// [OrderColumn.target] gives it: the position of a result column, or the bare name of a column or of an
// alias, or one in double quotes, that orders by what seen does not have, and ASC, DESC, or neither.
// SQLite reads any expression there, and advice says what to write in place of one. [recognizer.orderBy]
// handles aggregate expressions separately.
// A term that orders by what an earlier one orders by is not supported: SQLite orders by the first,
// so the later one orders nothing.
func (r *recognizer) orderColumn(o *ast.OrderingTerm, seen map[string]bool, s *Select, advice string) OrderColumn {
	r.accept(o)
	if c, ok := r.positionTerm(o, s, seen); ok {
		return c
	}
	x, ok := o.X.(*ast.ColumnRef)
	if !ok {
		if !s.Compound {
			r.noWindowOrder(o.X)
		}
		if !s.Compound || positionInDisguise(o.X) {
			// A value is a term of a compound where it is a result column of an arm.
			r.refuseConstant(o.X)
		}
		switch withoutParentheses(o.X).(type) {
		case *ast.Collate:
			r.reject("COLLATE")
		case *ast.ColumnRef:
			r.reject("parentheses in ORDER BY; leave them out")
		case *ast.Subquery, *ast.Exists:
			if r.inner.Present() {
				r.nested(nestedSubquery)
			}
			if s.Distinct && !s.Compound {
				r.reject("subquery in ORDER BY of a SELECT DISTINCT; leave out the term, or, if the subquery names a column of the statement, select without LIMIT, run it for each row with the values of the row as arguments, and sort and limit the rows in the application")
			}
			r.reject("subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias")
		}
		alias, window := namesAlias(s.Results, o.X)
		if window {
			r.reject(WindowAliasInOrder)
		}
		if advice == listedAdvice && alias {
			advice = "add it, with the expression in place of each alias that is no column, to the select list with an alias that is no column, and order by the alias"
		}
		r.reject("expression in ORDER BY; " + advice)
	}
	if isTrueOrFalse(x) && !x.Table.Present() {
		// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
		r.reject("TRUE or FALSE")
	}
	r.accept(x)
	c := OrderColumn{Name: r.reference(x)}
	c.Result = aliasOf(s.Results, c.Name.Fold())
	r.see(seen, c, s.Results)
	c.Descending = r.descending(o)
	return c
}

// limit: LIMIT and the number of rows: a decimal integer
// literal without a sign that fits in 64 bits, or a parameter. SQLite takes any expression there,
// which it converts to an integer when the select runs: a real or a text that holds an integer is
// that integer, and any other value is `datatype mismatch`; a negative number is no limit. By the
// exact types of s4ql, only an integer that is a limit is supported. LIMIT with OFFSET, also as
// LIMIT and two numbers, is not supported.
func (r *recognizer) limit(l *ast.Limit) Term {
	r.accept(l)
	r.take(l.Limit)
	v := r.limitCount(l.X)
	if l.Sep.Present() {
		// The next token is OFFSET, or the comma of `LIMIT a, b`, whose first number is the offset and
		// the second the count.
		r.reject("OFFSET")
	}
	return v
}

// limitCount: the number of rows of a LIMIT, the expression x, which starts at the next token.
func (r *recognizer) limitCount(x ast.Expr) Term {
	switch x := x.(type) {
	case *ast.Variable:
		var v Term
		v.Parameter, v.Span = r.parameter(x)
		return v
	case *ast.Literal:
		t := x.Value
		switch t.Kind {
		case token.Integer:
			if strings.HasPrefix(t.Text, "0x") || strings.HasPrefix(t.Text, "0X") {
				r.reject("hex literal")
			}
			i, err := strconv.ParseInt(t.Text, 10, 64)
			if err != nil {
				// SQLite reads the literal as a real, which is no integer.
				r.reject("integer outside 64 bits")
			}
			r.take(t)
			return Term{Value: Integer(i), Span: Span{Start: t.Offset, End: t.End()}}
		case token.Float, token.String, token.Blob, token.Null, token.CTimeKw:
			r.reject("LIMIT other than an integer")
		}
		r.reject(literalName(t))
	case *ast.Unary:
		switch x.Op.Kind {
		case token.Minus:
			// SQLite reads a negative number as no limit.
			r.reject("negative LIMIT")
		case token.Plus:
			r.reject("+ sign")
		}
	case *ast.ColumnRef:
		if isTrueOrFalse(x) {
			// SQLite reads a bare TRUE or FALSE as 1 or 0.
			r.reject("TRUE or FALSE")
		}
	case *ast.Paren:
		p := x
		switch x := withoutParentheses(x).(type) {
		case *ast.Literal:
			if x.Value.Kind == token.Integer {
				r.rejectParentheses(p)
			}
		case *ast.Variable:
			r.rejectParentheses(p)
		}
	}
	r.reject("LIMIT of an expression")
	return Term{}
}

// statementWhere w of a select, an update, or a delete, and not of a subquery: WHERE and its
// conditions, and its subqueries. When SQLite resolves the names of the WHERE, once it has found the
// tables, it counts the height of the WHERE and that of the select of each subquery in it together,
// and refuses more than [maxDepth] with `Expression tree is too large (maximum depth 1000)`. The
// pass refuses it at the first subquery that makes it too deep, once it has read the WHERE.
func (r *recognizer) statementWhere(w *ast.Where) ([]Condition, []Select) {
	where, height := r.where(w)
	r.checkWhereDepth(where, height)
	return where, r.subqueries
}

// checkOnDepth gives the height of the conditions of s, of which one clause has the height depth and each
// ON after it that of on. SQLite combines the clauses under one more AND for each before it resolves the
// names of any.
func (r *recognizer) checkOnDepth(s *Select, depth int, on []int) int {
	for _, d := range on {
		depth = max(depth, d) + 1
	}
	if depth > maxDepth {
		r.reject("WHERE deeper than SQLite's limit")
	}
	r.checkWhereDepth(s.On(), depth)
	return depth
}

func (r *recognizer) checkWhereDepth(where []Condition, height int) {
	for _, c := range where {
		for _, side := range c.Sides {
			r.checkWhereDepth(side, height)
		}
		for _, t := range []Term{c.Tested, c.Value} {
			if k := t.Subquery; k > 0 && height+r.heights[k-1] > maxDepth {
				panic(stop{&NotSupportedError{What: "WHERE deeper than SQLite's limit", Offset: t.Span.Start}})
			}
		}
	}
}

// where: WHERE and its conditions, and their height as SQLite counts it.
func (r *recognizer) where(w *ast.Where) ([]Condition, int) {
	r.accept(w)
	r.take(w.Where)
	return r.conditions(w.X)
}

// update: UPDATE table SET and one or more assignments, separated by commas, each a column = a value,
// where the value is a literal, a parameter, or an expression, an optional WHERE, and an
// optional RETURNING.
func (r *recognizer) update(c *ast.Update) *Update {
	r.accept(c)
	r.take(c.Update)
	r.accept(c.Table)
	s := &Update{Table: r.tableName(c.Table.Name)}
	if c.From == nil {
		r.own = s.Table.Fold()
	}
	r.take(c.Set)
	s.Set = r.assignments(c.Assignments, c.Commas, nil)
	s.Subqueries = r.subqueries
	if c.From != nil && len(c.From.Items) > 1 && r.isNext(c.From.From) {
		r.reject("join in UPDATE")
	}
	if c.Where != nil {
		s.Where, s.Subqueries = r.statementWhere(c.Where)
	}
	s.Returning = r.returning(c.Returning)
	return s
}

// assignments as of the SET of an update, or of the DO UPDATE of an ON CONFLICT clause with the
// columns of its target, separated by commas: one or more, each a column = a value, where the value
// is a literal, a parameter, or an expression, and no column is assigned twice or is one of target,
// by their folds. An update has at most [maxColumns], and DO UPDATE has no limit.
func (r *recognizer) assignments(as []*ast.Assignment, commas []ast.Token, target map[string]bool) []Assignment {
	var set []Assignment
	seen := map[string]bool{}
	for i, a := range as {
		if i > 0 {
			r.take(commas[i-1])
		}
		if i == maxColumns && !r.doUpdate && r.at() == a.Bounds().Start {
			// SQLite gives `too many columns in set list` for an update while it parses, whatever the
			// database holds. It does not count those of DO UPDATE, whose columns, more than a table
			// has, it looks for once it has found the table.
			r.reject("SET beyond SQLite's limit")
		}
		r.accept(a)
		if !a.Column.Present() {
			// The assignment is to a list of columns in parentheses.
			r.unexpected()
		}
		if r.isNext(a.Column) && quotingName(a.Column) == "" {
			switch f := asciiLower(dequote(a.Column)); {
			case seen[f]:
				// SQLite gives the column the value of its last assignment, and leaves the others unused.
				r.reject("column named twice")
			case target[f]:
				// SQLite changes the key of the row, which can then meet the key of another row.
				r.reject("assignment to a column of the conflict target")
			}
		}
		n := r.name(a.Column)
		seen[n.Fold()] = true
		r.take(a.Eq)
		set = append(set, Assignment{Column: n, Value: r.setValue(a.X)})
	}
	return set
}

// delete: DELETE FROM table, an optional WHERE, and an optional RETURNING.
func (r *recognizer) delete(c *ast.Delete) *Delete {
	r.accept(c)
	r.take(c.Delete)
	r.take(c.From)
	r.accept(c.Table)
	s := &Delete{Table: r.tableName(c.Table.Name)}
	r.own = s.Table.Fold()
	if c.Where != nil {
		s.Where, s.Subqueries = r.statementWhere(c.Where)
	}
	s.Returning = r.returning(c.Returning)
	return s
}

// conditions of a WHERE clause, the expression e, and their height as SQLite counts it: the ones that
// AND joins, in the order of the text, where those that OR joins are one condition, of [OpOr]. AND
// binds more tightly than OR. Parentheses around conditions group them and are nothing of their own,
// so `a AND (b AND c)` is three conditions, and `(a OR b) OR c` is one of three sides.
func (r *recognizer) conditions(e ast.Expr) ([]Condition, int) {
	if isBinary(e, token.Or) {
		c := Condition{Operator: OpOr}
		height := r.joined(e, token.Or, "WHERE deeper than SQLite's limit", func(e ast.Expr) int {
			side, height := r.conditions(e)
			if len(side) == 1 && side[0].Operator == OpOr {
				if len(c.Sides) > 0 {
					side[0].Sides[0][0].Grouped = true
				}
				c.Sides = append(c.Sides, side[0].Sides...)
			} else {
				c.Sides = append(c.Sides, side)
			}
			return height
		})
		return []Condition{c}, height
	}
	var conditions []Condition
	height := r.joined(e, token.And, "WHERE deeper than SQLite's limit", func(e ast.Expr) int {
		if p, ok := e.(*ast.Paren); ok && isCondition(e) {
			var inner []Condition
			var height int
			r.grouped(p, func() { inner, height = r.conditions(p.X) })
			if len(conditions) > 0 && len(inner) > 1 {
				inner[0].Grouped = true
			}
			conditions = append(conditions, inner...)
			return height
		}
		c, height := r.condition(e)
		conditions = append(conditions, c)
		return height
	})
	return conditions, height
}

// joined operands of e, which op, AND or OR, joins, each read by operand in the order of the text,
// which gives its height: the height of all of them as SQLite counts it, or a refusal as deep where it
// is more than [maxDepth]. An e that op does not join is one operand.
func (r *recognizer) joined(e ast.Expr, op token.Kind, deep string, operand func(ast.Expr) int) int {
	// AND and OR group to the left, so `a AND b AND c` is `(a AND b) AND c`: the operators are a spine
	// down the left, whose last holds the first operand. They are all accepted before the first operand
	// is read, so that a token that stops the recognizer there is named for what holds it.
	var spine []*ast.Binary
	for isBinary(e, op) {
		b := e.(*ast.Binary)
		r.accept(b)
		spine = append(spine, b)
		e = b.X
	}
	height := operand(e)
	for i := len(spine) - 1; i >= 0; i-- {
		// SQLite gives an AND and an OR the depth of its deeper operand and one more, and refuses an
		// expression deeper than maxDepth while it parses, whatever the database holds. When the operands
		// before make it too deep, the error is at the operator. The operand after it can make it too deep
		// too, and it is checked again after it.
		if height+1 > maxDepth {
			r.reject(deep)
		}
		if op == token.Or && r.doUpdate {
			// SQLite takes it there. Two statements in one transaction do the same.
			r.reject("OR in DO UPDATE; for each row, write an INSERT of its own with DO NOTHING and, if it inserts no row, an UPDATE of the row of that key with the condition and with the values for excluded, all in one transaction")
		}
		r.take(spine[i].Op)
		height = max(height, operand(spine[i].Y)) + 1
		if height > maxDepth {
			// The operand after the operator has a subquery or an expression that makes it too deep, which
			// SQLite refuses once it has read the operand, at the token after it.
			r.reject(deep)
		}
	}
	return height
}

// grouped takes the parentheses p around conditions, at most [maxParentheses] open at once with those
// of expressions, and what they hold with inner.
func (r *recognizer) grouped(p *ast.Paren, inner func()) {
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.accept(p)
	r.take(p.LParen)
	r.parentheses++
	inner()
	r.parentheses--
	r.take(p.RParen)
}

// withoutParentheses around it, the expression e.
func withoutParentheses(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.Paren)
		if !ok {
			return e
		}
		e = p.X
	}
}

// isCondition reports whether e, without the parentheses around it, is a condition or more, and not a
// value, which takes no parentheses where it stands alone.
func isCondition(e ast.Expr) bool {
	switch x := withoutParentheses(e).(type) {
	case *ast.Literal, *ast.Variable, *ast.ColumnRef, *ast.Subquery, *ast.FuncCall, *ast.Case, *ast.Cast:
		return false
	case *ast.Unary:
		return x.Op.Kind == token.Not
	case *ast.Binary:
		return x.Op.Kind == token.And || x.Op.Kind == token.Or || comparisons[x.Op.Kind] != 0
	}
	return true
}

// hasTruth reports whether e is a condition, whose value is 1, 0, or NULL.
func hasTruth(e ast.Expr) bool {
	switch e.(type) {
	case *ast.Like, *ast.Exists, *ast.InSelect, *ast.InTable:
		return true
	}
	return isTest(e)
}

// isString reports whether e is a text in quotes.
func isString(e ast.Expr) bool {
	x, ok := e.(*ast.Literal)
	return ok && x.Value.Kind == token.String
}

// truth reports whether e is an OR, a NOT, or a LIKE, whose value is 1, 0, or NULL.
func truth(e ast.Expr) bool {
	u, ok := e.(*ast.Unary)
	_, like := e.(*ast.Like)
	return isBinary(e, token.Or) || ok && u.Op.Kind == token.Not || like
}

// limitsToNone reports whether the LIMIT l can leave no row where the select gives some: it is no number
// above 0, or has an OFFSET.
func limitsToNone(l *ast.Limit) bool {
	if l == nil {
		return false
	}
	n, _, ok := integerLiteral(l.X)
	return !ok || n < 1 || l.Y != nil
}

// inUpsert says how to replace a subquery in DO UPDATE. What follows it is what to do with its value.
const inUpsert = " in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, "

// decideFirst says how to test the subquery of an EXISTS before the statement, where no condition of one
// statement that is supported does. What follows it is the condition to write, and then [ifItGives].
const decideFirst = "read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; "

// ifItGives says what to bind to the parameter of the condition after [decideFirst].
const ifItGives = ", with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN"

// unlessOutside is the case in which a rewrite of an EXISTS of s gives other rows, which the pass cannot tell for a
// column without a table: an aggregate is then one of the statement around the subquery. It is "" without an aggregate.
func unlessOutside(s *ast.Select) string {
	aggregated := false
	ast.Walk(s, func(n ast.Node) bool {
		c, ok := n.(*ast.FuncCall)
		aggregated = aggregated || ok && c.Over == nil && isAggregateName(asciiLower(dequote(c.Name)), len(c.Args))
		return !aggregated
	})
	if aggregated {
		return ", unless the argument of an aggregate has only columns of the statement around the subquery"
	}
	return ""
}

// notExistsRefusal names NOT of the EXISTS e where the select of e is one that no EXISTS takes, with what to write
// instead, or is "".
func (r *recognizer) notExistsRefusal(e *ast.Exists) string {
	const name = "NOT operator; "
	core, ok := e.Select.First.(*ast.SimpleSelect)
	if !ok {
		return ""
	}
	one := oneRow(core)
	switch {
	case !one && core.GroupBy == nil && len(e.Select.Compounds) == 0 && (core.Limit == nil || core.Limit.Y == nil):
		return ""
	case callsUnknown(e.Select):
		return ""
	case len(e.Select.Compounds) > 0, limitsToNone(core.Limit), one && core.Having != nil:
		return name + decideFirst + "write ? = 0" + ifItGives + unlessOutside(e.Select)
	case one:
		return name + "write 1 = 0 in its place, since an aggregate without GROUP BY always gives a row" + unlessOutside(e.Select)
	case core.GroupBy != nil && !namesOwnAlias(core, true):
		return name + "write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NULL" + unlessOutside(e.Select)
	}
	return ""
}

// instead says what to write in place of the list of the select core of an EXISTS, or of the EXISTS, where the list
// has an aggregate or the * of a table: SQLite does not compute the list, but an aggregate in it decides how many rows
// there are. It is "" for nil, and where no list of 1 is known to give the same: for a HAVING without an aggregate or a
// GROUP BY, which SQLite refuses, for an aggregate of [callsUnknown], and for a list that
// [namesOwnAlias] finds another clause to need.
func (r *recognizer) instead(core *ast.SimpleSelect) string {
	if core == nil || callsUnknown(r.existsOf) || !oneRow(core) && (core.GroupBy == nil && core.Having != nil || namesOwnAlias(core, core.Having != nil)) {
		return ""
	}
	const selectOne = "; write SELECT 1 with the same FROM and WHERE and no other clause, since EXISTS does not compute its list"
	switch {
	case r.inCompound || limitsToNone(core.Limit) || oneRow(core) && core.Having != nil:
		return "; " + decideFirst + "write ? = 1" + ifItGives + unlessOutside(r.existsOf)
	case oneRow(core):
		return "; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row" + unlessOutside(r.existsOf)
	case core.GroupBy != nil && core.Having != nil:
		return "; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it" + unlessOutside(r.existsOf)
	}
	return selectOne + unlessOutside(r.existsOf)
}

// callsUnknown reports whether the select s of an EXISTS has an aggregate for which the pass does not tell how many rows
// it leaves: one of columns outside its subquery alone, which can be one of any select around it, one that s4ql does not
// have, one with a subquery in it, or one in ORDER BY alone. A name in brackets or backticks can be that of any.
func callsUnknown(s *ast.Select) bool {
	found, _ := aggregatesOutside(s, nil)
	if core, ok := s.First.(*ast.SimpleSelect); ok && core.OrderBy != nil {
		found = found || core.GroupBy == nil && !oneRow(core) && callsAggregate(core.OrderBy)
	}
	ast.Walk(s, func(n ast.Node) bool {
		if c, ok := n.(*ast.FuncCall); ok && c.Over == nil {
			switch name := asciiLower(dequote(c.Name)); name {
			case "json_group_array", "json_group_object", "jsonb_group_array", "jsonb_group_object", "median", "percentile", "percentile_cont", "percentile_disc":
				found = true
			default:
				found = found || quotingName(c.Name) != "" || isAggregateName(name, len(c.Args)) && hasSubquery(c)
			}
		}
		return !found
	})
	return found
}

// columnRefs of e, in the order of the text.
func columnRefs(e ast.Node) []*ast.ColumnRef {
	var refs []*ast.ColumnRef
	ast.Walk(e, func(n ast.Node) bool {
		if ref, ok := n.(*ast.ColumnRef); ok {
			refs = append(refs, ref)
		}
		return true
	})
	return refs
}

// namesOwnAlias reports whether FROM or WHERE of core, or, if grouped, GROUP BY or HAVING needs its select list: it has a column without a
// table that has the name of an alias of the list, which without the list can be a column of the statement around the
// subquery, or a term of GROUP BY is a position.
func namesOwnAlias(core *ast.SimpleSelect, grouped bool) bool {
	aliases := map[string]bool{}
	for _, c := range core.Columns {
		if c.Alias.Present() {
			aliases[nameKey(c.Alias)] = true
		}
	}
	names := func(n ast.Node) bool {
		return len(aliases) > 0 && slices.ContainsFunc(columnRefs(n), func(ref *ast.ColumnRef) bool {
			return !ref.Table.Present() && aliases[nameKey(ref.Column)]
		})
	}
	if grouped && core.GroupBy != nil && (names(core.GroupBy) || slices.ContainsFunc(core.GroupBy.Exprs, positionInDisguise)) {
		return true
	}
	return core.From != nil && names(core.From) || core.Where != nil && names(core.Where) || grouped && core.Having != nil && names(core.Having)
}

// notRefusal names NOT of the condition or the value x, and what to write in its place: a condition
// that is true, false, and NULL where NOT of x is.
func notRefusal(x ast.Expr) string {
	const (
		name             = "NOT operator"
		oppositeOperator = "; write the opposite operator: = and <>, < and >=, > and <=, IS NULL and IS NOT NULL, IN and NOT IN are opposites"
	)
	switch x := withoutParentheses(x).(type) {
	case *ast.Is, *ast.InList, *ast.InSelect:
		return name + oppositeOperator
	case *ast.Like:
		if op := asciiLower(x.Op.Text); op != "like" {
			return likeRefusal(op, !x.Not.Present())
		}
		return name + "; write NOT LIKE for LIKE, and LIKE for NOT LIKE"
	case *ast.Binary:
		switch {
		case comparisons[x.Op.Kind] != 0:
			return name + oppositeOperator
		case x.Op.Kind == token.And || x.Op.Kind == token.Or:
			return name + "; write the opposite of each condition, with OR for AND and AND for OR"
		}
	case *ast.Exists:
		// One in DO UPDATE: every other runs, or [notExistsRefusal] refuses it.
		return "NOT EXISTS" + inUpsert + "and write ? = 0, with 1 for the parameter if it gives a row, and 0 if not"
	case *ast.Unary:
		switch {
		case x.Op.Kind == token.Not && isCondition(x.X):
			return name + "; leave out both NOTs"
		case x.Op.Kind == token.Not:
			return name + "; compare the value with 0, as in v <> 0"
		}
	case *ast.ColumnRef, *ast.Variable, *ast.Literal, *ast.Subquery, *ast.FuncCall, *ast.Case, *ast.Cast:
	default:
		return name
	}
	return name + "; compare the value with 0, as in v = 0"
}

// maxDepth of an expression in SQLite, SQLITE_MAX_EXPR_DEPTH, which the binding in internal/sqlite
// keeps at its default.
const maxDepth = 1000

// isBinary reports whether e is the binary operator of the kind k.
func isBinary(e ast.Expr, k token.Kind) bool {
	b, ok := e.(*ast.Binary)
	return ok && b.Op.Kind == k
}

// comparisons are the operators of a comparison, by the kind of their token.
var comparisons = map[token.Kind]Operator{
	token.EQ: OpEqual, token.NE: OpNotEqual, token.LT: OpLess, token.LE: OpLessOrEqual, token.GT: OpGreater,
	token.GE: OpGreaterOrEqual,
}

// condition e of a WHERE clause: two operands compared with one of the operators of [comparisons],
// a test for NULL, as [recognizer.isCondition] reads it, an IN or NOT IN condition, or EXISTS
// and a subquery, as [recognizer.existsSubquery] reads it, but in DO UPDATE. It gives the condition
// and its height as SQLite counts it. An operand is a column, a literal, a parameter, a scalar
// subquery, or an expression, as [recognizer.operand] reads it.
//
// The condition tests the operand with a column (or, where neither has one, with an aggregate, or
// the left one, where neither has that either),
// compared with the other, as [Condition] says: a comparison with the tested operand on the right,
// as `5 < a`, is read by the operator swapped, `a > 5`, with [Condition.ValueFirst] set; see
// [Condition] for why. Each operand is read in the order of the text, with the same names for what
// is not supported on either side, and its ? have their numbers in the order of the text.
//
// The next token is the first of e when it is called, since e follows WHERE or AND, and the first
// token of the left operand of a condition is the first of the condition.
func (r *recognizer) condition(e ast.Expr) (Condition, int) {
	switch e := e.(type) {
	case *ast.Is:
		return r.isCondition(e)
	case *ast.InList:
		return r.inCondition(e)
	case *ast.Like:
		return r.likeCondition(e)
	case *ast.InSelect:
		r.checkInSelect(e)
		r.accept(e)
		r.jsonCompared(0, []ast.Expr{e.X, nil})
		x := r.operand(e.X)
		op, value, height := r.inSelect(e, x.height, "WHERE deeper than SQLite's limit")
		return x.tests(Condition{Operator: op, Value: value}), height
	case *ast.InTable:
		r.inTable(e)
	case *ast.Exists:
		if r.doUpdate {
			// SQLite takes EXISTS there, whose subquery can name the columns of both rows.
			r.reject("EXISTS" + inUpsert + "and write ? = 1, with 1 for the parameter if it gives a row, and 0 if not")
		}
		r.existsCondition = true
		k, span, height := r.existsSubquery(e, "WHERE deeper than SQLite's limit")
		return Condition{Operator: OpExists, Value: Term{Subquery: k, Span: span}}, height
	case *ast.Unary:
		if e.Op.Kind == token.Not {
			if x, ok := withoutParentheses(e.X).(*ast.Exists); ok && !r.doUpdate {
				if what := r.notExistsRefusal(x); what != "" {
					r.reject(what)
				}
				return r.notExists(e)
			}
			r.reject(notRefusal(e.X))
		}
	case *ast.ColumnRef:
		if isTrueOrFalse(e) {
			// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
			r.reject("TRUE or FALSE")
		}
	case *ast.FuncCall:
		if what := functionOfLike(asciiLower(dequote(e.Name))); what != "" {
			r.reject(what)
		}
		r.rejectJSONFunction(e)
	}
	b, _ := e.(*ast.Binary)
	var op Operator
	if b != nil {
		op = comparisons[b.Op.Kind]
	}
	if op == 0 {
		r.jsonCondition(e)
		r.unexpected()
	}
	r.accept(b)
	r.jsonCompared(op, []ast.Expr{b.X, b.Y})
	left := r.operand(b.X)
	r.take(b.Op)
	right := r.operand(b.Y)
	height := max(left.height, right.height) + 1
	if height > maxDepth {
		// SQLite refuses the comparison once it has read it, at the token after it.
		r.reject("WHERE deeper than SQLite's limit")
	}
	return conditionOf(op, left, right), height
}

// notExists u, NOT of an EXISTS that can stand in parentheses: the condition of the EXISTS with its Not
// set, and its height as SQLite counts it, where NOT is an operator one deeper than its operand.
func (r *recognizer) notExists(u *ast.Unary) (Condition, int) {
	r.accept(u)
	r.take(u.Op)
	var c Condition
	var height int
	var read func(e ast.Expr)
	read = func(e ast.Expr) {
		if p, ok := e.(*ast.Paren); ok {
			r.grouped(p, func() { read(p.X) })
			return
		}
		c, height = r.condition(e)
	}
	read(u.X)
	if c.Not = true; height+1 > maxDepth {
		r.reject("WHERE deeper than SQLite's limit")
	}
	return c, height + 1
}

// conditionOf the operands left and right of a comparison by op, in the order of the text: it tests the
// one that [recognizer.condition] says. For a test for NULL and for IN, right is the zero comparand.
func conditionOf(op Operator, left, right comparand) Condition {
	c := Condition{Operator: op}
	switch {
	case left.column && right.column:
		// A column compared with a column tests the left one, whose value is the right one, a column
		// alone.
		span := right.term.Span
		c.Column, c.Value = left.name, Term{Expression: Expression{Kind: ExprColumn, Column: right.name, Span: span}, Span: span}
	case left.column:
		c.Column, c.Value = left.name, right.term
	case right.column:
		c.Column, c.Value = right.name, left.term
		c.Operator, c.ValueFirst = op.Swapped(), true
	case !left.hasColumnOrAggregate() && !right.hasColumnOrAggregate():
		c.Tested, c.Value = left.term, right.term
	case left.hasColumn() || !right.hasColumn() && left.hasAggregate():
		c.Expression, c.Value = left.term.Expression, right.term
	default:
		c.Expression, c.Value = right.term.Expression, left.term
		c.Operator, c.ValueFirst = op.Swapped(), true
	}
	return c
}

// inCondition e of a WHERE clause: an operand, as [recognizer.operand] reads it, which the condition
// tests, IN or NOT IN, and a list of elements in parentheses, as [recognizer.inList] reads it. It
// gives the condition and its height as SQLite counts it, as [inHeight] says.
func (r *recognizer) inCondition(e *ast.InList) (Condition, int) {
	r.accept(e)
	r.jsonCompared(0, append([]ast.Expr{e.X}, e.List...))
	x := r.operand(e.X)
	op, list, heights := r.inList(e, r.element)
	height := inHeight(op, x.height, list, heights)
	return r.listed(op, x, list, height), height
}

// element x of the list of a condition of a WHERE clause: a literal, a parameter, or an expression,
// with its height as SQLite counts it.
func (r *recognizer) element(x ast.Expr) (Term, int) {
	if plainValue(x) {
		// SQLite reads a sign as an operator of its own, one deeper than its literal.
		if _, ok := x.(*ast.Unary); ok {
			return r.term(x), 2
		}
		return r.term(x), 1
	}
	ex, height := r.expression(x, "WHERE deeper than SQLite's limit", anywhere)
	return Term{Expression: ex, Span: spanOf(x)}, height
}

// listed is the condition of the operator op that tests x against the terms of list, of the height
// height, which it checks.
func (r *recognizer) listed(op Operator, x comparand, list []Term, height int) Condition {
	if height > maxDepth {
		// SQLite refuses the condition once it has read it, at the token after it.
		r.reject("WHERE deeper than SQLite's limit")
	}
	return x.tests(Condition{Operator: op, List: list})
}

// likeCondition e of a WHERE clause: an operand, as [recognizer.operand] reads it but for a subquery,
// which the condition tests, LIKE or NOT LIKE, and the pattern and the escape character, as
// [recognizer.like] reads them. It gives the condition and its height as SQLite counts it.
func (r *recognizer) likeCondition(e *ast.Like) (Condition, int) {
	var x comparand
	op, list, height := r.like(e, func(e ast.Expr) int {
		x = r.operand(e)
		return x.height
	}, r.element)
	return r.listed(op, x, list, height), height
}

// like e, LIKE or NOT LIKE, whose first operand tested reads, giving its height, and whose pattern
// and escape character, after ESCAPE, element reads, each in the order of the text. It gives the
// operator, [OpLike] or [OpNotLike], the pattern and the escape character if e has one, and the height
// of e as SQLite counts it: LIKE is a call of the function like, one deeper than the deepest of its
// arguments, and NOT LIKE is NOT of it.
//
// GLOB, REGEXP, and MATCH are not supported. Neither is a subquery as an operand, nor COLLATE, which
// SQLite takes and which changes nothing: LIKE compares without a collation.
func (r *recognizer) like(e *ast.Like, tested func(ast.Expr) int, element func(ast.Expr) (Term, int)) (Operator, []Term, int) {
	if name := asciiLower(e.Op.Text); name != "like" {
		r.reject(likeRefusal(name, e.Not.Present()))
	}
	r.accept(e)
	operand := func(x ast.Expr) ast.Expr {
		switch withoutParentheses(x).(type) {
		case *ast.Subquery:
			r.refuseInLeftOn()
			r.reject("subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE")
		case *ast.Collate:
			r.reject("COLLATE beside LIKE; leave it out, since LIKE compares the same with every collation")
		}
		return x
	}
	height := tested(operand(e.X))
	op := OpLike
	if e.Not.Present() {
		r.take(e.Not)
		op = OpNotLike
	}
	r.take(e.Op)
	pattern, h := element(operand(e.Y))
	list, height := []Term{pattern}, max(height, h)
	if e.Escape.Present() {
		r.take(e.Escape)
		escape, h := element(operand(e.EscapeX))
		list, height = append(list, escape), max(height, h)
	}
	height++
	if op == OpNotLike {
		height++
	}
	return op, list, height
}

// likeRefusal names the operator or the function of the name, glob, regexp, or match, and what to
// write in its place. If negated, it stands under NOT, where rows that LIKE matches and it does not
// would be missing.
func likeRefusal(name string, negated bool) string {
	const inApplication = ", which takes the two cases of an ASCII letter as one, and test the rest in the application"
	const without = "; read the rows without the condition, and test it in the application"
	switch {
	case name == "glob" && negated:
		return "NOT GLOB" + without + ", or, for a prefix, write the texts outside its range, as in v < 'ab' OR v >= 'ac'"
	case name == "glob":
		return "GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z]" + inApplication + ", or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac'"
	case name == "regexp" && negated:
		return "NOT REGEXP, for which SQLite has no function" + without
	case name == "regexp":
		return "REGEXP, for which SQLite has no function; write LIKE with % and _" + inApplication
	case negated:
		return "NOT MATCH, which SQLite has for full-text search only" + without
	}
	return "MATCH, which SQLite has for full-text search only; write LIKE '%word%'" + inApplication
}

// functionOfLike names the function of the name if it is like or glob, and what to write in its place,
// and is "" for another one.
func functionOfLike(name string) string {
	switch name {
	case "like":
		return "function like; write the operator, as in v LIKE p for like(p, v)"
	case "glob":
		return likeRefusal(name, false)
	}
	return ""
}

// inList of e, after its operand: NOT if it has one, IN, and the elements in parentheses, separated by
// commas, one or more, each read by element in the order of the text. It gives the operator, [OpIn]
// or [OpNotIn], the elements, and the height of each. The empty list, which SQLite takes, is not
// supported: SQLite replaces `x IN ()` by 0 and `x NOT IN ()` by 1 while it parses, and leaves x out
// unless it calls a function, so that a name in x that no table has is no error there. An element that
// is a subquery is not supported: SQLite reads a list of one subquery as IN of that subquery.
func (r *recognizer) inList(e *ast.InList, element func(ast.Expr) (Term, int)) (Operator, []Term, []int) {
	op := OpIn
	if e.Not.Present() {
		r.take(e.Not)
		op = OpNotIn
	}
	r.take(e.In)
	r.take(e.LParen)
	if len(e.List) == 0 {
		r.reject("empty IN list; write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1")
	}
	list, heights := make([]Term, 0, len(e.List)), make([]int, 0, len(e.List))
	for i, x := range e.List {
		if i > 0 {
			r.take(e.Commas[i-1])
		}
		if u, ok := x.(*ast.Unary); ok && (u.Op.Kind == token.Minus || u.Op.Kind == token.Plus) {
			x = u.X
		}
		if _, ok := x.(*ast.Subquery); ok {
			if r.inReturning {
				r.reject(subqueryInReturning)
			}
			r.reject("subquery in an IN list; in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a <> (SELECT ...) AND a NOT IN (...)")
		}
		if p, ok := x.(*ast.Paren); ok && !r.inValues && hasTruth(withoutParentheses(p)) && r.isNext(p.LParen) {
			// SQLite compares the value as a text with a column of texts, and as a number with any other value.
			_, column := e.X.(*ast.ColumnRef)
			r.rejectValue(p, column && slices.ContainsFunc(e.List, isString))
		}
		t, height := element(e.List[i])
		list, heights = append(list, t), append(heights, height)
	}
	r.take(e.RParen)
	return op, list, heights
}

// inHeight of IN or NOT IN, op, of an operand of the height x and a list of elements of the heights:
// one more than the deepest of them, and one more again for NOT IN, which SQLite reads as NOT of IN.
// SQLite reads IN of one element without a column and without a call of randomblob, which it takes for
// a constant, as `x == +element`: the + makes that element one deeper.
func inHeight(op Operator, x int, list []Term, heights []int) int {
	height := x
	for i, h := range heights {
		if len(list) == 1 && !list[i].Expression.PerRow() && !list[i].Expression.HasAggregate() {
			h++
		}
		height = max(height, h)
	}
	height++
	if op == OpNotIn {
		height++
	}
	return height
}

// comparand is an operand of a comparison, as [recognizer.operand] reads it: a column alone, with
// its name and a term of only its span, or a term, and its height as SQLite counts it.
type comparand struct {
	column bool
	name   Name
	term   Term
	height int
}

// tests gives the condition in, of IN, with c as the side that it tests.
func (c comparand) tests(in Condition) Condition {
	switch {
	case c.column:
		in.Column = c.name
	case c.hasColumnOrAggregate():
		in.Expression = c.term.Expression
	default:
		in.Tested = c.term
	}
	return in
}

// hasColumn reports whether the operand is a column or an expression with a column.
func (c comparand) hasColumn() bool {
	return c.column || c.term.Expression.HasColumn()
}

// hasAggregate reports whether the operand is an expression with an aggregate.
func (c comparand) hasAggregate() bool {
	return c.term.Expression.HasAggregate()
}

// hasColumnOrAggregate reports whether the operand has a column or an aggregate.
func (c comparand) hasColumnOrAggregate() bool {
	return c.hasColumn() || c.hasAggregate()
}

// operand e of a comparison: the bare name of a column, as [recognizer.conditionColumn] reads it, 1
// deep; a scalar subquery, as [recognizer.subquery] reads it, with its height; a literal or a
// parameter, as [recognizer.term] reads it, 1 deep, or 2 with a sign; or an expression,
// as [recognizer.expression] reads it. A subquery after a - is not supported, at the subquery; one
// after a + is `+ sign`, as for a parameter. In DO UPDATE, excluded.c is an expression, 2 deep, and
// a subquery is not supported.
func (r *recognizer) operand(e ast.Expr) comparand {
	switch x := e.(type) {
	case *ast.ColumnRef:
		if r.isExcluded(x) {
			ex, height := r.excludedColumn(x)
			return comparand{term: Term{Expression: ex, Span: spanOf(e)}, height: height}
		}
		return comparand{column: true, name: r.conditionColumn(x, "", false), term: Term{Span: spanOf(e)}, height: referenceHeight(x)}
	case *ast.Subquery:
		if r.doUpdate {
			// SQLite takes a subquery there, which can name the columns of both rows.
			r.reject("subquery" + inUpsert + "and write a ? for its value, NULL if it gives no row")
		}
		t, height := r.subquery(x, "WHERE deeper than SQLite's limit")
		return comparand{term: t, height: height}
	case *ast.Unary:
		if _, ok := x.X.(*ast.Subquery); ok && x.Op.Kind == token.Minus {
			r.take(x.Op)
			r.reject("subquery after a sign")
		}
	}
	if plainValue(e) {
		// SQLite reads a sign as an operator of its own, one deeper than its literal.
		height := 1
		if _, ok := e.(*ast.Unary); ok {
			height = 2
		}
		return comparand{term: r.term(e), height: height}
	}
	x, height := r.expression(e, "WHERE deeper than SQLite's limit", anywhere)
	return comparand{term: Term{Expression: x, Span: spanOf(e)}, height: height}
}

// spanOf the expression e in the text.
func spanOf(e ast.Expr) Span {
	b := e.Bounds()
	return Span{Start: b.Start, End: b.End}
}

// setValue e of an assignment or of VALUES: a plain value, as [recognizer.term] reads it, or an
// expression, as [recognizer.expression] reads it, which may be a column alone. SQLite checks the
// depth of each value on its own. A column of VALUES is one that SQLite does not find, whatever the
// table has.
func (r *recognizer) setValue(e ast.Expr) Term {
	// An UPDATE for each value would test the condition on what the one before it set.
	r.perValue = "; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction"
	switch {
	case r.inValues:
		r.perValue = "; compute the value in the application and pass it as a ?"
	case r.doUpdate:
		r.perValue = "; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL"
	}
	defer func() { r.perValue = "" }()
	switch x := withoutParentheses(e).(type) {
	case *ast.Binary:
		if x.Op.Kind == token.Or {
			r.reject(r.orInValue())
		}
	case *ast.Unary:
		if x.Op.Kind == token.Not && isCondition(x.X) {
			r.reject("NOT operator" + r.perValue)
		}
	}
	if plainValue(e) {
		return r.term(e)
	}
	switch e := e.(type) {
	case *ast.Exists:
		switch {
		case r.doUpdate:
			r.reject("EXISTS" + inUpsert + "and write a ? for its value, 1 if it gives a row, and 0 if not")
		case !r.inValues:
			r.reject("EXISTS in SET" + r.perValue)
		}
	case *ast.Subquery:
		if r.doUpdate {
			r.reject("subquery" + inUpsert + "and write a ? for its value, NULL if it gives no row")
		}
		if !r.inValues {
			const deep = "expression deeper than SQLite's limit"
			t, height := r.subquery(e, deep)
			if height+r.heights[t.Subquery-1] > maxDepth {
				// SQLite counts both together when it resolves the names, as for a condition.
				panic(stop{&NotSupportedError{What: deep, Offset: t.Span.Start}})
			}
			return t
		}
	case *ast.InSelect:
		r.reject(r.setInValue())
	case *ast.InList, *ast.InTable:
		// IN as the whole value, which is no operand: named for what it is.
		r.unexpected()
	case *ast.Paren:
		switch e.X.(type) {
		case *ast.InList, *ast.InSelect, *ast.InTable:
			// IN in parentheses as the whole value is no operand either, and named as without them, as
			// IS and EXISTS are.
			r.accept(e)
			r.take(e.LParen)
			if _, ok := e.X.(*ast.InSelect); ok {
				r.reject(r.setInValue())
			}
			r.unexpected()
		}
	}
	x, _ := r.expression(e, "expression deeper than SQLite's limit", anywhere)
	return Term{Expression: x, Span: spanOf(e)}
}

// orInValue names an OR in the value of an assignment or of VALUES, with what to write instead.
func (r *recognizer) orInValue() string {
	if r.inValues {
		return "OR in VALUES" + r.perValue
	}
	return "OR in SET" + r.perValue
}

// setInValue names IN of a subquery as the value of an assignment or of VALUES, with what to write instead.
func (r *recognizer) setInValue() string {
	if r.inValues {
		return "IN of a subquery in VALUES" + r.perValue
	}
	return "IN of a subquery in SET" + r.perValue
}

// plainValue reports whether e is read as a plain value, a literal or a parameter, by
// [recognizer.term], or refused by it with the names that it gives: a literal, a ?, or a unary
// operator other than a - before a parameter, a name, parentheses, a call, or a CASE, each of which is
// an expression, as CURRENT_DATE, CURRENT_TIME, and CURRENT_TIMESTAMP are. A binary operator is never
// the operand of a -, which binds more tightly than every
// binary operator.
func plainValue(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Literal:
		return e.Value.Kind != token.CTimeKw
	case *ast.Variable:
		return true
	case *ast.Unary:
		if e.Op.Kind != token.Minus {
			return true
		}
		switch e.X.(type) {
		case *ast.Variable, *ast.ColumnRef, *ast.Paren, *ast.FuncCall, *ast.Case, *ast.Cast:
			return false
		}
		return true
	}
	return false
}

// maxParentheses that an expression may have open at once, those of a call included. SQLite has no
// such limit, but its parser holds each open parenthesis, and each operator that waits for its right
// operand, on a stack of 2,499 entries, and gives `Recursion limit` beyond it: `(1 + (1 + ...))`
// parses to 830 levels. A call holds its name and its parenthesis there, and one entry more. With at
// most 100 parentheses, no second sign, and two levels of binary operators of arithmetic, or one of
// ||, which never meet, an expression holds far fewer entries than that, so the pass never supports a
// text that SQLite's parser refuses.
const maxParentheses = 100

// arithmetic operators, by the kind of their token.
var arithmetic = map[token.Kind]ExpressionKind{
	token.Plus: ExprAdd, token.Minus: ExprSubtract, token.Star: ExprMultiply, token.Slash: ExprDivide,
}

// place of an expression: what holds it, which decides the operands that it refuses for what the
// text shows of their type. Arithmetic takes numbers, and || and the functions take text, as the
// rule "SQLite's answer or an error" has it: SQLite reads text as a number in arithmetic and writes
// a number or a blob as text for ||, lower, and hex, which s4ql does not copy. What the text cannot
// show, the type of a column or of an argument, is not decided here.
type place int

const (
	// anywhere is the whole value of an assignment or a side of a comparison, which takes every
	// expression.
	anywhere place = iota
	// inArithmetic is an operand of +, -, *, /, or a negation, which takes no text.
	inArithmetic
	// inConcat is an operand of ||, which takes no number, blob, or NULL.
	inConcat
	// inLower is the argument of lower, which takes no number, blob, or NULL.
	inLower
	// inHex is the argument of hex, which takes no number or NULL.
	inHex
	// inLength is the argument of randomblob, its length, which takes arithmetic and no text, blob,
	// NULL, real, or integer below 1.
	inLength
	// inFunction is less than the place of every argument of a function that [Function.Computes], as
	// [argumentPlace] gives it, which has an [Argument] added to it, and the function above its lowest
	// byte.
	inFunction
	// inCompared is added to the place of an argument for a value of a call there that
	// [Function.Compares].
	inCompared place = 1 << 16
)

// argumentPlace of the argument at i, from 0, of the function f, which [Function.Computes].
func argumentPlace(f Function, i int) place {
	return inFunction + place(f.Argument(i)) | place(f)<<8
}

// argument that p is the place of, or 0 for a place that [argumentPlace] does not give.
func (p place) argument() Argument {
	if p < 1<<8 {
		return 0
	}
	return Argument(p&0xff - inFunction)
}

// compared gives p for the values that a call of f at p compares and gives one of.
func (p place) compared(f Function) place {
	if p.argument() != 0 && f.Compares() {
		return p | inCompared
	}
	return p
}

// integer reports whether p takes integers and no reals.
func (p place) integer() bool {
	return p == inLength || p.argument() == ArgInteger
}

// takesBlob reports whether p takes a blob, as a place of any value and of a text or a blob do.
func (p place) takesBlob() bool {
	return p == anywhere || p == inHex || p.argument() == ArgTextOrBlob || p.argument() == ArgAny
}

// refusal of a literal, an operator of arithmetic, a negation, or a call, by what the text shows of
// its type, what, as an operand at the place p: "number", "real", "NULL", "blob", or "text". It gives
// the name of the refusal, or "" where p takes it. The length of randomblob takes a number but a
// real, and arithmetic takes no blob.
func (p place) refusal(what string) string {
	if a := p.argument(); a != 0 {
		refusal := argumentRefusal(Function(p&^inCompared>>8), a, what)
		if refusal != "" && p&inCompared != 0 {
			// A CAST of one value changes what it compares as.
			refusal += " around the outermost min, max, or nullif in the argument"
		}
		return refusal
	}
	switch {
	case p == inConcat:
		return what + " in a concatenation"
	case p == inHex && what == "blob":
		return ""
	case p == inLower, p == inHex:
		return what + " as an argument"
	case p == inLength && what != "number":
		return what + " as the length of randomblob"
	case p == inArithmetic && what == "blob":
		return "blob in arithmetic"
	}
	return ""
}

// argumentRefusal of a value of the type what, as [place.refusal] has it, as the argument a of f: ""
// where a takes it, or the name of the refusal with what gives SQLite's answer, which converts the
// argument as CAST does.
func argumentRefusal(f Function, a Argument, what string) string {
	typ := ""
	switch a {
	case ArgText, ArgTextOrBlob:
		if what == "text" || what == "blob" && a == ArgTextOrBlob {
			return ""
		}
		typ = "TEXT"
	case ArgInteger:
		if what == "number" {
			return ""
		}
		typ = "INTEGER"
	case ArgNumber:
		if what == "number" || what == "real" {
			return ""
		}
		typ = "REAL"
	case ArgAny:
		return ""
	}
	switch {
	case what == "NULL" && f == FuncChar:
		return "NULL as an argument; SQLite reads it as the character NUL, which no text of s4ql has"
	case what == "NULL" && f == FuncAbs:
		// The result has the type of the argument, also that of a NULL.
		return "NULL as an argument; write CAST(NULL AS REAL), or CAST(NULL AS INTEGER) beside an integer"
	case what == "NULL" && a == ArgTextOrBlob && (f == FuncInstr || f == FuncSubstr || f == FuncSubstring):
		return "NULL as an argument; write CAST(NULL AS TEXT), or CAST(NULL AS BLOB) beside a blob"
	case what == "NULL":
		return "NULL as an argument; write CAST(NULL AS " + typ + ")"
	}
	return what + " as an argument; write CAST(... AS " + typ + ")"
}

// expression e, which starts at the next token, at the place p, and its height as SQLite counts it:
// a literal, a parameter, and a column are 1 deep, a literal after a - 2 deep, and an operator or a
// call one deeper than its deeper operand. Parentheses add nothing. An operator or a call deeper than
// [maxDepth] is not supported, as deep: at the operator for its left operand, and at the token after
// its operand, or after the call, for another. A plain value is read by [recognizer.term], so a
// literal here is the operand of an operator or the argument of a call.
func (r *recognizer) expression(e ast.Expr, deep string, p place) (Expression, int) {
	if r.inResult {
		// In a result column, a condition that is no operand of anything is a value, which
		// [recognizer.result] reads; here it is an operand.
		switch e.(type) {
		case *ast.Is:
			r.reject("comparison as an operand" + r.ownColumn())
		case *ast.InList:
			r.reject("IN as an operand" + r.ownColumn())
		case *ast.Exists, *ast.Subquery, *ast.InSelect, *ast.InTable:
			if r.inReturning {
				r.reject(subqueryInReturning)
			}
			if isExists(e) {
				r.reject("EXISTS as an operand")
			}
		}
	}
	switch x := e.(type) {
	case *ast.InList, *ast.InSelect, *ast.InTable:
		// IN is a condition, which [recognizer.condition] and [recognizer.conditionValue] read where it
		// stands alone; here it is an operand.
		r.reject("IN as an operand")
	case *ast.Subquery:
		if r.choosing > 0 || r.doUpdate {
			r.noSubquery()
		}
		if advice := r.computedSubquery(); advice != "" {
			r.reject(advice)
		}
	case *ast.Like:
		// So is LIKE.
		name := asciiLower(x.Op.Text)
		switch {
		case name != "like":
			r.reject(likeRefusal(name, x.Not.Present()))
		case r.inDefault:
			r.reject("LIKE in a DEFAULT; write the value that it gives, 0, 1, or NULL")
		case r.inValues:
			r.reject("LIKE in VALUES; select it in a statement of its own first, and pass its value as a ?")
		case r.perValue != "":
			r.reject("LIKE in SET" + r.perValue)
		case r.inResult:
			r.reject("LIKE as an operand" + r.insteadOfValue())
		}
		r.reject("LIKE as an operand" + asCondition)
	case *ast.Paren:
		return r.parenthesized(x, deep, p)
	case *ast.Binary:
		if x.Op.Kind == token.Ptr {
			if what := p.jsonRefusal(x); what != "" {
				r.reject(what)
			}
			return r.json(x, deep)
		}
		return r.operators(x, deep, p)
	case *ast.Unary:
		return r.unary(x, deep, p)
	case *ast.FuncCall:
		return r.call(x, deep, p)
	case *ast.Case:
		return r.caseOf(x, deep, p)
	case *ast.Cast:
		return r.cast(x, deep, p)
	case *ast.ColumnRef:
		switch {
		case r.isExcluded(x):
			return r.excludedColumn(x)
		case isTrueOrFalse(x):
			// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
			r.reject("TRUE or FALSE")
		}
		r.accept(x)
		return Expression{Kind: ExprColumn, Column: r.reference(x), Span: spanOf(e)}, referenceHeight(x)
	case *ast.Variable:
		n, span := r.parameter(x)
		return Expression{Kind: ExprParameter, Parameter: n, Span: span}, 1
	case *ast.Literal:
		if x.Value.Kind == token.CTimeKw {
			return r.currentKeyword(x, p), 1
		}
		r.operandLiteral(x, p)
		v, span := r.value(x, false, r.at())
		if p == inLength {
			belowOne(v, span)
		}
		return Expression{Kind: ExprValue, Value: v, Span: span}, 1
	}
	r.unexpected()
	return Expression{}, 0
}

// operators from b down its left operands, at the place p, as [recognizer.expression] reads each. Operators
// of one precedence group to the left, so `a + b + c` is `(a + b) + c`, a tree as deep as the text has
// operators: it is walked in a loop, since a call for each operator would overflow the stack before the
// height of the expression is known.
func (r *recognizer) operators(b *ast.Binary, deep string, p place) (Expression, int) {
	type level struct {
		b        *ast.Binary
		kind     ExpressionKind
		operands place
	}
	var levels []level
	for left := b; left != nil && left.Op.Kind != token.Ptr; left, _ = left.X.(*ast.Binary) {
		b = left
		kind, operands := r.operator(b, p)
		levels = append(levels, level{b, kind, operands})
		p = operands
	}
	x, height := r.expression(b.X, deep, p)
	for i := len(levels) - 1; i >= 0; i-- {
		l := levels[i]
		if height+1 > maxDepth {
			r.reject(deep)
		}
		r.take(l.b.Op)
		right, h := r.expression(l.b.Y, deep, l.operands)
		if h+1 > maxDepth {
			r.reject(deep)
		}
		if l.kind == ExprDivide && isZero(right) {
			// SQLite gives NULL for a division by zero, which s4ql refuses.
			panic(stop{&NotSupportedError{What: "division by zero", Offset: right.Span.Start}})
		}
		x = Expression{Kind: l.kind, Operands: []Expression{x, right}, Span: spanOf(l.b)}
		height = max(height, h) + 1
	}
	return x, height
}

// operator of b at the place p, as an expression, and the place of its operands. One that gives no number
// and no text, or not what p takes, is not supported.
func (r *recognizer) operator(b *ast.Binary, p place) (ExpressionKind, place) {
	if r.inResult {
		switch {
		case comparisons[b.Op.Kind] != 0:
			r.reject("comparison as an operand" + r.ownColumn())
		case b.Op.Kind == token.And:
			r.reject("AND as a value" + r.ownColumn())
		case b.Op.Kind == token.Or:
			r.reject("OR as a value" + r.insteadOfValue())
		}
	}
	kind := arithmetic[b.Op.Kind]
	operands := inArithmetic
	switch {
	case kind != 0 && p.refusal("number") != "":
		r.reject(p.refusal("number"))
	case b.Op.Kind == token.Concat && p == inArithmetic:
		// SQLite reads the text that || gives as a number.
		r.reject("text in arithmetic")
	case b.Op.Kind == token.Concat && (p == inLength || p.argument() != 0 && p.refusal("text") != ""):
		r.reject(p.refusal("text"))
	case b.Op.Kind == token.Concat:
		kind, operands = ExprConcat, inConcat
	case r.inDefault && comparisons[b.Op.Kind] != 0:
		// SQLite takes a condition in a DEFAULT, and stores its 1 or 0.
		r.reject("comparison in a DEFAULT")
	case r.inDefault && b.Op.Kind == token.And:
		r.reject("AND in a DEFAULT")
	case r.inDefault && b.Op.Kind == token.Or:
		r.reject("OR in a DEFAULT; write the value that it gives, 0, 1, or NULL")
	case b.Op.Kind == token.Or && r.perValue != "":
		r.reject(r.orInValue())
	case b.Op.Kind == token.Or:
		r.reject("OR as an operand" + asCondition)
	case kind == 0:
		r.unexpected()
	}
	r.accept(b)
	return kind, operands
}

// operandLiteral l at the place p: not supported if p does not take it, by what the text shows of its
// type. In arithmetic, SQLite reads a string or a blob as a number and gives NULL for NULL; for ||
// and for the functions, it writes a number or a blob as text, and gives NULL for NULL, or the empty
// text for hex.
func (r *recognizer) operandLiteral(l *ast.Literal, p place) {
	if p == inArithmetic {
		switch l.Value.Kind {
		case token.String:
			r.reject("string in arithmetic")
		case token.Blob:
			r.reject("blob in arithmetic")
		case token.Null:
			r.reject("NULL in arithmetic")
		}
		return
	}
	what := ""
	switch l.Value.Kind {
	case token.Float:
		what = "number"
		if p.integer() {
			// SQLite takes the integer part of a real.
			what = "real"
		}
	case token.Integer, token.QNumber:
		what = "number"
	case token.String:
		if p == inLength || p.argument() != 0 {
			// SQLite reads text as a number for the length, and as 0 where it is none.
			what = "text"
		}
	case token.Blob:
		what = "blob"
	case token.Null:
		what = "NULL"
	}
	if what != "" && p.refusal(what) != "" {
		r.reject(p.refusal(what))
	}
}

// unary operator u of an expression at the place p: a - before a number, which is a literal as
// [recognizer.literal] reads it, 2 deep, or a - before a parameter, a column, parentheses, or a
// call, which is [ExprNegate], one deeper than its operand. A + and every other unary operator are
// not supported, by the names that a value has for them, and so is a second sign and a - before a
// string, a blob, or NULL. A negation and a negative number are numbers, which || and the functions
// do not take.
func (r *recognizer) unary(u *ast.Unary, deep string, p place) (Expression, int) {
	if u.Op.Kind == token.Minus {
		if l, ok := u.X.(*ast.Literal); ok {
			switch l.Value.Kind {
			case token.Integer, token.Float, token.QNumber:
				if what := p.refusal("number"); what != "" {
					r.reject(what)
				}
				if p.integer() && l.Value.Kind == token.Float {
					r.reject(p.refusal("real"))
				}
			}
			v, span := r.literal(u)
			if p == inLength {
				belowOne(v, span)
			}
			return Expression{Kind: ExprValue, Value: v, Span: span}, 2
		}
	}
	switch {
	case u.Op.Kind == token.Plus && isNull(u.X):
		r.reject("NULL after a sign")
	case u.Op.Kind != token.Minus:
		r.reject(r.unaryRefusal(u.Op, u.X))
	case p.refusal("number") != "":
		r.reject(p.refusal("number"))
	}
	r.accept(u)
	r.take(u.Op)
	if x, ok := u.X.(*ast.Unary); ok {
		if x.Op.Kind == token.Minus || x.Op.Kind == token.Plus {
			r.reject("second sign")
		}
		r.reject(r.unaryRefusal(x.Op, x.X))
	}
	x, height := r.expression(u.X, deep, inArithmetic)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	return Expression{Kind: ExprNegate, Operands: []Expression{x}, Span: spanOf(u)}, height + 1
}

// currentKeyword l, CURRENT_DATE, CURRENT_TIME, or CURRENT_TIMESTAMP, at the place p, in any case of
// its ASCII letters: the call of date, time, or datetime without an argument, which SQLite reads as a
// call of a function of the name of the keyword that computes the same. It is 1 deep. As the text of
// any other call, it is not supported in arithmetic or as the length of randomblob.
func (r *recognizer) currentKeyword(l *ast.Literal, p place) Expression {
	f := map[string]Function{"current_date": FuncDate, "current_time": FuncTime, "current_timestamp": FuncDatetime}[asciiLower(l.Value.Text)]
	if what := p.callRefusal(f); what != "" {
		r.reject(what)
	}
	r.accept(l)
	r.take(l.Value)
	return Expression{Kind: ExprCall, Function: f, Span: spanOf(l)}
}

// callRefusal of a call of the function f at the place p, by the type of what f gives, or "" where p
// takes it.
func (p place) callRefusal(f Function) string {
	if f.Computes() {
		switch f.Result() {
		case TypeInteger:
			return p.refusal("number")
		case TypeReal:
			if p.integer() {
				return p.refusal("real")
			}
			return p.refusal("number")
		case TypeBlob:
			return p.refusal("blob")
		}
		if f == FuncAbs {
			return p.refusal("number")
		}
	}
	switch {
	case f == FuncRandomblob:
		// SQLite reads a blob as a number in arithmetic and for the length, and as text for || and
		// lower.
		return p.refusal("blob")
	case f == FuncUnixepoch, f == FuncJulianday && !p.integer():
		return p.refusal("number")
	case f == FuncJulianday:
		// SQLite takes the integer part of a real where it takes an integer.
		return p.refusal("real")
	case p == inArithmetic:
		// SQLite reads the text that the function gives as a number.
		return "text in arithmetic"
	case p == inLength, p.argument() != 0:
		return p.refusal("text")
	}
	return ""
}

// isDateOrTime reports whether e is CURRENT_DATE, CURRENT_TIME, or CURRENT_TIMESTAMP, or a call of
// strftime or of one of [timeFunctions].
func isDateOrTime(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Literal:
		return e.Value.Kind == token.CTimeKw
	case *ast.FuncCall:
		name := asciiLower(dequote(e.Name))
		return quotingName(e.Name) == "" && (name == "strftime" || timeFunctions[name] != 0)
	}
	return false
}

// timeFunctions that take no argument but 'now', by their names: see [Function.Current].
var timeFunctions = map[string]Function{
	"date": FuncDate, "time": FuncTime, "datetime": FuncDatetime, "unixepoch": FuncUnixepoch, "julianday": FuncJulianday,
}

// timeResult refuses e, the date or the time of [isDateOrTime] at its first token, as the result column
// of a scalar subquery, with what to write instead: the same value elsewhere where e [isPlainTime], and
// what the application computes where not.
func (r *recognizer) timeResult(e ast.Expr) {
	instead := "compute the value in the application, and pass it as a ? in place of the subquery, or as max(?) in it where it has a FROM"
	switch {
	case isPlainTime(e):
		instead = "write it in place of the subquery, or max() of it, without ORDER BY and LIMIT 1, where the subquery has a FROM"
	case hasColumn(e):
		// The rows of the subquery may differ in the value, so max() need not be that of the first.
		instead = "select the column in a statement of its own, compute the value in the application, and pass it as a ? in place of the subquery"
	}
	r.reject("date or time in the select list of a subquery; " + instead)
}

// isPlainTime reports whether e, a date or a time of [isDateOrTime], is one that [recognizer.call]
// takes and that is the same for every row: a keyword, or a call with no argument but 'now' and, for
// strftime, a format that is a literal or a parameter.
func isPlainTime(e ast.Expr) bool {
	c, ok := e.(*ast.FuncCall)
	if !ok {
		return true
	}
	if c.Distinct.Present() || c.Star.Present() || c.OrderBy != nil || c.Filter != nil || c.Over != nil {
		return false
	}
	times := c.Args
	if asciiLower(dequote(c.Name)) == "strftime" {
		if len(times) == 0 {
			return false
		}
		switch times[0].(type) {
		case *ast.Literal, *ast.Variable:
		default:
			return false
		}
		times = times[1:]
	}
	return len(times) == 0 || len(times) == 1 && isNow(times[0])
}

// hasColumn reports whether e is or has a column.
func hasColumn(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		_, ok := n.(*ast.ColumnRef)
		found = found || ok
		return !found
	})
	return found
}

// inApplication is what to do instead of the call c of a function that s4ql does not compute.
func (r *recognizer) inApplication(c *ast.FuncCall) string {
	switch {
	case r.inDefault:
		return "leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT"
	case hasColumn(c) && !r.inValues:
		// The value differs from row to row, so no parameter can hold it.
		return r.give() + " the column and compute the value in the application"
	}
	return "compute the value in the application and pass it as a ?"
}

// timeValue e of the call c of a function of date and time, the string 'now' as [isNow] reads it. Any
// other is not supported, at e, with what to do instead.
func (r *recognizer) timeValue(c *ast.FuncCall, e ast.Expr) {
	if !isNow(e) {
		const what = "time value other than 'now'"
		col, ok := e.(*ast.ColumnRef)
		now := ok && !col.Table.Present() && quotingName(col.Column) == "" && asciiLower(dequote(col.Column)) == "now"
		// A name, also in double quotes, is a column in SQLite, and may be meant as the string.
		switch {
		case now && r.inValues:
			r.reject(what + "; write 'now' in single quotes")
		case now && !r.inDefault:
			r.reject(what + "; write 'now' in single quotes, or " + r.give() + " the column of that name and compute the value in the application")
		}
		r.reject(what + "; " + r.inApplication(c))
	}
	r.accept(e)
	r.take(e.(*ast.Literal).Value)
}

// modifier e, the first of the call c of the function f of date and time, which no call takes, at e, with
// what to write instead. only reports whether it is the one modifier of the call.
func (r *recognizer) modifier(c *ast.FuncCall, f Function, e ast.Expr, only bool) {
	l, ok := e.(*ast.Literal)
	name := ""
	if ok && only && l.Value.Kind == token.String {
		name = asciiLower(l.Value.Text)
	}
	const what = "modifier of a date and time function"
	if name == "'subsec'" || name == "'subsecond'" {
		// SQLite writes the milliseconds with it, but for a date, and julianday always has them.
		switch f {
		case FuncDate, FuncJulianday:
			r.reject(what + "; leave it out, which gives the same value")
		case FuncTime:
			r.reject(what + "; write strftime('%H:%M:%f')")
		case FuncDatetime:
			r.reject(what + "; write date() || ' ' || strftime('%H:%M:%f')")
		}
	}
	if ok && only && f == FuncUnixepoch && name != "'subsec'" && name != "'subsecond'" {
		r.reject(what + "; add or subtract seconds, as in unixepoch() - 86400 for '-1 day', or " + r.inApplication(c))
	}
	r.reject(what + "; " + r.inApplication(c))
}

// call c of a function at the place p: lower, hex, strftime, randomblob, or one of [timeFunctions], by
// a bare name or one in double quotes in any case of its ASCII letters, as SQLite finds a function,
// with one argument, an expression at the place of the argument of that function, in parentheses that
// count to [maxParentheses]. The format of strftime takes what the argument of lower takes, and
// strftime may have a second argument, the time value 'now' as [isNow] reads it, which the typed form
// leaves out, since strftime(f) and strftime(f, 'now') are the same call. The length of randomblob is
// arithmetic, as an operand of arithmetic is, but no literal of a real or of an integer below 1, and
// no text or blob. A function of [timeFunctions] takes no argument or 'now', which the typed form
// leaves out too. A call is one deeper than its argument, and 'now' counts as one. Every other
// function is not supported, at its name: timediff and random by a name of their own; and so is a
// function outside [defaultFunctions] in a DEFAULT; and a call of a function at a place that does not
// take what it gives, as [place.callRefusal] says; another number of arguments, at the token after the
// opening parenthesis where no argument is, or at the comma after the first, but for strftime and the
// functions of [timeFunctions], whose time value other than 'now' is not supported at the value, and
// whose modifiers at the first of them; DISTINCT, ALL, and * in the parentheses, and ORDER BY, FILTER,
// and OVER, by the names of their fields and nodes; and parentheses around the argument, which hold
// nothing of their own. SQLite gives `wrong number of arguments to function lower()` for another
// number or for *, `ORDER BY may not be used with non-aggregate lower()`, `FILTER may not be used with
// non-aggregate lower()`, and `lower() may not be used as a window function` once it has found the
// tables, and takes DISTINCT and ALL. strftime takes any number of arguments in SQLite, and is NULL
// without one.
func (r *recognizer) call(c *ast.FuncCall, deep string, p place) (Expression, int) {
	if what := quotingName(c.Name); what != "" {
		r.reject(what)
	}
	var f Function
	var argument place
	r.noWindow(c)
	name := asciiLower(dequote(c.Name))
	if isAggregateName(name, len(c.Args)) {
		if r.inDefault {
			r.reject("aggregate in a DEFAULT")
		}
		if r.inValues {
			// Of several rows with a value that is not constant, SQLite makes a select of each, which gives
			// an aggregate over no table a value.
			r.reject("aggregate in VALUES; select it from its table in a statement of its own, in the same transaction, and pass the value as a ?")
		}
		return r.aggregate(c, deep, p)
	}
	if f, ok := computing[name]; ok {
		return r.computed(c, f, deep, p)
	}
	switch name {
	case "lower":
		f, argument = FuncLower, inLower
	case "hex":
		f, argument = FuncHex, inHex
	case "strftime":
		f, argument = FuncStrftime, inLower
	case "randomblob":
		if r.arm {
			r.reject("randomblob in a compound SELECT; call it in a SELECT that reads the rows, as in SELECT a, randomblob(16) FROM (SELECT a FROM ... UNION ALL SELECT a FROM ...), with UNION ALL also for UNION, if every SELECT calls it for the same result column, and otherwise run each SELECT in a statement of its own and put the rows together in the application")
		}
		if r.bodyEnd.Present() {
			r.reject("randomblob in a CTE or a subquery in FROM; call it in the SELECT that reads the rows")
		}
		f, argument = FuncRandomblob, inLength
	case "coalesce":
		return r.choice(c, FuncCoalesce, deep, p)
	case "ifnull":
		return r.choice(c, FuncIfnull, deep, p)
	case "nullif":
		return r.choice(c, FuncNullif, deep, p)
	case "iif":
		return r.choice(c, FuncIif, deep, p)
	case "if":
		return r.choice(c, FuncIf, deep, p)
	case "min":
		return r.choice(c, FuncMin, deep, p)
	case "max":
		return r.choice(c, FuncMax, deep, p)
	case "date", "time", "datetime", "julianday", "unixepoch":
		f = timeFunctions[name]
	case "timediff":
		if r.inDefault {
			r.reject("timediff; " + r.inApplication(c))
		}
		r.reject("timediff; compute the difference in the application")
	case "random":
		r.reject("random other than randomblob")
	default:
		if what := functionOfLike(name); what != "" {
			r.reject(what)
		}
		r.rejectJSONFunction(c)
		r.reject("function that s4ql does not have; " + r.inApplication(c))
	}
	if r.inDefault && !defaultFunctions[f] {
		r.reject("function that a DEFAULT does not take")
	}
	if what := p.callRefusal(f); what != "" {
		r.reject(what)
	}
	r.accept(c)
	r.take(c.Name)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.LParen)
	r.parentheses++
	if c.Distinct.Present() && r.isNext(c.Distinct) {
		r.reject(distinctInCall(c.Distinct, ""))
	}
	if c.Star.Present() {
		r.unexpected()
	}
	if f.Current() {
		// SQLite counts the argument, one below the call.
		height := 1
		if len(c.Args) > 0 {
			r.timeValue(c, c.Args[0])
			height = 2
		}
		if len(c.Args) > 1 {
			r.take(c.Commas[0])
			r.modifier(c, f, c.Args[1], len(c.Args) == 2)
		}
		r.parentheses--
		r.take(c.RParen)
		return Expression{Kind: ExprCall, Function: f, Span: Span{Start: c.Name.Offset, End: c.RParen.End()}}, height
	}
	if len(c.Args) == 0 {
		if f == FuncStrftime {
			r.reject("strftime without a format")
		}
		r.reject("wrong number of arguments")
	}
	if p, ok := c.Args[0].(*ast.Paren); ok {
		if !r.inValues && isCondition(p) {
			if f == FuncRandomblob {
				r.reject(valueCondition + "; write a length of 1 or more in their place")
			}
			r.rejectValue(p, true)
		}
		r.rejectParentheses(p)
	}
	x, height := r.expression(c.Args[0], deep, argument)
	if len(c.Args) > 1 && f == FuncStrftime {
		r.take(c.Commas[0])
		r.timeValue(c, c.Args[1])
		if len(c.Args) > 2 {
			r.take(c.Commas[1])
			r.modifier(c, f, c.Args[2], len(c.Args) == 3)
		}
	} else if len(c.Args) > 1 {
		r.reject("wrong number of arguments")
	}
	r.parentheses--
	r.take(c.RParen)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	return Expression{Kind: ExprCall, Function: f, Operands: []Expression{x}, Span: Span{Start: c.Name.Offset, End: c.RParen.End()}}, height + 1
}

// computing are the functions that [Function.Computes], by their names, but for the casts.
var computing = func() map[string]Function {
	names := map[string]Function{}
	for f := range signatures {
		if f.Cast() == 0 && !f.ReadsJSON() {
			names[f.String()] = f
		}
	}
	return names
}()

// computed is a call c of the function f, which [Function.Computes], at the place p, with as many
// arguments as [Function.Arguments] says and at most SQLite's 1,000, in parentheses that count to
// [maxParentheses]. Each stands at the place of its [Argument], as [recognizer.argument] reads it. A
// substr of a blob where p takes none is refused at the substr, since the part of its CAST to text is
// another one. The call is one deeper than its deepest argument. SQLite gives `wrong number of
// arguments to function length()` for another number once it has found the tables.
func (r *recognizer) computed(c *ast.FuncCall, f Function, deep string, p place) (Expression, int) {
	if r.inDefault && !defaultFunctions[f] {
		r.reject("function that a DEFAULT does not take")
	}
	if what := p.callRefusal(f); what != "" {
		r.reject(what)
	}
	r.accept(c)
	r.take(c.Name)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.LParen)
	r.parentheses++
	if c.Distinct.Present() && r.isNext(c.Distinct) {
		r.reject(distinctInCall(c.Distinct, ""))
	}
	if c.Star.Present() {
		r.unexpected()
	}
	least, most := f.Arguments()
	if most == 0 {
		most = 1000
	}
	if f == FuncChar && len(c.Args) == 0 {
		r.reject("char without an argument; write ''")
	}
	if len(c.Args) < least || len(c.Args) > most {
		r.reject("wrong number of arguments")
	}
	e := Expression{Kind: ExprCall, Function: f}
	height := 0
	for i, a := range c.Args {
		if i > 0 {
			r.take(c.Commas[i-1])
		}
		x, h := r.argument(a, deep, argumentPlace(f, i))
		e.Operands = append(e.Operands, x)
		height = max(height, h)
	}
	if (f == FuncSubstr || f == FuncSubstring) && !p.takesBlob() && e.Operands[0].types()&hasBlob != 0 {
		panic(stop{&NotSupportedError{What: p.refusal("blob"), Offset: c.Name.Offset}})
	}
	r.parentheses--
	r.take(c.RParen)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	e.Span = Span{Start: c.Name.Offset, End: c.RParen.End()}
	return e, height + 1
}

// argument a of a function that [Function.Computes], or of a CAST, at the place p, and its height: what
// a CASE takes as a value, as [recognizer.chosen] reads it, but NULL only where p takes it, and no
// parentheses around it.
func (r *recognizer) argument(a ast.Expr, deep string, p place) (Expression, int) {
	if _, ok := a.(*ast.Paren); ok {
		r.reject("parentheses")
	}
	if l, ok := a.(*ast.Literal); ok && l.Value.Kind == token.Null && p.refusal("NULL") != "" {
		r.reject(p.refusal("NULL"))
	}
	r.choosing++
	defer func() { r.choosing-- }()
	return r.chosen(a, deep, p)
}

// cast is CAST(x AS type) at the place p, as [recognizer.computed] reads a call of a function of one
// argument, with the type by a bare name in any case of its ASCII letters: INTEGER, INT, REAL, TEXT, or
// BLOB. SQLite takes any type there, also none, and converts to the affinity that its text gives, so
// another type is not supported, at the type, with the one to write.
func (r *recognizer) cast(c *ast.Cast, deep string, p place) (Expression, int) {
	f := castTo(c.Type)
	if r.inDefault && f != 0 && !defaultFunctions[f] {
		r.reject("function that a DEFAULT does not take")
	}
	if f != 0 && p.callRefusal(f) != "" {
		r.reject(p.callRefusal(f))
	}
	r.accept(c)
	r.take(c.Cast)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.LParen)
	r.parentheses++
	var x Expression
	var height int
	if b := jsonValue(c.X); b != nil {
		x, height = r.castOfJSON(b, f, deep)
	} else {
		r.needlessAroundJSON(c.X)
		if readsJSON(c.X) != nil {
			r.castOfJSONText(f)
		}
		x, height = r.argument(c.X, deep, argumentPlace(FuncCastText, 0))
	}
	r.take(c.As)
	if f == 0 {
		r.reject("type of CAST other than INTEGER, REAL, TEXT, and BLOB; write " + affinityOf(c.Type))
	}
	r.accept(c.Type)
	r.take(c.Type.Names[0])
	r.parentheses--
	r.take(c.RParen)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	return Expression{Kind: ExprCall, Function: f, Operands: []Expression{x}, Span: Span{Start: c.Cast.Offset, End: c.RParen.End()}}, height + 1
}

// castTo gives the function of a CAST to the type t, or 0 for a type that a CAST does not take.
func castTo(t *ast.TypeName) Function {
	if t == nil || len(t.Names) != 1 || t.LParen.Present() {
		return 0
	}
	switch asciiLower(t.Names[0].Text) {
	case "integer", "int":
		return FuncCastInteger
	case "real":
		return FuncCastReal
	case "text":
		return FuncCastText
	case "blob":
		return FuncCastBlob
	}
	return 0
}

// affinityOf the type t of a CAST that [castTo] does not take, by what its names have in them, as SQLite
// finds it: the type that converts as t does, or for one that is a number of either kind both.
func affinityOf(t *ast.TypeName) string {
	var names strings.Builder
	if t != nil {
		for _, n := range t.Names {
			names.WriteString(asciiLower(n.Text) + " ")
		}
	}
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(names.String(), p) })
	}
	switch {
	case has("int"):
		return "INTEGER"
	case has("char", "clob", "text"):
		return "TEXT"
	case has("blob"):
		return "BLOB"
	case has("real", "floa", "doub"):
		return "REAL"
	}
	return "INTEGER for digits alone that fit 64 bits, or REAL"
}

// choice is a call c of the function f, which gives one of its arguments, at the place p: coalesce, iif,
// if, min, and max, of two arguments or more, and ifnull and nullif of two, in parentheses that count to
// [maxParentheses]. Each argument that the call may give stands at p, as [recognizer.chosen] reads it,
// each condition of iif is one of a WHERE, as [recognizer.when] reads it, and the second argument of
// nullif is an operand of a comparison. The call is one deeper than its deepest argument. SQLite gives
// `wrong number of arguments to function coalesce()` for another number once it has found the tables,
// and `too many arguments on function coalesce` for more than 1,000, its
// SQLITE_MAX_FUNCTION_ARG, while it parses.
func (r *recognizer) choice(c *ast.FuncCall, f Function, deep string, p place) (Expression, int) {
	if r.inDefault && !defaultFunctions[f] {
		r.reject("function that a DEFAULT does not take")
	}
	r.accept(c)
	r.take(c.Name)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.LParen)
	r.parentheses++
	r.choosing++
	defer func() { r.choosing-- }()
	if c.Distinct.Present() && r.isNext(c.Distinct) {
		r.reject(distinctInCall(c.Distinct, ""))
	}
	if c.Distinct.Present() || c.Star.Present() {
		r.unexpected()
	}
	two := f == FuncIfnull || f == FuncNullif
	if len(c.Args) < 2 || two && len(c.Args) > 2 || len(c.Args) > 1000 {
		r.reject("wrong number of arguments")
	}
	if f == FuncNullif {
		r.jsonCompared(0, c.Args)
	}
	e := Expression{Kind: ExprCall, Function: f}
	height := 0
	for i, a := range c.Args {
		if i > 0 {
			r.take(c.Commas[i-1])
		}
		if p, ok := a.(*ast.Paren); ok {
			value := f != FuncIif && f != FuncIf || i%2 == 1 || i == len(c.Args)-1
			switch {
			case value && isTest(withoutParentheses(p)):
				r.rejectChosen(p)
			case value:
				r.rejectParentheses(p)
			}
		}
		var x Expression
		var h int
		switch {
		case f == FuncNullif && i == 1:
			x, h = r.chosen(a, deep, anywhere)
		case (f == FuncIif || f == FuncIf) && i%2 == 0 && i < len(c.Args)-1:
			x, h = r.when(a, deep)
		default:
			x, h = r.chosen(a, deep, p.compared(f))
		}
		e.Operands = append(e.Operands, x)
		height = max(height, h)
	}
	r.parentheses--
	r.take(c.RParen)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	e.Span = Span{Start: c.Name.Offset, End: c.RParen.End()}
	return e, height + 1
}

// caseOf is a CASE c at the place p, which counts to [maxParentheses] as a parenthesis does, since
// SQLite's parser holds it on its stack until its END: CASE, an operand or none, WHEN and THEN one or
// more times, ELSE or none, and END. Each value after THEN and ELSE stands at p, as [recognizer.chosen]
// reads it. Without an operand, what WHEN has is a condition, as [recognizer.when] reads it, and with
// one, both are operands of a comparison. The CASE is one deeper than the deepest of all of them.
func (r *recognizer) caseOf(c *ast.Case, deep string, p place) (Expression, int) {
	r.accept(c)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.Case)
	r.parentheses++
	r.choosing++
	defer func() { r.choosing-- }()
	e := Expression{Kind: ExprCase, Span: spanOf(c)}
	height := 0
	add := func(x Expression, h int) {
		e.Operands = append(e.Operands, x)
		height = max(height, h)
	}
	if c.Operand != nil {
		e.Kind = ExprMatch
		compared := []ast.Expr{c.Operand}
		for _, w := range c.Whens {
			compared = append(compared, w.Condition)
		}
		r.jsonCompared(0, compared)
		add(r.chosen(c.Operand, deep, anywhere))
	}
	for _, w := range c.Whens {
		r.accept(w)
		r.take(w.When)
		if c.Operand != nil {
			add(r.chosen(w.Condition, deep, anywhere))
		} else {
			add(r.when(w.Condition, deep))
		}
		r.take(w.Then)
		add(r.chosen(w.Result, deep, p))
	}
	if c.Else.Present() {
		r.take(c.Else)
		add(r.chosen(c.ElseX, deep, p))
	}
	r.parentheses--
	r.take(c.End)
	if height+1 > maxDepth {
		r.reject(deep)
	}
	return e, height + 1
}

// rejectChosen refuses the condition e as a value of a CASE or of a function that gives one of its arguments.
func (r *recognizer) rejectChosen(e ast.Expr) {
	instead := "; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END"
	switch {
	case inCase(e):
	case r.inValues, r.inDefault:
		// The row has the advice.
		instead = ""
	case r.inResult, r.inReturning, r.inAgg, r.inHaving, r.inGroupBy, r.inSort:
		instead = r.insteadOfValue()
	case r.perValue != "":
		instead = r.perValue
	default:
		instead = asCondition + ", or compute it outside the statement where NULL counts as true"
	}
	r.reject("condition as a value of CASE or a function" + instead)
}

// inCase reports whether a CASE can give the value of the condition e: it takes neither a LIKE nor a subquery,
// and in its two conditions randomblob gives two values.
func inCase(e ast.Expr) bool {
	taken := true
	ast.Walk(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Like, *ast.Exists, *ast.InSelect, *ast.InTable, *ast.Subquery:
			taken = false
		case *ast.FuncCall:
			taken = taken && asciiLower(dequote(n.Name)) != "randomblob"
		}
		return taken
	})
	return taken
}

// chosen is a value e that a CASE or a function at the place p may give, or that one compares, and its
// height: the literal NULL, which every place takes there, since the others may be chosen, or an
// expression at p. A condition and a subquery, which SQLite takes there, are not supported, and the names say what to
// write.
func (r *recognizer) chosen(e ast.Expr, deep string, p place) (Expression, int) {
	switch x := e.(type) {
	case *ast.Literal:
		if x.Value.Kind == token.Null {
			v, span := r.value(x, false, r.at())
			return Expression{Kind: ExprValue, Value: v, Span: span}, 1
		}
	case *ast.Exists:
		r.noExists()
	case *ast.InSelect, *ast.InTable:
		r.noSet(", with the test as CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END")
	case *ast.Unary:
		if _, ok := x.X.(*ast.Exists); ok {
			r.noExists()
		}
	}
	if isTest(withoutParentheses(e)) {
		r.rejectChosen(e)
	}
	return r.expression(e, deep, p)
}

// noSubquery refuses a subquery in a CASE or in a function that gives one of its arguments. A DEFAULT, in
// which SQLite refuses it too, takes neither an argument nor a join in its place, and VALUES takes no join. In
// RETURNING it reads what the statement changed, so its value before the statement can be another.
func (r *recognizer) noSubquery() {
	switch {
	case r.inDefault:
		r.reject("subquery in a DEFAULT")
	case r.inValues:
		r.reject("subquery in CASE or a function; run it on its own, in the same transaction, and pass its value as a ?")
	case r.inReturning:
		r.reject(subqueryInReturning)
	}
	if advice := r.computedSubquery(); advice != "" {
		r.reject(advice)
	}
	switch {
	case r.inSubquery():
		r.nested(nestedSubquery)
	case r.inHaving:
		r.reject("subquery in an expression in HAVING; select the groups first, without this condition, any window function, and any LIMIT, run the subquery for each of them in the same transaction, with the values that it names as arguments, and test the condition in the application")
	}
	r.reject("subquery in an expression" + inUpsert + "and write a ? for its value, NULL if it gives no row")
}

// noExists is [recognizer.noSubquery] for EXISTS and NOT EXISTS.
func (r *recognizer) noExists() {
	switch r.tree.Cmd.(type) {
	case *ast.Update, *ast.Delete:
		if !r.inSubquery() && !r.inReturning {
			r.reject("EXISTS in an expression; select the primary keys first, with EXISTS (...) as a result column, in the same transaction, compute in the application, and write the rows by their keys")
		}
	}
	r.noSubquery()
}

// computedSubquery refuses a subquery whose value the statement computes with, with what to write instead, or
// is "" where nothing that is said here holds.
func (r *recognizer) computedSubquery() string {
	if r.inSubquery() || r.inHaving || r.inReturning {
		return ""
	}
	switch r.tree.Cmd.(type) {
	case *ast.SelectCmd:
		r.refuseInLeftOn()
		return "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x"
	case *ast.Update, *ast.Delete:
		return "subquery in an expression; compute the value in the list of the subquery, as in (SELECT coalesce(max(c), 0) + 1 FROM ...), where max(c) is the c of its only row, or, if it has GROUP BY, HAVING, or LIMIT, select the primary keys and its value first, in the same transaction, compute in the application, and write the rows by their keys"
	}
	return ""
}

// noSet refuses IN of a subquery or of a table where [recognizer.noSubquery] refuses a subquery. as is how
// to write IN of the list there, or "" where it stands as it is.
func (r *recognizer) noSet(as string) {
	switch {
	case r.inDefault, r.inReturning:
		r.noSubquery()
	case r.inValues:
		r.reject("IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own, in the same transaction, and write them in the list" + as)
	}
	r.reject("IN of a subquery or a table in CASE or a function; run a SELECT of the values as a statement of its own first, and write them in the list" + as + ", or, if it names a column of this statement, run it for each row with the values of the row as arguments, and compute the CASE or the function in the application")
}

// isTest reports whether e is a condition of a kind that CASE takes after WHEN, or refuses there with
// what to write, whose value SQLite takes for a number.
func isTest(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Is, *ast.InList, *ast.Between:
		return true
	case *ast.Unary:
		return x.Op.Kind == token.Not
	case *ast.Binary:
		return comparisons[x.Op.Kind] != 0 || x.Op.Kind == token.And || x.Op.Kind == token.Or
	}
	return false
}

// when is a condition e of CASE without an operand or of iif, and its height as SQLite counts it: one
// condition of a WHERE, as [recognizer.conditionValue] reads it as a value, or several joined by AND,
// which are the operands of an [ExprAnd]. A subquery and EXISTS are not supported in one, nor is a
// literal before IS, as in a WHERE; see [recognizer.isCondition].
func (r *recognizer) when(e ast.Expr, deep string) (Expression, int) {
	or := false
	for isBinary(e, token.Or) {
		// Accepted as [recognizer.conditions] accepts it, so that the conditions before it are read first.
		or = true
		r.accept(e)
		e = e.(*ast.Binary).X
	}
	whole := e
	var ands []*ast.Binary
	for isBinary(e, token.And) {
		b := e.(*ast.Binary)
		r.accept(b)
		ands = append(ands, b)
		e = b.X
	}
	inResult := r.inResult
	r.inResult = true
	defer func() { r.inResult = inResult }()
	x, height := r.whenTest(e, deep)
	conditions := []Expression{x}
	for i := len(ands) - 1; i >= 0; i-- {
		r.take(ands[i].Op)
		c, h := r.whenTest(ands[i].Y, deep)
		conditions = append(conditions, c)
		height = max(height, h) + 1
		if height > maxDepth {
			r.reject(deep)
		}
	}
	if or {
		r.reject(orInWhen)
	}
	if len(conditions) == 1 {
		return x, height
	}
	return Expression{Kind: ExprAnd, Operands: conditions, Span: spanOf(whole)}, height
}

// orInWhen refuses an OR in a condition that [recognizer.when] reads.
const orInWhen = "OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN"

// whenTest is one condition e of those that [recognizer.when] reads.
func (r *recognizer) whenTest(e ast.Expr, deep string) (Expression, int) {
	switch x := e.(type) {
	case *ast.Exists:
		r.noExists()
	case *ast.InSelect, *ast.InTable:
		r.noSet("")
	case *ast.Subquery:
		return r.expression(e, deep, anywhere)
	case *ast.Like:
		if asciiLower(x.Op.Text) == "like" && !r.inDefault && r.perValue == "" {
			r.reject("LIKE in a condition of CASE or iif; write a statement for each value, with the LIKE in its WHERE")
		}
		return r.expression(e, deep, anywhere)
	case *ast.NullTest:
		return r.expression(e, deep, anywhere)
	case *ast.Paren:
		if isBinary(withoutParentheses(x), token.Or) {
			// Beside an AND, the condition without them is another one, so the advice cannot be to leave
			// them out.
			r.reject(orInWhen)
		}
		r.rejectNeedless(x)
	case *ast.Unary:
		if x.Op.Kind == token.Not {
			if _, ok := x.X.(*ast.Exists); ok {
				r.noExists()
			}
			r.reject("NOT in a condition of CASE or iif; write the opposite condition, such as <> for =")
		}
	case *ast.Between:
		if x.Not.Present() {
			r.reject("NOT BETWEEN in a condition of CASE or iif; write a WHEN with < and a WHEN with >, with the same THEN")
		}
		r.reject("BETWEEN in a condition of CASE or iif; write >= and <= with AND")
	case *ast.Is:
		if testsLiteral(x) {
			r.reject("literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false")
		}
	}
	c, height, ok := r.conditionValue(e)
	if !ok {
		if isTest(e) {
			r.unexpected()
		}
		r.rejectJSONFunction(e)
		if ref, ok := e.(*ast.ColumnRef); ok && isTrueOrFalse(ref) {
			r.reject(`TRUE or FALSE as a condition of CASE or iif; write 1 = 1 or 1 = 0, or "true" <> 0 for a column of that name`)
		}
		r.jsonCondition(e)
		r.reject("condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real")
	}
	return c, height
}

// testsLiteral reports whether e tests a literal for NULL. SQLite's parser reads one that is false as 0, and
// drops the conditions without a call that AND joins with it, so that no name in them is looked up.
// CURRENT_TIMESTAMP and the like are calls to it.
func testsLiteral(e *ast.Is) bool {
	tested := e.X
	if u, ok := tested.(*ast.Unary); ok && u.Op.Kind == token.Minus {
		tested = u.X
	}
	l, ok := tested.(*ast.Literal)
	return ok && l.Value.Kind != token.CTimeKw && isNull(e.Y) && !e.Distinct.Present()
}

// isAggregateName reports whether name, in ASCII lower case, is an aggregate function of SQLite,
// with the number of arguments args: min and max are aggregates only with one argument (with two or
// more they are scalar functions, and with zero arguments SQLite rejects them for the wrong number
// of arguments).
func isAggregateName(name string, args int) bool {
	switch name {
	case "count", "sum", "avg", "total", "group_concat", "string_agg":
		return true
	case "min", "max":
		return args == 1
	}
	return false
}

// aggregate recognizes count(*) or one argument in parentheses, that of count with or without DISTINCT. Each call adds one
// level to the height of its argument and counts toward [maxParentheses].
func (r *recognizer) aggregate(c *ast.FuncCall, deep string, p place) (Expression, int) {
	r.noWindow(c)
	lower := asciiLower(dequote(c.Name))
	numeric := lower == "sum" || lower == "avg"
	if !numeric && lower != "count" && lower != "min" && lower != "max" {
		if c.Distinct.Kind == token.Distinct {
			r.reject(distinctInCall(c.Distinct, lower))
		}
		r.reject("aggregate other than count, min, max, sum, or avg")
	}
	distinct := lower == "count" && c.Distinct.Kind == token.Distinct && len(c.Args) > 0
	plain := (!c.Distinct.Present() || distinct) && c.OrderBy == nil && c.Filter == nil && c.Over == nil && (lower == "count" && c.Star.Present() || len(c.Args) == 1 || distinct)
	if plain {
		if r.inner.Present() && !r.scalarAggregate {
			r.reject("aggregate in a subquery" + r.instead(r.existsList))
		}
		if lower == "count" || numeric {
			if what := p.refusal("number"); what != "" {
				r.reject(what)
			}
		}
		// Refuse more than 1,000 aggregates, well below SQLite's 2,000-term limit (where SQLite
		// compares blobs, floats, and large integers by raw token text rather than parsed value).
		if r.aggregates == 1000 {
			r.reject("more than 1000 aggregates")
		}
		if r.inAggWhere && !r.inAgg && r.whereAggSeen {
			if r.hasOn && !r.inner.Present() {
				r.reject("second aggregate in WHERE and ON")
			}
			r.reject("second aggregate in WHERE")
		}
	}
	r.aggregates++
	if r.inAggWhere && !r.inAgg {
		r.whereAggSeen = true
	}
	r.accept(c)
	name := r.name(c.Name)
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	r.take(c.LParen)
	r.parentheses++
	switch {
	case distinct:
		r.take(c.Distinct)
	case c.Distinct.Present() && len(c.Args) > 0 && r.isNext(c.Distinct):
		r.reject(distinctInCall(c.Distinct, lower))
	}
	if numeric && len(c.Args) == 0 {
		r.reject("wrong number of arguments")
	}
	if c.Star.Present() {
		r.take(c.Star)
		r.parentheses--
		r.take(c.RParen)
		if c.Filter != nil || c.Over != nil {
			r.unexpected()
		}
		return Expression{Kind: ExprAggregate, Aggregate: AggCountStar, Name: name, Span: Span{Start: c.Name.Offset, End: c.RParen.End()}}, 1
	}
	if len(c.Args) == 0 {
		r.reject("count without *")
	}
	if p, ok := c.Args[0].(*ast.Paren); ok {
		if isCondition(p) {
			r.inAgg, r.inSum = true, lower == "sum" && !r.inHaving && !r.inSort && truth(withoutParentheses(p))
			r.rejectValue(p, false)
		}
		r.rejectParentheses(p)
	}
	inAgg, inSum := r.inAgg, r.inSum
	r.inAgg, r.inSum = true, lower == "sum" && !r.inHaving && !r.inSort && truth(c.Args[0])
	arg, height := r.expression(c.Args[0], deep, anywhere)
	operands := []Expression{arg}
	for i, x := range c.Args[1:] {
		// SQLite refuses more than 1,000 when it parses the call.
		if !distinct || len(operands) == 1000 {
			r.reject("wrong number of arguments")
		}
		// SQLite looks the names up before it counts the arguments.
		r.take(c.Commas[i])
		if p, ok := x.(*ast.Paren); ok {
			r.rejectParentheses(p)
		}
		operand, h := r.expression(x, deep, anywhere)
		operands, height = append(operands, operand), max(height, h)
	}
	r.inAgg, r.inSum = inAgg, inSum
	r.parentheses--
	r.take(c.RParen)
	if c.Filter != nil || c.Over != nil {
		r.unexpected()
	}
	if height+1 > maxDepth {
		r.reject(deep)
	}
	agg := AggCount
	switch lower {
	case "min":
		agg = AggMin
	case "max":
		agg = AggMax
	case "sum":
		agg = AggSum
	case "avg":
		agg = AggAvg
	}
	if distinct {
		agg = AggCountDistinct
	}
	if agg == AggMin || agg == AggMax {
		if what := aggregatePlaceRefusal(p, arg); what != "" {
			panic(stop{&NotSupportedError{What: what, Offset: c.Name.Offset}})
		}
	}
	return Expression{Kind: ExprAggregate, Aggregate: agg, Name: name, Operands: operands, Span: Span{Start: c.Name.Offset, End: c.RParen.End()}}, height + 1
}

// aggregatePlaceRefusal gives the refusal name when min(arg) or max(arg) stands at the place p, or
// "" if p takes what the text shows of arg's type.
func aggregatePlaceRefusal(p place, arg Expression) string {
	if p == anywhere {
		return ""
	}
	if arg.Chooses() {
		// Its choices stand at p, but for NULL, which p takes there.
		for _, i := range arg.Choices() {
			if what := aggregatePlaceRefusal(p, arg.Operands[i]); what != "" && staticClass(arg.Operands[i]) != "NULL" {
				return what
			}
		}
		return ""
	}
	class := staticClass(arg)
	if class == "" {
		return ""
	}
	if p == inArithmetic {
		switch class {
		case "text":
			return "text in arithmetic"
		case "blob":
			return "blob in arithmetic"
		case "NULL":
			return "NULL in arithmetic"
		}
		return ""
	}
	if class == "text" && p != inLength && p.argument() == 0 {
		return ""
	}
	if class == "real" && !p.integer() {
		class = "number"
	}
	return p.refusal(class)
}

// staticClass reports what the text alone shows of e's type for [aggregatePlaceRefusal]: "number",
// "real", "text", "blob", "NULL", or "" when a column, a parameter, or the choice of a CASE or a
// function decides the type.
func staticClass(e Expression) string {
	switch e.Kind {
	case ExprValue:
		switch e.Value.(type) {
		case Integer:
			return "number"
		case Real:
			return "real"
		case Text:
			return "text"
		case Blob:
			return "blob"
		case Null:
			return "NULL"
		}
	case ExprNegate, ExprAdd, ExprSubtract, ExprMultiply, ExprDivide:
		return "number"
	case ExprConcat:
		return "text"
	case ExprCall:
		if e.Chooses() {
			return ""
		}
		if e.Function.Computes() {
			switch e.Function.Result() {
			case TypeInteger:
				return "number"
			case TypeReal:
				return "real"
			case TypeText:
				return "text"
			case TypeBlob:
				return "blob"
			}
			if e.Function == FuncAbs && staticClass(e.Operands[0]) != "real" {
				return "number"
			}
			return staticClass(e.Operands[0])
		}
		switch e.Function {
		case FuncRandomblob:
			return "blob"
		case FuncUnixepoch:
			return "number"
		case FuncJulianday:
			return "real"
		}
		return "text"
	case ExprAggregate:
		if e.Aggregate != AggMin && e.Aggregate != AggMax {
			return "number"
		}
		return staticClass(e.Operands[0])
	}
	return ""
}

// belowOne refuses the value v of a literal, at its span, as the length of randomblob, where it is
// an integer below 1. SQLite gives one random byte for such a length.
func belowOne(v Value, span Span) {
	if i, ok := v.(Integer); ok && i < 1 {
		panic(stop{&NotSupportedError{What: "length of randomblob below 1", Offset: span.Start}})
	}
}

// isNow reports whether e is the string literal 'now' in any case of its ASCII letters, as SQLite
// reads the time value now, without a space before or after it. SQLite takes ('now') too, which s4ql
// refuses: the parser keeps the parentheses, so e is no literal then.
func isNow(e ast.Expr) bool {
	l, ok := e.(*ast.Literal)
	return ok && l.Value.Kind == token.String && asciiLower(strings.ReplaceAll(l.Value.Text[1:len(l.Value.Text)-1], "''", "'")) == "now"
}

// parenthesized expression p at the place at: parentheses around an operator, at most
// [maxParentheses] of them open at once. Parentheses around a single literal, parameter, column,
// subquery, or call, or around parentheses, are not supported: SQLite reads them as what they hold,
// so they hold nothing of their own.
func (r *recognizer) parenthesized(p *ast.Paren, deep string, at place) (Expression, int) {
	if r.parentheses == maxParentheses {
		r.reject("parentheses deeper than 100")
	}
	switch x := p.X.(type) {
	case *ast.Literal, *ast.Variable, *ast.ColumnRef, *ast.Subquery, *ast.Paren, *ast.FuncCall, *ast.Case, *ast.Cast:
		r.rejectParentheses(p)
	case *ast.Unary:
		if _, ok := x.X.(*ast.Literal); ok && x.Op.Kind == token.Minus {
			r.rejectParentheses(p)
		}
	case *ast.Is, *ast.Exists, *ast.InList, *ast.InSelect, *ast.InTable:
		if r.inResult {
			// Parentheses around a condition, which hold nothing of their own either.
			r.rejectParentheses(p)
		}
	case *ast.Binary:
		if r.inResult && (comparisons[x.Op.Kind] != 0 || x.Op.Kind == token.And || x.Op.Kind == token.Or) {
			r.rejectParentheses(p)
		}
	}
	r.accept(p)
	r.take(p.LParen)
	r.parentheses++
	x, height := r.expression(p.X, deep, at)
	r.parentheses--
	r.take(p.RParen)
	return x, height
}

// isZero reports whether the expression e is the literal 0 or 0.0, with or without a sign, also one
// that SQLite reads as 0.0, as `1e-400`. Only a literal has a Value.
func isZero(e Expression) bool {
	switch v := e.Value.(type) {
	case Integer:
		return v == 0
	case Real:
		return v == 0
	}
	return false
}

// isCondition: a column, excluded.c (in DO UPDATE), an aggregate, a parameter, or a scalar subquery IS
// NULL or IS NOT NULL, and its height as SQLite counts it: the column, count(*), the parameter, and
// NULL are 1 deep, excluded.c and a column with the name of its table 2, a 1-argument aggregate one
// more than its argument, a subquery one more than its select, and IS one deeper. excluded.c and
// aggregates are the Expression of the condition, and a parameter or a subquery its Tested; other
// aggregate forms are refused with the same error as beside any other operator.
//
// A literal before IS is not supported: SQLite replaces `5 is null` by 0 while it parses, and then
// the conditions that AND joins it with, so that a name in them that no table has is no error there.
func (r *recognizer) isCondition(e *ast.Is) (Condition, int) {
	r.accept(e)
	var c Condition
	height := 2
	if r.isExcluded(e.X) {
		c.Expression, height = r.excludedColumn(e.X)
		height++
	} else if fn, ok := e.X.(*ast.FuncCall); ok && quotingName(fn.Name) == "" && isAggregateName(asciiLower(dequote(fn.Name)), len(fn.Args)) {
		c.Expression, height = r.aggregate(fn, "WHERE deeper than SQLite's limit", anywhere)
		height++
		if height > maxDepth {
			r.reject("WHERE deeper than SQLite's limit")
		}
	} else if b := readsJSON(e.X); b != nil {
		x := comparand{term: Term{Span: spanOf(b)}}
		x.term.Expression, x.height = r.json(b, "WHERE deeper than SQLite's limit")
		c, height = x.tests(c), x.height+1
		if height > maxDepth {
			r.reject("WHERE deeper than SQLite's limit")
		}
	} else if testedForNull(e.X) {
		x := r.operand(e.X)
		c.Tested, height = x.term, x.height+1
		if height > maxDepth {
			r.reject("WHERE deeper than SQLite's limit")
		}
	} else {
		if readsJSON(withoutParentheses(e.X)) != nil {
			r.reject("parentheses" + leaveOut)
		}
		x := e.X
		if like, ok := withoutParentheses(x).(*ast.Like); ok {
			for p, ok := x.(*ast.Paren); ok; p, ok = p.X.(*ast.Paren) {
				r.take(p.LParen)
			}
			x = like
		}
		switch x := x.(type) {
		case *ast.InList, *ast.InSelect, *ast.InTable:
			// IN as the operand of IS, as of any other operator.
			r.reject("IN as an operand")
		case *ast.Like:
			if name := asciiLower(x.Op.Text); name != "like" {
				r.reject(likeRefusal(name, x.Not.Present()))
			}
			if !isNull(e.Y) {
				r.reject("LIKE as an operand" + asCondition)
			}
			r.reject("LIKE tested for NULL; test each operand, the escape character too, as in v IS NULL OR p IS NULL, or v IS NOT NULL AND p IS NOT NULL")
		case *ast.FuncCall:
			r.noWindow(x)
			r.rejectJSONFunction(x)
		case *ast.Cast:
			if jsonValue(x.X) != nil && isNull(e.Y) {
				r.reject("CAST of ->> tested for NULL; write x ->> '$.a' IS NULL, or IS NOT NULL")
			}
		}
		if x, ok := e.X.(*ast.ColumnRef); ok {
			height = referenceHeight(x) + 1
		}
		c.Column = r.conditionColumn(e.X, "value before IS", isNull(e.Y) && !r.inLeft)
	}
	c.Operator = OpIsNull
	r.take(e.Is)
	if e.Not.Present() {
		r.take(e.Not)
		c.Operator = OpIsNotNull
	}
	if e.Distinct.Present() {
		r.reject("IS DISTINCT FROM")
	}
	if !isNull(e.Y) {
		switch e.Y.(type) {
		case *ast.Literal, *ast.Variable, *ast.ColumnRef, *ast.Unary, *ast.Subquery:
			r.reject("IS with a value other than NULL")
		}
		r.unexpected()
	}
	r.take(e.Y.(*ast.Literal).Value)
	return c, height
}

// testedForNull reports whether x is a value that a test for NULL takes: a parameter or a subquery,
// without a sign.
func testedForNull(x ast.Expr) bool {
	switch x.(type) {
	case *ast.Variable, *ast.Subquery:
		return true
	}
	return false
}

// conditionColumn of a condition, the expression x on either side of its operator, which starts at the next
// token: the bare name of a column. A literal or a parameter there, with a sign or without one, is
// not supported as value, the name of that form. Where the caller reads a value on the left as the
// value of the condition, it calls this only for a left side that is no value, with value "".
//
// tested is set for a test for NULL that an application can make on the rows without it.
func (r *recognizer) conditionColumn(x ast.Expr, value string, tested bool) Name {
	ref, ok := x.(*ast.ColumnRef)
	p, parenthesized := x.(*ast.Paren)
	switch {
	case parenthesized && r.isNext(p.LParen):
		if _, ok := withoutParentheses(p).(*ast.ColumnRef); ok || testedForNull(withoutParentheses(p)) {
			r.rejectNeedless(p)
		}
		if !tested {
			r.reject("parentheses")
		}
		r.reject("parentheses; select the value in them as a result column, without LIMIT, and test it for NULL outside the statement")
	case ok && isTrueOrFalse(ref):
		// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
		r.reject("TRUE or FALSE")
	case isValue(x):
		r.reject(value)
	case !ok:
		r.unexpected()
	}
	r.accept(ref)
	return r.reference(ref)
}

// isValue reports whether x is a literal, a parameter, or a subquery, with a sign or without one.
func isValue(x ast.Expr) bool {
	if u, ok := x.(*ast.Unary); ok && (u.Op.Kind == token.Minus || u.Op.Kind == token.Plus) {
		x = u.X
	}
	switch x.(type) {
	case *ast.Literal, *ast.Variable, *ast.Subquery:
		return true
	}
	return false
}

// isTrueOrFalse reports whether c is the bare word TRUE or FALSE, without a table.
func isTrueOrFalse(c *ast.ColumnRef) bool {
	return !c.Table.Present() && (isWord(c.Column, "true") || isWord(c.Column, "false"))
}

// resultColumn rc of the select list of the scalar subquery sel, after the names of the columns before it: a
// * that is the only result column, or the bare name of a column. It gives the names with that of rc
// added.
func (r *recognizer) resultColumn(rc *ast.ResultColumn, sel *ast.Select, before []Name) []Name {
	if rc.Star.Present() && !rc.Table.Present() {
		if len(sel.First.(*ast.SimpleSelect).Columns) > 1 && r.isNext(rc.Star) {
			r.reject("* and another result column")
		}
		r.take(rc.Star)
		return before
	}
	ref, ok := rc.Expr.(*ast.ColumnRef)
	if !ok {
		if r.at() == rc.Bounds().Start {
			if c, ok := rc.Expr.(*ast.FuncCall); ok && r.inner.Present() && callsWindow(c) {
				if what := windowForm(c, r.core); what != "" {
					r.reject(what)
				}
				r.noWindowInSubquery(false)
			}
			if rc.Expr != nil && isDateOrTime(rc.Expr) {
				r.timeResult(rc.Expr)
			}
			if p, ok := rc.Expr.(*ast.Paren); ok {
				if _, ok := withoutParentheses(p).(*ast.ColumnRef); ok {
					r.rejectParentheses(p)
				}
			}
			r.reject("result column other than a column or *" + r.insteadOfResult(rc.Expr, sel))
		}
		r.unexpected()
	}
	if r.isNext(ref.Column) && (isWord(ref.Column, "true") || isWord(ref.Column, "false")) {
		// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
		r.reject("TRUE or FALSE")
	}
	r.accept(rc)
	r.accept(ref)
	return append(before, r.reference(ref))
}

// insteadOfResult says what to write in place of e, a result column of the scalar subquery sel that is no
// column, or nil for a * with a table. A value that is the same for every row stands for the subquery only
// if that always has a row, and max() of it only if a row of the FROM is one of the subquery.
func (r *recognizer) insteadOfResult(e ast.Expr, sel *ast.Select) string {
	core := sel.First.(*ast.SimpleSelect)
	constant := e != nil && isConstant(e) && !isCondition(e) && sel.Compounds == nil && core.GroupBy == nil && core.Having == nil
	switch {
	case r.inDefault:
		return ""
	case namesOutside(sel, nil):
		return "; read the rows of the outer table, and then the value for each of them, in statements of one transaction"
	case constant && core.From == nil && core.Where == nil && core.Limit == nil:
		return "; write the value in place of the subquery"
	case constant && core.From == nil && core.Where != nil && readsColumn(core.Where.X):
		return "; read the rows of the outer table, and then the value for each of them, in statements of one transaction"
	case constant && core.From == nil && (core.Where == nil || !hasSubquery(core.Where.X)):
		return "; pass its value as a ?, or NULL where its WHERE or LIMIT leaves no row"
	case constant && core.From != nil && (core.Limit == nil || takesFirst(core.Limit)):
		return "; write max() of the value, which is the same for every row, without DISTINCT, ORDER BY, and LIMIT"
	}
	return "; read the value in a statement of its own, and bind it"
}

// readsColumn reports whether e has a column outside its subqueries.
func readsColumn(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		ref, ok := n.(*ast.ColumnRef)
		found = found || ok && !isTrueOrFalse(ref)
		_, inner := n.(*ast.Select)
		return !inner
	})
	return found
}

// hasSubquery reports whether e has a subquery.
func hasSubquery(e ast.Expr) bool {
	found := false
	ast.Walk(e, func(n ast.Node) bool {
		_, ok := n.(*ast.Select)
		found = found || ok
		return !found
	})
	return found
}

// takesFirst reports whether l is a literal of 1 or more, without an OFFSET.
func takesFirst(l *ast.Limit) bool {
	x, ok := l.X.(*ast.Literal)
	return ok && l.Y == nil && x.Value.Kind == token.Integer && strings.Trim(x.Value.Text, "0xX") != ""
}

// selectList of a select, including an aggregate scalar subquery or EXISTS: one or more result
// columns, separated by commas, each as [recognizer.result] reads it, in any mix and number. It gives
// the names of a list of * alone or of columns alone without an alias, as [Select.Columns] holds
// them, and any other list as [Select.Results] holds it, and the height of its deepest result column
// as SQLite counts it.
func (r *recognizer) selectList(core *ast.SimpleSelect, exists bool) ([]Name, []ResultColumn, int) {
	results := make([]ResultColumn, 0, len(core.Columns))
	height := 1
	hasAgg := false
	firstForbidden := ""
	var randomAggs []Expression
	// outside reports whether the column n of a subquery is one of the statement around it, by its table.
	outside := func(n Name) bool { return core.From != nil && r.outside(n) }
	for i, rc := range core.Columns {
		if i > 0 {
			r.take(core.Commas[i-1])
		}
		res, h := r.result(core, exists, rc)
		aggPos, hasResAgg := firstAggregateOffset(res.Value.Expression)
		colPos, forbidden, bare := forbiddenBesideAggregate(core, res, rc.Bounds().Start, outside)
		if bare != (Name{}) {
			forbidden = r.besideColumn(forbidden, bare, nil)
		}
		if core.GroupBy != nil {
			// A column outside a call is checked once the keys are known.
			if res.Star && (len(core.Columns) > 1 || res.StarTable.Raw != "") {
				panic(stop{&NotSupportedError{What: "* with GROUP BY", Offset: colPos}})
			}
			forbidden = ""
		}
		if hasResAgg {
			if firstForbidden != "" {
				panic(stop{&NotSupportedError{What: firstForbidden, Offset: aggPos}})
			}
			dupPos, hasDup := r.duplicateRandomAggregate(res.Value.Expression, &randomAggs)
			if forbidden != "" {
				at := colPos
				if !hasAgg {
					at = max(aggPos, colPos)
				}
				if hasDup && dupPos < at {
					panic(stop{&NotSupportedError{What: "duplicate aggregate with randomblob", Offset: dupPos}})
				}
				panic(stop{&NotSupportedError{What: forbidden, Offset: at}})
			}
			if hasDup {
				panic(stop{&NotSupportedError{What: "duplicate aggregate with randomblob", Offset: dupPos}})
			}
			hasAgg = true
		} else if forbidden != "" {
			if hasAgg {
				panic(stop{&NotSupportedError{What: forbidden, Offset: colPos}})
			}
			if firstForbidden == "" {
				firstForbidden = forbidden
			}
		}
		results = append(results, res)
		height = max(height, h)
	}
	if len(results) == 1 && results[0].Star && results[0].StarTable.Raw == "" && (core.Having == nil || core.GroupBy != nil) {
		return nil, nil, height
	}
	if core.GroupBy != nil || core.Having != nil {
		return nil, results, height
	}
	var columns []Name
	for _, rc := range results {
		if rc.Column == (Name{}) || rc.Alias != (Name{}) {
			return nil, results, height
		}
		columns = append(columns, rc.Column)
	}
	return columns, nil, height
}

// forbiddenBesideAggregate reports the byte offset and refusal name if the result column rc of core holds * or
// a bare column outside every aggregate, with the column, or a refusal "" if rc may stand beside an aggregate. A
// column for which outside is true has one value for all rows, and may.
func forbiddenBesideAggregate(core *ast.SimpleSelect, rc ResultColumn, start int, outside func(Name) bool) (int, string, Name) {
	if rc.Star {
		return start, "* beside an aggregate", Name{}
	}
	if rc.Column != (Name{}) && !outside(rc.Column) {
		return rc.Column.Offset, "column beside an aggregate", rc.Column
	}
	if rc.Value.Expression.Kind == ExprWindow {
		return start, besideAggregate(core), Name{}
	}
	if e, ok := columnOutside(rc.Value.Expression, outside); ok {
		return e.Span.Start, "column beside an aggregate", e.Column
	}
	return 0, "", Name{}
}

// besideColumn is the refusal what of the column n, which has no value of its own beside an aggregate or a GROUP
// BY, with what to write for an alias of the results, or for a column of the statement around the subquery that
// has it.
func (r *recognizer) besideColumn(what string, n Name, results []ResultColumn) string {
	switch {
	case !r.inSubquery() || n.Qualifier != "":
		return what
	case slices.ContainsFunc(results, func(c ResultColumn) bool { return c.Alias != (Name{}) && c.Alias.Fold() == n.Fold() }):
		return what + "; where no column of its tables has the name, write the expression that the alias names in its place"
	}
	return what + "; write a column that is outside the subquery with its table before it, as in t.c"
}

// columnOutside gives the first column outside every [ExprAggregate] in e for which outside is not true, and
// whether e has one.
func columnOutside(e Expression, outside func(Name) bool) (Expression, bool) {
	switch e.Kind {
	case ExprColumn, ExprExcluded:
		return e, !outside(e.Column)
	case ExprAggregate:
		return Expression{}, false
	}
	for _, o := range e.Operands {
		if c, ok := columnOutside(o, outside); ok {
			return c, true
		}
	}
	return Expression{}, false
}

// firstAggregateOffset reports the byte offset of the first [ExprAggregate] in e, or (0, false) if
// e has none.
func firstAggregateOffset(e Expression) (int, bool) {
	if e.Kind == ExprAggregate {
		return e.Span.Start, true
	}
	for _, o := range e.Operands {
		if off, ok := firstAggregateOffset(o); ok {
			return off, true
		}
	}
	return 0, false
}

// duplicateRandomAggregate records every outermost aggregate in e whose argument calls randomblob
// in seen, returning the byte offset of the first one that matches an earlier entry and true.
func (r *recognizer) duplicateRandomAggregate(e Expression, seen *[]Expression) (int, bool) {
	if e.Kind == ExprAggregate {
		if !e.Random() {
			return 0, false
		}
		for _, prev := range *seen {
			if prev.Equal(r.writtenAs(e, prev, false)) {
				return e.Span.Start, true
			}
		}
		*seen = append(*seen, e)
		return 0, false
	}
	for _, o := range e.Operands {
		if off, ok := r.duplicateRandomAggregate(o, seen); ok {
			return off, true
		}
	}
	return 0, false
}

// result column rc of a select list: * without the name of a table; the bare name of a column, or
// one in double quotes; or a value: a literal or a parameter, as [recognizer.term] reads it, or an
// expression, as [recognizer.expression] reads it at the place that takes every expression, which
// is deeper than SQLite's limit on its own, as a value of SET is. A column and a value may have an
// alias: AS and a bare name, or one in double quotes, that is not empty. SQLite takes an alias without
// AS, and one in single quotes, brackets, or backticks, which the pass supports nowhere. It gives the
// result column and its height as SQLite counts it: 1 for *, 2 for the * of a table, and that of its value,
// where a column with the name of its table is higher than one without.
func (r *recognizer) result(core *ast.SimpleSelect, exists bool, rc *ast.ResultColumn) (ResultColumn, int) {
	if r.at() != rc.Bounds().Start {
		// A token before the result column, such as DISTINCT, is next.
		r.unexpected()
	}
	if rc.Star.Present() {
		var table Name
		if rc.Table.Present() {
			if r.inReturning {
				// SQLite gives `RETURNING may not use "TABLE.*" wildcards`.
				r.reject("* of a table in RETURNING; write *")
			}
			if !r.qualified || r.inner.Present() {
				if r.existsList != nil && !slices.Contains(tableNames(r.existsList), asciiLower(dequote(rc.Table))) {
					// SQLite gives `no such table`.
					r.reject("* of a table")
				}
				r.reject("* of a table" + r.instead(r.existsList))
			}
			table = r.name(rc.Table)
			r.take(rc.Dot)
			r.hasQualifier = true
		}
		r.accept(rc)
		r.take(rc.Star)
		if rc.Table.Present() {
			return ResultColumn{Star: true, StarTable: table}, 2
		}
		return ResultColumn{Star: true, StarTable: table}, 1
	}
	var res ResultColumn
	height := 1
	start := r.at()
	if ref, ok := rc.Expr.(*ast.ColumnRef); ok {
		switch {
		case isTrueOrFalse(ref):
			// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
			r.reject("TRUE or FALSE")
		}
		r.accept(rc)
		r.accept(ref)
		res.Column = r.reference(ref)
		height = referenceHeight(ref)
	} else {
		inResult := r.inResult
		r.inResult = true
		r.accept(rc)
		switch rc.Expr.(type) {
		case *ast.Exists, *ast.InSelect, *ast.InTable:
			if r.inReturning {
				r.reject(subqueryInReturning)
			}
		}
		if sq, ok := rc.Expr.(*ast.Subquery); ok && !r.inReturning && !r.inner.Present() {
			const deep = "expression deeper than SQLite's limit"
			var t Term
			t, height = r.subquery(sq, deep)
			if height+r.heights[t.Subquery-1] > maxDepth {
				// SQLite counts both together when it resolves the names, as for EXISTS.
				panic(stop{&NotSupportedError{What: deep, Offset: t.Span.Start}})
			}
			res.Value = Term{Expression: Expression{Kind: ExprSubquery, Subquery: t.Subquery, Span: t.Span}, Span: t.Span}
		} else if c, ok := rc.Expr.(*ast.FuncCall); ok && callsWindow(c) {
			res.Value = Term{Expression: r.window(core, exists, c), Span: spanOf(rc.Expr)}
		} else if x, h, ok := r.conditionValue(rc.Expr); ok {
			res.Value, height = Term{Expression: x, Span: spanOf(rc.Expr)}, h
		} else if plainValue(rc.Expr) {
			// SQLite reads a sign as an operator of its own, one deeper than its literal.
			if _, ok := rc.Expr.(*ast.Unary); ok {
				height = 2
			}
			res.Value = r.term(rc.Expr)
		} else {
			var x Expression
			x, height = r.expression(rc.Expr, "expression deeper than SQLite's limit", anywhere)
			res.Value = Term{Expression: x, Span: spanOf(rc.Expr)}
		}
		r.inResult = inResult
		if !rc.Alias.Present() {
			// SQLite names the value by the text from its first token up to the next token after
			// it, without the spaces at its end. The last value of a select without FROM and without
			// a semicolon has no token after it, and its name runs to the end of the text, which then
			// holds nothing but spaces and comments after it.
			end := r.at()
			if r.next == len(r.tokens) {
				end = len(r.src)
			}
			res.Text = strings.TrimRight(r.src[start:end], " \t\n\v\f\r")
		}
	}
	if rc.Alias.Present() {
		if !rc.As.Present() && r.isNext(rc.Alias) {
			if r.inReturning {
				r.reject("alias without AS in RETURNING; write AS before it")
			}
			r.reject("alias without AS")
		}
		if r.inner.Present() && !r.scalarAggregate {
			// The select list of the subquery of EXISTS: SQLite takes the alias for its result column in
			// the WHERE and the ORDER BY of the subquery, as a name of its own there.
			r.reject("alias in a subquery")
		}
		r.take(rc.As)
		res.Alias = r.name(rc.Alias)
	}
	return res, height
}

// conditionValue e of a result column, and true, if e is a condition, which gives a value there: a
// comparison of two operands, as [recognizer.comparisonOperand] reads them, by one of the operators of
// [comparisons]; an operand IS NULL or IS NOT NULL; an operand IN or NOT IN a list of operands, as
// [recognizer.inList] reads it; an operand LIKE or NOT LIKE a pattern, as [recognizer.like] reads it; or EXISTS and a subquery, as [recognizer.existsSubquery] reads it. A condition as an operand of another is not supported, as
// [recognizer.expression] says, nor are AND, OR, and NOT between conditions. It gives the condition
// and its height as SQLite counts it. When SQLite resolves the names of EXISTS, once it has found the
// tables, it counts its height and that of its select together, and refuses more than [maxDepth]
// with `Expression tree is too large (maximum depth 1000)`, which the pass refuses at EXISTS. For
// any other e, it gives false and takes nothing.
func (r *recognizer) conditionValue(e ast.Expr) (Expression, int, bool) {
	const deep = "expression deeper than SQLite's limit"
	switch x := e.(type) {
	case *ast.Exists:
		k, span, height := r.existsSubquery(x, deep)
		if height+r.heights[k-1] > maxDepth {
			panic(stop{&NotSupportedError{What: deep, Offset: span.Start}})
		}
		return Expression{Kind: ExprExists, Subquery: k, Span: span}, height, true
	case *ast.Is:
		r.accept(x)
		var operand Expression
		var height int
		if b := jsonValue(x.X); b != nil {
			operand, height = r.json(b, deep)
		} else {
			r.needlessAroundJSON(x.X)
			operand, height = r.comparisonOperand(x.X)
		}
		if height+1 > maxDepth {
			r.reject(deep)
		}
		op := OpIsNull
		r.take(x.Is)
		if x.Not.Present() {
			r.take(x.Not)
			op = OpIsNotNull
		}
		if x.Distinct.Present() {
			r.reject("IS DISTINCT FROM")
		}
		if !isNull(x.Y) {
			switch x.Y.(type) {
			case *ast.Literal, *ast.Variable, *ast.ColumnRef, *ast.Unary, *ast.Subquery:
				r.reject("IS with a value other than NULL")
			}
			r.unexpected()
		}
		r.take(x.Y.(*ast.Literal).Value)
		return Expression{Kind: ExprIsNull, Operator: op, Operands: []Expression{operand}, Span: spanOf(e)}, height + 1, true
	case *ast.Binary:
		op := comparisons[x.Op.Kind]
		if op == 0 {
			return Expression{}, 0, false
		}
		r.accept(x)
		r.jsonCompared(op, []ast.Expr{x.X, x.Y})
		left, hl := r.comparisonOperand(x.X)
		if hl+1 > maxDepth {
			r.reject(deep)
		}
		r.take(x.Op)
		right, hr := r.comparisonOperand(x.Y)
		if hr+1 > maxDepth {
			r.reject(deep)
		}
		return Expression{Kind: ExprCompare, Operator: op, Operands: []Expression{left, right}, Span: spanOf(e)}, max(hl, hr) + 1, true
	case *ast.InList:
		r.accept(x)
		r.jsonCompared(0, append([]ast.Expr{x.X}, x.List...))
		left, hl := r.comparisonOperand(x.X)
		op, list, heights := r.inList(x, func(e ast.Expr) (Term, int) {
			ex, height := r.comparisonOperand(e)
			return Term{Expression: ex, Span: spanOf(e)}, height
		})
		operands := append(make([]Expression, 0, 1+len(list)), left)
		for _, t := range list {
			operands = append(operands, t.Expression)
		}
		height := inHeight(op, hl, list, heights)
		if height > maxDepth {
			r.reject(deep)
		}
		return Expression{Kind: ExprIn, Operator: op, Operands: operands, Span: spanOf(e)}, height, true
	case *ast.Like:
		var operands []Expression
		op, _, height := r.like(x, func(e ast.Expr) int {
			ex, height := r.comparisonOperand(e)
			operands = append(operands, ex)
			return height
		}, func(e ast.Expr) (Term, int) {
			ex, height := r.comparisonOperand(e)
			operands = append(operands, ex)
			return Term{}, height
		})
		if height > maxDepth {
			r.reject(deep)
		}
		return Expression{Kind: ExprLike, Operator: op, Operands: operands, Span: spanOf(e)}, height, true
	case *ast.InSelect:
		r.checkInSelect(x)
		r.accept(x)
		r.jsonCompared(0, []ast.Expr{x.X, nil})
		left, hl := r.comparisonOperand(x.X)
		op, value, height := r.inSelect(x, hl, deep)
		return Expression{Kind: ExprIn, Operator: op, Operands: []Expression{left}, Subquery: value.Subquery, Span: spanOf(e)}, height, true
	case *ast.InTable:
		r.inTable(x)
	}
	return Expression{}, 0, false
}

// comparisonOperand e of a comparison or a test for NULL of a result column: an expression, as
// [recognizer.expression] reads it at the place that takes every expression, a literal NULL among
// them, and its height. A scalar subquery there is not supported, nor is a condition.
func (r *recognizer) comparisonOperand(e ast.Expr) (Expression, int) {
	return r.expression(e, "expression deeper than SQLite's limit", anywhere)
}

// drop: DROP TABLE table, or DROP INDEX index, each with an optional IF EXISTS.
func (r *recognizer) drop(c *ast.Drop) Statement {
	r.accept(c)
	r.take(c.Drop)
	switch c.Object.Kind {
	case token.Table:
		r.take(c.Object)
		ifExists := r.ifExists(c.IfExists)
		return &DropTable{IfExists: ifExists, Table: r.tableName(c.Name)}
	case token.Index:
		r.take(c.Object)
		ifExists := r.ifExists(c.IfExists)
		// SQLite finds an index that it made itself by its name, sqlite_autoindex_ and more, and gives
		// an error for it, so the name of a DROP INDEX may start with sqlite_.
		if r.isNext(c.Name.Name) && strings.HasPrefix(asciiLower(dequote(c.Name.Name)), "sqlite_") {
			return &DropIndex{IfExists: ifExists, Index: r.name(c.Name.Name)}
		}
		return &DropIndex{IfExists: ifExists, Index: r.indexName(c.Name)}
	}
	r.reject("DROP " + strings.ToUpper(c.Object.Text))
	return nil
}

// alterTable: ALTER TABLE name and one of four actions: ADD, an optional COLUMN, and a column, as CREATE
// TABLE declares one; DROP, an optional COLUMN, and the name of a column; RENAME, an optional COLUMN, a
// column, TO, and its new name; or RENAME TO and the new name of the table, which CREATE TABLE must take.
// Every other action is not supported, by its own name and with what to write in its place, at the
// first token of the statement.
//
// PRIMARY KEY and a default that is not constant are part of the form of ADD, since SQLite gives them an
// error of its own once it has found the table: see [AddColumn.ColumnError].
func (r *recognizer) alterTable(c *ast.AlterTable) Statement {
	// The rows are in a second table while the table is dropped.
	const rebuild = "; in one transaction, create a second table like it but without its foreign keys, copy the rows there with INSERT INTO ... SELECT, drop the table, create it "
	// A table that another references cannot be dropped.
	const children = ", and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way"
	switch a := c.Action.(type) {
	case *ast.AlterColumnNotNull:
		if a.Set.Present() {
			r.reject("ALTER TABLE ALTER COLUMN SET NOT NULL" + rebuild + "with NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again" + children)
		}
		r.reject("ALTER TABLE ALTER COLUMN DROP NOT NULL" + rebuild + "without NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again" + children)
	case *ast.AddCheck:
		r.reject("ALTER TABLE ADD CHECK; check the values in the application, those of the rows that the table has and those of each later write")
	case *ast.DropConstraint:
		r.reject("ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name")
	}
	r.accept(c)
	r.take(c.Alter)
	r.take(c.Table)
	name := r.tableName(c.Name)
	switch a := c.Action.(type) {
	case *ast.DropColumn:
		r.accept(a)
		r.take(a.Drop)
		if a.Column.Present() {
			r.take(a.Column)
		}
		return &DropColumn{Table: name, Column: r.name(a.Name)}
	case *ast.RenameColumn:
		r.accept(a)
		r.take(a.Rename)
		if a.Column.Present() {
			r.take(a.Column)
		}
		s := &RenameColumn{Table: name, Column: r.name(a.Old)}
		r.take(a.To)
		if slices.Contains([]string{"current_date", "current_time", "current_timestamp", "cast", "raise"}, asciiLower(a.New.Text)) {
			// Where an expression can stand, these are a value or the start of one. SQLite writes a name
			// without quotes into the statements that it keeps for the table and its indexes, and refuses it
			// where one names the column in a key: `error in index i after rename`.
			r.reject("new name of a column that is a keyword; write it in double quotes")
		}
		s.New = r.name(a.New)
		return s
	case *ast.RenameTable:
		r.accept(a)
		r.take(a.Rename)
		r.take(a.To)
		return &RenameTable{Table: name, New: r.tableName(ast.QualifiedName{Name: a.Name})}
	}
	return r.addColumn(c.Action.(*ast.AddColumn), name)
}

// addColumn a to the table with the name, as [recognizer.alterTable] says.
func (r *recognizer) addColumn(a *ast.AddColumn, name Name) *AddColumn {
	s := &AddColumn{Table: name}
	r.accept(a)
	r.take(a.Add)
	if a.Column.Present() {
		r.take(a.Column)
	}
	r.inAdd = true
	// The table is one for the foreign keys of the column. A UNIQUE, which could go to it too, is refused.
	table := &CreateTable{}
	s.Column = r.column(a.Def, false, table)
	r.inAdd = false
	table.Columns = []Column{s.Column}
	r.foreignKeyActions(table)
	s.ForeignKeys = table.ForeignKeys
	end := len(r.src)
	if r.tree.Semi.Present() {
		end = r.tree.Semi.Offset
	}
	from := s.Column.Name.Offset
	s.SQL = strings.TrimRight(r.src[from:end], "; \t\n\v\f\r")
	if offset, ok := openComment(r.src, from, from+len(s.SQL)); ok {
		panic(stop{&NotSupportedError{What: "comment at the end of ALTER TABLE ADD COLUMN; put it after a semicolon", Offset: offset}})
	}
	return s
}

// openComment reports whether the text of an added column, [AddColumn.SQL], which src holds from one
// offset to another, ends in a comment that is open without what follows it, and gives the offset of
// the comment. SQLite writes the text into the statement that it keeps for the table, with the rest of
// that statement after it on the same line, which such a comment swallows: SQLite then gives
// `error in table t after add column: incomplete input`, and adds nothing.
func openComment(src string, from, end int) (int, bool) {
	last, comment := from, false
	for pos := from; pos < end; {
		kind, n := token.Next(src[pos:])
		if n == 0 {
			break
		}
		last, comment = pos, kind == token.Comment
		pos += n
	}
	if !comment {
		return 0, false
	}
	text := src[last:end]
	closed := strings.HasPrefix(text, "/*") && len(text) >= len("/**/") && strings.HasSuffix(text, "*/")
	return last, !closed
}

// createIndex: CREATE INDEX or CREATE UNIQUE INDEX, an optional IF NOT EXISTS, index ON table and, in parentheses, one or
// more columns of the index, separated by commas.
func (r *recognizer) createIndex(c *ast.CreateIndex) *CreateIndex {
	r.accept(c)
	r.take(c.Create)
	unique := c.Unique.Present()
	if unique {
		r.take(c.Unique)
	}
	r.take(c.Index)
	ifNotExists := r.ifExists(c.IfNotExists)
	if ifNotExists {
		r.notIf(c.Name)
	}
	s := &CreateIndex{Unique: unique, IfNotExists: ifNotExists, Index: r.indexName(c.Name)}
	r.take(c.On)
	// The grammar takes one name after ON, without a schema.
	s.Table = r.tableName(ast.QualifiedName{Name: c.Table})
	r.take(c.LParen)
	seen := map[string]bool{}
	for i, o := range c.Columns {
		if i > 0 {
			r.take(c.Commas[i-1])
		}
		if i == maxColumns {
			// SQLite gives `too many columns in index` once it has found the table, before it looks for
			// the columns.
			r.reject("index beyond SQLite's limit")
		}
		column := r.indexColumn(o, seen, unique)
		seen[column.Name.Fold()] = true
		s.Columns = append(s.Columns, column)
	}
	r.take(c.RParen)
	if c.Where != nil && r.isNext(c.Where.Where) {
		if unique {
			r.reject("partial UNIQUE INDEX; add a column that has the value where the WHERE holds and NULL elsewhere, and make the unique index on it, since NULLs are never equal")
		}
		r.reject("partial index")
	}
	// SQLite keeps the text up to the semicolon, or to the end of the text, and without a semicolon
	// token still drops one final ';' byte, which turns a trailing comment /*; into an unclosed /*
	// that SQLite cannot parse back when it reloads the schema.
	end := len(r.src)
	if r.tree.Semi.Present() {
		end = r.tree.Semi.Offset
	} else if r.src[end-1] == ';' {
		end--
		if offset, ok := trailingUnclosedComment(r.src, c.RParen.End(), end); ok {
			panic(stop{&NotSupportedError{What: "comment /*; at the end of CREATE INDEX", Offset: offset}})
		}
	}
	s.SQL = "CREATE INDEX " + r.src[s.Index.Offset:end]
	if unique {
		s.SQL = "CREATE UNIQUE INDEX " + r.src[s.Index.Offset:end]
	}
	return s
}

// trailingUnclosedComment reports whether dropping the final ';' byte of src at end leaves the last
// token after from no longer a comment: when the last token was the three-byte comment /*;, dropping
// ';' leaves /*, which SQLite tokenizes as / and *. When it does, it returns the start offset of
// that comment and true.
func trailingUnclosedComment(src string, from, end int) (int, bool) {
	last := from
	for pos := from; pos < len(src); {
		_, n := token.Next(src[pos:])
		if n == 0 {
			break
		}
		last = pos
		pos += n
	}
	kind, n := token.Next(src[last:end])
	if kind != token.Comment || n != end-last {
		return last, true
	}
	return 0, false
}

// indexColumn o of a CREATE INDEX, after the columns of seen, by their folds: the bare name of a
// column, or one in double quotes, that seen does not have, and ASC, DESC, or neither. SQLite reads
// a string in single quotes there as a name too, and parentheses around a name as the name; the pass
// supports neither. Anything else is an expression, or a name with a COLLATE or with the name of its
// table, which SQLite refuses. unique reports whether the index is unique.
func (r *recognizer) indexColumn(o *ast.OrderingTerm, seen map[string]bool, unique bool) IndexColumn {
	expression, collate := "index on an expression", "COLLATE"
	if unique {
		expression = "UNIQUE INDEX on an expression; store the value of the expression in a column of its own, and make the unique index on that"
		collate = "COLLATE in a UNIQUE INDEX; leave it out, and for one that ignores case store lower(?) in a column of its own, and make the unique index on that"
	}
	r.accept(o)
	switch x := o.X.(type) {
	case *ast.ColumnRef:
		switch {
		case x.Table.Present():
			// SQLite gives `the "." operator prohibited in index expressions`.
			r.reject("column with the name of a table")
		case isTrueOrFalse(x):
			// SQLite reads a bare TRUE or FALSE as 1 or 0 where the table has no column of that name.
			r.reject("TRUE or FALSE")
		case r.isNext(x.Column) && quotingName(x.Column) == "" && seen[asciiLower(dequote(x.Column))]:
			// SQLite makes an index of the column twice.
			r.reject("column named twice")
		}
		r.accept(x)
	case *ast.Literal:
		if x.Value.Kind == token.String {
			r.reject("single-quoted name")
		}
		r.reject(expression)
	case *ast.Collate:
		r.reject(collate)
	case *ast.Paren:
		if _, ok := withoutParentheses(x).(*ast.ColumnRef); ok {
			r.rejectParentheses(x)
		}
		r.reject("index on an expression")
	default:
		r.reject(expression)
	}
	c := IndexColumn{Name: r.name(o.X.(*ast.ColumnRef).Column)}
	if o.Order.Present() {
		r.take(o.Order)
		c.Descending = o.Order.Kind == token.Desc
	}
	return c
}

// ifExists takes IF NOT EXISTS or IF EXISTS, i, if the statement has it, and reports whether it has.
// The parser gives i only in the place of the clause, and only whole: IF and EXISTS, with NOT for
// IF NOT EXISTS, and without it for IF EXISTS.
func (r *recognizer) ifExists(i ast.IfNotExists) bool {
	if !i.If.Present() {
		return false
	}
	r.take(i.If)
	if i.Not.Present() {
		r.take(i.Not)
	}
	r.take(i.Exists)
	return true
}

// notIf rejects the name of a table or an index after IF NOT EXISTS, q, if it is the bare word IF,
// in any case of its letters. SQLite keeps the text of the statement from the name on in
// sqlite_schema, as CREATE TABLE IF ... or CREATE INDEX IF ..., which it cannot parse again: it
// gives `malformed database schema (if) - near "(": syntax error`, or near "on" for an index, and
// creates nothing. Without the clause, IF there starts the clause, so the name is a syntax error.
func (r *recognizer) notIf(q ast.QualifiedName) {
	if r.isNext(q.Name) && isWord(q.Name, "if") {
		r.reject("bare name IF after IF NOT EXISTS")
	}
}

// indexName: the name of an index, which must not be reserved, without a schema.
func (r *recognizer) indexName(q ast.QualifiedName) Name {
	if r.isNext(q.Name) && reservedPrefix(dequote(q.Name)) {
		// SQLite gives `object name reserved for internal use` for sqlite_ in CREATE INDEX, once it has
		// found the table.
		r.reject("reserved index name")
	}
	return r.name(q.Name)
}

// tableName: the name of a table, which must not be reserved, without a schema.
func (r *recognizer) tableName(q ast.QualifiedName) Name {
	if r.isNext(q.Name) {
		// A name in brackets, backticks, or single quotes keeps its quotes in its value, so it is not
		// reserved, and name rejects it.
		if what := reservedName(dequote(q.Name)); what != "" {
			r.reject(what)
		}
	}
	return r.name(q.Name)
}

// name: a bare name, or one in double quotes, that is not empty. SQLite takes `""` for a name, and
// s4ql holds no table or column without a name.
func (r *recognizer) name(t ast.Token) Name {
	if what := quotingName(t); what != "" && r.isNext(t) {
		r.reject(what)
	}
	value := dequote(t)
	if value == "" && r.isNext(t) {
		r.reject("empty name")
	}
	r.take(t)
	return Name{Raw: t.Text, Value: value, Offset: t.Offset}
}

// quotingName gives why the quoting of the name t is not supported, or "" if it is: a single-quoted
// string, brackets, and backticks are not.
func quotingName(t ast.Token) string {
	switch {
	case t.Kind == token.String:
		return "single-quoted name"
	case t.Text[0] == '[':
		return "name in brackets"
	case t.Text[0] == '`':
		return "name in backticks"
	}
	return ""
}

// dequote the name t: the text of a bare name, and that of a name in double quotes without the quotes
// and with "" for each quote inside. Only a name of kind ID starts with a double quote.
func dequote(t ast.Token) string {
	if t.Text[0] == '"' {
		return strings.ReplaceAll(t.Text[1:len(t.Text)-1], `""`, `"`)
	}
	return t.Text
}
