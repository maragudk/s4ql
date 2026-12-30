package stmttest

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// TableColumn of a table as SQLite has it: its name as the table stores it, its declared type, such
// as INT, whether it is the primary key, whether it takes NULL, which the primary key never does,
// and its default, the text of the literal of its DEFAULT as SQLite keeps it, which
// pragma_table_info gives as dflt_value, or "" if it has none.
type TableColumn struct {
	Name       string
	Type       string
	PrimaryKey bool
	Nullable   bool
	Default    string
	// Place of the column in a primary key of several columns, from 1, and 0 or 1 for the column of a
	// key of one column.
	Place int
	// Unnamed is whether the text of the statement that is judged has no name that is that of the column, as [Unnamed]
	// says, so that a scan can do without the column.
	Unnamed bool
}

// KeyOf the table of the columns: the positions of the columns of its primary key, in the order of the key.
func KeyOf(columns []TableColumn) []int {
	var key []int
	for i, c := range columns {
		if c.PrimaryKey {
			key = append(key, i)
		}
	}
	slices.SortStableFunc(key, func(a, b int) int { return columns[a].Place - columns[b].Place })
	return key
}

// KeyNames of the primary key of the table of the columns, in the order of the key.
func KeyNames(columns []TableColumn) []string {
	var names []string
	for _, i := range KeyOf(columns) {
		names = append(names, columns[i].Name)
	}
	return names
}

// quotedList of the names, for the text of a statement.
func quotedList(names []string) string {
	var list []string
	for _, name := range names {
		list = append(list, Quote(name))
	}
	return strings.Join(list, ", ")
}

// Positions of the values of the insert in the table of the columns, in the order of the values:
// the position of the column of each value, by its name in the list of the insert, folded as SQLite
// compares names, or in the order of the table without a list. It is nil, and false, if a name of
// the list is no column of the table, or if the number of values is not that of the list, or of the
// columns without a list, which SQLite refuses when it prepares the insert, as it does rows of
// different numbers of values. The values are those of each row.
func Positions(columns []TableColumn, insert *stmt.Insert) ([]int, bool) {
	want := len(insert.Columns)
	if insert.Columns == nil {
		want = len(columns)
	}
	if len(insert.Values) != want || insert.RowsError() != nil {
		return nil, false
	}
	var positions []int
	for i := range insert.Values {
		if insert.Columns == nil {
			positions = append(positions, i)
			continue
		}
		position := ColumnOf(columns, insert.Columns[i])
		if position < 0 {
			return nil, false
		}
		positions = append(positions, position)
	}
	return positions, true
}

// ColumnOf the name in the table of the columns, folded as SQLite compares names: its position, or
// -1 if the table has no column of the name. It does not look at a table that the name is written with:
// SQLite does not prepare a statement of one table that writes another table there.
func ColumnOf(columns []TableColumn, name stmt.Name) int {
	name.Qualifier = ""
	for position, c := range columns {
		if (stmt.Name{Value: c.Name}).Fold() == name.Fold() {
			return position
		}
	}
	return -1
}

// TypeRule of the insert into the table of the name, as the table stores it, and of the columns, in
// the order of the table, with the arguments args, each an int64, a float64, a string, a []byte, or
// nil for NULL, as SQLite binds them: s4ql's "not supported" for the first column, in the order of
// the table, whose value, a literal or an argument, is of another type than the column, where SQLite
// would convert the value or give an error of its own. NULL has no type, so it is of no other type
// than any column. The rule is "" where every value has the type of its column, and where SQLite
// gives its own error first: for a name of the list that the table does not have, for another number
// of values, and for NULL, given or for a column that the list leaves out and whose default is NULL
// or none, in a column that does not take it, which gets SQLite's `NOT NULL constraint failed`
// before SQLite looks at a type. A column that the list leaves out gets its default, which is of the
// type of its column.
//
// Of an insert of several rows, the rule is that of the first row that has a value of another type,
// also where a row gives NULL to a column that does not take it, since every refusal comes before a
// row is written. Of an insert with an expression in VALUES, which computes, it is so for one row too, and
// the first refusal of an operand of an expression, in the order of the text, comes before the types.
func TypeRule(table string, columns []TableColumn, insert *stmt.Insert, args []any) string {
	return typeRule(table, columns, insert, args, true)
}

// ComputedTypeRule is [TypeRule] for an insert that computes the default of a column that its list
// leaves out, a default that is an expression: the refusal comes also where the row gives NULL to a
// column that does not take it, since every refusal comes before anything is computed, and the
// default is computed before SQLite's `NOT NULL constraint failed`.
func ComputedTypeRule(table string, columns []TableColumn, insert *stmt.Insert, args []any) string {
	return typeRule(table, columns, insert, args, false)
}

// DefaultExpression of a column of the declared type typ whose default SQLite keeps as the text
// dflt, which is what the parentheses of a DEFAULT hold, with its comments: the expression that the
// statement pass reads from it, and true; or false for no default, for one that is a literal, and for
// a text that the pass does not take as the default of a column of the type.
func DefaultExpression(typ, dflt string) (stmt.Expression, bool) {
	if dflt == "" {
		return stmt.Expression{}, false
	}
	// The line ends before the closing parenthesis, since the text may end in a comment.
	s, err := stmt.Check("create table t (k int primary key, v " + typ + " default (" + dflt + "\n)) strict, without rowid")
	if err != nil {
		return stmt.Expression{}, false
	}
	e := s.(*stmt.CreateTable).Columns[1].Default.Expression
	return e, e.Present()
}

// DefaultFailure of the insert into the table of the columns, in the order of the table, by s4ql's
// rule of an insert that computes a default, under the length limit of limit bytes, or none where it
// is 0. computes reports whether the insert leaves out a column whose default is an expression, as
// [DefaultExpression] reads it. Such an insert computes each such default in the order of the table,
// after its refusals, which [ComputedTypeRule] gives, and before the NOT NULL of its row; f is the
// first failure, as [ExpressionFailure] finds it from SQLite's results of the operands, through query,
// in the default of the column of the name column, or nil where none fails. A default with strftime
// is judged at the instant of SQLite's statement of the query, which must be that of the insert and
// inside the range of the date and time functions, since the walk does not model the error of a time
// outside it. It is false and nil for an insert that SQLite does not prepare for its names or its
// number of values.
func DefaultFailure(columns []TableColumn, insert *stmt.Insert, limit int, query func(src string, args []any) ([]string, error)) (computes bool, column string, f *Failure, err error) {
	positions, ok := Positions(columns, insert)
	if !ok {
		return false, "", nil, nil
	}
	for position, c := range columns {
		e, ok := DefaultExpression(c.Type, c.Default)
		if !ok || slices.Contains(positions, position) {
			continue
		}
		computes = true
		if f, err = ExpressionFailure(e, nil, limit, query); f != nil || err != nil {
			return true, c.Name, f, err
		}
	}
	return computes, "", nil, nil
}

// DefaultMessage of s4ql's evaluation error of the failure f of the default of the column of the
// table, each by its name as the table stores it, such as "s4ql: integer overflow in + in the DEFAULT
// of the column t.v": it names the kind, the operator or the function, and the column, and no offset,
// since the expression is in no text of the statement that fails.
func DefaultMessage(table, column string, f Failure) string {
	e := &expr.Error{Kind: f.Kind, Op: f.Op, Function: f.Function}
	return fmt.Sprintf("%v in the DEFAULT of the column %v.%v", strings.TrimSuffix(e.Error(), " (at offset 0)"), table, column)
}

// JustifyDefault the evaluation error of the failure f of the default of the column c, which SQLite
// keeps as the text c.Default, and from which the statement pass reads the expression e, as
// [DefaultExpression] reads it and [DefaultFailure] finds f from SQLite's results of the operators
// of e: what is wrong with it, or "". It ties the failure to SQLite's own reading of the text, in
// one query, which SQLite may refuse with the error:
//
//   - SQLite reads the text as the pass reads it: its value of the text and its value of e, as
//     [ExpressionText] writes it, are the same, of the same type.
//   - SQLite's value of the text is one that s4ql refuses, by the rule of SQLite's answer or an
//     error. A division by zero is NULL, which every later operator keeps. Of a column of integers
//     an overflow is a real or NULL, since an integer result that leaves 64 bits becomes a real in
//     SQLite, and no later operator of integers makes it an integer again. Of a column of reals an
//     overflow or a real result that is not finite may be any real or NULL, since a later operator
//     can make the real of the quirk finite again, as `1 / (1e308 * 10.0)` is 0.0, so the quirk of
//     the operator of f, which SQLite showed on e, justifies it. The arithmetic of a default of text
//     or a blob is in the length of a randomblob, and randomblob turns the quirk of its length into
//     a blob of one byte, for NULL or a length below 1, or of the integer part of a real, so the
//     quirk of the operator of f, which SQLite showed on e, justifies any value of such a default,
//     and, for an overflow, SQLite's `string or blob too big` in place of the query, where the real
//     of the overflow is too long a length; a default of text or a blob without randomblob has no
//     evaluation error of its operators. A default with a CASE or a function that gives one of its
//     arguments can have such an operator in a condition, and one with a function of
//     [stmt.Function.Computes] in an argument, which can turn a quirk into any value, as typeof does, so
//     any value of it is justified in the same way.
//
// Two readings that SQLite computes to NULL are the same value, so a misreading that only changes
// which error comes first, where both give NULL, is not found here.
//
// query is that of [FirstFailure].
func JustifyDefault(c TableColumn, e stmt.Expression, f Failure, query func(src string, args []any) ([]string, error)) (string, error) {
	text, args := ExpressionText(e, nil)
	// The text of the default may end in a line comment, so its line ends before the parenthesis.
	rows, err := query("select case when not (typeof(a) = typeof(b) and a is b) then 0 when a is null then 1 when typeof(a) = 'real' then 2 else 3 end"+
		" from (select ("+c.Default+"\n) as a, ("+text+") as b)", args)
	class := ColumnClass(c.Type)
	random := (class == "text" || class == "blob") && e.Random()
	if err != nil && random && strings.Contains(err.Error(), "string or blob too big") && f.Kind == expr.ErrOverflow {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("the rows %q of the value of a default", rows)
	}
	switch rows[0] {
	case "0":
		return fmt.Sprintf("SQLite reads the default (%v) of the column %v otherwise than the statement pass, as %v", c.Default, c.Name, text), nil
	case "1":
		if class == "integer" || class == "real" {
			return "", nil
		}
	case "2":
		if (class == "integer" || class == "real") && f.Kind != expr.ErrDivisionByZero {
			return "", nil
		}
	}
	// A default that chooses can compare the result of the operator, and one with a function or a CAST can
	// convert it, and then give any value.
	if random || typedBySets(e) {
		return "", nil
	}
	what := map[string]string{"1": "NULL", "2": "a real", "3": "a value that is neither NULL nor a real"}[rows[0]]
	return fmt.Sprintf("SQLite computes the default (%v) of the column %v of type %v to %v, which s4ql does not refuse with %v", c.Default, c.Name, c.Type, what, f.Kind), nil
}

// IsDefaultMessage reports whether message is that of s4ql's evaluation error of the default of some
// column, as [DefaultMessage] writes it, of one of [EvaluationKinds] or of a time outside the range of
// strftime.
func IsDefaultMessage(message string) bool {
	_, column, ok := strings.Cut(message, " in the DEFAULT of the column ")
	kinds := append(slices.Clone(EvaluationKinds), expr.ErrTimeRange)
	return ok && column != "" && slices.ContainsFunc(kinds, func(kind error) bool { return strings.HasPrefix(message, kind.Error()+" in ") })
}

// typeRule is [TypeRule], which gives "" for NULL in a column that does not take it only if
// notNullFirst.
func typeRule(table string, columns []TableColumn, insert *stmt.Insert, args []any, notNullFirst bool) string {
	positions, ok := Positions(columns, insert)
	if !ok || len(args) != insert.Parameters() {
		return ""
	}
	values := valuesOf(columns, positions)
	if HasValueExpressions(insert) {
		notNullFirst = false
		for _, row := range insert.Rows() {
			for _, v := range row {
				if v.Expression.Present() {
					if _, refused := expressionClass(v.Expression, nil, args); len(refused) > 0 {
						return refused[0]
					}
				}
			}
		}
	}
	for position, i := range values {
		if c := columns[position]; notNullFirst && insert.More == nil && !takesNull(c) && (i < 0 && defaultIsNull(c) || i >= 0 && isNull(insert.Values[i], args)) {
			return ""
		}
	}
	for _, row := range insert.Rows() {
		for position, i := range values {
			if i < 0 {
				continue
			}
			if e := row[i].Expression; e.Present() {
				class, _ := expressionClass(e, nil, args)
				if c := columns[position]; !meets(class, ColumnClass(c.Type)) || arithmeticOf(e, class) && !numeric(ColumnClass(c.Type)) {
					return fmt.Sprintf("s4ql: not supported: an expression of type %v for %v", class, columnNamed(table, c))
				}
				continue
			}
			kind, what := ValueKind(row[i], args)
			if c := columns[position]; kind != "null" && columnHolds[c.Type] != kind {
				return fmt.Sprintf("s4ql: not supported: %v for the column %v.%v of type %v", what, table, c.Name, c.Type)
			}
		}
	}
	return ""
}

// NameStatus is the result of resolving names in [MissingName] and [MissingColumn].
type NameStatus int

const (
	// NameOK reports that every column exists and no misused aggregate stopped resolution.
	NameOK NameStatus = iota
	// NameMissing reports that a column was not found and SQLite reports `no such column`.
	NameMissing
	// NameMisuse reports that a misused aggregate stopped name resolution before any later name.
	NameMisuse
)

// pendingName tracks a pending error in [walkNames] and [MissingColumn]: either a missing column
// (missing != nil) or a misused aggregate (misuse == true, which is not a missing column).
type pendingName struct {
	missing *stmt.Name
	misuse  bool
}

func (p pendingName) set() bool {
	return p.missing != nil || p.misuse
}

// MissingName of the expression e of a table of the columns, as a walk of its own, such as the value
// of an assignment of SET: the name that SQLite's `no such column` names and [NameMissing], or
// [NameMisuse] if a misused aggregate ends the walk first, or [NameOK] if the table has every column
// of e without aggregate misuse. SQLite walks it as [MissingColumn] walks a side of a comparison,
// and a missing column inside a call or a test for NULL that no later one replaces ends the walk at
// its end.
func MissingName(columns []TableColumn, e stmt.Expression) (stmt.Name, NameStatus) {
	var p pendingName
	if name, status := walkNames(columns, nil, e, false, &p); status != NameOK {
		return name, status
	}
	if p.missing != nil {
		return *p.missing, NameMissing
	}
	if p.misuse {
		return stmt.Name{}, NameMisuse
	}
	return stmt.Name{}, NameOK
}

// walkNames of the expression e of a table of the columns, with the pending error *p that the walk
// goes on with: the name and [NameMissing], or [NameMisuse], when the walk stops, and [NameOK] when
// it continues. When allowAgg is false, an [stmt.ExprAggregate] sets *p to a pending aggregate
// misuse, and an alias of an aggregate result column in aliases stops the walk with [NameMisuse];
// any other select-list alias in aliases resolves as [NameOK].
func walkNames(columns []TableColumn, aliases map[string]bool, e stmt.Expression, allowAgg bool, p *pendingName) (stmt.Name, NameStatus) {
	switch e.Kind {
	case stmt.ExprColumn:
		if ColumnOf(columns, e.Column) < 0 {
			if isAgg, ok := aliases[e.Column.Fold()]; ok {
				if !allowAgg && isAgg {
					return stmt.Name{}, NameMisuse
				}
				return stmt.Name{}, NameOK
			}
			return e.Column, NameMissing
		}
		return stmt.Name{}, NameOK
	case stmt.ExprAggregate:
		if !allowAgg {
			*p = pendingName{misuse: true}
		}
		for _, o := range e.Operands {
			if name, status := walkNames(columns, aliases, o, false, p); status != NameOK {
				if status == NameMissing {
					*p = pendingName{missing: &name}
				} else {
					*p = pendingName{misuse: true}
				}
				break
			}
		}
		return stmt.Name{}, NameOK
	case stmt.ExprCall, stmt.ExprIsNull:
		for _, o := range e.Operands {
			if name, status := walkNames(columns, aliases, o, allowAgg, p); status != NameOK {
				if status == NameMissing {
					*p = pendingName{missing: &name}
				} else {
					*p = pendingName{misuse: true}
				}
				break
			}
		}
		return stmt.Name{}, NameOK
	}
	if p.set() {
		if p.missing != nil {
			return *p.missing, NameMissing
		}
		return stmt.Name{}, NameMisuse
	}
	for _, o := range e.Operands {
		if name, status := walkNames(columns, aliases, o, allowAgg, p); status != NameOK {
			return name, status
		}
	}
	return stmt.Name{}, NameOK
}

// resultMissing reports whether a result column of the select s names a column that the table of the
// columns does not have, alone or in an expression, which SQLite refuses with `no such column`.
func resultMissing(columns []TableColumn, s *stmt.Select) bool {
	for _, r := range s.Results {
		names := expressionNames(r.Value.Expression)
		if r.Column.Raw != "" {
			names = append(names, r.Column)
		}
		if slices.ContainsFunc(names, func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 }) {
			return true
		}
	}
	return false
}

// MissingColumn of the select s of the table of the columns, in the order of the table: the name
// that SQLite's `no such column` names and [NameMissing], [NameMisuse] if a misused aggregate stops
// name resolution first, or [NameOK] if the table has every column that s names without aggregate
// misuse. SQLite looks the select list up first, in its order, and then the conditions, in the order
// of the text: the first comparison of a column that the table does not have gives the error. A test
// for NULL of such a column does not stop SQLite, which goes on with the error of that column: a
// later such test replaces it, and the next comparison ends the walk with it. A comparison with an
// expression or a column alone looks its names up in the order of the text, as SQLite walks the tree
// of each side, whose every node it reaches before the nodes under it: a missing column inside the
// argument of a call or a test for NULL does not stop the walk either, and a later missing column
// or misused aggregate replaces it, but any node other than a column, a call, a test for NULL, or
// an aggregate ends the walk with it, and a literal, a parameter, or a subquery after it too. IN or NOT IN of a list is one such walk, of the
// side that it tests and then each element, in the order of the text. Then come the columns of the
// ORDER BY in their order, among which the number of a result column that the select does not have counts as one.
func MissingColumn(columns []TableColumn, s *stmt.Select) (stmt.Name, NameStatus) {
	for _, name := range s.Columns {
		if ColumnOf(columns, name) < 0 {
			return name, NameMissing
		}
	}
	allowAgg := s.HasAggregate()
	var aliases map[string]bool
	for _, r := range s.Results {
		if r.Column.Raw != "" && ColumnOf(columns, r.Column) < 0 {
			return r.Column, NameMissing
		}
		if r.Value.Expression.Present() {
			var rp pendingName
			if name, status := walkNames(columns, nil, r.Value.Expression, allowAgg, &rp); status != NameOK {
				return name, status
			}
			if rp.missing != nil {
				return *rp.missing, NameMissing
			}
			if rp.misuse {
				return stmt.Name{}, NameMisuse
			}
		}
		if r.Alias != (stmt.Name{}) {
			if aliases == nil {
				aliases = make(map[string]bool)
			}
			fold := r.Alias.Fold()
			if _, ok := aliases[fold]; !ok {
				aliases[fold] = r.Value.Expression.HasAggregate()
			}
		}
	}
	var p pendingName
	walk := func(e stmt.Expression) (stmt.Name, NameStatus) { return walkNames(columns, aliases, e, allowAgg, &p) }
	where := s.Where
	for i, c := range where {
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			if c.Expression.Present() {
				if name, status := walk(c.Expression); status != NameOK {
					if status == NameMissing {
						p = pendingName{missing: &name}
					} else {
						p = pendingName{misuse: true}
					}
				}
				continue
			}
			if !c.TestsValue() && ColumnOf(columns, c.Column) < 0 {
				p = pendingName{missing: &where[i].Column}
			}
			continue
		}
		if p.set() {
			if p.missing != nil {
				return *p.missing, NameMissing
			}
			return stmt.Name{}, NameMisuse
		}
		if c.Operator == stmt.OpExists {
			continue
		}
		tested := c.Expression
		if c.TestsValue() {
			tested = c.Tested.Expression
		} else if !tested.Present() {
			tested = stmt.Expression{Kind: stmt.ExprColumn, Column: c.Column}
		}
		sides := []stmt.Expression{tested, c.Value.Expression}
		if c.ValueFirst {
			sides[0], sides[1] = sides[1], sides[0]
		}
		if isIn(c) {
			sides = sides[:1]
			for _, e := range c.List {
				sides = append(sides, e.Expression)
			}
		}
		for _, e := range sides {
			if !e.Present() {
				if p.set() {
					// A literal, a parameter, or a subquery.
					if p.missing != nil {
						return *p.missing, NameMissing
					}
					return stmt.Name{}, NameMisuse
				}
				continue
			}
			if name, status := walk(e); status != NameOK {
				return name, status
			}
		}
	}
	if p.set() {
		if p.missing != nil {
			return *p.missing, NameMissing
		}
		return stmt.Name{}, NameMisuse
	}
	results := max(len(s.Results), 1)
	for _, r := range s.Results {
		if r.Star {
			results += len(columns) - 1
		}
	}
	if s.Results == nil {
		if results = len(s.Columns); results == 0 {
			// A * alone.
			results = len(columns)
		}
	}
	// beyond is the first number after the end of the list, which SQLite refuses after every name of the clause.
	var beyond *stmt.Name
	for _, c := range s.OrderBy {
		switch {
		case c.Result > 0:
		case c.Position != 0:
			if c.Position < 0 {
				return c.Name, NameMissing
			}
			if c.Position > results && beyond == nil {
				beyond = &c.Name
			}
		case c.Expression.Present():
			if name, status := walk(c.Expression); status != NameOK {
				return name, status
			}
			if p.missing != nil {
				return *p.missing, NameMissing
			}
		case ColumnOf(columns, c.Name) < 0:
			return c.Name, NameMissing
		}
	}
	if beyond != nil {
		return *beyond, NameMissing
	}
	return stmt.Name{}, NameOK
}

// ConditionRule of the select of the table of the name, as the table stores it, and of the columns,
// in the order of the table, with the arguments args as for [TypeRule]: s4ql's "not supported" for
// the first condition, in the order of the text, whose value, a literal or an argument, is of another
// type than its column, where SQLite would convert the value or compare it as it is. NULL has no
// type, so it is of no other type than any column. The rule is "" where every value has the type of
// its column, and where SQLite gives its own error first: for a column of the select list or of a
// condition that the table does not have, for a misused aggregate in WHERE, and for another number
// of arguments than parameters.
func ConditionRule(table string, columns []TableColumn, s *stmt.Select, args []any) string {
	if _, status := MissingColumn(columns, s); status != NameOK || len(args) != s.Parameters() {
		return ""
	}
	return WhereRule(table, columns, s.Where, args)
}

// UpdateRule of the update u of the table of the name, as the table stores it, and of the columns,
// in the order of the table, with the arguments args as for [TypeRule]: s4ql's "not supported" for
// the first column of its SET, in the order of the table, whose value is of another type than the
// column, and then for the first condition of its WHERE whose value is of another type than its
// column, as for a select. A refusal comes before anything is computed or read, so also before
// SQLite's `NOT NULL constraint failed` of a column of SET, whether the update finds a row or not. The
// rule is "" where every value has the type of its column, and where SQLite gives its own error
// first: for a column of SET, and then of WHERE, that the table does not have, and for another number
// of arguments than parameters. It panics for an update with arithmetic or a column alone, which
// [HasExpression] reports, whose refusals the engine gives in an order of its own: [ArithmeticRefusals]
// gives each that may come.
func UpdateRule(table string, columns []TableColumn, u *stmt.Update, args []any) string {
	if HasExpression(u) {
		panic("stmttest: UpdateRule of an update with an arithmetic expression or a column alone, whose refusals come in the engine's own order: see ArithmeticRefusals")
	}
	if len(args) != u.Parameters() {
		return ""
	}
	byPosition := map[int]int{}
	for i, a := range u.Set {
		position := ColumnOf(columns, a.Column)
		if position < 0 {
			return ""
		}
		byPosition[position] = i
	}
	if _, status := MissingColumn(columns, &stmt.Select{Where: u.Where}); status != NameOK {
		return ""
	}
	for position, c := range columns {
		i, ok := byPosition[position]
		if !ok {
			continue
		}
		if kind, what := ValueKind(u.Set[i].Value, args); kind != "null" && columnHolds[c.Type] != kind {
			return fmt.Sprintf("s4ql: not supported: %v for the column %v.%v of type %v", what, table, c.Name, c.Type)
		}
	}
	return WhereRule(table, columns, u.Where, args)
}

// HasExpression reports whether the statement s has an arithmetic expression or a column alone, as
// in `where a = b` or `set a = b`: as the value of an assignment of its SET, or as either side of a
// condition of its WHERE or of the WHERE of one of its scalar subqueries. The engine gives the
// refusals of the types of such a statement in an order of its own, so the rules of this package
// that give one refusal, [WhereRule], [ConditionRule], [UpdateRule], and [DeleteRule], panic for it,
// and [ArithmeticRefusals] gives every refusal that may come instead; [Justify] judges its evaluation
// errors. [ChosenAccess], [KeyAccess], and [WhereCases] give nothing for it: its access is that of the
// select of its conditions that are not computed for each row, each constant with the value that
// SQLite gives it, which a caller that runs SQLite builds and gives [ChosenAccess].
func HasExpression(s stmt.Statement) bool {
	var where []stmt.Condition
	var subqueries []stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		where, subqueries = s.Where, s.Subqueries
	case *stmt.Update:
		where, subqueries = s.Where, s.Subqueries
		for _, a := range s.Set {
			if a.Value.Expression.Present() {
				return true
			}
		}
	case *stmt.Delete:
		where, subqueries = s.Where, s.Subqueries
	}
	if slices.ContainsFunc(where, conditionExpressed) {
		return true
	}
	for _, q := range subqueries {
		if q.HasAggregate() || slices.ContainsFunc(q.Where, conditionExpressed) {
			return true
		}
	}
	return false
}

// isIn reports whether the condition c is IN or NOT IN of a list.
func isIn(c stmt.Condition) bool {
	return c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn
}

// inComparisons of the conditions where, in the order of the text: each condition, and for IN or NOT
// IN of a list the comparison `x = element` of each of its elements in its place, whose types and
// refusals are those of IN, as the engine checks IN. The names of IN are one walk, which
// [MissingColumn] makes.
func inComparisons(where []stmt.Condition) []stmt.Condition {
	if !slices.ContainsFunc(where, isIn) {
		return where
	}
	var cs []stmt.Condition
	for _, c := range where {
		if !isIn(c) || c.Value.Subquery > 0 {
			cs = append(cs, c)
			continue
		}
		for _, e := range c.List {
			cs = append(cs, stmt.Condition{Column: c.Column, Expression: c.Expression, Tested: c.Tested, Operator: stmt.OpEqual, Value: e})
		}
	}
	return cs
}

// conditionExpressed reports whether the condition c tests an expression or has one as its value, or
// as an element of IN of a list.
func conditionExpressed(c stmt.Condition) bool {
	return c.Expression.Present() || c.Value.Expression.Present() || slices.ContainsFunc(c.List, func(e stmt.Term) bool { return e.Expression.Present() })
}

// DeleteRule of the delete d of the table of the name and the columns, with the arguments args, as
// [ConditionRule] gives it for a select with the same WHERE.
func DeleteRule(table string, columns []TableColumn, d *stmt.Delete, args []any) string {
	return ConditionRule(table, columns, &stmt.Select{Table: d.Table, Where: d.Where, Subqueries: d.Subqueries}, args)
}

// FoundQuery of the conditions of a WHERE on the table, whose scalar subqueries are subs: a select
// that gives a row if the conditions hold for a row of the table, and the arguments of its
// parameters, each as SQLite binds it, from the literals of the conditions and from args for their
// parameters, as the statement of the conditions numbers them.
func FoundQuery(table stmt.Name, where []stmt.Condition, subs []stmt.Select, args []any) (string, []any) {
	conditions, bound := whereText(where, subs, args)
	return "select 1 from " + Quote(table.Value) + conditions + " limit 1", bound
}

// SelectText of the select s with the arguments args of its parameters: the select again, with its DISTINCT, its
// select list, each value of it as [TermText] writes it and without its alias, or *, its table, and its WHERE, each name in double quotes, a ? for each value of a
// condition, a subquery of slice 15 as [subqueryText] writes it, and orderBy after it, and the
// arguments of its parameters, as [FoundQuery] gives them.
func SelectText(s *stmt.Select, args []any, orderBy string) (string, []any) {
	list := "*"
	var bound []any
	switch {
	case s.Results != nil:
		var items []string
		for _, r := range s.Results {
			switch {
			case r.Star:
				items = append(items, "*")
			case r.Column.Raw != "":
				items = append(items, Quote(r.Column.Value))
			default:
				text, textArgs := TermText(r.Value, s.Subqueries, args)
				items, bound = append(items, text), append(bound, textArgs...)
			}
		}
		list = strings.Join(items, ", ")
	case s.Columns != nil:
		var names []string
		for _, c := range s.Columns {
			names = append(names, Quote(c.Value))
		}
		list = strings.Join(names, ", ")
	}
	conditions, whereArgs := whereText(s.Where, s.Subqueries, args)
	verb := "select "
	if s.Distinct {
		verb += "distinct "
	}
	return verb + list + " from " + Quote(s.Table.Value) + conditions + orderBy, append(bound, whereArgs...)
}

// whereText of the conditions of a WHERE, whose scalar subqueries are subs, with a ? for each value,
// a subquery as [subqueryText] writes it, and an arithmetic expression as [ExpressionText] writes it,
// after " where ", or "" for no condition, and the arguments of its parameters, as [FoundQuery] gives
// them. A condition that says [stmt.Condition.ValueFirst] is written so, with the value on the left
// and the operator as the text wrote it, so that a statement of the text runs the form that its
// conditions came from.
func whereText(where []stmt.Condition, subs []stmt.Select, args []any) (string, []any) {
	var conditions []string
	var bound []any
	for _, c := range where {
		if c.Operator == stmt.OpOr {
			var sides []string
			for _, side := range c.Sides {
				text, textArgs := whereText(side, subs, args)
				sides, bound = append(sides, strings.TrimPrefix(text, " where ")), append(bound, textArgs...)
			}
			conditions = append(conditions, "("+strings.Join(sides, " or ")+")")
			continue
		}
		if c.Operator == stmt.OpExists {
			text, textArgs := subqueryText(subs[c.Value.Subquery-1], args)
			conditions, bound = append(conditions, "exists "+text), append(bound, textArgs...)
			continue
		}
		tested, testedArgs := Quote(c.Column.Value), []any(nil)
		switch {
		case c.TestsValue():
			tested, testedArgs = TermText(c.Tested, subs, args)
		case c.Expression.Present():
			tested, testedArgs = ExpressionText(c.Expression, args)
		}
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			conditions, bound = append(conditions, tested+" "+c.Operator.String()), append(bound, testedArgs...)
			continue
		}
		if c.Operator == stmt.OpIn || c.Operator == stmt.OpNotIn {
			bound = append(bound, testedArgs...)
			var elements []string
			for _, e := range c.List {
				text, textArgs := TermText(e, subs, args)
				elements, bound = append(elements, text), append(bound, textArgs...)
			}
			conditions = append(conditions, tested+" "+c.Operator.String()+" ("+strings.Join(elements, ", ")+")")
			continue
		}
		if isLike(c.Operator) {
			bound = append(bound, testedArgs...)
			text := tested
			for i, e := range c.List {
				operand, operandArgs := TermText(e, subs, args)
				text += []string{" " + c.Operator.String() + " ", " escape "}[i] + operand
				bound = append(bound, operandArgs...)
			}
			conditions = append(conditions, text)
			continue
		}
		value, valueArgs := TermText(c.Value, subs, args)
		if c.ValueFirst {
			conditions, bound = append(conditions, value+" "+c.Operator.Swapped().String()+" "+tested), append(append(bound, valueArgs...), testedArgs...)
		} else {
			conditions, bound = append(conditions, tested+" "+c.Operator.String()+" "+value), append(append(bound, testedArgs...), valueArgs...)
		}
	}
	if len(conditions) == 0 {
		return "", nil
	}
	return " where " + strings.Join(conditions, " and "), bound
}

// TermText of the term t of a statement whose scalar subqueries are subs, with the arguments args of
// the statement: a ? for a literal or a parameter, a subquery as [subqueryText] writes it, also after
// EXISTS, and an expression as [ExpressionText] writes it, and the arguments of its parameters.
func TermText(t stmt.Term, subs []stmt.Select, args []any) (string, []any) {
	switch {
	case t.Expression.Kind == stmt.ExprExists:
		text, bound := subqueryText(subs[t.Expression.Subquery-1], args)
		return "exists " + text, bound
	case t.Expression.Kind == stmt.ExprSubquery:
		return subqueryText(subs[t.Expression.Subquery-1], args)
	case t.Expression.Present():
		return ExpressionText(t.Expression, args)
	case t.Subquery > 0:
		return subqueryText(subs[t.Subquery-1], args)
	}
	return "?", []any{BoundValue(t, args)}
}

// ExpressionText of the expression e with the arguments args of the statement that holds it: every
// column in double quotes, excluded.c with its column so, a ? for every literal and parameter, a
// negation as -( ), a call with its arguments, a test for NULL, IN of a list, and every binary
// operator, also a comparison, in parentheses, so that SQLite reads the tree of e, and the arguments of its ?, each literal as SQLite binds it, in the
// order of the text. For abs of the smallest integer, which SQLite fails for, the text gives NULL.
func ExpressionText(e stmt.Expression, args []any) (string, []any) {
	if e.Chooses() || e.Kind == stmt.ExprAnd {
		var bound []any
		return choiceText(e, func(o stmt.Expression) string {
			text, textArgs := ExpressionText(o, args)
			bound = append(bound, textArgs...)
			return text
		}), bound
	}
	switch e.Kind {
	case stmt.ExprCall:
		if e.Function.Current() {
			return e.Function.String() + "('now')", nil
		}
		var texts []string
		var bound []any
		for _, o := range e.Operands {
			text, textArgs := ExpressionText(o, args)
			texts, bound = append(texts, text), append(bound, textArgs...)
		}
		if e.Function == stmt.FuncAbs {
			// SQLite fails for the smallest integer, also on a row that it sorts and does not give.
			if e.Operands[0].Function == stmt.FuncAbs {
				// The value of an abs is never below 0.
				return "abs(" + texts[0] + ")", bound
			}
			if o := e.Operands[0]; hasAbs(o) && !o.HasAggregate() {
				// A text that names its operand once, so that nested calls do not multiply it.
				return "(select abs(case when typeof(stmttest_a) <> 'integer' or stmttest_a > -9223372036854775808 then stmttest_a end) from (select " + texts[0] + " as stmttest_a))", bound
			}
			return fmt.Sprintf("abs(case when typeof(%[1]v) <> 'integer' or %[1]v > -9223372036854775808 then %[1]v end)", texts[0]), slices.Concat(bound, bound, bound)
		}
		return e.Function.Call(texts...), bound
	case stmt.ExprAggregate:
		var bound []any
		return aggregateText(e, func(o stmt.Expression) string {
			text, textArgs := ExpressionText(o, args)
			bound = append(bound, textArgs...)
			return text
		}), bound
	case stmt.ExprWindow:
		if e.Window.Function == stmt.WindowCount {
			return e.Window.Function.String(), nil
		}
		var partitions, orders []string
		var bound []any
		for i, o := range e.Operands {
			term, termArgs := ExpressionText(o, args)
			bound = append(bound, termArgs...)
			if i < e.Window.Partitions {
				partitions = append(partitions, term)
				continue
			}
			if e.Descending[i-e.Window.Partitions] {
				term += " desc"
			}
			orders = append(orders, term)
		}
		text := "order by " + strings.Join(orders, ", ")
		if partitions != nil {
			text = "partition by " + strings.Join(partitions, ", ") + " " + text
		}
		return "row_number() over (" + text + ")", bound
	case stmt.ExprValue:
		return "?", []any{BoundValue(stmt.Term{Value: e.Value}, args)}
	case stmt.ExprParameter:
		return "?", []any{args[e.Parameter-1]}
	case stmt.ExprColumn:
		return Quote(e.Column.Value), nil
	case stmt.ExprExcluded:
		return "excluded." + Quote(e.Column.Value), nil
	case stmt.ExprNegate:
		text, bound := ExpressionText(e.Operands[0], args)
		return "-(" + text + ")", bound
	case stmt.ExprIsNull:
		text, bound := ExpressionText(e.Operands[0], args)
		return "(" + text + " " + e.Operator.String() + ")", bound
	case stmt.ExprExists:
		panic("stmttest: EXISTS has no text without the subqueries of its statement, which TermText takes")
	case stmt.ExprIn:
		text, bound := ExpressionText(e.Operands[0], args)
		var elements []string
		for _, o := range e.Operands[1:] {
			element, elementArgs := ExpressionText(o, args)
			elements, bound = append(elements, element), append(bound, elementArgs...)
		}
		return "(" + text + " " + e.Operator.String() + " (" + strings.Join(elements, ", ") + "))", bound
	case stmt.ExprLike:
		text, bound := ExpressionText(e.Operands[0], args)
		for i, o := range e.Operands[1:] {
			operand, operandArgs := ExpressionText(o, args)
			text += []string{" " + e.Operator.String() + " ", " escape "}[i] + operand
			bound = append(bound, operandArgs...)
		}
		return "(" + text + ")", bound
	}
	op := e.Kind.String()
	if e.Kind == stmt.ExprCompare {
		op = e.Operator.String()
	}
	left, leftArgs := ExpressionText(e.Operands[0], args)
	right, rightArgs := ExpressionText(e.Operands[1], args)
	return "(" + left + " " + op + " " + right + ")", append(leftArgs, rightArgs...)
}

// subqueryText of the scalar subquery q, of slice 15, with the arguments args of the statement that
// holds it: its select in parentheses, as [SelectText] writes a select, with its ORDER BY and its
// LIMIT, a ? for an argument of LIMIT, and the arguments of its parameters, in the order of the text.
func subqueryText(q stmt.Select, args []any) (string, []any) {
	var by []string
	for _, c := range q.OrderBy {
		term := Quote(c.Name.Value)
		if c.Descending {
			term += " desc"
		}
		by = append(by, term)
	}
	orderBy := ""
	if by != nil {
		orderBy = " order by " + strings.Join(by, ", ")
	}
	text, bound := SelectText(&stmt.Select{Distinct: q.Distinct, Table: q.Table, Columns: q.Columns, Results: q.Results, Where: q.Where}, args, orderBy)
	switch {
	case q.Limit.Parameter > 0:
		text += " limit ?"
		bound = append(bound, args[q.Limit.Parameter-1])
	case q.Limited():
		text += fmt.Sprint(" limit ", int64(q.Limit.Value.(stmt.Integer)))
	}
	return "(" + text + ")", bound
}

// BoundValue of term, a literal or the argument of args for its parameter, as SQLite binds it: an
// int64, a float64, a string, a []byte, or nil for [stmt.Null] and for a [stmt.Term] without a
// literal or parameter (such as the zero term of a test for NULL). It panics for a term of a subquery
// or an expression, which has no value of its own to bind, so that it is never read as NULL.
func BoundValue(term stmt.Term, args []any) any {
	switch {
	case term.Subquery > 0:
		panic(fmt.Sprint("stmttest.BoundValue of the term of subquery ", term.Subquery, ", which has no value of its own"))
	case term.Expression.Present():
		panic("stmttest.BoundValue of the term of an expression, which has no value of its own")
	}
	if term.Parameter > 0 {
		return args[term.Parameter-1]
	}
	switch v := term.Value.(type) {
	case stmt.Integer:
		return int64(v)
	case stmt.Real:
		return float64(v)
	case stmt.Text:
		return string(v)
	case stmt.Blob:
		return []byte(v)
	}
	return nil
}

// RowQueries of the update u of a table whose key is the columns with the names key, with the
// arguments args as SQLite binds them: a create of the temporary table s4ql_found of the keys of the
// rows that the WHERE of u finds, in the order of the terms of an ORDER BY order, and the arguments
// of its parameters; and an update with the SET of u of the row whose key is the one at an offset of
// s4ql_found, and the arguments of its parameters but the last, which is the offset. The updates of
// one row each, in the order of the offsets, change the rows as u changes them, one at a time in that
// order, and each measures the record of its row afresh, as a statement that changes many rows does
// not in every build of SQLite: see the known difference of a record that is too long in
// docs/todo/sql-front-end.md.
func RowQueries(u *stmt.Update, key []string, order string, args []any) (found string, foundArgs []any, one string, oneArgs []any) {
	conditions, bound := whereText(u.Where, u.Subqueries, args)
	table := Quote(u.Table.Value)
	sets, oneArgs := setText(u, args)
	var list, same []string
	for i, name := range key {
		list = append(list, fmt.Sprintf("%v as k%v", Quote(name), i))
		same = append(same, fmt.Sprintf("%v = (select k%v from temp.s4ql_found order by rowid limit 1 offset ?%v)", Quote(name), i, len(oneArgs)+1))
	}
	// The select alone is a statement of the pass, so that it runs for s4ql's order, as [Unserved]
	// writes it.
	found, _ = Unserved("select " + strings.Join(list, ", ") + " from " + table + conditions + " order by " + order)
	found = "create temp table s4ql_found as " + found
	one = "update " + table + " set " + sets + " where " + strings.Join(same, " and ")
	return found, bound, one, oneArgs
}

// UpdateText of the update u, with the arguments args as SQLite binds them: the text of u alone,
// with its SET and its WHERE and without its RETURNING, and the arguments of its parameters. Its
// plan in SQLite reads the rows as that of u does, since RETURNING changes the order of the changes
// of an update and not its access.
func UpdateText(u *stmt.Update, args []any) (string, []any) {
	conditions, bound := whereText(u.Where, u.Subqueries, args)
	sets, setArgs := setText(u, args)
	return "update " + Quote(u.Table.Value) + " set " + sets + conditions, append(setArgs, bound...)
}

// setText of the SET of the update u, with the arguments args as SQLite binds them, and the
// arguments of its parameters.
func setText(u *stmt.Update, args []any) (string, []any) {
	var sets []string
	var setArgs []any
	for _, a := range u.Set {
		value, valueArgs := TermText(a.Value, u.Subqueries, args)
		sets = append(sets, Quote(a.Column.Value)+" = "+value)
		setArgs = append(setArgs, valueArgs...)
	}
	return strings.Join(sets, ", "), setArgs
}

// WhereRule of the conditions of a WHERE of the table of the name and the columns, which the table
// has, with the arguments args of the statement, by the numbers of the parameters: s4ql's "not
// supported" for the first condition, in the order of the text, whose value is of another type than
// its column, as [ConditionRule] gives it, or "". A scalar subquery, of slice 15, has the type of the
// column of its table, which the conditions do not hold, so the rule passes over it. It panics for a
// condition with arithmetic or a column alone, which [HasExpression] reports: see
// [ArithmeticRefusals].
func WhereRule(table string, columns []TableColumn, where []stmt.Condition, args []any) string {
	if slices.ContainsFunc(where, conditionExpressed) {
		panic("stmttest: WhereRule of a condition with an arithmetic expression or a column alone, whose refusals come in the engine's own order: see ArithmeticRefusals")
	}
	for _, c := range inComparisons(Leaves(where)) {
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull || c.Value.Subquery > 0 {
			continue
		}
		kind, what := ValueKind(c.Value, args)
		if column := columns[ColumnOf(columns, c.Column)]; kind != "null" && columnHolds[column.Type] != kind {
			return fmt.Sprintf("s4ql: not supported: %v compared with the column %v.%v of type %v", what, table, column.Name, column.Type)
		}
	}
	return ""
}

// valuesOf the columns: for each column, in the order of the table, the index of its value among
// the values of an insert at the positions, or -1 for a column that the insert leaves out.
func valuesOf(columns []TableColumn, positions []int) []int {
	values := make([]int, len(columns))
	for i := range values {
		values[i] = -1
	}
	for i, position := range positions {
		values[position] = i
	}
	return values
}

// takesNull reports whether the column c takes NULL: never the primary key.
func takesNull(c TableColumn) bool {
	return c.Nullable && !c.PrimaryKey
}

// defaultIsNull reports whether the column c gets NULL where an insert leaves it out: it has no
// default, or DEFAULT NULL, in any case of the letters.
func defaultIsNull(c TableColumn) bool {
	return c.Default == "" || strings.EqualFold(c.Default, "null")
}

// isNull reports whether the value of the term, a literal or the argument of args for its parameter,
// is NULL.
func isNull(term stmt.Term, args []any) bool {
	kind, _ := ValueKind(term, args)
	return kind == "null"
}

// columnHolds is the kind of value, as [ValueKind] names it, that a column of each declared type
// holds.
var columnHolds = map[string]string{"INT": "integer", "INTEGER": "integer", "REAL": "real", "TEXT": "text", "BLOB": "blob"}

// ValueKind of the value of a term of an insert, a literal or the argument of args for its
// parameter, as SQLite binds it: "integer", "real", "text", "blob", or "null", and how s4ql's message
// of a value of another type than its column names the value, which no message does for NULL. An
// argument is NULL if it is nil, and a []byte that is nil is a blob. It panics for an argument of
// another type than int64, float64, string, and []byte, and for a literal of no kind.
func ValueKind(term stmt.Term, args []any) (kind, what string) {
	if term.Parameter > 0 {
		a := args[term.Parameter-1]
		switch a.(type) {
		case int64:
			kind = "integer"
		case float64:
			kind = "real"
		case string:
			kind = "text"
		case []byte:
			kind = "blob"
		case nil:
			return "null", fmt.Sprintf("argument %v, which is NULL,", term.Parameter)
		default:
			panic(fmt.Sprintf("stmttest: an argument of type %v for SQLite", reflect.TypeOf(a)))
		}
		name := map[string]string{"integer": "an integer", "real": "a real", "text": "text", "blob": "a blob"}[kind]
		return kind, fmt.Sprintf("argument %v, which is %v,", term.Parameter, name)
	}
	switch v := term.Value.(type) {
	case stmt.Integer:
		return "integer", "an integer literal"
	case stmt.Real:
		return "real", "a real literal"
	case stmt.Text:
		return "text", "a string literal"
	case stmt.Blob:
		return "blob", "a blob literal"
	case stmt.Null:
		return "null", "a NULL literal"
	default:
		panic(fmt.Sprintf("stmttest: a literal of type %T", v))
	}
}

// Faults of the insert into the table of the columns, with the arguments args as for [TypeRule], by
// kind, in the order in which SQLite and s4ql look for them: each name of the list that the table
// does not have, "a column that the table does not have"; another number of values, "the wrong
// number of values"; each column that the list leaves out, that does not take NULL, and whose
// default is NULL or none, "a column without a value"; each NULL that the insert gives for the key,
// "NULL in the key", or for another column that does not take it, "NULL in a column that does not
// take it"; and each value of another type than its column, "a value of another type in the key" or
// "a value of another type in another column", which NULL never is. A column that takes NULL and
// that the list leaves out gets NULL or its default, and a column with a default that is not NULL
// gets the default, which is no fault. A wrong number of values, and a name that the table does not
// have, leave out the faults of the values.
func Faults(columns []TableColumn, insert *stmt.Insert, args []any) []string {
	var faults []string
	for _, name := range insert.Columns {
		if ColumnOf(columns, name) < 0 {
			faults = append(faults, "a column that the table does not have")
		}
	}
	want := len(insert.Columns)
	if insert.Columns == nil {
		want = len(columns)
	}
	if len(insert.Values) != want {
		faults = append(faults, "the wrong number of values")
	}
	positions, ok := Positions(columns, insert)
	if !ok || len(args) != insert.Parameters() {
		return faults
	}
	for position, i := range valuesOf(columns, positions) {
		if c := columns[position]; i < 0 && !takesNull(c) && defaultIsNull(c) {
			faults = append(faults, "a column without a value")
		}
	}
	for i, position := range positions {
		if c := columns[position]; !takesNull(c) && isNull(insert.Values[i], args) {
			faults = append(faults, map[bool]string{true: "NULL in the key", false: "NULL in a column that does not take it"}[c.PrimaryKey])
		}
	}
	for i, position := range positions {
		kind, _ := ValueKind(insert.Values[i], args)
		if c := columns[position]; kind != "null" && columnHolds[c.Type] != kind {
			faults = append(faults, map[bool]string{true: "a value of another type in the key", false: "a value of another type in another column"}[c.PrimaryKey])
		}
	}
	return faults
}

// NullCases of the insert into the table of the columns, with the arguments args as for [TypeRule],
// for a count of what a test reaches of NULL: each NULL that the insert gives, in the order of its
// values, as "NULL literal into" or "NULL argument into" and "the key", "a column that takes NULL",
// or "a column that does not take NULL"; "insert that leaves out a column that takes NULL" if its
// list leaves out one that gets NULL, whose default is NULL or none; and "insert of NULL beside a
// value of another type" if it gives NULL and a
// value of another type than its column, as [Faults] finds it. It is nil for an insert that SQLite
// refuses for its names or its number of values, and for another number of arguments than
// parameters.
func NullCases(columns []TableColumn, insert *stmt.Insert, args []any) []string {
	positions, ok := Positions(columns, insert)
	if !ok || len(args) != insert.Parameters() {
		return nil
	}
	var cases []string
	for i, position := range positions {
		if !isNull(insert.Values[i], args) {
			continue
		}
		into := "a column that takes NULL"
		switch c := columns[position]; {
		case c.PrimaryKey:
			into = "the key"
		case !takesNull(c):
			into = "a column that does not take NULL"
		}
		cases = append(cases, fmt.Sprint("NULL ", map[bool]string{true: "argument", false: "literal"}[insert.Values[i].Parameter > 0], " into ", into))
	}
	given := len(cases) > 0
	for position, i := range valuesOf(columns, positions) {
		if i < 0 && takesNull(columns[position]) && defaultIsNull(columns[position]) {
			cases = append(cases, "insert that leaves out a column that takes NULL")
			break
		}
	}
	if given && slices.ContainsFunc(Faults(columns, insert, args), func(f string) bool { return strings.HasPrefix(f, "a value of another type") }) {
		cases = append(cases, "insert of NULL beside a value of another type")
	}
	return cases
}

// LongDefault is the length, in bytes, of the literal of a default from which [DefaultCases] calls
// it long: a quarter of [LengthLimit].
const LongDefault = LengthLimit / 4

// DefaultCases of the insert into the table of the columns, with the arguments args as for
// [TypeRule], for a count of what a test reaches of the defaults of slice 11. For each column that
// the list leaves out and that has a default, in the order of the table: "insert that leaves out the
// key with a default" for the key, whose default is not NULL; "insert that leaves out a column with a
// default of integer" (of real, of text, or of blob) for another column whose default is not NULL;
// and for DEFAULT NULL "insert that leaves out the key with DEFAULT NULL", "insert that leaves out a
// column that takes NULL with DEFAULT NULL", or "insert that leaves out a column that does not take
// NULL with DEFAULT NULL". Then "insert that leaves out a column with a long default" once, if the
// literal of a default of a column that the list leaves out is [LongDefault] bytes or longer; and
// for each NULL that the insert gives, as a literal or an argument, to a column with a default that
// is not NULL, "NULL given for a column with a default, which takes NULL" or "NULL given for a column
// with a default, which does not take NULL". It is nil for an insert that SQLite refuses for its
// names or its number of values, and for another number of arguments than parameters.
func DefaultCases(columns []TableColumn, insert *stmt.Insert, args []any) []string {
	positions, ok := Positions(columns, insert)
	if !ok || len(args) != insert.Parameters() {
		return nil
	}
	var cases []string
	long := false
	for position, i := range valuesOf(columns, positions) {
		c := columns[position]
		if c.Default == "" {
			continue
		}
		if i >= 0 {
			if isNull(insert.Values[i], args) && !defaultIsNull(c) {
				cases = append(cases, "NULL given for a column with a default, which "+map[bool]string{true: "takes NULL", false: "does not take NULL"}[takesNull(c)])
			}
			continue
		}
		long = long || len(c.Default) >= LongDefault
		switch {
		case defaultIsNull(c) && c.PrimaryKey:
			cases = append(cases, "insert that leaves out the key with DEFAULT NULL")
		case defaultIsNull(c) && takesNull(c):
			cases = append(cases, "insert that leaves out a column that takes NULL with DEFAULT NULL")
		case defaultIsNull(c):
			cases = append(cases, "insert that leaves out a column that does not take NULL with DEFAULT NULL")
		case c.PrimaryKey:
			cases = append(cases, "insert that leaves out the key with a default")
		default:
			cases = append(cases, "insert that leaves out a column with a default of "+columnHolds[c.Type])
		}
	}
	if long {
		cases = append(cases, "insert that leaves out a column with a long default")
	}
	return cases
}

// LeavesOutIndexed reports whether the insert into the table of the columns, in the order of the
// table, with the indexes, leaves out a column with a default, also DEFAULT NULL, that an index
// holds, so that the index must hold the default. It is false for an insert that SQLite refuses for
// its names or its number of values. A position of an index that is no column, such as SQLite's -1
// for the rowid, holds no default.
func LeavesOutIndexed(columns []TableColumn, indexes []TableIndex, insert *stmt.Insert) bool {
	positions, ok := Positions(columns, insert)
	if !ok {
		return false
	}
	values := valuesOf(columns, positions)
	for _, ix := range indexes {
		for _, c := range ix.Columns {
			if c.Position >= 0 && c.Position < len(columns) && values[c.Position] < 0 && columns[c.Position].Default != "" {
				return true
			}
		}
	}
	return false
}

// WhereCases of the select s with WHERE of the table of the columns, in the order of the table, with
// the arguments args as for [TypeRule], for a count of what a test reaches of slice 7. For a column of
// a condition that the table does not have, where the select list has every column that it names:
// "WHERE with a column that the table does not have", in a comparison or under IS NULL or IS NOT
// NULL, and alone, before other conditions, or after them, and "WHERE with a column in double quotes
// that the table does not have" for one in double quotes; and nothing more, since SQLite gives its
// error first. Otherwise, with as many arguments as parameters: the operator of each condition on
// the key or on another column, such as "<= on the key"; the value of each comparison, a literal by
// its kind, as [LiteralKind] names it, an argument, as [ArgumentKind] names it, or "comparison with a
// subquery" for a scalar subquery of slice 15; "WHERE with a
// value of another type" if [ConditionRule] refuses the select, and nothing more; "WHERE that tests
// a column more than once"; "WHERE with contradicting conditions" if two conditions on one column
// are IS NULL and IS NOT NULL, or compare with one value by inverse operators, such as < and >=; and
// how s4ql reads the rows, as [KeyAccess] gives it, after "WHERE that reads ". It is nil for a
// select without WHERE, one of a column of the select list that the table does not have, and one
// with another number of arguments than parameters, and one with an expression, which
// [HasExpression] reports.
func WhereCases(columns []TableColumn, s *stmt.Select, args []any) []string {
	if s.Where == nil || HasExpression(s) || slices.ContainsFunc(s.Columns, func(n stmt.Name) bool { return ColumnOf(columns, n) < 0 }) {
		return nil
	}
	var cases []string
	for i, c := range s.Where {
		if ColumnOf(columns, c.Column) >= 0 {
			continue
		}
		in := "in a comparison"
		if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull {
			in = "under IS NULL or IS NOT NULL"
		}
		at := "after other conditions"
		switch {
		case len(s.Where) == 1:
			at = "alone"
		case i < len(s.Where)-1:
			at = "before other conditions"
		}
		cases = append(cases, fmt.Sprint("WHERE with a column that the table does not have ", in, ", ", at))
		if c.Column.Raw[0] == '"' {
			cases = append(cases, "WHERE with a column in double quotes that the table does not have")
		}
	}
	if cases != nil || len(args) != s.Parameters() {
		return cases
	}
	for _, c := range s.Where {
		on := "on another column"
		if columns[ColumnOf(columns, c.Column)].PrimaryKey {
			on = "on the key"
		}
		cases = append(cases, fmt.Sprint(c.Operator, " ", on))
		switch {
		case c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull || isIn(c):
		case c.Value.Subquery > 0:
			cases = append(cases, "comparison with a subquery")
		case c.Value.Parameter > 0:
			cases = append(cases, "comparison with argument "+ArgumentKind(args[c.Value.Parameter-1]))
		default:
			cases = append(cases, "comparison with literal "+LiteralKind(c.Value.Value))
		}
	}
	if ConditionRule("t", columns, s, args) != "" {
		return append(cases, "WHERE with a value of another type")
	}
	tested := map[int]bool{}
	twice, contradicts := false, false
	for i, c := range s.Where {
		if isIn(c) {
			continue
		}
		position := ColumnOf(columns, c.Column)
		twice = twice || tested[position]
		tested[position] = true
		for _, d := range s.Where[:i] {
			if ColumnOf(columns, d.Column) != position || inverses[d.Operator] != c.Operator {
				continue
			}
			// A subquery or an expression has no value known here, so it contradicts nothing.
			if c.Value.Subquery > 0 || c.Value.Expression.Present() || d.Value.Subquery > 0 || d.Value.Expression.Present() {
				continue
			}
			a, b := BoundValue(c.Value, args), BoundValue(d.Value, args)
			if c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull || a != nil && b != nil && sameValue(a, b) {
				contradicts = true
			}
		}
	}
	if twice {
		cases = append(cases, "WHERE that tests a column more than once")
	}
	if contradicts {
		cases = append(cases, "WHERE with contradicting conditions")
	}
	return append(cases, "WHERE that reads "+KeyAccess(columns, s, args))
}

// ValueFirstCases of the WHERE of the select s, with the arguments args of its parameters: for each
// comparison that its text writes with the value on the left of the column, of slice 12, "value on
// the left of" and the operator as the text writes it, which [stmt.Operator.Swapped] gives, such as
// "value on the left of <" for `5 < a`; and "value on the left compared with NULL" for one whose
// value is the literal NULL or the argument nil. Whether a parameter is NULL is known only when args
// has an argument for each parameter. It does not depend on the table, so it names also a
// comparison of a column that the table does not have.
func ValueFirstCases(s *stmt.Select, args []any) []string {
	var cases []string
	for _, c := range s.Where {
		if !c.ValueFirst {
			continue
		}
		cases = append(cases, fmt.Sprint("value on the left of ", c.Operator.Swapped()))
		_, literal := c.Value.Value.(stmt.Null)
		if literal || c.Value.Parameter > 0 && len(args) == s.Parameters() && args[c.Value.Parameter-1] == nil {
			cases = append(cases, "value on the left compared with NULL")
		}
	}
	return cases
}

// SelectOf the WHERE of the update or the delete s, with the arguments args of s: a select of * of its
// table with its conditions, whose parameters are numbered from 1, as those of a select of its own
// are, and the arguments of those parameters, as [WhereCases] and [KeyAccess] take them, with the
// scalar subqueries of s, of slice 15, whose parameters are numbered so too. It is nil for another
// statement, and for another number of arguments than s has parameters.
func SelectOf(s stmt.Statement, args []any) (*stmt.Select, []any) {
	var table stmt.Name
	var where []stmt.Condition
	offset := 0
	switch s := s.(type) {
	case *stmt.Update:
		table, where = s.Table, s.Where
		for _, a := range s.Set {
			offset += len(expressionParameters(a.Value.Expression))
			if a.Value.Parameter > 0 {
				offset++
			}
		}
	case *stmt.Delete:
		table, where = s.Table, s.Where
	default:
		return nil, nil
	}
	if len(args) != s.Parameters() {
		return nil, nil
	}
	sel := &stmt.Select{Table: table}
	for _, c := range where {
		sel.Where = append(sel.Where, renumbered(c, offset))
	}
	for _, q := range subqueriesOf(s) {
		// The parameters of a subquery come after those of SET too.
		q.Where = slices.Clone(q.Where)
		for i := range q.Where {
			q.Where[i] = renumbered(q.Where[i], offset)
		}
		q.Results = slices.Clone(q.Results)
		for i := range q.Results {
			q.Results[i].Value = renumberedTerm(q.Results[i].Value, offset)
		}
		if q.Limit.Parameter > 0 {
			q.Limit.Parameter -= offset
		}
		sel.Subqueries = append(sel.Subqueries, q)
	}
	return sel, args[offset:]
}

// renumbered condition c, whose parameters, also those of its arithmetic and of the elements of
// IN, come offset earlier.
func renumbered(c stmt.Condition, offset int) stmt.Condition {
	c.Expression, c.Value = renumberedExpression(c.Expression, offset), renumberedTerm(c.Value, offset)
	if c.List != nil {
		list := make([]stmt.Term, len(c.List))
		for i, e := range c.List {
			list[i] = renumberedTerm(e, offset)
		}
		c.List = list
	}
	return c
}

// renumberedTerm t, whose parameter, or those of its expression, come offset earlier.
func renumberedTerm(t stmt.Term, offset int) stmt.Term {
	if t.Parameter > 0 {
		t.Parameter -= offset
	}
	t.Expression = renumberedExpression(t.Expression, offset)
	return t
}

// renumberedExpression e, whose parameters come offset earlier.
func renumberedExpression(e stmt.Expression, offset int) stmt.Expression {
	if e.Kind == stmt.ExprParameter {
		e.Parameter -= offset
	}
	if len(e.Operands) > 0 {
		operands := make([]stmt.Expression, len(e.Operands))
		for i, o := range e.Operands {
			operands[i] = renumberedExpression(o, offset)
		}
		e.Operands = operands
	}
	return e
}

// expressionParameters of the expression e: its parameters, in the order of the text.
func expressionParameters(e stmt.Expression) []int {
	if e.Kind == stmt.ExprParameter {
		return []int{e.Parameter}
	}
	var ps []int
	for _, o := range e.Operands {
		ps = append(ps, expressionParameters(o)...)
	}
	return ps
}

// SetCases of the update u of the table of the columns, in the order of the table, with the arguments
// args as for [TypeRule], for a count of what a test reaches of slice 8. For a column of SET that the
// table does not have: "SET of a column that the table does not have", also "in double quotes" for
// one in double quotes, and nothing more, since SQLite gives its error first. Otherwise: "SET of the
// key" if it sets the key; "SET of every column" if it sets each; "SET of NULL for a column that
// does not take it" for the key or a column with NOT NULL; with as many arguments as parameters, the
// value of each, a literal by its kind, as [LiteralKind] names it, after "SET with literal ", or an
// argument, as [ArgumentKind] names it, after "SET with argument ", or "SET with arithmetic or a
// column alone"; and "SET with a value of another type" for a plain value that is not NULL of
// another type than its column.
func SetCases(columns []TableColumn, u *stmt.Update, args []any) []string {
	var cases []string
	for _, a := range u.Set {
		if ColumnOf(columns, a.Column) < 0 {
			cases = append(cases, "SET of a column that the table does not have")
			if a.Column.Raw[0] == '"' {
				cases = append(cases, "SET of a column in double quotes that the table does not have")
			}
			return cases
		}
	}
	argsOK := len(args) == u.Parameters()
	key, other, null := false, false, false
	for _, a := range u.Set {
		c := columns[ColumnOf(columns, a.Column)]
		key = key || c.PrimaryKey
		switch {
		case a.Value.Expression.Present():
			// Arithmetic or a column alone, whose type and NULL the rows decide.
			cases = append(cases, "SET with arithmetic or a column alone")
			continue
		case a.Value.Parameter == 0:
			cases = append(cases, "SET with literal "+LiteralKind(a.Value.Value))
		case argsOK:
			cases = append(cases, "SET with argument "+ArgumentKind(args[a.Value.Parameter-1]))
		}
		if !argsOK {
			continue
		}
		kind, _ := ValueKind(a.Value, args)
		switch {
		case kind == "null":
			null = null || !takesNull(c)
		case columnHolds[c.Type] != kind:
			other = true
		}
	}
	if key {
		cases = append(cases, "SET of the key")
	}
	if len(u.Set) == len(columns) {
		cases = append(cases, "SET of every column")
	}
	if null {
		cases = append(cases, "SET of NULL for a column that does not take it")
	}
	if other {
		cases = append(cases, "SET with a value of another type")
	}
	return cases
}

// KeyAccess of the select s with WHERE of the table of the columns, with the arguments args as for
// [TypeRule], by the roadmap's rule of slice 7 as the README of the engine details it: "no row" if a
// comparison is with NULL or the key is tested with IS NULL, which is never true of a row; "a get of
// one key" for a condition key = value; "a scan from a lower bound", "a scan to an upper bound", or
// "a scan between two bounds" for the tightest bounds of the conditions on the key with <, <=, >,
// and >=, where of two bounds at one value the open one is the tighter, and "a scan between two
// bounds that hold no key" if no key is within them; and otherwise "a scan of every row". It is ""
// for a table with a key of several columns, or for an IN of a list on the key that no get leaves to the
// filter, whose accesses are those of [ChosenAccess], and for a select that
// SQLite or s4ql refuses: for a column that the table does not have, another
// number of arguments than parameters, or a value of another type than its column, as
// [ConditionRule] gives it, and for a select with a scalar subquery of slice 15, whose access depends
// on the value that the subquery gives, and for one with an expression, which [HasExpression]
// reports.
func KeyAccess(columns []TableColumn, s *stmt.Select, args []any) string {
	if _, status := MissingColumn(columns, s); HasExpression(s) || status != NameOK || resultMissing(columns, s) || len(args) != s.Parameters() || ConditionRule("t", columns, s, args) != "" || s.Subqueries != nil || len(KeyOf(columns)) > 1 {
		return ""
	}
	type bound struct {
		value any
		open  bool
	}
	// tighter of the bound a, which may be nil, and b, upper bounds if upper.
	tighter := func(a *bound, b bound, upper bool) *bound {
		if a == nil {
			return &b
		}
		n := compareValues(b.value, a.value)
		if upper {
			n = -n
		}
		if n > 0 || n == 0 && b.open {
			return &b
		}
		return a
	}
	var lower, upper *bound
	get := false
	points := false
	for _, c := range s.Where {
		if isIn(c) {
			points = points || c.Operator == stmt.OpIn && columns[ColumnOf(columns, c.Column)].PrimaryKey
			continue
		}
		isNull := c.Operator == stmt.OpIsNull || c.Operator == stmt.OpIsNotNull
		if !isNull && BoundValue(c.Value, args) == nil {
			return "no row"
		}
		if !columns[ColumnOf(columns, c.Column)].PrimaryKey {
			continue
		}
		v := BoundValue(c.Value, args)
		switch c.Operator {
		case stmt.OpIsNull:
			return "no row"
		case stmt.OpEqual:
			get = true
		case stmt.OpLess, stmt.OpLessOrEqual:
			upper = tighter(upper, bound{value: v, open: c.Operator == stmt.OpLess}, true)
		case stmt.OpGreater, stmt.OpGreaterOrEqual:
			lower = tighter(lower, bound{value: v, open: c.Operator == stmt.OpGreater}, false)
		}
	}
	switch {
	case get:
		return "a get of one key"
	case points:
		return ""
	case lower != nil && upper != nil:
		if n := compareValues(lower.value, upper.value); n > 0 || n == 0 && (lower.open || upper.open) {
			return "a scan between two bounds that hold no key"
		}
		return "a scan between two bounds"
	case lower != nil:
		return "a scan from a lower bound"
	case upper != nil:
		return "a scan to an upper bound"
	}
	return "a scan of every row"
}

// sameValue reports whether a and b, values of [BoundValue] and not NULL, are the same value as SQLite
// compares them: an integer and a real, which a column of INT takes both, by their exact value, and
// values of two other kinds never.
func sameValue(a, b any) bool {
	x, isInt := a.(int64)
	f, isReal := b.(float64)
	if !isInt || !isReal {
		x, isInt = b.(int64)
		f, isReal = a.(float64)
	}
	switch {
	case isInt && isReal:
		return !math.IsNaN(f) && new(big.Float).SetInt64(x).Cmp(big.NewFloat(f)) == 0
	case reflect.TypeOf(a) != reflect.TypeOf(b):
		return false
	}
	return compareValues(a, b) == 0
}

// compareValues a and b, of one kind of [BoundValue] and not NULL, as SQLite compares them: numbers by
// their value, so that 0.0 is -0.0, and text and blobs by their bytes. It panics for values of two
// kinds.
func compareValues(a, b any) int {
	switch a := a.(type) {
	case int64:
		return cmp.Compare(a, b.(int64))
	case float64:
		return cmp.Compare(a, b.(float64))
	case string:
		return strings.Compare(a, b.(string))
	case []byte:
		return bytes.Compare(a, b.([]byte))
	}
	panic(fmt.Sprintf("stmttest: a comparison of %T with %T", a, b))
}

// TableIndex of a table as SQLite has it: its name as it was created, and its columns, each the
// position of its column in the table and whether the index holds it in descending order.
type TableIndex struct {
	Name    string
	Columns []IndexKeyColumn
	// Unique is whether no two rows have the same values in the columns, without NULL.
	Unique bool
}

// IndexKeyColumn of a [TableIndex].
type IndexKeyColumn struct {
	Position   int
	Descending bool
}

// Access of a WHERE to the rows of its table, as [ChosenAccess] gives it.
type Access struct {
	// None reads no row, Get reads the row of one primary key, whose values are Pins, and Full reads
	// every row. Otherwise the access is a scan by the index of the name Index, or by the primary key
	// if Index is "".
	None, Get, Full bool
	Index           string
	// Pins are the values that the leading columns of the key are pinned to, in the order of the key,
	// as [BoundValue] gives them: nil for a column pinned by IS NULL.
	Pins []any
	// Points, if it is not nil, holds the values that the access looks up in the column of the key after
	// those of Pins, one after the other, in ascending order: those of the list of an IN that are not
	// NULL, each once, and none for a list of NULL alone, of which the access reads no row. After holds the
	// values that the columns after that one are pinned to, as Pins.
	Points, After []any
	// Lower and Upper bound the column of the key after the pinned ones and that of Points, if they are
	// not nil, and leave the bound itself out if open.
	Lower, Upper         any
	LowerOpen, UpperOpen bool
	// Ranges, if it is not nil, are the accesses that an OR of ranges makes of the key, one for each side that can be true,
	// in the order of the text. A row can be in several, and the access reads it once.
	Ranges []Access
	// End is that of the min or the max which the access gives by the first row that passes the conditions, or nil.
	End *AccessEnd
	// Covering is whether the index holds every column that the statement names, and is read alone.
	Covering bool
	// Delivered reports whether the select has an ORDER BY whose order the key of the access delivers,
	// backward if Backward, and Sorted whether it has one whose rows are sorted. A select without
	// ORDER BY has neither.
	Delivered, Backward, Sorted bool
}

// AccessEnd is the one min or max that is all that a select without GROUP BY computes, of the column at the position.
type AccessEnd struct {
	Position int
	Min      bool
	// Filtered is whether the select has a condition that is not among those of the WHERE that [ChosenAccess] gets, and
	// Served whether each of them holds for every row that the access gives.
	Filtered, Served bool
}

// Held is the number of leading columns of the key that hold one value in each lookup of the access.
func (a Access) Held() int {
	if a.Points == nil {
		return len(a.Pins)
	}
	return len(a.Pins) + 1 + len(a.After)
}

// accessTerm is a condition that can serve an access: of the column at the position with a value, or,
// for IN, with the values of its list.
type accessTerm struct {
	position int
	op       stmt.Operator
	value    any
	points   []any
	// sides are those of an OR, whose position is -1.
	sides [][]accessTerm
}

// accessTerms gives the conditions of where that can serve an access. NOT IN of a list serves none. An OR has the terms of
// each of its sides.
func accessTerms(columns []TableColumn, where []stmt.Condition, args []any) []accessTerm {
	var terms []accessTerm
	for _, c := range where {
		switch {
		case c.Operator == stmt.OpOr:
			or := accessTerm{position: -1, op: c.Operator}
			for _, side := range c.Sides {
				or.sides = append(or.sides, accessTerms(columns, side, args))
			}
			terms = append(terms, or)
		case c.Operator == stmt.OpIn:
			terms = append(terms, accessTerm{position: ColumnOf(columns, c.Column), op: c.Operator, points: pointsOf(c.List, args)})
		case !isIn(c):
			terms = append(terms, accessTerm{position: ColumnOf(columns, c.Column), op: c.Operator, value: BoundValue(c.Value, args)})
		}
	}
	return terms
}

// pointsOf the list of an IN: its values that are not NULL, each once, in ascending order, and not nil.
func pointsOf(list []stmt.Term, args []any) []any {
	points := []any{}
	for _, e := range list {
		v := BoundValue(e, args)
		if v == nil {
			continue
		}
		at, found := 0, false
		for _, p := range points {
			n := compareValues(p, v)
			if found = n == 0; n >= 0 {
				break
			}
			at++
		}
		if !found {
			points = slices.Insert(points, at, v)
		}
	}
	return points
}

// pinOf the column at the position: the value of the first of the terms that pins it, by IS NULL only
// if byNull, and whether one does.
func pinOf(columns []TableColumn, terms []accessTerm, position int, byNull bool) (any, bool) {
	for _, t := range terms {
		switch {
		case t.position != position:
		case t.op == stmt.OpEqual:
			return t.value, true
		case t.op == stmt.OpIsNull && byNull && takesNull(columns[position]):
			return nil, true
		}
	}
	return nil, false
}

// neverTrue reports whether the term is never true of a row, whatever the rows are: a comparison with NULL, or IS NULL of a
// column of the primary key.
func neverTrue(columns []TableColumn, t accessTerm) bool {
	switch t.op {
	case stmt.OpIsNull:
		return columns[t.position].PrimaryKey
	case stmt.OpIsNotNull, stmt.OpIn, stmt.OpOr:
		return false
	}
	return t.value == nil
}

// rangesOf the key for the first OR of the terms of which every side has a term that pins, lists, or bounds the column after
// the pinned ones of around, the access by the other terms: the access of each side together with these, without those of a side
// that is never true or gives a value outside the bounds of around.
// It is nil if no OR has that.
func rangesOf(columns []TableColumn, terms []accessTerm, key []int, around Access) []Access {
	pinned := len(around.Pins)
	if pinned == len(key) {
		return nil
	}
	serves := func(t accessTerm) bool {
		switch t.op {
		case stmt.OpEqual, stmt.OpIn, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
			return t.position == key[pinned]
		case stmt.OpIsNull:
			return t.position == key[pinned] && takesNull(columns[t.position])
		}
		return false
	}
	plain := slices.DeleteFunc(slices.Clone(terms), func(t accessTerm) bool { return t.op == stmt.OpOr })
	for _, or := range terms {
		if or.op != stmt.OpOr || slices.ContainsFunc(or.sides, func(side []accessTerm) bool { return !slices.ContainsFunc(side, serves) }) {
			continue
		}
		ranges := []Access{}
		for _, side := range or.sides {
			if !slices.ContainsFunc(side, func(t accessTerm) bool { return neverTrue(columns, t) }) {
				in := fitAccess(columns, slices.Concat(plain, side), key)
				if len(in.Pins) > pinned && around.leavesOut(in.Pins[pinned]) {
					continue
				}
				if in.Points != nil && len(in.Pins) == pinned {
					in.Points = slices.DeleteFunc(slices.Clone(in.Points), around.leavesOut)
				}
				ranges = append(ranges, in)
			}
		}
		return ranges
	}
	return nil
}

// leavesOut reports whether v is outside the bounds of a, as NULL is of every bound.
func (a Access) leavesOut(v any) bool {
	below := a.Lower != nil && (v == nil || compareValues(v, a.Lower) < 0 || a.LowerOpen && compareValues(v, a.Lower) == 0)
	above := a.Upper != nil && (v == nil || compareValues(v, a.Upper) > 0 || a.UpperOpen && compareValues(v, a.Upper) == 0)
	return below || above
}

// ListsEquals reports whether the OR c is an equality of the same column in each side, or an IN of one value, which SQLite
// takes for an IN.
func ListsEquals(columns []TableColumn, c stmt.Condition) bool {
	return !slices.ContainsFunc(c.Sides, func(side []stmt.Condition) bool {
		equal := side[0].Operator == stmt.OpEqual || side[0].Operator == stmt.OpIn && len(side[0].List) == 1
		return len(side) != 1 || !equal || ColumnOf(columns, side[0].Column) != ColumnOf(columns, c.Sides[0][0].Column)
	})
}

// fitAccess gives the pins and the bounds of a scan by the key, whose columns are at the positions of
// key, for the terms.
func fitAccess(columns []TableColumn, terms []accessTerm, key []int) Access {
	var a Access
	// tighter reports whether the bound v, open if open, leaves out more values than the bound w,
	// open if wOpen, or w is nil, of upper bounds if upper.
	tighter := func(v any, open bool, w any, wOpen, upper bool) bool {
		if w == nil {
			return true
		}
		n := compareValues(v, w)
		if upper {
			n = -n
		}
		return n > 0 || n == 0 && open && !wOpen
	}
	for _, position := range key {
		if v, ok := pinOf(columns, terms, position, true); ok {
			if a.Points == nil {
				a.Pins = append(a.Pins, v)
			} else {
				a.After = append(a.After, v)
			}
			continue
		}
		if in := slices.IndexFunc(terms, func(t accessTerm) bool { return t.position == position && t.op == stmt.OpIn }); in >= 0 && a.Points == nil {
			a.Points = terms[in].points
			continue
		}
		for _, t := range terms {
			open := t.op == stmt.OpLess || t.op == stmt.OpGreater
			switch {
			case t.position != position:
			case (t.op == stmt.OpLess || t.op == stmt.OpLessOrEqual) && tighter(t.value, open, a.Upper, a.UpperOpen, true):
				a.Upper, a.UpperOpen = t.value, open
			case (t.op == stmt.OpGreater || t.op == stmt.OpGreaterOrEqual) && tighter(t.value, open, a.Lower, a.LowerOpen, false):
				a.Lower, a.LowerOpen = t.value, open
			}
		}
		break
	}
	if a.Points == nil {
		a.Ranges = rangesOf(columns, terms, key, a)
	}
	return a
}

// Ends gives the one min or max of a column that is all that the select s of one table of the columns computes, or nothing.
// serving is the number of the conditions of s that [ChosenAccess] gets.
func Ends(columns []TableColumn, s *stmt.Select, serving int) []AccessEnd {
	if s.Joins != nil || s.Body != nil {
		return nil
	}
	return endsOf(s, serving < len(s.Where), func(n stmt.Name) int { return ColumnOf(columns, n) })
}

// endsOf is [Ends] of s, which is filtered by a condition that serves no access or not, and whose names resolve gives the
// positions of, or -1.
func endsOf(s *stmt.Select, filtered bool, resolve func(stmt.Name) int) []AccessEnd {
	if len(s.GroupBy) > 0 || s.Distinct {
		return nil
	}
	var calls []stmt.Expression
	var plain func(e stmt.Expression) bool
	plain = func(e stmt.Expression) bool {
		if e.Kind == stmt.ExprWindow {
			return false
		}
		if e.Kind == stmt.ExprAggregate {
			if !slices.ContainsFunc(calls, e.Same) {
				calls = append(calls, e)
			}
			return true
		}
		return !slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return !plain(o) })
	}
	computed := slices.Clone(s.Having)
	for _, r := range s.Results {
		computed = append(computed, r.Value.Expression)
	}
	for _, o := range s.OrderBy {
		computed = append(computed, o.Expression)
	}
	if slices.ContainsFunc(computed, func(e stmt.Expression) bool { return !plain(e) }) || len(calls) != 1 {
		return nil
	}
	call := calls[0]
	if call.Aggregate != stmt.AggMin && call.Aggregate != stmt.AggMax || len(call.Operands) != 1 || call.Operands[0].Kind != stmt.ExprColumn {
		return nil
	}
	position := resolve(call.Operands[0].Column)
	if position < 0 {
		return nil
	}
	return []AccessEnd{{Position: position, Min: call.Aggregate == stmt.AggMin, Filtered: filtered}}
}

// RangeSides gives the OR c with those conditions of its sides that can make ranges of a key, each value a literal, or false for
// an OR with a side that has none. args are the arguments of the select. A condition whose value is an expression or a
// subquery makes none: it is computed when a row reaches it.
func RangeSides(c stmt.Condition, args []any) (stmt.Condition, bool) {
	or := stmt.Condition{Operator: stmt.OpOr}
	computed := func(t stmt.Term) bool { return t.Expression.Present() || t.Subquery > 0 }
	for _, side := range c.Sides {
		var serving []stmt.Condition
		for _, in := range side {
			if in.Column.Raw == "" || in.Sides != nil || in.Expression.Present() || in.TestsValue() {
				continue
			}
			term := stmt.Condition{Column: in.Column, Operator: in.Operator}
			switch in.Operator {
			case stmt.OpIn:
				if in.Value.Subquery > 0 || slices.ContainsFunc(in.List, computed) {
					continue
				}
				for _, t := range in.List {
					term.List = append(term.List, LiteralTerm(BoundValue(t, args)))
				}
			case stmt.OpEqual, stmt.OpLess, stmt.OpLessOrEqual, stmt.OpGreater, stmt.OpGreaterOrEqual:
				if computed(in.Value) {
					continue
				}
				term.Value = LiteralTerm(BoundValue(in.Value, args))
			case stmt.OpIsNull:
			default:
				continue
			}
			serving = append(serving, term)
		}
		if serving == nil {
			return or, false
		}
		or.Sides = append(or.Sides, serving)
	}
	return or, true
}

// placed is the end e in the access a by the key of the columns, for the terms, or nil if the rows that the key has together
// do not come in the order of the column of e: it has to be a column that a pins, or the one after those. backward is
// whether the access reads the key backward for it.
func (e AccessEnd) placed(columns []TableColumn, terms []accessTerm, key []int, descending []bool, a Access) (end *AccessEnd, backward bool) {
	at := slices.Index(key, e.Position)
	if at < 0 || at > len(a.Pins) {
		return nil, false
	}
	// A column that a condition pins has one value, and needs no direction.
	if _, pinned := pinOf(columns, terms, e.Position, true); !pinned {
		backward = descending[at] == e.Min
	}
	on := map[int]int{}
	for _, t := range terms {
		on[t.position]++
	}
	e.Served = !e.Filtered
	for _, t := range terms {
		at := slices.Index(key, t.position)
		switch {
		case t.op == stmt.OpIsNotNull:
			e.Served = e.Served && (t.position == e.Position || !takesNull(columns[t.position]))
		case t.op == stmt.OpOr || t.op == stmt.OpNotEqual || at < 0 || at > len(a.Pins):
			e.Served = false
		case t.op == stmt.OpEqual || t.op == stmt.OpIsNull || t.op == stmt.OpIn:
			e.Served = e.Served && on[t.position] == 1 && (at < len(a.Pins)) == (t.op != stmt.OpIn)
		default:
			e.Served = e.Served && at == len(a.Pins) && a.Points == nil
		}
	}
	return &e, backward
}

// beats reports whether a wins over the candidate b before it, for a select with ORDER BY and LIMIT if limited: by the
// first of these in which they differ.
func (a Access) beats(b Access, limited bool) bool {
	ranks := func(a Access) []bool {
		return []bool{a.Points == nil, a.End != nil && a.End.Served, limited && a.Delivered, a.Lower != nil || a.Upper != nil, a.Ranges != nil,
			a.Delivered || a.End != nil, a.Index == "" || a.Covering}
	}
	if a.Held() != b.Held() {
		return a.Held() > b.Held()
	}
	of, other := ranks(a), ranks(b)
	for i := range of {
		if of[i] != other[i] {
			return of[i]
		}
	}
	return false
}

// covers reports whether the key, whose columns are at the positions, has every column that the statement names.
func covers(columns []TableColumn, key []int) bool {
	for i, c := range columns {
		if !c.Unnamed && !slices.Contains(key, i) {
			return false
		}
	}
	return true
}

// ChosenAccess of the select s with WHERE or ORDER BY of the table of the columns, in the order of
// the table, with the indexes, in the order in which they were created, and with the arguments args as
// for [TypeRule], by the rules of slice 9 as the roadmap states them: the key of an index is its
// columns followed by the columns of the primary key that it does not hold, and a column is pinned by
// = or by IS NULL. A WHERE that pins the whole primary key with = reads its row. Otherwise the index,
// or the primary key, that has the most leading columns of its key pinned wins, and of those with as
// many, one with a range on the next column; a tie goes to the primary key, then to the index created
// first; and when the primary key wins with nothing pinned and nothing bounded, every row is read.
// Before these, as in slice 7, a WHERE that compares a column with NULL, or tests the primary key with
// IS NULL, reads no row.
//
// The first IN of a list on a column that nothing else pins holds that column to each value of the list in
// turn, and counts as a pin of it in the choice. One IN serves an access, and one on a later column of
// the key ends what the key holds, as a column without a condition does. With = and one IN on every column
// of the primary key, its rows are read whatever the indexes. Of the candidates that pin as many columns, one
// without an IN comes first. The column has several values, so in an ORDER BY it is as one that nothing pins.
//
// What the roadmap leaves open is as the builder of slice 9 decided it, in the todo: a column is
// pinned by the first condition in the order of the text that pins it; IS NULL pins only a column
// that takes NULL, since no row has NULL in another; and the bounds of the range are the tightest of
// the conditions with <, <=, >, and >= on the column, where of two at one value the open one is the
// tighter.
//
// With an ORDER BY, the rules of slice 13 as they were agreed: among the candidates that pin as many
// columns, with a LIMIT one that delivers the order wins over one that only has a range, and without a
// LIMIT a range wins over the order, and then the order over none; then the primary key, and then the
// index created first. No row and the row of one primary key deliver every order, forward. A
// candidate delivers the order when, with the columns that the WHERE pins taken out of its key and
// out of the ORDER BY, what is left of the ORDER BY is the start of what is left of the key, every
// column in the direction of the key, forward, or every one in the other, backward; an ORDER BY of
// pinned columns alone is delivered forward. The access is Sorted where it does not deliver the order.
// A LIMIT without ORDER BY changes nothing in the choice.
//
// Three more rules of [docs/roadmap.md] have their place among these. For the one min or max ends of a select, a candidate
// whose key has the rows in the order of its column, of which the first gives the value whatever else the row holds, comes
// before those with a range, as the order does under a LIMIT; one that has to look for a row that passes comes where the
// order comes without a LIMIT. An OR that makes ranges of the key comes after a range that all rows have to be in. And of the
// candidates that are still alike, one whose index holds every column that the statement names comes before one that
// looks up the row, where the primary key, which is the row, looks up none.
//
// It reports false for a select that SQLite or s4ql refuses, as [KeyAccess] gives "" for one, also
// for a column of the ORDER BY that the table does not have, and for an argument of the LIMIT that is
// no int64 from 0, which s4ql refuses, for a select with a scalar subquery of slice 15, and for one
// with an expression, which [HasExpression] reports, and for a name of its select list that is no
// column of the table. The ORDER BY is the one that [AccessOrder] gives.
func ChosenAccess(columns []TableColumn, indexes []TableIndex, s *stmt.Select, args []any, ends ...AccessEnd) (Access, bool) {
	if resultMissing(columns, s) {
		return Access{}, false
	}
	if slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool { return o.Position > 0 }) {
		s = Named(s, columns)
	}
	if s.Results != nil {
		if slices.ContainsFunc(s.OrderBy, func(o stmt.OrderColumn) bool { return o.Result == 0 && ColumnOf(columns, o.Name) < 0 }) {
			return Access{}, false
		}
		resolved := *s
		resolved.OrderBy = AccessOrder(s)
		s = &resolved
	}
	// flat has the conditions of the sides of an OR as if they were its own.
	flat := *s
	flat.Where = Leaves(s.Where)
	if _, status := MissingColumn(columns, &flat); HasExpression(&flat) || status != NameOK || len(args) != flat.Parameters() || ConditionRule("t", columns, &flat, args) != "" || s.Subqueries != nil {
		return Access{}, false
	}
	if s.Limit.Parameter > 0 {
		if n, ok := args[s.Limit.Parameter-1].(int64); !ok || n < 0 {
			return Access{}, false
		}
	}
	ordered := s.OrderBy != nil || len(s.GroupBy) > 0
	terms := accessTerms(columns, s.Where, args)
	for _, t := range terms {
		if neverTrue(columns, t) {
			return Access{None: true, Delivered: ordered}, true
		}
	}
	primary := KeyOf(columns)
	pin := func(position int, byNull bool) (any, bool) { return pinOf(columns, terms, position, byNull) }
	get := Access{Get: true, Delivered: ordered}
	for _, position := range primary {
		v, ok := pin(position, false)
		if !ok {
			get.Pins = nil
			break
		}
		get.Pins = append(get.Pins, v)
	}
	if get.Pins != nil {
		return get, true
	}
	// pinned reports whether a condition pins the column at the position.
	pinned := func(position int) bool {
		_, ok := pin(position, true)
		return ok
	}
	// delivers reports whether a scan by the key, whose columns hold the positions in the directions
	// of descending, gives the rows in the order of the ORDER BY, and whether it gives them backward.
	delivers := func(key []int, descending []bool) (delivered, backward bool) {
		if len(s.GroupBy) > 0 {
			return deliversGroups(columns, s, key, descending), false
		}
		var restKey []int
		var restDescending []bool
		for i, position := range key {
			if !pinned(position) {
				restKey, restDescending = append(restKey, position), append(restDescending, descending[i])
			}
		}
		var rest []stmt.OrderColumn
		for _, c := range s.OrderBy {
			if !pinned(ColumnOf(columns, c.Name)) {
				rest = append(rest, c)
			}
		}
		if len(rest) > len(restKey) {
			return false, false
		}
		for i, c := range rest {
			turned := c.Descending != restDescending[i]
			switch {
			case ColumnOf(columns, c.Name) != restKey[i]:
				return false, false
			case i == 0:
				backward = turned
			case turned != backward:
				return false, false
			}
		}
		return true, backward
	}
	// fitted is the access of a scan by the key of the index of the name, or of the primary key, whose
	// columns are held in the directions of descending.
	fitted := func(name string, key []int, descending []bool) Access {
		a := fitAccess(columns, terms, key)
		a.Index = name
		if ordered {
			a.Delivered, a.Backward = delivers(key, descending)
			a.Sorted = !a.Delivered
		}
		if len(ends) > 0 {
			a.End, a.Backward = ends[0].placed(columns, terms, key, descending, a)
		}
		a.Covering = name != "" && covers(columns, key)
		return a
	}
	best := fitted("", primary, make([]bool, len(primary)))
	if best.Points != nil && best.Held() == len(primary) {
		return best, true
	}
	for _, ix := range indexes {
		var key []int
		var descending []bool
		for _, c := range ix.Columns {
			key, descending = append(key, c.Position), append(descending, c.Descending)
		}
		for _, position := range primary {
			if !slices.Contains(key, position) {
				key, descending = append(key, position), append(descending, false)
			}
		}
		if a := fitted(ix.Name, key, descending); a.beats(best, s.Limited()) {
			best = a
		}
	}
	if best.Index == "" && best.Held() == 0 && best.Lower == nil && best.Upper == nil && best.Ranges == nil && best.End == nil {
		return Access{Full: true, Delivered: best.Delivered, Backward: best.Backward, Sorted: best.Sorted}, true
	}
	return best, true
}

// Same reports whether the accesses a and b read the same rows: of the same kind, by the same index,
// as SQLite compares names, with pins and bounds of the same values, as SQLite compares them, so that
// 0.0 is -0.0, and with the same bounds open.
func (a Access) Same(b Access) bool {
	equal := func(x, y any) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return reflect.TypeOf(x) == reflect.TypeOf(y) && compareValues(x, y) == 0
	}
	if a.None != b.None || a.Get != b.Get || a.Full != b.Full || nameOf(Quote(a.Index), 0).Fold() != nameOf(Quote(b.Index), 0).Fold() || (a.Points == nil) != (b.Points == nil) ||
		(a.Ranges == nil) != (b.Ranges == nil) || (a.End == nil) != (b.End == nil) || a.Covering != b.Covering || a.End != nil && a.Backward != b.Backward ||
		!slices.EqualFunc(a.Pins, b.Pins, equal) || !slices.EqualFunc(a.Points, b.Points, equal) || !slices.EqualFunc(a.After, b.After, equal) {
		return false
	}
	return equal(a.Lower, b.Lower) && equal(a.Upper, b.Upper) && (a.Lower == nil || a.LowerOpen == b.LowerOpen) && (a.Upper == nil || a.UpperOpen == b.UpperOpen) &&
		a.Delivered == b.Delivered && a.Sorted == b.Sorted && (!a.Delivered || a.Backward == b.Backward)
}

// String of the access in words, with its values: "no row", "a get of one key" and the key, "a scan
// of every row", or a scan by the primary key or by an index, with the number of columns that it
// pins and their values, if any, the values of an IN that it looks up, if any, and its bounds, if any, such as `a scan of the index i with 2 pinned
// []interface {}{1, "a"} from a lower bound (3`, where ( and ) are open and [ and ] closed; and for a
// select with ORDER BY ", delivered forward", ", delivered backward", or ", sorted" after that.
func (a Access) String() string {
	var s string
	switch {
	case a.None:
		s = "no row"
	case a.Get:
		s = fmt.Sprintf("a get of one key %#v", a.Pins)
	case a.Full:
		s = "a scan of every row"
	default:
		s = "a scan"
		if a.Index != "" {
			s += " of the index " + a.Index
		}
		if len(a.Pins) > 0 {
			s += fmt.Sprintf(" with %v pinned %#v", len(a.Pins), a.Pins)
		}
		if a.Points != nil {
			s += fmt.Sprintf(" of each of %#v", a.Points)
		}
		if len(a.After) > 0 {
			s += fmt.Sprintf(" and then %v pinned %#v", len(a.After), a.After)
		}
		if a.Lower != nil {
			s += fmt.Sprintf(" from a lower bound %v%#v", map[bool]string{true: "(", false: "["}[a.LowerOpen], a.Lower)
		}
		if a.Upper != nil {
			s += fmt.Sprintf(" to an upper bound %#v%v", a.Upper, map[bool]string{true: ")", false: "]"}[a.UpperOpen])
		}
		if a.Ranges != nil {
			s += " of the ranges of an OR"
		}
		if a.Covering {
			s += " that covers the statement"
		}
		if a.End != nil {
			s += " from its end " + map[bool]string{true: "backward", false: "forward"}[a.Backward]
		}
	}
	switch {
	case a.Delivered && a.Backward:
		s += ", delivered backward"
	case a.Delivered:
		s += ", delivered forward"
	case a.Sorted:
		s += ", sorted"
	}
	return s
}

// IndexRule of the create index or the drop index s, on a database whose tables, by the folds of
// their names as [stmt.Name.Fold] gives them, have the columns, and whose indexes are the folds of
// the names in indexes: SQLite's message, or "" if SQLite runs the statement. A create index gives
// `no such table: main.<table>`, then `there is already a table named <index>`, then `index <index>
// already exists`, then `no such column` for the first column in the order of the text that the table
// does not have, with SQLite's question about quotes for a name in double quotes, in the order in
// which SQLite checks them; a drop index gives `no such index: <index>`, also for the name of a
// table. With IF NOT EXISTS and an index of the name, and with IF EXISTS and none, it is "", as
// SQLite does nothing there, which [ExistsRule] says. The names are as the statement writes them,
// without their quotes. The rule does not know the length limit, nor a read-only transaction.
func IndexRule(tables map[string][]TableColumn, indexes map[string]bool, s stmt.Statement) string {
	if ExistsRule(tables, indexes, s) != "" {
		return ""
	}
	switch s := s.(type) {
	case *stmt.CreateIndex:
		columns, ok := tables[s.Table.Fold()]
		switch {
		case !ok:
			return "no such table: main." + s.Table.Value
		case tables[s.Index.Fold()] != nil:
			return "there is already a table named " + s.Index.Value
		case indexes[s.Index.Fold()]:
			return "index " + s.Index.Value + " already exists"
		}
		for _, c := range s.Columns {
			if ColumnOf(columns, c.Name) < 0 {
				if c.Name.Raw[0] == '"' {
					return `no such column: "` + c.Name.Value + `" - should this be a string literal in single-quotes?`
				}
				return "no such column: " + c.Name.Value
			}
		}
	case *stmt.DropIndex:
		if !indexes[s.Index.Fold()] {
			return "no such index: " + s.Index.Value
		}
		if strings.HasPrefix(s.Index.Fold(), "sqlite_autoindex_") {
			return "index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped"
		}
	}
	return ""
}

// ExistsRule of the statement s, on a database whose tables, by the folds of their names as
// [stmt.Name.Fold] gives them, have the columns, and whose indexes are the folds of the names in
// indexes: why SQLite does nothing for a statement of IF NOT EXISTS or IF EXISTS of slice 10, or ""
// where it does what the plain statement does, with its errors, and for every statement without the
// clause. A table and an index share their names.
//
//   - A create table with IF NOT EXISTS does nothing where a table has its name: "a table of the
//     name exists", whatever its columns are. Where an index has the name, SQLite gives the plain
//     statement's error.
//   - A drop table with IF EXISTS does nothing where no table has its name: "no table of the name
//     exists", or "no table of the name exists, and an index has it".
//   - A create index with IF NOT EXISTS does nothing where its table exists, no table has the name of
//     the index, and an index has it, on any table: "an index of the name exists", or "an index of
//     the name exists, and the table lacks a column of the statement", as SQLite looks for the
//     columns only after the index. Without its table, and with a table of the name of the index,
//     SQLite gives the errors of the plain statement, which [IndexRule] gives, first.
//   - A drop index with IF EXISTS does nothing where no index has its name: "no index of the name
//     exists", or "no index of the name exists, and a table has it".
//
// SQLite stops a statement that does nothing before the length limit and before it writes, so the
// rule needs neither to know the limit nor whether the transaction is read-only.
func ExistsRule(tables map[string][]TableColumn, indexes map[string]bool, s stmt.Statement) string {
	switch s := s.(type) {
	case *stmt.CreateTable:
		if s.IfNotExists && tables[s.Table.Fold()] != nil {
			return "a table of the name exists"
		}
	case *stmt.DropTable:
		switch {
		case !s.IfExists || tables[s.Table.Fold()] != nil:
		case indexes[s.Table.Fold()]:
			return "no table of the name exists, and an index has it"
		default:
			return "no table of the name exists"
		}
	case *stmt.CreateIndex:
		columns, ok := tables[s.Table.Fold()]
		if !s.IfNotExists || !ok || tables[s.Index.Fold()] != nil || !indexes[s.Index.Fold()] {
			return ""
		}
		if slices.ContainsFunc(s.Columns, func(c stmt.IndexColumn) bool { return ColumnOf(columns, c.Name) < 0 }) {
			return "an index of the name exists, and the table lacks a column of the statement"
		}
		return "an index of the name exists"
	case *stmt.DropIndex:
		switch {
		case !s.IfExists || indexes[s.Index.Fold()]:
		case tables[s.Index.Fold()] != nil:
			return "no index of the name exists, and a table has it"
		default:
			return "no index of the name exists"
		}
	}
	return ""
}

// TwiceRule of the select q, which SQLite prepares, of one table of the columns: s4ql's "not supported"
// for a term of ORDER BY or of GROUP BY that an earlier one of the clause is too, where one is
// written with its table and one is not, or only the table tells what one stands for; or "". The statement
// pass refuses the other repetitions.
func TwiceRule(columns []TableColumn, q *stmt.Select) string {
	const twice = "s4ql: not supported: column named twice in %v (at offset %v)"
	var bare func(e stmt.Expression) stmt.Expression
	bare = func(e stmt.Expression) stmt.Expression {
		e.Column.Qualifier = ""
		e.Operands = slices.Clone(e.Operands)
		for i, o := range e.Operands {
			e.Operands[i] = bare(o)
		}
		return e
	}
	named := Named(q, columns)
	seen := map[int]bool{}
	for i, o := range named.OrderBy {
		position := ColumnOf(columns, OrderedName(q, o))
		if position < 0 && o.Result > 0 {
			position = -o.Result
		}
		if o.Expression.Present() || o.Group > 0 || position == -1 && o.Result == 0 {
			continue
		}
		if seen[position] {
			return fmt.Sprintf(twice, "ORDER BY", q.OrderBy[i].Name.Offset)
		}
		seen[position] = true
	}
	var terms []stmt.Expression
	for i, e := range named.GroupBy {
		term := bare(e)
		if slices.ContainsFunc(terms, term.Equal) {
			return fmt.Sprintf(twice, "GROUP BY", q.GroupOffsets[i])
		}
		terms = append(terms, term)
	}
	groups := map[int]bool{}
	for _, o := range named.OrderBy {
		at := o.Name.Offset
		if o.Expression.Present() {
			at = o.Expression.Span.Start
		}
		if o.Group > 0 && groups[o.Group] {
			return fmt.Sprintf(twice, "ORDER BY", at)
		}
		groups[o.Group] = true
	}
	return ""
}

// OrderRule of the select, the update, or the delete s, which SQLite prepares, with the arguments args as SQLite binds them, whose tables columnsOf
// gives, by the name, as the table stores it, and its columns, in the order of the table: s4ql's "not
// supported" for the first LIMIT, of a scalar subquery of s in the order of the text and then of the
// select itself, whose ORDER BY does not hold every column of the primary key of its table, or of another
// unique set of which no column takes NULL, as uniqueOf gives those of a table, or that
// has no ORDER BY; or "". A column that a condition pins counts as one of the ORDER BY, and a list that is the same in all
// rows that tie needs none. A nil uniqueOf is for tables without another. It comes after
// every other refusal of the statement before the statement reads a row: those of the types of its values and
// of the argument of a LIMIT. A table that columnsOf does not give, with nil columns, decides nothing, as
// SQLite does not prepare such a statement, and neither does a join, which [JoinModel] judges.
func OrderRule(s stmt.Statement, args []any, columnsOf func(name string) (string, []TableColumn), uniqueOf func(table string, columns []TableColumn) []UniqueSet) string {
	var limited []*stmt.Select
	switch s := s.(type) {
	case *stmt.Select:
		for i := range s.Subqueries {
			limited = append(limited, &s.Subqueries[i])
		}
		limited = append(limited, s)
	case *stmt.Update:
		for i := range s.Subqueries {
			limited = append(limited, &s.Subqueries[i])
		}
	case *stmt.Delete:
		for i := range s.Subqueries {
			limited = append(limited, &s.Subqueries[i])
		}
	}
	exists := existsOf(s)
	sets := setsOf(s)
	tables := func(n stmt.Name) JoinTable {
		name, columns := columnsOf(n.Value)
		if columns == nil || uniqueOf == nil {
			return JoinTable{Columns: columns}
		}
		return JoinTable{Columns: columns, Indexes: uniqueIndexes(uniqueOf(name, columns))}
	}
	lateral := func(subquery int) bool {
		sel, ok := s.(*stmt.Select)
		return ok && outside(&sel.Subqueries[subquery-1], func(n stmt.Name) JoinTable {
			_, columns := columnsOf(n.Value)
			return JoinTable{Columns: columns}
		})
	}
	for i, q := range limited {
		if !q.Limited() || q.Random || len(q.Joins) > 0 || slices.Contains(exists, i+1) {
			// The order of the rows does not decide whether there is one, and a random one is what the statement asks for.
			continue
		}
		name, columns := columnsOf(q.Table.Value)
		if columns == nil {
			continue
		}
		if q == s || slices.Contains(sets, i+1) {
			var outer *stmt.Select
			if q != s {
				outer = aroundOf(s)
			}
			if _, ok := inOrderUnder(q, outer, tables, args); !ok {
				return fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tieOf(q), q.Limit.Span.Start)
			}
			continue
		}
		if rule := orderRuleOf(name, columns, Named(q, columns), uniqueOf, lateral); rule != "" {
			return rule
		}
	}
	return ""
}

// orderRuleOf the select q with a LIMIT, of the table of the name and the columns: its refusal by
// [OrderRule], or "". lateral reports whether the subquery of a number is correlated.
func orderRuleOf(name string, columns []TableColumn, q *stmt.Select, uniqueOf func(table string, columns []TableColumn) []UniqueSet, lateral func(subquery int) bool) string {
	if len(q.GroupBy) > 0 {
		ordered := map[int]bool{}
		for _, o := range q.OrderBy {
			if o.Group > 0 {
				ordered[o.Group] = true
			}
		}
		if len(ordered) < len(q.GroupBy) {
			return fmt.Sprintf("s4ql: not supported: LIMIT without ORDER BY on every GROUP BY column (at offset %v)", q.Limit.Span.Start)
		}
		return ""
	}
	var sets []UniqueSet
	if uniqueOf != nil {
		sets = uniqueOf(name, columns)
	}
	table := JoinTable{Columns: columns, Indexes: uniqueIndexes(sets)}
	m := newJoinModel(q, []JoinTable{table})
	m.outside = lateral
	has := func(position int) bool {
		return slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool { return ColumnOf(columns, OrderedName(q, o)) == position })
	}
	if q.Distinct {
		// An ORDER BY can name only the one result column, so no two rows tie in it.
		none := func(int) bool { return false }
		if q.OrderBy == nil {
			if _, ok := TellsApart(columns, sets, none, m.pinned(0)); ok {
				return ""
			}
			if _, ok := m.showsAlike(func(int) columnSet { return none }, lateral); ok {
				return ""
			}
			return fmt.Sprintf("s4ql: not supported: LIMIT on SELECT DISTINCT without ORDER BY (at offset %v)", q.Limit.Span.Start)
		}
		return ""
	}
	if numbered(q, columns) {
		return ""
	}
	if _, ok := TellsApart(columns, sets, has, m.pinned(0)); ok {
		return ""
	}
	if _, ok := m.showsAlike(func(int) columnSet { return has }, lateral); ok {
		return ""
	}
	if q.OrderBy == nil {
		return fmt.Sprintf("s4ql: not supported: LIMIT without ORDER BY (at offset %v)", q.Limit.Span.Start)
	}
	return fmt.Sprintf("s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset %v)", q.Limit.Span.Start)
}

// aroundOf gives the select s, or one of the table of an update or a delete.
func aroundOf(s stmt.Statement) *stmt.Select {
	switch s := s.(type) {
	case *stmt.Select:
		return s
	case *stmt.Update:
		return &stmt.Select{Table: s.Table}
	case *stmt.Delete:
		return &stmt.Select{Table: s.Table}
	}
	return nil
}

// uniqueIndexes gives an index for each of the sets.
func uniqueIndexes(sets []UniqueSet) (indexes []TableIndex) {
	for _, s := range sets {
		ix := TableIndex{Name: s.Index, Unique: true}
		for _, position := range s.Columns {
			ix.Columns = append(ix.Columns, IndexKeyColumn{Position: position})
		}
		indexes = append(indexes, ix)
	}
	return indexes
}

// TellsApart reports whether columns, those at the positions of which has is true, tell the rows of the table of
// the columns apart: whether they hold its primary key, or all columns of one of its unique sets, none of which takes
// NULL. A column that pinned has, of one value in every row, which is not NULL, is one too, whether or not it takes NULL.
// index is the name of that set, and "" where they hold more than one, or the primary key, and need no index.
func TellsApart(columns []TableColumn, sets []UniqueSet, has, pinned columnSet) (index string, ok bool) {
	held := 0
	for _, set := range append([]UniqueSet{{Columns: KeyOf(columns)}}, sets...) {
		n := 0
		for _, position := range set.Columns {
			if pinned(position) || has(position) && !takesNull(columns[position]) {
				n++
			}
		}
		if n == len(set.Columns) {
			held, index = held+1, set.Index
		}
	}
	if held != 1 {
		index = ""
	}
	return index, held > 0
}

// numbered reports whether the ORDER BY of the select q, of a table of the columns, has the alias of a row_number
// and each term of its PARTITION BY, so that no two rows tie.
func numbered(q *stmt.Select, columns []TableColumn) bool {
	return slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool {
		if o.Result == 0 {
			return false
		}
		n := q.Results[o.Result-1].Value.Expression
		return n.Kind == stmt.ExprWindow && n.Window.Function == stmt.WindowRowNumber && !slices.ContainsFunc(n.PartitionBy(), func(p stmt.Expression) bool {
			return !slices.ContainsFunc(q.OrderBy, func(o stmt.OrderColumn) bool {
				if p.Kind == stmt.ExprColumn {
					return ColumnOf(columns, p.Column) >= 0 && ColumnOf(columns, OrderedName(q, o)) == ColumnOf(columns, p.Column)
				}
				return o.Result > 0 && q.Results[o.Result-1].Value.Expression.Equal(p)
			})
		})
	})
}

// AccessOrder of the select q: the terms of its ORDER BY by which its access delivers or sorts its
// rows, each as of the column that it orders by. A term of an alias of a column orders by that column,
// and one of an alias of a literal, a parameter, or EXISTS by one value for every row, so it is left
// out. With an alias of another expression, the rows are sorted after the access, which reads them as
// for no ORDER BY, so there are none.
func AccessOrder(q *stmt.Select) []stmt.OrderColumn {
	var order []stmt.OrderColumn
	for _, o := range q.OrderBy {
		if o.Result == 0 {
			order = append(order, o)
			continue
		}
		r := q.Results[o.Result-1]
		switch e := r.Value.Expression; {
		case r.Column.Raw != "":
			order = append(order, stmt.OrderColumn{Name: r.Column, Descending: o.Descending})
		case e.Present() && e.Kind != stmt.ExprExists:
			return nil
		}
	}
	return order
}

// OrderedName of the term o of the ORDER BY of the select q: the name of the column that it orders
// by, its own, or that of the column of the result column whose alias it is; or the zero Name for an
// alias of a value, an expression, a literal, or a parameter, which orders by no column.
func OrderedName(q *stmt.Select, o stmt.OrderColumn) stmt.Name {
	if o.Result == 0 {
		return o.Name
	}
	return q.Results[o.Result-1].Column
}

// OrderRefusal reports whether message is of a kind of refusal that [OrderRule] gives.
func OrderRefusal(message string) bool {
	return strings.HasPrefix(message, "s4ql: not supported: LIMIT without ORDER BY on every GROUP BY column (at offset ") || strings.HasPrefix(message, "s4ql: not supported: LIMIT without ORDER BY") ||
		strings.HasPrefix(message, "s4ql: not supported: LIMIT on SELECT DISTINCT without ORDER BY") || strings.HasPrefix(message, "s4ql: not supported: LIMIT under an ORDER BY that can tie")
}
